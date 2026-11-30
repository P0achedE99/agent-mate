package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// Worker 运行时失败落表的相关常量。
const (
	// failureKindJob / failureKindConsumer 是落表的两个失败类别（迁移 000064
	// 的 CHECK 同口径）：job=周期任务返回错误，consumer=队列消费重试耗尽。
	failureKindJob      = "job"
	failureKindConsumer = "consumer"
	// failureMessageRunes 是落表错误原文的截断长度（按 rune）：错误文本可能
	// 极长（如包着 SQL 语句），截断避免单行失败记录无界膨胀。
	failureMessageRunes = 500
	// failureKeepDays 是失败记录的保留天数：监控页只看最近 24 小时，落表是
	// 排障回溯用的，30 天足够；过期的行由 workerfail.prune 任务清理。
	failureKeepDays = 30
	// failureWriteBudget 是单次写入 / 清理的时间上限：只约束后台写入协程与
	// 清理任务本身，绝不落在任务与消费的失败路径上。
	failureWriteBudget = 5 * time.Second
	// failureQueueSize 是异步落表的有界队列长度：数据库挂起时新事件在队列
	// 满后直接丢弃（限频告警），调用方永远不会阻塞等待。
	failureQueueSize = 256
	// failureDropWarnInterval 是队列满丢弃的告警限频间隔：丢弃只影响排障
	// 辅助数据，不值得每个事件刷一条 warn。
	failureDropWarnInterval = 30 * time.Second
	// failureFlushWait 是进程退出时尽力刷完队列的等待上限：落表是辅助数据，
	// 不能拖慢优雅退出。
	failureFlushWait = 2 * time.Second
)

// 归一化只用于计算 error_hash：根因文本常带可变 ID（消息 ID、任务 ID、行数
// 等），不归一的话同类错误会按不同 ID 拆成很多行，去重合并就失效了。先替换
// UUID（否则其中的数字段会先被数字规则吃掉），再把连续数字换成占位符。
var (
	failureUUIDPattern   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	failureNumberPattern = regexp.MustCompile(`\d+`)
)

// workerFailure 是 worker_failures 表的行模型（见迁移 000064）。
type workerFailure struct {
	ID              string    `gorm:"column:id"`
	Kind            string    `gorm:"column:kind"`
	Name            string    `gorm:"column:name"`
	ErrorHash       string    `gorm:"column:error_hash"`
	ErrorMessage    string    `gorm:"column:error_message"`
	Count           int       `gorm:"column:count"`
	FirstOccurredAt time.Time `gorm:"column:first_occurred_at"`
	LastOccurredAt  time.Time `gorm:"column:last_occurred_at"`
}

func (workerFailure) TableName() string { return "worker_failures" }

// failureEvent 是一条待写入的失败事件：Record 在调用方协程里只做取文本、
// 截断与哈希（都是纯内存操作），真正的数据库写入由后台协程完成。
type failureEvent struct {
	kind string
	name string
	msg  string
	hash string
	at   time.Time
}

// FailureLog 是 Worker 运行时失败的去重落表与监控取数：周期任务失败与队列
// 消费重试耗尽时经 Record 异步落表（有界队列 + 单写入协程，同 kind+name+
// 错误根因只留一行累计次数），管理员运行监控经 opsmon.FailureReporter 从
// 这里读「后台任务与队列消费」的最近失败。db 为 nil（测试与无数据库的
// 场景）时全部方法空操作；写入协程在首次 Record 时惰性启动，随 Close 收尾。
type FailureLog struct {
	db *gorm.DB
	// log 只用于写入失败与丢弃的告警；默认 Nop，由 Worker 装配时接上进程
	// 日志器（构造函数只收 db，是简报定的签名，测试构造即得静默实例）。
	log zerolog.Logger

	// once 惰性启动写入协程（监控取数的实例从不 Record，不拉协程）；
	// closed 置位后 Record 只丢弃不再入队；stop/done 用于 Close 尽力刷完。
	once   sync.Once
	ch     chan failureEvent
	stop   chan struct{}
	done   chan struct{}
	closed atomic.Bool

	// 队列满丢弃的限频告警状态（丢弃发生在调用方协程，需互斥）。
	dropMu       sync.Mutex
	dropCount    int
	lastDropWarn time.Time
}

// NewFailureLog 构造失败落表。
func NewFailureLog(db *gorm.DB) *FailureLog {
	return &FailureLog{db: db, log: zerolog.Nop()}
}

// failureText 取落表文本：业务错误的 Error() 只有「[code] 用户文案」，根因
// 在 Detail() 里（自动化、标题生成、文档入库等的失败都是这种错误）——只落
// 用户文案会让监控页看不出原因、不同根因还会合并成同一行，所以取与同处
// 日志同一口径的 Detail()（只含错误自身信息，不含请求参数与密钥值）；
// Detail 为空（未知错误）时回退 Error()。
func failureText(err error) string {
	if d := failureDetail(err); d != "" {
		return d
	}
	return err.Error()
}

// normalizeForHash 把错误文本里的可变部分（UUID、数字）换成占位符。
// 只在计算 error_hash 时使用；error_message 保留原文，排障看的仍是真实值。
func normalizeForHash(msg string) string {
	b := failureUUIDPattern.ReplaceAllString(msg, "<uuid>")
	return failureNumberPattern.ReplaceAllString(b, "<n>")
}

// failureHash 算错误摘要的稳定哈希：同一根因跨进程、跨重启必须得到同一个
// 键才能合并计数，所以用内容哈希而不是随机串或自增序号。只对截断后的文本
// 计算——前 500 字相同的错误视为同因（可变 ID 已先归一化成占位符）。
func failureHash(msg string) string {
	sum := sha256.Sum256([]byte(normalizeForHash(msg)))
	return hex.EncodeToString(sum[:16])
}

// Record 把一次失败按 (kind, name, 错误根因) 异步落表：取出文本、算好哈希
// 后投进有界队列即返回（数据库挂起时调用方最多等一次 channel 投递，纳秒
// 级），由单写入协程 upsert——首次插入 count=1、两个时间都是现在；重复出现
// 只加计数并更新最近时间，error_message 保留第一次的原文（同因失败的多次
// 变体里首因最有排查价值，且避免频繁抖动的错误文本反复改写行）。队列满即
// 丢弃并限频 warn：落表是排障辅助，绝不影响任务 / 消费本身的结果。
func (f *FailureLog) Record(_ context.Context, kind, name string, err error) {
	if f == nil || f.db == nil || err == nil || name == "" {
		return
	}
	msg := opsmon.TruncateMessage(failureText(err), failureMessageRunes)
	f.enqueue(failureEvent{
		kind: kind,
		name: name,
		msg:  msg,
		hash: failureHash(msg),
		at:   time.Now().UTC(),
	})
}

// enqueue 把事件投进有界队列（惰性启动写入协程）。队列满时丢弃并限频告警。
func (f *FailureLog) enqueue(ev failureEvent) {
	f.once.Do(func() {
		f.ch = make(chan failureEvent, failureQueueSize)
		f.stop = make(chan struct{})
		f.done = make(chan struct{})
		go f.writeLoop()
	})
	if f.closed.Load() {
		return
	}
	select {
	case f.ch <- ev:
	default:
		f.warnDrop()
	}
}

// warnDrop 记一次队列满丢弃，按固定间隔限频输出 warn（带丢弃数）。
func (f *FailureLog) warnDrop() {
	f.dropMu.Lock()
	defer f.dropMu.Unlock()
	f.dropCount++
	now := time.Now()
	if now.Sub(f.lastDropWarn) < failureDropWarnInterval {
		return
	}
	f.log.Warn().Int("dropped", f.dropCount).
		Msg("失败落表队列已满，丢弃本次记录（不影响任务与消费本身）")
	f.dropCount = 0
	f.lastDropWarn = now
}

// writeLoop 是唯一的写入协程：顺序消费队列事件做 upsert（单写入者保证同键
// 计数不会乱序）；收到停止信号后非阻塞清空余量再退出。
func (f *FailureLog) writeLoop() {
	defer close(f.done)
	for {
		select {
		case ev := <-f.ch:
			f.upsert(ev)
		case <-f.stop:
			// 已置 closed，不再有新的入队，非阻塞清空必然终止
			for {
				select {
				case ev := <-f.ch:
					f.upsert(ev)
				default:
					return
				}
			}
		}
	}
}

// upsert 执行一次带 5 秒预算的写入；失败只记 warn。
func (f *FailureLog) upsert(ev failureEvent) {
	ctx, cancel := context.WithTimeout(context.Background(), failureWriteBudget)
	defer cancel()
	row := workerFailure{
		ID:              idgen.NewID(),
		Kind:            ev.kind,
		Name:            ev.name,
		ErrorHash:       ev.hash,
		ErrorMessage:    ev.msg,
		Count:           1,
		FirstOccurredAt: ev.at,
		LastOccurredAt:  ev.at,
	}
	// 冲突目标与迁移的唯一约束 (kind, name, error_hash) 一致；count 用
	// 表内现值自增，避免并发落表互相覆盖
	if e := f.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "kind"}, {Name: "name"}, {Name: "error_hash"}},
		DoUpdates: clause.Assignments(map[string]any{
			"count":            gorm.Expr("worker_failures.count + 1"),
			"last_occurred_at": ev.at,
		}),
	}).Create(&row).Error; e != nil {
		f.log.Warn().Err(e).Str("kind", ev.kind).Str("name", ev.name).
			Msg("失败落表写入失败，已跳过（不影响任务与消费本身）")
	}
}

// Close 停止写入协程：先拒绝新事件，再尽力刷完队列里的余量，最多等
// failureFlushWait——落表是辅助数据，不能拖慢进程退出。幂等，可安全重复
// 调用（Worker.Close 与测试清理都会调）。
func (f *FailureLog) Close() {
	if f == nil || f.db == nil {
		return
	}
	if !f.closed.CompareAndSwap(false, true) {
		return
	}
	if f.ch == nil {
		return
	}
	close(f.stop)
	select {
	case <-f.done:
	case <-time.After(failureFlushWait):
		f.log.Warn().Msg("等待失败落表队列刷完超时，剩余记录放弃")
	}
}

// Prune 删除最近一次出现时间早于保留期的失败行。keepDays <= 0 按默认保留期。
// 返回错误供调用方（workerfail.prune 周期任务）按任务失败处理。
func (f *FailureLog) Prune(ctx context.Context, keepDays int) error {
	if f == nil || f.db == nil {
		return nil
	}
	if keepDays <= 0 {
		keepDays = failureKeepDays
	}
	ctx, cancel := context.WithTimeout(ctx, failureWriteBudget)
	defer cancel()
	cutoff := time.Now().UTC().AddDate(0, 0, -keepDays)
	if err := f.db.WithContext(ctx).
		Where("last_occurred_at < ?", cutoff).
		Delete(&workerFailure{}).Error; err != nil {
		return fmt.Errorf("清理过期失败记录失败: %w", err)
	}
	return nil
}

// RecentFailures 实现 opsmon.FailureReporter：返回窗口内（since 起、含当刻）
// 的最近失败，按最近发生时间倒序，最多 limit 条。count > 1 的行把累计次数
// 带进文案——管理员一眼区分偶发与持续失败；这些不是用户数据，UserID 恒为
// 空串。
func (f *FailureLog) RecentFailures(ctx context.Context, since time.Time, limit int) ([]opsmon.Failure, error) {
	if f == nil || f.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = opsmon.DefaultLimit
	}
	var rows []workerFailure
	if err := f.db.WithContext(ctx).
		Where("last_occurred_at >= ?", since).
		Order("last_occurred_at DESC").
		Limit(limit).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("查询 Worker 失败记录失败: %w", err)
	}
	out := make([]opsmon.Failure, 0, len(rows))
	for _, r := range rows {
		kind := "后台任务"
		source := opsmon.SourceWorkerJob
		if r.Kind == failureKindConsumer {
			kind = "队列消费"
			source = opsmon.SourceQueueConsumer
		}
		// 前缀 + 原因整体控制在 300 字符内：监控服务聚合时还会按同一上限
		// 再截一次，先在这里收口避免文案尾部被切掉。count 是该行生命周期
		// 内的累计值，不是连续失败次数
		cause := opsmon.TruncateMessage(r.ErrorMessage, 300)
		if r.Count > 1 {
			prefix := fmt.Sprintf("累计 %d 次：", r.Count)
			cause = prefix + opsmon.TruncateMessage(cause, 300-len([]rune(prefix)))
		}
		out = append(out, opsmon.Failure{
			Source:       source,
			ID:           r.ID,
			Kind:         kind,
			UserID:       "",
			ErrorMessage: cause,
			FailedAt:     r.LastOccurredAt,
		})
	}
	return out, nil
}

// 编译期断言：Worker 失败落表满足运行监控的取数接口。
var _ opsmon.FailureReporter = (*FailureLog)(nil)
