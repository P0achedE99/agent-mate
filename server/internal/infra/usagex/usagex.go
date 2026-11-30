// Package usagex 提供异步批量写入的用量记录器，供模型网关与 DeepSeek 网关共用。
// Record 永不阻塞业务路径：条目进带缓冲的队列，由后台 goroutine
// 按批量阈值或定时刷入 usage_logs；进程退出时 Close 排空缓冲尽量写完。
package usagex

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/time/rate"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// BusinessType 业务类型，取值与接口契约的 UsageBusinessType 一致。
type BusinessType string

const (
	BizChat            BusinessType = "chat"
	BizEmbedding       BusinessType = "embedding"
	BizRerank          BusinessType = "rerank"
	BizASR             BusinessType = "asr"
	BizTTS             BusinessType = "tts"
	BizSearch          BusinessType = "search"
	BizFetch           BusinessType = "fetch"
	BizOCR             BusinessType = "ocr"
	BizImageGeneration BusinessType = "image_generation"
	BizVideoGeneration BusinessType = "video_generation"
)

// Unit 用量计量单位。
type Unit string

const (
	UnitTokens  Unit = "tokens"
	UnitCalls   Unit = "calls"
	UnitSeconds Unit = "seconds"
	UnitPages   Unit = "pages"
	UnitChars   Unit = "chars"
	UnitImages  Unit = "images"
)

// 缓冲与刷写参数。批量够大以减少单条 INSERT 的往返，定时间隔足够短
// 让低峰期的零星记录也能及时落库。
const (
	defaultBufferSize = 4096
	defaultBatchSize  = 128
	defaultInterval   = 2 * time.Second
	writeTimeout      = 10 * time.Second
)

// Entry 是一次用量记录。UserID 为必填，其余按业务可选；
// Cost 未知填 0（零值），ProviderID/SessionID 留空表示无。
type Entry struct {
	UserID       string       // 用户 ID（uuid 字符串）
	ProviderID   string       // 渠道 ID，可空
	BusinessType BusinessType // chat/embedding/rerank/asr/tts/search/fetch/ocr
	Model        string       // 产生用量的模型 ID；语音、搜索等无模型调用留空
	Quantity     float64      // 用量数值（如 token 数、秒数、页数）
	Unit         Unit         // 计量单位
	InputTokens  int64        // 输入 token，语音类业务为 0
	OutputTokens int64        // 输出 token，语音类业务为 0
	Cost         float64      // 费用（元），未知填 0；大于 0 记为自报（cost_source=reported）
	RequestID    string       // 请求 ID，串起一次调用的全链路
	SessionID    string       // 会话 ID，非对话场景可空
}

// usageLog 是 usage_logs 表的行模型，仅本包用于写入。
type usageLog struct {
	ID           string    `gorm:"column:id"`
	UserID       string    `gorm:"column:user_id"`
	ProviderID   *string   `gorm:"column:provider_id"`
	BusinessType string    `gorm:"column:business_type"`
	Model        string    `gorm:"column:model"`
	Quantity     float64   `gorm:"column:quantity"`
	Unit         string    `gorm:"column:unit"`
	InputTokens  int64     `gorm:"column:input_tokens"`
	OutputTokens int64     `gorm:"column:output_tokens"`
	Cost         float64   `gorm:"column:cost"`
	CostSource   string    `gorm:"column:cost_source;default:unknown"`
	RequestID    string    `gorm:"column:request_id"`
	SessionID    *string   `gorm:"column:session_id"`
	CreatedAt    time.Time `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (usageLog) TableName() string { return "usage_logs" }

// store 抽象落库动作，单测用假实现替换，不必连真实数据库。
type store interface {
	insertBatch(ctx context.Context, rows []usageLog) error
}

// gormStore 用进程共享的 GORM 连接池写入。
type gormStore struct{ db *gorm.DB }

func (s gormStore) insertBatch(ctx context.Context, rows []usageLog) error {
	return s.db.WithContext(ctx).Create(&rows).Error
}

// Recorder 是异步批量用量记录器。构造后即可并发使用，进程退出前必须 Close。
type Recorder struct {
	buf      chan Entry
	st       store
	logger   zerolog.Logger
	interval time.Duration
	batch    int
	// dropLog 限制"缓冲已满"告警的频率：缓冲持续打满时每条丢弃都告警
	// 会打爆日志，丢条数不必逐条报告。
	dropLog *rate.Limiter
	// badLog 同理限制"缺用户 ID"告警的频率。
	badLog *rate.Limiter

	stopped  chan struct{} // Close 关闭它，flusher 进入排空流程
	flushed  chan struct{} // flusher 结束时关闭
	stopOnce sync.Once
}

// NewRecorder 构造记录器并启动后台刷写 goroutine。db 为 nil 时返回不落库的
// 记录器仅用于占位（开发环境装饰），正常装配路径 db 不会为 nil。
func NewRecorder(db *gorm.DB, logger zerolog.Logger) *Recorder {
	var st store
	if db != nil {
		st = gormStore{db: db}
	}
	r := &Recorder{
		buf:      make(chan Entry, defaultBufferSize),
		st:       st,
		logger:   logger.With().Str("pkg", "usagex").Logger(),
		interval: defaultInterval,
		batch:    defaultBatchSize,
		dropLog:  rate.NewLimiter(rate.Limit(1), 1),
		badLog:   rate.NewLimiter(rate.Limit(1), 1),
		stopped:  make(chan struct{}),
		flushed:  make(chan struct{}),
	}
	go r.run()
	return r
}

// Record 异步记一条用量。永不阻塞：缓冲满则丢弃并记日志
// （用量是统计数据，丢一条不值得拖慢对话主链路）；已 Close 后同样丢弃。
func (r *Recorder) Record(_ context.Context, e Entry) {
	select {
	case <-r.stopped:
		r.logger.Warn().Str("business_type", string(e.BusinessType)).Msg("记录器已关闭，该条用量未记录")
		return
	default:
	}
	select {
	case r.buf <- e:
	default:
		if r.dropLog.Allow() {
			r.logger.Warn().Str("business_type", string(e.BusinessType)).Msg("用量缓冲已满，丢弃该条记录")
		}
	}
}

// Close 停止接收新记录并排空缓冲刷入数据库，阻塞到刷写结束。
// 由进程优雅退出路径（deps.close）调用，失败只记日志不阻断退出。
func (r *Recorder) Close() {
	r.stopOnce.Do(func() { close(r.stopped) })
	<-r.flushed
}

// run 是后台刷写循环：攒批到阈值或到期即刷一次；收到停止信号后
// 把缓冲里的剩余条目全部刷完再退出。
func (r *Recorder) run() {
	defer close(r.flushed)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	pending := make([]Entry, 0, r.batch)

	flush := func() {
		if len(pending) == 0 {
			return
		}
		// 入库前先校验：user_id 列 NOT NULL，一条空用户 ID 的记录会让整批
		// INSERT 失败，同一刷写窗口内所有用户的对话用量一起丢。脏条目直接
		// 丢弃并告警，不进批（来源处应当补齐用户归属）。
		rows := make([]usageLog, 0, len(pending))
		for _, e := range pending {
			if e.UserID == "" {
				if r.badLog.Allow() {
					r.logger.Warn().Str("business_type", string(e.BusinessType)).Msg("用量缺少用户 ID，丢弃该条记录")
				}
				continue
			}
			rows = append(rows, toRow(e))
		}
		pending = pending[:0]
		if len(rows) == 0 {
			return
		}
		if r.st == nil {
			r.logger.Warn().Int("count", len(rows)).Msg("无数据库连接，该批用量未落库")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
		defer cancel()
		if err := r.st.insertBatch(ctx, rows); err != nil {
			// 整批失败时降级为逐条写，隔离坏数据：一条非法记录（如超长的
			// 业务字段）不该把同批其他用户的用量一起拖垮。
			r.logger.Error().Err(err).Int("count", len(rows)).Msg("用量批量写入失败，降级为逐条写入")
			for _, row := range rows {
				if rowErr := r.st.insertBatch(ctx, []usageLog{row}); rowErr != nil {
					r.logger.Error().Err(rowErr).Str("id", row.ID).Msg("用量单条写入失败，该条丢失")
				}
			}
		}
	}

	for {
		select {
		case e := <-r.buf:
			pending = append(pending, e)
			if len(pending) >= r.batch {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-r.stopped:
			// 排空缓冲里的剩余条目后做最后一次刷写
			for {
				select {
				case e := <-r.buf:
					pending = append(pending, e)
					if len(pending) >= r.batch {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

// toRow 把条目转成表行；ID 由应用层生成（uuid v7），可空字段转指针。
// 调用方自己算出了费用（Cost > 0）记为自报，否则保持未知等对账回填。
func toRow(e Entry) usageLog {
	row := usageLog{
		ID:           idgen.NewID(),
		UserID:       e.UserID,
		BusinessType: string(e.BusinessType),
		Model:        e.Model,
		Quantity:     e.Quantity,
		Unit:         string(e.Unit),
		InputTokens:  e.InputTokens,
		OutputTokens: e.OutputTokens,
		Cost:         e.Cost,
		CostSource:   CostSourceUnknown,
		RequestID:    e.RequestID,
		CreatedAt:    time.Now().UTC(),
	}
	if e.Cost > 0 {
		row.CostSource = CostSourceReported
	}
	if e.ProviderID != "" {
		row.ProviderID = &e.ProviderID
	}
	if e.SessionID != "" {
		row.SessionID = &e.SessionID
	}
	return row
}
