package accountdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/rs/zerolog"

	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 本模块业务错误码：15200-15209（号段 15200 起为本模块新分配，全仓与契约
// 均未使用）。密码错误统一口径「密码不正确」，不区分账号状态，不回显原因
// 细节；已注销账号统一 403；最后一个启用中的管理员不能注销（422）。
var (
	errPasswordWrong = errs.New(15200, 400, "密码不正确")
	errAccountGone   = errs.New(15201, 403, "账号已注销")
	errExportFailed  = errs.New(15202, 500, "数据导出失败，请稍后再试")
	errTooFrequent   = errs.New(15203, 429, "操作太频繁，请一小时后再试")
	errNotConfigured = errs.New(15204, 500, "该功能尚未就绪，请稍后再试")
	errLastAdmin     = authmw.ErrLastAdmin // 15205/422：最后管理员哨兵唯一定义在 authmw，指针同一 errors.Is 才成立
	// errStorageCategoryNotClearable 一键清除传了不可清除的类别（422）：
	// 知识库文件去知识库里删，头像在设置里换
	errStorageCategoryNotClearable = errs.New(15206, 422,
		"该存储类别不允许清除，只能清除对话文件与语音；知识库文件请到知识库里删除，头像请在设置中更换")
)

// PasswordVerifier 是密码校验与注销标记的能力（auth 模块经窄接口提供）：
// 密码校验与登录同一套 Argon2 哈希；MarkDeleted 吊销全部登录态并标记注销。
type PasswordVerifier interface {
	// VerifyPassword 校验当前登录密码；用户不存在或已注销返回 false。
	VerifyPassword(ctx context.Context, userID, password string) (bool, error)
	// MarkDeleted 吊销该用户全部登录态并把账号标记为已注销。
	MarkDeleted(ctx context.Context, userID string) error
	// IsDeleted 查询账号是否已注销（含用户行已硬删的情况）。
	IsDeleted(ctx context.Context, userID string) (bool, error)
	// DeletionState 返回注销状态与用户行是否仍存在：deleted=已标记注销，
	// exists=用户行还在（行没了说明清理已完成）。清理消费者用它区分
	// 「待清理」「已清理完成的重复投递」与「非注销用户」。
	DeletionState(ctx context.Context, userID string) (deleted, exists bool, err error)
	// IsLastActiveAdmin 判断该用户是否是最后一个启用中的管理员
	//（最后一个管理员不能注销自己，参照管理员停用保护的同一口径）。
	IsLastActiveAdmin(ctx context.Context, userID string) (bool, error)
}

// Exporter 是业务模块的导出能力：返回该用户在此模块产生的全部数据
// （敏感字段由各模块自行剔除）。任何一个导出器失败，整个导出失败。
type Exporter interface {
	ExportUserData(ctx context.Context, userID string) (any, error)
}

// Purger 是业务模块的清理能力：删除该用户在本模块的全部数据。实现必须
// 幂等——清理消息可能因重试被消费多次，且终局复查会把全部清理器再跑一遍。
type Purger interface {
	PurgeUserData(ctx context.Context, userID string) error
}

// ConversationCleaner 是清空全部会话的能力（chat 模块提供）：删除该用户
// 全部会话（含归档、分支与无头会话），并停止本进程进行中的生成。
type ConversationCleaner interface {
	ClearAllConversations(ctx context.Context, userID string) (int64, error)
}

// GenerationStopper 是停止该用户全部在途生成的能力（chat 模块提供）：
// 注销流程在标记之前调用，避免清理期间还有回答在往库里写。
type GenerationStopper interface {
	StopUserGenerations(ctx context.Context, userID string) error
	// ClearStopMarkers 撤销该用户会话上的跨实例停止标记（操作最终失败、
	// 账号仍可用时调用，避免标记误停 15 分钟内的无头续跑）。
	ClearStopMarkers(ctx context.Context, userID string) error
}

// TaskCanceller 是取消进行中子 agent 任务的能力（agenttask 模块提供）：
// 清空对话与注销前先取消，避免清理后任务还在往库里写。
type TaskCanceller interface {
	CancelRunningForUser(ctx context.Context, userID string) (int, error)
}

// JobCanceller 是取消在途生成作业的能力（imagegen / videogen 各自提供）：
// 作业被置为终态后，完成路径的条件更新不再生效，不会写入结果文件。
type JobCanceller interface {
	CancelRunningForUser(ctx context.Context, userID string) (int, error)
}

// ShareRevoker 是吊销该用户全部分享链接的能力（share 模块提供）：清空
// 对话后链接指向的会话已不存在，主动吊销避免留出「死链接仍可解析」的窗口。
type ShareRevoker interface {
	RevokeAllForUser(ctx context.Context, userID string) error
}

// UserHardDeleter 是用户行硬删能力（auth 模块提供）：终局复查成功之后、
// 置 done 之前单独调用。实现必须带 deleted_at 守卫并在未注销 / 0 行时
// 返回错误（不得静默成功）。
type UserHardDeleter interface {
	HardDeleteUser(ctx context.Context, userID string) error
}

// MQPublisher 是队列发布能力（生产由 mqx.Conn 提供）。发布经发布确认，
// 失败返回错误由调用方重试。
type MQPublisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

// NamedExporter 是一张有序导出器表里的一项。顺序由 registry 装配决定，
// 导出文档与清理执行都保持这个顺序。
type NamedExporter struct {
	Key         string // 导出文档分节键（如 account / conversations）
	Title       string // 分节中文标题
	Description string // 分节内容说明（含「不包含什么」）
	Impl        Exporter
}

// NamedPurger 是一张有序清理表里的一项。顺序即执行顺序（file 与 auth
// 必须在最后：文件对象删除与用户行硬删收尾）。
type NamedPurger struct {
	Name string
	Impl Purger
}

// Service 是数据自主权的业务层：三个高危操作 + Worker 的清理消费者 +
// 兜底扫描任务。
type Service struct {
	log      zerolog.Logger
	repo     purgeRepo
	verifier PasswordVerifier
	limiter  RateLimiter // 可为 nil：不限流（仅测试）
	// fallback 是进程内降级限流器：Redis 故障时启用。必须是 Service 级
	// 单例（与 auth 的降级器同一做法）——每次现场新建的桶是空的，等于
	// 限流失效。
	fallback *memoryLimiter
	mq       MQPublisher // 可为 nil：注销入口不可用（部分单测）

	exports []NamedExporter // 有序导出器表（仅接口服务装配）
	purgers []NamedPurger   // 有序清理表（接口服务与 Worker 都装配）

	clear    ConversationCleaner // 可为 nil：清空对话不可用（Worker 不需要）
	genStop  GenerationStopper   // 可为 nil：停止生成不可用（部分单测）
	tasks    TaskCanceller       // 可为 nil：任务取消不可用（部分单测）
	images   JobCanceller        // 可为 nil：生图取消不可用（部分单测）
	videos   JobCanceller        // 可为 nil：生视频取消不可用（部分单测）
	shareRev ShareRevoker        // 可为 nil：吊销分享不可用（部分单测）
	hardDel  UserHardDeleter     // 可为 nil：终局硬删不可用（部分单测；生产必接线）
	storage  StorageManager      // 可为 nil：存储概览与一键清除不可用（部分单测）

	now func() time.Time // 时间源，测试注入
}

// NewService 构造业务层。进程内降级限流器在这里建一次，整个生命周期复用。
func NewService(repo purgeRepo, verifier PasswordVerifier, limiter RateLimiter, mq MQPublisher, logger zerolog.Logger) *Service {
	return &Service{
		log:      logger.With().Str("module", "accountdata").Logger(),
		repo:     repo,
		verifier: verifier,
		limiter:  limiter,
		fallback: newMemoryLimiter(),
		mq:       mq,
		now:      time.Now,
	}
}

// SetExports 注入有序导出器表（registry 装配调用）。
func (s *Service) SetExports(ex []NamedExporter) { s.exports = ex }

// SetPurgers 注入有序清理表（registry 装配调用）。
func (s *Service) SetPurgers(pg []NamedPurger) { s.purgers = pg }

// SetConversationCleaner 注入清空会话能力（registry 装配调用）。
func (s *Service) SetConversationCleaner(c ConversationCleaner) { s.clear = c }

// SetGenerationStopper 注入停止生成能力（registry 装配调用）。
func (s *Service) SetGenerationStopper(g GenerationStopper) { s.genStop = g }

// SetTaskCanceller 注入任务取消能力（registry 装配调用）。
func (s *Service) SetTaskCanceller(t TaskCanceller) { s.tasks = t }

// SetImageJobCanceller 注入生图作业取消能力（registry 装配调用）。
func (s *Service) SetImageJobCanceller(c JobCanceller) { s.images = c }

// SetVideoJobCanceller 注入生视频作业取消能力（registry 装配调用）。
func (s *Service) SetVideoJobCanceller(c JobCanceller) { s.videos = c }

// SetShareRevoker 注入吊销分享能力（registry 装配调用）。
func (s *Service) SetShareRevoker(r ShareRevoker) { s.shareRev = r }

// SetUserHardDeleter 注入用户行硬删能力（registry 装配调用）。
func (s *Service) SetUserHardDeleter(h UserHardDeleter) { s.hardDel = h }

// SetStorageManager 注入存储空间能力（registry 装配调用）。
func (s *Service) SetStorageManager(m StorageManager) { s.storage = m }

// SetNow 注入时间源（测试用）。
func (s *Service) SetNow(fn func() time.Time) { s.now = fn }

// attempt 通用尝试限流：Redis 故障时降级到 Service 级进程内限流器（单例，
// 桶跨请求累积，限额在故障期间仍然生效）；两边都失败才放行——限流器不能
// 把主流程拖死，但也不能静默失去防护。
func (s *Service) attempt(ctx context.Context, bucket string, limit int) error {
	if s.limiter == nil {
		return nil
	}
	allowed, err := s.limiter.Attempt(ctx, bucket, limit)
	if err != nil {
		s.log.Warn().Err(err).Str("bucket", bucket).Msg("限流器故障，本次降级为进程内限流")
		allowed, err = s.fallback.Attempt(ctx, bucket, limit)
		if err != nil {
			return nil
		}
	}
	if !allowed {
		return errTooFrequent
	}
	return nil
}

// 限流桶的类别标识。
const (
	kindExport  = "export"
	kindClear   = "clear"
	kindDelete  = "delete"
	kindStorage = "storage"
)

// limiterBucket 组装按用户的限流桶标识（用户 ID 已是 uuid，直接进 key）。
func limiterBucket(kind, userID string) string {
	return fmt.Sprintf("accrl:%s:%s", kind, userID)
}

// guardRateAndPassword 各高危操作的公共前半段：限速 → 已注销拦截 → 密码校验。
// 密码错误统一返回「密码不正确」，不区分账号状态。
func (s *Service) guardRateAndPassword(ctx context.Context, kind, userID, password string) error {
	switch kind {
	case kindExport:
		if err := s.attempt(ctx, limiterBucket(kind, userID), exportLimit); err != nil {
			return err
		}
	case kindClear:
		if err := s.attempt(ctx, limiterBucket(kind, userID), clearLimit); err != nil {
			return err
		}
	case kindDelete:
		if err := s.attempt(ctx, limiterBucket(kind, userID), deleteLimit); err != nil {
			return err
		}
	case kindStorage:
		if err := s.attempt(ctx, limiterBucket(kind, userID), storageLimit); err != nil {
			return err
		}
	}
	deleted, err := s.verifier.IsDeleted(ctx, userID)
	if err != nil {
		return err
	}
	if deleted {
		return errAccountGone
	}
	ok, err := s.verifier.VerifyPassword(ctx, userID, password)
	if err != nil {
		return err
	}
	if !ok {
		return errPasswordWrong
	}
	return nil
}

// exportBudget 是导出的整体时间预算：各模块逐个收集，超过预算立即以明确
// 的中文错误结束，而不是把请求挂着不动。
const exportBudget = 60 * time.Second

// Export 导出全部数据：校验密码后逐模块收集，任何一个模块失败（或超时）
// 整个导出失败（宁可失败也不静默缺一块）。返回完整导出文档。
func (s *Service) Export(ctx context.Context, userID, password string) (*ExportDocument, error) {
	if err := s.guardRateAndPassword(ctx, kindExport, userID, password); err != nil {
		return nil, err
	}
	if len(s.exports) == 0 {
		return nil, errNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, exportBudget)
	defer cancel()
	doc := &ExportDocument{
		Format:     exportFormat,
		Version:    exportVersion,
		ExportedAt: s.now().UTC().Format(time.RFC3339),
		Notes: []string{
			"本文件包含你在 AgentMate 产生的全部数据，按模块分节。",
			"文件本体（图片、文档、音频、生成的图片与视频）不打包在导出里，各分节中给出的文件名与大小仅供核对，需要另行逐个下载。",
			"密码哈希、登录令牌、API Key、自动化触发令牌与出站鉴权头等凭据类信息一律不出现在导出中。",
			"部分分节沿用系统内部行模型的字段命名（PascalCase），与多数分节的 snake_case 不一致；凡涉及敏感信息的分节一律使用显式的 snake_case 结构，敏感字段不会出现在导出中。",
		},
		Sections: make([]ExportSection, 0, len(s.exports)),
	}
	for _, ex := range s.exports {
		if err := ctx.Err(); err != nil {
			// 预算耗尽：明确报错而不是挂着，也不静默缺一块
			return nil, errExportFailed.WithDetail(fmt.Sprintf("导出分节 %s 前超时: %v", ex.Key, err))
		}
		data, err := ex.Impl.ExportUserData(ctx, userID)
		if err != nil {
			// 任何一块失败都整体失败：导出承诺的是「全部数据」，
			// 静默缺一块比明确报错更危险
			return nil, errExportFailed.WithDetail(fmt.Sprintf("导出分节 %s 失败: %v", ex.Key, err))
		}
		doc.Sections = append(doc.Sections, ExportSection{
			Key:         ex.Key,
			Title:       ex.Title,
			Description: ex.Description,
			Data:        data,
		})
	}
	return doc, nil
}

// ExportFileName 生成导出文件名（附件下载用）：agentmate-export-<日期>.json。
func ExportFileName(now time.Time) string {
	return exportFileName + "-" + now.Format("2006-01-02") + ".json"
}

// stopInflightWork 停掉该用户全部在途工作：子 agent 任务、生图 / 生视频
// 作业、本进程在途的对话生成。清空对话与注销都要先走这一步，避免清理
// 之后还有写入（迟到的写入由清理的两遍执行兜底，但先停能少留垃圾）。
func (s *Service) stopInflightWork(ctx context.Context, userID string) {
	if s.tasks != nil {
		if n, err := s.tasks.CancelRunningForUser(ctx, userID); err != nil {
			s.log.Warn().Err(err).Str("user_id", userID).Msg("取消进行中的子 agent 任务失败，交给清理的两遍执行兜底")
		} else if n > 0 {
			s.log.Info().Str("user_id", userID).Int("count", n).Msg("已取消进行中的子 agent 任务")
		}
	}
	if s.images != nil {
		if n, err := s.images.CancelRunningForUser(ctx, userID); err != nil {
			s.log.Warn().Err(err).Str("user_id", userID).Msg("取消在途生图作业失败，交给清理的两遍执行兜底")
		} else if n > 0 {
			s.log.Info().Str("user_id", userID).Int("count", n).Msg("已取消在途生图作业")
		}
	}
	if s.videos != nil {
		if n, err := s.videos.CancelRunningForUser(ctx, userID); err != nil {
			s.log.Warn().Err(err).Str("user_id", userID).Msg("取消在途生视频作业失败，交给清理的两遍执行兜底")
		} else if n > 0 {
			s.log.Info().Str("user_id", userID).Int("count", n).Msg("已取消在途生视频作业")
		}
	}
	// 清空对话路径由 ClearAllConversations 自己停本进程的生成（同一共享
	// 实例）；注销路径在这里显式停一次（会话留给后台清理删）
	if s.genStop != nil {
		if err := s.genStop.StopUserGenerations(ctx, userID); err != nil {
			s.log.Warn().Err(err).Str("user_id", userID).Msg("停止在途生成失败，交给清理的两遍执行兜底")
		}
	}
}

// clearStopMarkersBestEffort 撤销本次写入的跨实例停止标记（尽力而为，
// 失败只记日志：标记带 15 分钟 TTL，残留最多误停一刻钟的无头续跑）。
func (s *Service) clearStopMarkersBestEffort(ctx context.Context, userID string) {
	if s.genStop == nil {
		return
	}
	if err := s.genStop.ClearStopMarkers(ctx, userID); err != nil {
		s.log.Warn().Err(err).Str("user_id", userID).Msg("撤销停止标记失败，标记将随 TTL 过期")
	}
}

// ClearConversations 清空全部对话：校验密码 → 停在途工作 → 吊销这些会话
// 的分享链接 → 停止全部进行中的生成并删除全部会话。自动化、笔记、待办
// 等其它数据不动。
func (s *Service) ClearConversations(ctx context.Context, userID, password string) (int64, error) {
	if err := s.guardRateAndPassword(ctx, kindClear, userID, password); err != nil {
		return 0, err
	}
	if s.clear == nil {
		return 0, errNotConfigured
	}
	// 先停再删：取消是落库的终态写，先做可以避免「会话没了、任务还在
	// 跑并向已删除的会话写汇报」的中间态
	s.stopInflightWork(ctx, userID)
	// 会话删除后分享链接指向空会话：随本次调用一并吊销
	if s.shareRev != nil {
		if err := s.shareRev.RevokeAllForUser(ctx, userID); err != nil {
			return 0, errs.ErrInternal.WithDetail(fmt.Sprintf("吊销分享链接失败: %v", err))
		}
	}
	deleted, err := s.clear.ClearAllConversations(ctx, userID)
	if err != nil {
		// 清空失败：账号仍可用，撤销停止标记避免误停 15 分钟内的无头续跑
		s.clearStopMarkersBestEffort(ctx, userID)
		return 0, err
	}
	s.log.Info().Str("user_id", userID).Int64("deleted", deleted).Msg("用户已清空全部对话")
	return deleted, nil
}

// DeleteAccount 注销账号：校验密码 → 最后管理员保护 → 停在途工作 →
// 登记清理任务 → 吊销登录态并标记已注销 → 投递清理消息。登记在标记之前：
// 两步无法放进同一个跨模块事务，用顺序 + 补偿保证不留死角——标记失败就
// 删掉进度行原样退回（用户可重试）；标记成功后的一切失败由兜底扫描覆盖
// （进度行已存在）。返回后用户立即无法登录、旧令牌无法换新、受保护接口
// 一律被拒；数据由 Worker 按固定顺序清理（需要一点时间）。
func (s *Service) DeleteAccount(ctx context.Context, userID, password string) error {
	if err := s.guardRateAndPassword(ctx, kindDelete, userID, password); err != nil {
		return err
	}
	// 最后一个启用中的管理员不能注销自己（与管理员停用保护同一口径），
	// 否则系统失去全部管理入口
	last, err := s.verifier.IsLastActiveAdmin(ctx, userID)
	if err != nil {
		return err
	}
	if last {
		return errLastAdmin
	}
	// 停在途工作必须在标记之前：标记后各执行侧的状态复核不再放行新写入，
	// 但已在飞的收尾仍可能落库；先取消把窗口压到最小
	s.stopInflightWork(ctx, userID)
	now := s.now().UTC()
	// 先登记进度行（幂等 upsert），再标记注销；标记失败 → 复核注销态后
	// 决定补偿方向：事务其实已提交（只是客户端收到错误，如 ctx 取消）时
	// 保留进度行交兜底扫描，账号真正未注销才删行原样退回
	if err := s.repo.Enqueue(ctx, userID, now); err != nil {
		s.clearStopMarkersBestEffort(ctx, userID)
		return errs.ErrInternal.WithDetail("清理任务登记失败: " + err.Error())
	}
	if err := s.verifier.MarkDeleted(ctx, userID); err != nil {
		// 补偿与复核都脱离请求的取消与超时（MarkDeleted 失败的常见原因
		// 恰恰是客户端断开导致 ctx 被取消，用原 ctx 必然连不上库）
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		marked, exists, derr := s.verifier.DeletionState(dctx, userID)
		if derr == nil && marked && exists {
			// 事务其实已提交、账号确已注销：保留进度行，让兜底扫描完成
			// 清理（删行会让注销账号永远不被清理）
			dcancel()
			s.log.Warn().Err(err).Str("user_id", userID).
				Msg("注销标记已提交但调用方收到错误，保留清理任务交兜底扫描完成")
		} else {
			// 账号未注销：撤销本次写入的停止标记并补偿删行（用仍存活的
			// dctx，dcancel 移到删行之后），原样退回
			s.clearStopMarkersBestEffort(ctx, userID)
			delErr := s.repo.DeleteRow(dctx, userID)
			dcancel()
			if delErr != nil {
				// 补偿失败也不影响返回：行留在 queued，兜底扫描会重投，
				// 消费者发现账号并未注销会安全忽略（见 HandlePurgeDelivery）
				s.log.Warn().Err(delErr).Str("user_id", userID).Msg("注销标记失败的补偿删行也未成功，进度行留在待清理态")
			}
			return err
		}
	}
	// 消息丢了也不留死角：兜底扫描会重投久未推进的清理任务（见 RunPurgeSweep）
	if err := s.publishPurge(ctx, userID); err != nil {
		s.log.Warn().Err(err).Str("user_id", userID).Msg("注销清理消息投递失败，等待兜底扫描重投")
	}
	s.log.Info().Str("user_id", userID).Msg("账号已注销，等待后台清理")
	return nil
}

// publishPurge 投递清理消息（JSON，只含用户 ID）。
func (s *Service) publishPurge(ctx context.Context, userID string) error {
	if s.mq == nil {
		return errors.New("队列未接线")
	}
	body, err := json.Marshal(purgeMessage{Version: purgeMsgVersion, UserID: userID})
	if err != nil {
		return err
	}
	return s.mq.Publish(ctx, mqx.AccountPurgeQueue, body)
}

// purgeSettleDelay 是注销受理到开始清理之间的最短等待：给在途工作
// （已取消的任务与作业、停止中的生成）留出收尾窗口，避免清理刚跑完、
// 迟到的写入又落进来。终局复查（第二遍清理）进一步兜住残余。
const purgeSettleDelay = 2 * time.Minute

// settleCrossWait 是第一遍清理到终局复查（第二遍）之间的等待：以首次清理
// 开始（run_started_at，约等于停在途工作的时刻）为锚点，等满 11 分钟——
// 一轮生成的时长上限是 10 分钟，收尾与落库略晚于它，第二遍必须晚于一切
// 迟到写入才有效（生成最长 10 分钟 + 收尾余量）。
const settleCrossWait = 11 * time.Minute

// HandlePurgeDelivery 是 Worker 的清理消费者：按固定顺序调用各模块的
// PurgeUserData（全部幂等），跑完一遍后**再跑一遍终局复查**（迟到写入的
// 兜底），全部成功后**单独执行用户行硬删**、置 done 并删除进度行。
// 第一遍的 auth 清理只清邀请码引用与设备行（用户行保留、继续被 15201
// 拦截）；硬删属于终局复查成功后的单独一步。未注销的账号一律拒绝执行
// 清理（残留的进度行被安全忽略）。
func (s *Service) HandlePurgeDelivery(ctx context.Context, body []byte) error {
	var msg purgeMessage
	if err := json.Unmarshal(body, &msg); err != nil || msg.UserID == "" {
		// 解析不了的消息重试也不会成功：返回错误让它走死信队列人工排查
		return fmt.Errorf("注销清理消息体不合法: %v", err)
	}
	now := s.now().UTC()
	// 第一道防线（无条件）：无论进度行是否存在，先复核账号确实已注销。
	// 未注销 → 删掉残留进度行后直接 ACK，绝不执行任何不可逆清理；
	// 用户行已硬删（!exists）说明清理已收口、只差补删进度行——硬删在
	// 终局复查成功之后才执行，不存在「第一遍删了行、第二遍不可达」的路径。
	deleted, exists, err := s.verifier.DeletionState(ctx, msg.UserID)
	if err != nil {
		return err
	}
	row, rowErr := s.repo.Get(ctx, msg.UserID)
	if rowErr != nil {
		return rowErr
	}
	if !exists || !deleted {
		if row != nil {
			dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			derr := s.repo.DeleteRow(dctx, msg.UserID)
			dcancel()
			if derr != nil {
				s.log.Warn().Err(derr).Str("user_id", msg.UserID).Msg("残留进度行删除失败，交由兜底扫描继续复核")
				return nil
			}
			if exists {
				// 清理已收口（硬删完成）但 done 行残留：补删即可，不打 Warn
				s.log.Info().Str("user_id", msg.UserID).Msg("清理已完成的重复投递，补删残留进度行")
			} else {
				s.log.Warn().Str("user_id", msg.UserID).Msg("清理消息指向未注销的账号，已忽略并删除残留进度行")
			}
		} else {
			if exists {
				s.log.Info().Str("user_id", msg.UserID).Msg("清理已完成的重复投递（用户行已硬删，无进度行）")
			} else {
				s.log.Warn().Str("user_id", msg.UserID).Msg("清理消息指向未注销的账号，已忽略")
			}
		}
		return nil
	}

	if row == nil {
		// 进度行缺失但账号确已注销（如服务端崩溃在登记与投递之间）：补登记继续
		if err := s.repo.Enqueue(ctx, msg.UserID, now); err != nil {
			return err
		}
		if row, err = s.repo.Get(ctx, msg.UserID); err != nil || row == nil {
			return err
		}
	}
	if row.State == purgeStateDone {
		// done 行残留（DeleteRow 曾失败）：扫描重投到这里，删掉即收口
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		derr := s.repo.DeleteRow(dctx, msg.UserID)
		dcancel()
		if derr != nil {
			s.log.Warn().Err(derr).Str("user_id", msg.UserID).Msg("done 残留进度行删除失败，下轮扫描再试")
		}
		return nil
	}
	// 首次尝试前先等收尾窗口（queued 且尚未尝试过）：给已取消的在途工作
	// 留 2 分钟收尾；本条消息先 ACK，由兜底扫描在窗口后重新投递。重试
	//（failed）不受窗口约束，按队列既有节奏尽快重跑。
	if row.State == purgeStateQueued && row.Attempts == 0 && now.Sub(row.UpdatedAt) < purgeSettleDelay {
		return nil
	}
	// settling：第一遍清理已完成，等在途工作收尾（自首次清理开始满
	// settleCrossWait）后跑终局复查；未到点先 ACK，由兜底扫描到点重投
	if row.State == purgeStateSettling {
		if row.RunStartedAt == nil || now.Sub(*row.RunStartedAt) < settleCrossWait {
			return nil
		}
		// 终局复查（第二遍）：清掉第一遍之后迟到的写入；全部清理器幂等，
		// 用户行仍在（第一遍的 auth 清理只清邀请码引用与设备行）
		if err := s.runPurge(ctx, msg.UserID); err != nil {
			be := errs.From(err)
			if merr := s.repo.MarkFailed(ctx, msg.UserID, sanitizeLastError(be.Detail()), s.now().UTC()); merr != nil {
				s.log.Error().Err(merr).Str("user_id", msg.UserID).Msg("清理失败状态写入失败")
			}
			return err
		}
		// 终局硬删用户行（唯一硬删点；带 deleted_at 守卫，0 行报错走失败路径）
		if s.hardDel != nil {
			if err := s.hardDel.HardDeleteUser(ctx, msg.UserID); err != nil {
				be := errs.From(err)
				if merr := s.repo.MarkFailed(ctx, msg.UserID, sanitizeLastError(be.Detail()), s.now().UTC()); merr != nil {
					s.log.Error().Err(merr).Str("user_id", msg.UserID).Msg("清理失败状态写入失败")
				}
				return errs.ErrInternal.WithDetail(fmt.Sprintf("终局硬删用户行失败: %v", be.Detail()))
			}
		} else {
			s.log.Warn().Str("user_id", msg.UserID).Msg("用户行硬删能力未接线，跳过硬删（生产装配必接）")
		}
		if err := s.repo.MarkDone(ctx, msg.UserID, s.now().UTC()); err != nil {
			return err
		}
		if err := s.repo.DeleteRow(ctx, msg.UserID); err != nil {
			s.log.Warn().Err(err).Str("user_id", msg.UserID).Msg("清理进度行删除失败，保留 done 行")
		}
		s.log.Info().Str("user_id", msg.UserID).Msg("账号后台清理完成（含终局复查与用户行硬删）")
		return nil
	}
	if err := s.repo.MarkRunning(ctx, msg.UserID, now); err != nil {
		return err
	}
	// 第一遍全量清理（auth 项只清邀请码引用与设备行，用户行保留——硬删
	// 属于终局复查之后的单独一步）。成功 → 进入 settling；失败 → 记 failed
	// 交队列重试
	if err := s.runPurge(ctx, msg.UserID); err != nil {
		attempts := row.Attempts + 1
		be := errs.From(err)
		// last_error 写「模块名 + 脱敏后的根因」：底层错误文本来自
		// 各清理器自身（不含密码 / 令牌 / 密钥），比通用文案可排查
		if merr := s.repo.MarkFailed(ctx, msg.UserID, sanitizeLastError(be.Detail()), s.now().UTC()); merr != nil {
			s.log.Error().Err(merr).Str("user_id", msg.UserID).Msg("清理失败状态写入失败")
		}
		if attempts >= maxPurgeAttempts {
			// 达到重试上限：消息即将进死信队列，留下终局告警供人工排查
			s.log.Error().Err(err).Str("user_id", msg.UserID).
				Int("attempts", attempts).Str("detail", be.Detail()).
				Msg("注销清理重试达到上限，任务即将进入死信队列，需要人工排查")
		}
		return err
	}
	if err := s.repo.MarkSettling(ctx, msg.UserID, s.now().UTC()); err != nil {
		return err
	}
	// settling 期间消息先 ACK；兜底扫描到点后重投终局复查
	return nil
}

// runPurge 按固定顺序执行全部模块的清理。任何一步失败立即停止并返回：
// 重试从头再跑一遍（每一步都幂等），不会跳过失败的模块。
func (s *Service) runPurge(ctx context.Context, userID string) error {
	if len(s.purgers) == 0 {
		return errors.New("清理表未装配")
	}
	for _, p := range s.purgers {
		if err := p.Impl.PurgeUserData(ctx, userID); err != nil {
			// 中文说明指出是哪个模块失败；底层细节经 WithDetail 只进日志
			s.log.Warn().Err(err).Str("user_id", userID).Str("module", p.Name).
				Msg("注销清理的模块步骤失败，本次按失败处理")
			return errs.ErrInternal.WithDetail(fmt.Sprintf("模块 %s 清理失败: %v", p.Name, errs.From(err).Detail()))
		}
	}
	return nil
}

// purgeSweepInterval 是兜底扫描的运行间隔；staleAfter 是首次重投的等待
// （与清理收尾窗口对齐），之后按 attempts 指数退避（见 ListStaleQueued）。
const (
	purgeSweepInterval = time.Minute
	purgeStaleAfter    = 2 * time.Minute
	purgeSweepLimit    = 50
)

// RunPurgeSweep 兜底扫描：重投久未推进的清理任务，兜住「入队成功但消息
// 丢失」「重试超限进了死信但任务没清完」两种残留路径，不留半删不删的账号。
func (s *Service) RunPurgeSweep(ctx context.Context) error {
	if s.mq == nil {
		return nil
	}
	ids, err := s.repo.ListStaleQueued(ctx, s.now().UTC().Add(-purgeStaleAfter), purgeSweepLimit)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.publishPurge(ctx, id); err != nil {
			s.log.Warn().Err(err).Str("user_id", id).Msg("兜底扫描重投清理消息失败，下轮再试")
			continue
		}
		s.log.Info().Str("user_id", id).Msg("兜底扫描重投了注销清理消息")
	}
	return nil
}

// PurgeSweepInterval 暴露兜底扫描的间隔（registry 登记周期任务用）。
func PurgeSweepInterval() time.Duration { return purgeSweepInterval }

// lastErrorRedact 是 last_error 写入前的保守脱敏规则：错误文本可能携带
// 请求参数回显（如驱动把 DSN / URL 拼进错误信息），按这些模式把疑似
// 凭据的片段替换为占位符。宁可错杀（误伤非敏感长串），不可漏放。
var (
	lastErrAssign = regexp.MustCompile(`(?i)(password|passwd|pwd|token|secret|api[_-]?key|authorization)\s*[=:]\s*[^\s,;&"']{4,}`)
	lastErrBearer = regexp.MustCompile(`(?i)bearer\s+[a-z0-9._~+/=-]{8,}`)
	lastErrLong   = regexp.MustCompile(`[A-Za-z0-9+/=_-]{24,}`)
)

// sanitizeLastError 对写进 last_error 的根因文本做一次保守清洗。
func sanitizeLastError(msg string) string {
	msg = lastErrAssign.ReplaceAllString(msg, "$1=***")
	msg = lastErrBearer.ReplaceAllString(msg, "Bearer ***")
	msg = lastErrLong.ReplaceAllString(msg, "***")
	return msg
}
