package automation

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// RunQueue 是自动化运行消息的队列名。拓扑（主队列 / 死信 / 重试四件套）
// 在 internal/infra/mq 的 DeclareTopology 一次声明，队列名字面量只在
// infra/mq 出现一次，这里引用它的导出常量；消费者由第二棒的 Worker 登记
// 领取。
const RunQueue = mqx.AutomationRunQueue

// 入站与手动的频率上限（契约 429/13803）与数量上限（契约 422/13809）：
// webhook 每自动化每小时 30 次、入站每用户每小时 120 次、手动每自动化
// 每小时 30 次、每个用户最多 50 个自动化。
const (
	webhookHourlyLimit     = 30
	webhookLimitWindow     = time.Hour
	inboundUserHourlyLimit = 120
	manualHourlyLimit      = 30
	manualLimitWindow      = time.Hour
	maxAutomationsPerUser  = 50
	hookIPLimit            = 60
	hookIPWindow           = time.Minute
	payloadCacheTTL        = 24 * time.Hour
	payloadKeyPrefix       = "automation:payload:"
	inboundUserKeyPrefix   = "automation:hook:user:"
	inboundAutoKeyPrefix   = "automation:hook:auto:"
	hookIPKeyPrefix        = "automation:hook:ip:"
	payloadLostMessage     = "触发数据已丢失"
	hookUnavailableMessage = "服务暂时不可用，本次运行已终止"
)

// Publisher 是入队所需的窄接口：单测用假生产者替换，不必连真实 RabbitMQ。
// *mqx.Conn 天然满足。
type Publisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}

// PayloadCache 是 webhook payload 补投缓存的窄接口（registry 用 Redis 适配）：
// 入队时写入（键为 run ID，TTL 24 小时），补投消息不带 payload，消费时按
// run ID 取回。实现侧的键要加统一前缀。
type PayloadCache interface {
	Save(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Load 取回缓存值；键不存在返回 (nil, nil)。
	Load(ctx context.Context, key string) ([]byte, error)
	// Delete 消费成功后清理（尽力而为）。
	Delete(ctx context.Context, key string) error
}

// HitCounter 是原子计数限流的窄接口（registry 用 Redis INCR+过期适配）：
// 先计数后插入的限流在并发下会被绕过，原子计数保证不超额。暂时性故障返回
// 错误，调用方退回数据库计数并保持现有口径。
type HitCounter interface {
	// Increment 原子自增并保证键带过期（首次自增时设置），返回自增后的值。
	Increment(ctx context.Context, key string, ttl time.Duration) (int64, error)
}

// ConversationCleaner 是无头会话清理的窄接口（registry 用 chat 适配）：
// 运行记录修剪时把被修剪运行的归档会话一并删掉（「查看完整回答」只对
// 保留的记录有效）。实现侧必须校验归属且只删归档会话。
type ConversationCleaner interface {
	DeleteArchived(ctx context.Context, userID, conversationID string) error
}

// AgentValidator 是智能体归属校验的窄接口：agent_id 必须是本人的智能体
// （或内置智能体）。实现由装配层注入（registry 适配 agents.Service.Get），
// 本模块不依赖智能体包的具体类型；未注入时（部分单测环境）跳过校验。
type AgentValidator interface {
	ValidateAgent(ctx context.Context, userID, agentID string) error
}

// RunMessage 是发到 RunQueue 的消息形状（第二棒的消费者按它写）。payload
// 只有 webhook 触发携带：外部系统的请求体原样 JSON，是第二棒眼里的
// 不可信数据——消费者要按不可信输入处理（长度已在上游截到 64 KiB）。
type RunMessage struct {
	RunID        string          `json:"run_id"`
	AutomationID string          `json:"automation_id"`
	UserID       string          `json:"user_id"`
	TriggerType  string          `json:"trigger_type"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

// Service 是自动化的业务逻辑。
type Service struct {
	st     store
	codec  *crypto.Codec
	mq     Publisher
	agents AgentValidator // 可为空：nil 时跳过智能体归属校验（装配层必接）
	logger zerolog.Logger
	nowFn  func() time.Time // 单测注入固定时钟；生产恒为 time.Now

	// ---- 第二棒（执行）的协作依赖，全部经窄接口注入，可为空（部分单测
	// 环境）：消费者与调度器在未接线时按「服务暂不可用」把运行记为失败 ----
	runner   Runner         // chat 的无头运行入口
	events   EventPublisher // 运行结束的同步事件（SSE automation.completed）
	notifier Notifier       // notify 动作：站内通知
	todos    TodoCreator    // create_todo 动作：创建待办
	models   ModelGateway   // 自然语言起草的对话模型（parse 用）
	// webhookHooks 是 webhook 动作安全客户端的拨号环节注入（测试放行环回
	// 地址用，照 netguard 现有测试的做法）；生产恒为零值（全默认校验）。
	webhookHooks netguard.DialHooks
	// payloads 是 webhook payload 的补投缓存（Redis 适配）；nil 时不缓存
	// （单测环境），补投消息将取不回 payload。
	payloads PayloadCache
	// hits 是原子计数限流（Redis INCR 适配）；nil 或故障时退回数据库计数
	// 并保持现有口径（只数已入队的运行）。
	hits HitCounter
	// conversations 是无头会话清理的窄接口（chat 适配）；nil 时修剪运行
	// 记录不连带删会话（部分单测环境）。
	conversations ConversationCleaner
	// deliverer 是「自动化结果回到对话」的投递窄接口（chat 适配，主对话
	// 第二棒）；nil 时运行终态不回对话（收件箱通知照常）。
	deliverer ConversationDeliverer
}

// NewService 构造服务。mq 为 nil 时（部分单测环境）触发路径返回内部错误；
// codec 为 nil 时涉及 webhook 动作密钥加密的操作返回 errCodecMissing（13807）。
func NewService(st store, codec *crypto.Codec, mq Publisher, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		codec:  codec,
		mq:     mq,
		logger: logger.With().Str("module", "automation").Logger(),
		nowFn:  time.Now,
	}
}

// SetPayloadCache 注入 webhook payload 的补投缓存（装配层调用）。
func (s *Service) SetPayloadCache(p PayloadCache) { s.payloads = p }

// SetHitCounter 注入原子计数限流（装配层调用）。未注入时退回数据库计数。
func (s *Service) SetHitCounter(h HitCounter) { s.hits = h }

// payloadKey 是补投缓存的键（值为 run ID 维度）。
func payloadKey(runID string) string { return payloadKeyPrefix + runID }

// SetAgentValidator 注入智能体归属校验（装配层调用）。未注入时跳过校验。
func (s *Service) SetAgentValidator(g AgentValidator) { s.agents = g }

// setNow 注入固定时钟（仅供本包测试使用）。
func (s *Service) setNow(fn func() time.Time) { s.nowFn = fn }

// ---- 面向 HTTP 的操作 ----

// List 返回当前用户的自动化分页列表（定时任务按 next_run_at 升序在前）。
func (s *Service) List(ctx context.Context, userID string, page, pageSize int) ([]AutomationDTO, int64, error) {
	rows, total, err := s.st.List(ctx, userID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询自动化列表失败: " + err.Error())
	}
	out := make([]AutomationDTO, 0, len(rows))
	for _, a := range rows {
		out = append(out, toAutomationDTO(a))
	}
	return out, total, nil
}

// Create 新建自动化：校验触发器与动作 → 校验智能体归属 → 加密动作密钥 →
// 算 next_run_at → 落库。名称在用户内唯一。webhook 触发器在此生成触发
// 令牌（明文只在本次响应出现）。once 触发器的 next_run_at 就是 run_at。
func (s *Service) Create(ctx context.Context, userID string, req AutomationCreateRequest) (AutomationMutationDTO, error) {
	now := s.nowFn().UTC()
	trigger, runAt, err := validateTrigger(req.Trigger, now)
	if err != nil {
		return AutomationMutationDTO{}, err
	}
	if err := s.validateAgent(ctx, userID, req.AgentID); err != nil {
		return AutomationMutationDTO{}, err
	}
	if conflict, err := s.st.ExistsName(ctx, userID, req.Name); err != nil {
		return AutomationMutationDTO{}, errs.ErrInternal.WithDetail("检查自动化名称失败: " + err.Error())
	} else if conflict {
		return AutomationMutationDTO{}, errNameConflict
	}
	if req.Prompt == "" || utf8.RuneCountInString(req.Prompt) > 8000 {
		return AutomationMutationDTO{}, errInvalidAutomation.WithUserMsg("prompt 长度必须在 1 到 8000 之间")
	}
	// 每个用户最多 50 个自动化（契约 422/13809）：数据库计数为准，创建后
	// 超出即拒绝（并发创建最多短暂超出 1 条，数量上限不是资金口径）
	n, err := s.st.CountByUser(ctx, userID)
	if err != nil {
		return AutomationMutationDTO{}, errs.ErrInternal.WithDetail("统计自动化数量失败: " + err.Error())
	}
	if n >= maxAutomationsPerUser {
		return AutomationMutationDTO{}, errAutomationLimit
	}

	id := idgen.NewID()
	actions, err := buildStoredActions(req.Actions, nil, id, s.codec)
	if err != nil {
		return AutomationMutationDTO{}, err
	}
	a := Automation{
		ID:          id,
		UserID:      userID,
		Name:        req.Name,
		Description: req.Description,
		Enabled:     req.Enabled == nil || *req.Enabled,
		AgentID:     req.AgentID,
		Prompt:      req.Prompt,
		Trigger:     trigger,
		RunAt:       runAt,
		Actions:     actions,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	switch trigger.Type {
	case TriggerSchedule:
		if err := s.computeNextRun(&a, now); err != nil {
			return AutomationMutationDTO{}, err
		}
	case TriggerOnce:
		// 一次性自动化的「下次运行时间」就是 run_at；到点由调度器触发一次
		// 并停用（AdvanceWithRun 一并落库）
		next := *runAt
		a.NextRunAt = &next
	}
	var token string
	if trigger.Type == TriggerWebhook {
		if token, err = s.newToken(ctx, userID, &a); err != nil {
			return AutomationMutationDTO{}, err
		}
	}
	if err := s.st.Create(ctx, &a); err != nil {
		if pe := s.passThroughStoreErr(err, "create"); pe != nil {
			return AutomationMutationDTO{}, pe
		}
		return AutomationMutationDTO{}, errs.ErrInternal.WithDetail("写入自动化失败: " + err.Error())
	}
	return AutomationMutationDTO{AutomationDTO: toAutomationDTO(a), WebhookToken: tokenPtr(token)}, nil
}

// tokenPtr 把新令牌明文转成响应字段：空串（没有新令牌）返回 nil，
// 响应里就不出现 webhook_token 字段。
func tokenPtr(token string) *string {
	if token == "" {
		return nil
	}
	return &token
}

// Get 取当前用户的单个自动化；不存在或不是本人的都按 404 处理。
func (s *Service) Get(ctx context.Context, userID, id string) (AutomationDTO, error) {
	a, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return AutomationDTO{}, err
	}
	return toAutomationDTO(*a), nil
}

// Update 只更新出现的字段（至少一项）；actions 出现即整体替换（webhook
// 动作省略 secret 时按类型继承原 webhook 动作的密钥，见 buildStoredActions）；
// trigger 出现即重算 next_run_at（once 触发器同步写 run_at 列），改成
// webhook 触发器时生成新令牌（本次响应返回明文）；
// deliver_to_conversation 切换「结果回到对话」。
func (s *Service) Update(ctx context.Context, userID, id string, req AutomationUpdateRequest) (AutomationMutationDTO, error) {
	if req.Name == nil && req.Description == nil && req.AgentID == nil &&
		req.Prompt == nil && req.Trigger == nil && req.Actions == nil &&
		req.DeliverToConversation == nil {
		return AutomationMutationDTO{}, errInvalidAutomation.WithUserMsg("至少要提供一个修改字段")
	}
	a, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return AutomationMutationDTO{}, err
	}
	oldTokenHash := a.WebhookTokenHash
	if req.Name != nil && *req.Name != a.Name {
		if *req.Name == "" || utf8.RuneCountInString(*req.Name) > 64 {
			return AutomationMutationDTO{}, errInvalidAutomation.WithUserMsg("name 长度必须在 1 到 64 之间")
		}
		if conflict, err := s.st.ExistsName(ctx, userID, *req.Name); err != nil {
			return AutomationMutationDTO{}, errs.ErrInternal.WithDetail("检查自动化名称失败: " + err.Error())
		} else if conflict {
			return AutomationMutationDTO{}, errNameConflict
		}
		a.Name = *req.Name
	}
	if req.Description != nil {
		if utf8.RuneCountInString(*req.Description) > 1024 {
			return AutomationMutationDTO{}, errInvalidAutomation.WithUserMsg("description 不能超过 1024 字符")
		}
		a.Description = *req.Description
	}
	if req.DeliverToConversation != nil {
		a.DeliverToConversation = *req.DeliverToConversation
	}
	if req.AgentID != nil {
		if err := s.validateAgent(ctx, userID, *req.AgentID); err != nil {
			return AutomationMutationDTO{}, err
		}
		a.AgentID = *req.AgentID
	}
	if req.Prompt != nil {
		if *req.Prompt == "" || utf8.RuneCountInString(*req.Prompt) > 8000 {
			return AutomationMutationDTO{}, errInvalidAutomation.WithUserMsg("prompt 长度必须在 1 到 8000 之间")
		}
		a.Prompt = *req.Prompt
	}
	var token string
	if req.Trigger != nil {
		trigger, runAt, err := validateTrigger(*req.Trigger, s.nowFn().UTC())
		if err != nil {
			return AutomationMutationDTO{}, err
		}
		oldWebhook := a.Trigger.Type == TriggerWebhook
		a.Trigger = trigger
		a.RunAt = runAt
		switch trigger.Type {
		case TriggerSchedule:
			// 改回定时：令牌随之失效（触发器不再是 webhook），重算下次运行
			a.WebhookTokenHash = nil
			a.NextRunAt = nil
			if err := s.computeNextRun(a, s.nowFn().UTC()); err != nil {
				return AutomationMutationDTO{}, err
			}
		case TriggerOnce:
			// 改成（或改期）一次性：下次运行时间就是新的 run_at
			next := *runAt
			a.NextRunAt = &next
		case TriggerWebhook:
			a.NextRunAt = nil
			if !oldWebhook || a.WebhookTokenHash == nil {
				// 首次改为 webhook 触发器：生成令牌，明文本次返回
				if token, err = s.newToken(ctx, userID, a); err != nil {
					return AutomationMutationDTO{}, err
				}
			}
			// webhook→webhook 的修改不动令牌；轮换走 rotate 端点
		}
	}
	if req.Actions != nil {
		actions, err := buildStoredActions(*req.Actions, a.Actions, a.ID, s.codec)
		if err != nil {
			return AutomationMutationDTO{}, err
		}
		a.Actions = actions
	}
	// 落库分两路。触发器被修改时走 SaveWithTrigger：trigger、run_at、
	// next_run_at（及切换导致的令牌哈希变化）必须在同一条 UPDATE 里写——
	// 000054 的 CHECK 约束要求 once 与 run_at 同存同灭，先写 trigger 再
	// 用列级更新清/补 run_at 的旧做法，第一条 UPDATE 就撞约束（凡涉及
	// once 的切换一律 500 且数据未变）。只改其它字段时仍走 Save：只写
	// 用户可改的列，不回写 next_run_at / last_run_at / webhook_token_hash /
	// run_at——读取（mustGet）与写回之间调度器可能刚推进 next_run_at、
	// 轮换端点可能刚换了令牌哈希，旧值写回会让同一时刻重复触发（动作与
	// 费用翻倍）、轮换被回退
	if req.Trigger != nil {
		if err := s.st.SaveWithTrigger(ctx, a, a.WebhookTokenHash != oldTokenHash); err != nil {
			if pe := s.passThroughStoreErr(err, "update_with_trigger"); pe != nil {
				return AutomationMutationDTO{}, pe
			}
			return AutomationMutationDTO{}, errs.ErrInternal.WithDetail("更新自动化失败: " + err.Error())
		}
	} else if err := s.st.Save(ctx, a); err != nil {
		if pe := s.passThroughStoreErr(err, "update"); pe != nil {
			return AutomationMutationDTO{}, pe
		}
		return AutomationMutationDTO{}, errs.ErrInternal.WithDetail("更新自动化失败: " + err.Error())
	}
	return AutomationMutationDTO{AutomationDTO: toAutomationDTO(*a), WebhookToken: tokenPtr(token)}, nil
}

// Delete 删除自动化，同时删除它的全部运行记录（级联）。没有数据库外键，
// 级联由仓储在同一事务里完成：删一半失败整体回滚。成功返回 204。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	if _, err := s.mustGet(ctx, userID, id); err != nil {
		return err
	}
	deleted, err := s.st.DeleteCascade(ctx, userID, id)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除自动化失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("自动化不存在")
	}
	return nil
}

// Toggle 开关自动化。重新启用定时自动化时，若 next_run_at 已经过期
// （停用期间错过的时刻），按当前时间重算——避免一启用就被调度器按
// 过期时刻触发（错过处理的兜底在第二棒，这里不把已过期时刻交给它）。
func (s *Service) Toggle(ctx context.Context, userID, id string, enabled bool) (AutomationDTO, error) {
	a, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return AutomationDTO{}, err
	}
	a.Enabled = enabled
	now := s.nowFn().UTC()
	recomputed := false
	if enabled && a.Trigger.Type == TriggerSchedule &&
		(a.NextRunAt == nil || a.NextRunAt.Before(now)) {
		if err := s.computeNextRun(a, now); err != nil {
			return AutomationDTO{}, err
		}
		recomputed = true
	}
	if enabled && a.Trigger.Type == TriggerOnce && a.RunAt != nil && !a.RunAt.After(now) {
		// 一次性自动化已过点：重新启用不复活过去的时刻——next_run_at 保持
		// 清空，调度器扫不到（要再跑一次请修改触发器给出新的 run_at）。
		// run_at 已被 AdvanceWithRun 停用时本来就是 nil，这里兜用户手动
		// 停用后过点再启用的路径
		a.NextRunAt = nil
		recomputed = true
	}
	// 重新启用的定时自动化重算过 next_run_at 时，先把调度列用列级更新写入，
	// 再置开关：顺序反了的话，启用与推进之间调度器能按过期的 next_run_at
	// 扫到刚启用的行（ListDue 的条件是 enabled 且 next_run_at <= now），
	// 按停用期间错过的旧时刻触发一次；先推进后启用没有这个窗口。触发器未
	// 变，两列分开写不涉及 000054 的约束。
	if recomputed {
		if err := s.st.UpdateNextRunAt(ctx, a.ID, a.NextRunAt); err != nil {
			return AutomationDTO{}, errs.ErrInternal.WithDetail("更新下次运行时间失败: " + err.Error())
		}
	}
	// 开关走列级更新（SetEnabled），不整行回写：读改写窗口里用户可能刚改
	// 了触发器——旧 trigger 写回会与刚更新的 run_at 组成违反 000054 CHECK
	// 约束的行（开关得到 500），也可能静默回退并发的其它修改；调度列的
	// 口径见 Update
	if err := s.st.SetEnabled(ctx, a.UserID, a.ID, enabled); err != nil {
		return AutomationDTO{}, errs.ErrInternal.WithDetail("更新自动化开关失败: " + err.Error())
	}
	return toAutomationDTO(*a), nil
}

// RunNow 手动运行：同一自动化有在途运行（queued/running）时 409/13805。
// 与 enabled 无关：手动运行是用户的显式动作。在途互斥与建记录用一条带
// NOT EXISTS 子查询的原子插入完成（两条语句在并发双击下会建两条记录）；
// 每个自动化每小时最多 30 次手动运行（429/13803）。入队失败回滚刚建的
// 记录并按服务暂不可用处理。
func (s *Service) RunNow(ctx context.Context, userID, id string) (RunDTO, error) {
	a, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return RunDTO{}, err
	}
	since := s.nowFn().UTC().Add(-manualLimitWindow)
	n, err := s.st.CountManualRunsSince(ctx, a.ID, since)
	if err != nil {
		return RunDTO{}, errs.ErrInternal.WithDetail("检查手动运行频率失败: " + err.Error())
	}
	if n >= manualHourlyLimit {
		return RunDTO{}, errTriggerLimited
	}
	return s.enqueueRun(ctx, a, RunTriggerManual, nil)
}

// ListRuns 返回某自动化的运行记录分页列表（入队时间倒序）。
func (s *Service) ListRuns(ctx context.Context, userID, automationID string, page, pageSize int) ([]RunDTO, int64, error) {
	if _, err := s.mustGet(ctx, userID, automationID); err != nil {
		return nil, 0, err
	}
	rows, total, err := s.st.ListRuns(ctx, userID, automationID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询运行记录失败: " + err.Error())
	}
	out := make([]RunDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, toRunDTO(r))
	}
	return out, total, nil
}

// RotateToken 重新生成 webhook 触发令牌：旧令牌立即失效（库里哈希被替换），
// 新令牌明文只在本次响应出现一次。非 webhook 触发器没有令牌可轮换（422）。
// 保存走列级更新（UpdateTokenHash），不整行回写：避免覆盖并发的其他修改。
func (s *Service) RotateToken(ctx context.Context, userID, id string) (RotateTokenDTO, error) {
	a, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return RotateTokenDTO{}, err
	}
	if a.Trigger.Type != TriggerWebhook {
		return RotateTokenDTO{}, errInvalidAutomation.WithUserMsg("该自动化不是 webhook 触发器，没有触发令牌")
	}
	token, err := s.newToken(ctx, userID, a)
	if err != nil {
		return RotateTokenDTO{}, err
	}
	if err := s.st.UpdateTokenHash(ctx, userID, a.ID, a.WebhookTokenHash); err != nil {
		return RotateTokenDTO{}, errs.ErrInternal.WithDetail("保存触发令牌失败: " + err.Error())
	}
	return RotateTokenDTO{WebhookToken: token}, nil
}

// TriggerWebhook 处理入站触发（POST /hooks/automations）：令牌哈希命中且
// 自动化是启用的 webhook 触发器才放行；无效令牌、停用的、非 webhook 的
// 一律 404——不区分原因，避免拿令牌枚举探测。限流两道（超出 429/13803）：
// 每个自动化每小时 30 次、每个用户每小时 120 次，均为原子计数（并发下
// 不超额）；计数器未接线或故障时退回数据库计数（口径不变：只数已入队的
// webhook 运行，被拒的请求不累积）。
func (s *Service) TriggerWebhook(ctx context.Context, token string, payload json.RawMessage) (RunDTO, error) {
	a, err := s.st.GetByTokenHash(ctx, HashWebhookToken(token))
	if err != nil {
		return RunDTO{}, errs.ErrInternal.WithDetail("查询触发令牌失败: " + err.Error())
	}
	if a == nil || !a.Enabled || a.Trigger.Type != TriggerWebhook {
		return RunDTO{}, errs.ErrNotFound
	}
	since := s.nowFn().UTC().Add(-webhookLimitWindow)
	limited, err := s.limitExceeded(ctx, inboundAutoKeyPrefix+a.ID, webhookLimitWindow,
		webhookHourlyLimit, func() (int64, error) { return s.st.CountWebhookRuns(ctx, a.ID, since) })
	if err != nil {
		return RunDTO{}, errs.ErrInternal.WithDetail("检查触发频率失败: " + err.Error())
	}
	if limited {
		return RunDTO{}, errTriggerLimited
	}
	limited, err = s.limitExceeded(ctx, inboundUserKeyPrefix+a.UserID, webhookLimitWindow,
		inboundUserHourlyLimit, func() (int64, error) { return s.st.CountWebhookRunsByUser(ctx, a.UserID, since) })
	if err != nil {
		return RunDTO{}, errs.ErrInternal.WithDetail("检查触发频率失败: " + err.Error())
	}
	if limited {
		return RunDTO{}, errTriggerLimited
	}
	return s.enqueueRun(ctx, a, RunTriggerWebhook, payload)
}

// limitExceeded 判断某限流键是否已达上限：优先 Redis 原子自增（并发请求
// 各自拿到不同的计数，不会同时越线）；计数器未接线或故障时退回数据库
// 计数（fallback 的查询，保持「只数已入队」的现有口径）。原子路径按
// 「第 limit+1 次尝试被拒」判，数据库路径按「已有 limit 条」判。
func (s *Service) limitExceeded(ctx context.Context, key string, ttl time.Duration, limit int64, fallback func() (int64, error)) (bool, error) {
	if s.hits != nil {
		n, err := s.hits.Increment(ctx, key, ttl)
		if err == nil {
			return n > limit, nil
		}
		s.logger.Warn().Err(err).Msg("原子计数限流失败，退回数据库计数")
	}
	n, err := fallback()
	if err != nil {
		return false, err
	}
	return n >= limit, nil
}

// AllowHookIP 按客户端 IP 给入站触发限流（每分钟 60 次，超出 429）：无效
// 令牌的请求同样计数，挡住拿令牌枚举探测的频率。计数器未接线（部分单测
// 环境）或故障时放行——令牌校验仍是真正的鉴权关口。
func (s *Service) AllowHookIP(ctx context.Context, ip string) bool {
	if ip == "" || s.hits == nil {
		return true
	}
	n, err := s.hits.Increment(ctx, hookIPKeyPrefix+ip, hookIPWindow)
	if err != nil {
		s.logger.Warn().Err(err).Msg("入站触发 IP 限流计数失败，本次放行")
		return true
	}
	return n <= hookIPLimit
}

// ---- 内部工具 ----

// passThroughStoreErr 仓储归一出的业务错误透传：仓储把数据库约束冲突翻译成
// 了 13801 / 13800 业务错误（见 repo 的 isUniqueViolation /
// normalizeTriggerConstraint），服务层若不认，一律走 errs.ErrInternal 会把
// 归一好的 422 重新包回 500。重名冲突是并发下的正常结果，静默透传；触发器
// 约束归一出的 13800 意味着校验已通过的写入仍撞了约束（多半是服务端组装
// 行的 bug），而 resp.Fail 只对 5xx 打日志，这里补一条 error 日志，别让
// 透传把服务端问题变成无日志的 422。非归一错误返回 nil，调用方继续按内部
// 错误处理。
func (s *Service) passThroughStoreErr(err error, op string) error {
	switch {
	case errors.Is(err, errNameConflict):
		return err
	case errors.Is(err, errInvalidAutomation):
		s.logger.Error().Err(err).Str("op", op).Msg("写入撞触发器约束，已按参数错误返回")
		return err
	}
	return nil
}

// mustGet 取当前用户的自动化，不存在（或不是本人的）返回 404。路径参数
// 先校验 UUID 格式：不合法直接 404，不打到数据库（uuid 列收到非 UUID 值
// 会在数据库层报语法错误，变成 500）。
func (s *Service) mustGet(ctx context.Context, userID, id string) (*Automation, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errs.ErrNotFound
	}
	a, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询自动化失败: " + err.Error())
	}
	if a == nil {
		return nil, errs.ErrNotFound.WithDetail("自动化不存在")
	}
	return a, nil
}

// validateAgent 校验 agent_id 是本人的智能体（或内置）。网关未注入时跳过
// （装配层必接；部分单测环境没有智能体模块）。校验失败统一 422/13806，
// 不区分「不存在」与「不可用」。
func (s *Service) validateAgent(ctx context.Context, userID, agentID string) error {
	if s.agents == nil {
		return nil
	}
	if err := s.agents.ValidateAgent(ctx, userID, agentID); err != nil {
		return errAgentInvalid.WithDetail("校验智能体失败: " + err.Error())
	}
	return nil
}

// computeNextRun 计算 schedule 触发器的 next_run_at（UTC+8 语义，见
// NextRunAfter）。表达式在可预见的将来没有任何触发时刻时按 13802 拒绝
// （如 2 月 30 日：解析合法但永远等不到）。
func (s *Service) computeNextRun(a *Automation, now time.Time) error {
	next, ok := NextRunAfter(a.Trigger.Cron, now)
	if !ok {
		return errInvalidCron.WithUserMsg("定时表达式在可预见的将来（4 年）没有任何触发时间")
	}
	next = next.UTC()
	a.NextRunAt = &next
	return nil
}

// newToken 为自动化生成新的触发令牌：明文经返回值交回（只在创建 / 修改为
// webhook / 轮换的响应出现一次），哈希写进 a.WebhookTokenHash（随后落库）。
func (s *Service) newToken(_ context.Context, _ string, a *Automation) (string, error) {
	token, hash, err := generateWebhookToken()
	if err != nil {
		return "", err
	}
	hashCopy := hash
	a.WebhookTokenHash = &hashCopy
	return token, nil
}

// enqueueRun 建一条 queued 运行记录并把运行消息发到队列。manual 触发用
// 带 NOT EXISTS 子查询的原子插入做在途互斥（并发双击只建一条记录，另一
// 边得到 409/13805）；先落库拿运行 ID，再发布；发布失败删掉刚建的记录
// （避免留下永远没人消费的孤儿记录）并按服务暂不可用返回——客户端重试
// 即可，不会重复执行（记录已回滚）。webhook 触发的 payload 除随消息发布
// 外另存补投缓存（键为 run ID，TTL 24 小时）：被并发上限挡下的运行正是
// 靠补投重试，而补投消息不带 payload，消费时从这里取回。
func (s *Service) enqueueRun(ctx context.Context, a *Automation, triggerType string, payload json.RawMessage) (RunDTO, error) {
	now := s.nowFn().UTC()
	run := AutomationRun{
		ID:           idgen.NewID(),
		AutomationID: a.ID,
		UserID:       a.UserID,
		Status:       RunStatusQueued,
		TriggerType:  triggerType,
		CreatedAt:    now,
	}
	if triggerType == RunTriggerManual {
		inserted, err := s.st.CreateRunIfIdle(ctx, &run)
		if err != nil {
			return RunDTO{}, errs.ErrInternal.WithDetail("写入运行记录失败: " + err.Error())
		}
		if !inserted {
			return RunDTO{}, errRunInProgress
		}
	} else {
		if err := s.st.CreateRun(ctx, &run); err != nil {
			return RunDTO{}, errs.ErrInternal.WithDetail("写入运行记录失败: " + err.Error())
		}
	}
	if triggerType == RunTriggerWebhook && len(payload) > 0 && s.payloads != nil {
		if cerr := s.payloads.Save(ctx, payloadKey(run.ID), payload, payloadCacheTTL); cerr != nil {
			// 缓存失败不阻断入队：原消息仍带完整 payload，只有补投路径受影响
			s.logger.Warn().Err(cerr).Str("run_id", run.ID).Msg("webhook payload 补投缓存写入失败")
		}
	}
	msg, err := json.Marshal(RunMessage{
		RunID:        run.ID,
		AutomationID: a.ID,
		UserID:       a.UserID,
		TriggerType:  triggerType,
		Payload:      payload,
	})
	if err == nil {
		if s.mq == nil {
			err = errors.New("消息生产者未配置")
		} else {
			err = s.mq.Publish(ctx, RunQueue, msg)
		}
	}
	if err != nil {
		if _, delErr := s.st.DeleteRun(ctx, run.ID); delErr != nil {
			// 回滚失败只能留下孤儿记录并如实上报：第二棒的消费者可按
			// run_id 幂等认领，不会重复执行
			s.logger.Error().Str("run_id", run.ID).Err(delErr).Msg("入队失败且回滚运行记录失败")
		}
		return RunDTO{}, errs.ErrServiceDirty.WithDetail("运行入队失败: " + err.Error())
	}
	return toRunDTO(run), nil
}
