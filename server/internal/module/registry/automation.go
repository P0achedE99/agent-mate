// automation 模块的自我登记：挂 /api/v1/automations 十个操作与入站触发
// /api/v1/hooks/automations；登记队列 agentmate.automation.run 的消费者
// 与周期任务 automation.schedule（30 秒一轮的调度器：到期触发、补投滞留
// 运行、清理中断的运行，见 automation/worker.go）。
//
// 跨模块依赖在本文件里适配成 automation 包声明的窄接口：无头运行（chat
// 共享实例）、站内通知、待办创建、同步事件（chat 的事件中枢）与起草用的
// 对话模型。智能体归属校验网关（agent_id 必须是本人的智能体或内置）同样
// 在这里接线：校验落在智能体模块自己的 service（内置智能体不落库）。
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	goredis "github.com/redis/go-redis/v9"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/automation"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	todo "gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(automationDefinition())
}

// automationDefinition 组装 automation 模块的装配定义。独立成函数便于
// 注册测试在清空注册表后验证收录与排序（包内测试会重置全局注册表）。
func automationDefinition() Definition {
	return Definition{
		Name:  "automation", // 依赖智能体（40）、待办（120）、通知（130）之后装配
		Order: 190,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := automation.NewService(automation.NewRepo(c.DB), c.Codec, c.MQ, c.Logger)
			wireAutomation(c, svc)
			h := automation.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 队列消费者：自动化运行（定时 / 入站触发 / 手动共用一个队列）。
		Worker: func(w *app.Worker) map[string]app.ConsumerFunc {
			svc := automation.NewService(automation.NewRepo(w.C().DB), w.C().Codec, w.C().MQ, w.C().Logger)
			wireAutomation(w.C(), svc)
			return map[string]app.ConsumerFunc{
				automation.RunQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleRunDelivery(ctx, d.Body)
				},
			}
		},
		// 周期任务：30 秒一轮的调度器。打开 CatchUp：Worker 重启后立即补跑
		// 一轮（到期的定时自动化不用等一个抖动间隔；停机错过的判定与补投
		// 都在任务体里）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := automation.NewService(automation.NewRepo(w.C().DB), w.C().Codec, w.C().MQ, w.C().Logger)
			wireAutomation(w.C(), svc)
			return []app.Job{
				{Name: "automation.schedule", Every: 30 * time.Second, Timeout: 60 * time.Second, CatchUp: true, Run: svc.RunSchedulePass},
			}
		},
	}
}

// wireAutomation 给一个 automation 服务实例接上全部跨模块窄接口。接口服务
// 与 Worker 各自构造实例、共用同一份适配器实现；被适配的服务要么无状态
// 要么经各自注册文件的懒构造共享（sharedChatService / 懒构造的 todo），
// 一致性由同一份数据库数据保证。
func wireAutomation(c *app.Container, svc *automation.Service) {
	svc.SetAgentValidator(automationAgentValidator{inner: sharedAgentsService(c)})
	svc.SetRunner(automationRunner{inner: sharedChatService(c)})
	svc.SetNotifier(automationNotifier{inner: newNotifyService(c)})
	svc.SetTodoCreator(&automationTodoCreator{c: c})
	svc.SetEventPublisher(automationEventPublisher{inner: sharedChatService(c).Events()})
	svc.SetModelGateway(automationModelGateway{c: c})
	svc.SetPayloadCache(automationPayloadCache{inner: c.Redis})
	svc.SetHitCounter(automationHitCounter{inner: c.Redis})
	svc.SetConversationCleaner(automationConversationCleaner{inner: sharedChatService(c)})
	// 结果回到对话（主对话第二棒）：运行终态经 chat 的主动消息入口落回
	// 来源会话（没了落主对话），收件箱通知照常
	svc.SetConversationDeliverer(automationConversationDeliverer{inner: sharedChatService(c)})
}

// 编译期断言：适配器实现了 automation 声明的窄接口。
var (
	_ automation.AgentValidator        = automationAgentValidator{}
	_ automation.Runner                = automationRunner{}
	_ automation.Notifier              = automationNotifier{}
	_ automation.TodoCreator           = (*automationTodoCreator)(nil)
	_ automation.EventPublisher        = automationEventPublisher{}
	_ automation.ModelGateway          = automationModelGateway{}
	_ automation.PayloadCache          = automationPayloadCache{}
	_ automation.HitCounter            = automationHitCounter{}
	_ automation.ConversationCleaner   = automationConversationCleaner{}
	_ automation.ConversationDeliverer = automationConversationDeliverer{}
	_ chat.AutomationGateway           = (*automationChatGateway)(nil)
)

// automationAgentValidator 把智能体模块的 service 适配成
// automation.AgentValidator：只回答「这个智能体对这位用户是否可用」。
type automationAgentValidator struct{ inner *agents.Service }

// ValidateAgent 实现 automation.AgentValidator。智能体的 Get 对内置智能体
// 直接放行、自建的做归属校验，正是自动化选智能体的同一口径；查不到的
// 错误由 automation 侧统一归一成 422/13806。
func (g automationAgentValidator) ValidateAgent(ctx context.Context, userID, agentID string) error {
	_, err := g.inner.Get(ctx, userID, agentID)
	return err
}

// automationRunner 把会话模块的共享实例适配成 automation.Runner：无头运行
// 的入参换算在这里完成（标题、无头开关与时长上限逐字段对应）。
type automationRunner struct{ inner *chat.Service }

// RunHeadless 实现 automation.Runner。用量是不透明 JSON，换算后原样透传
// （运行记录 usage 列与契约 usage 形状一致）；状态口径由 automation 侧
// 映射成运行记录的状态，这里原样带回。UntrustedInput（webhook 触发）逐
// 字段对应 chat 的「不可信输入」级别。
func (g automationRunner) RunHeadless(ctx context.Context, userID string, in automation.RunInput) (automation.RunOutput, error) {
	res, err := g.inner.RunHeadless(ctx, userID, chat.HeadlessRunInput{
		AgentID:        in.AgentID,
		Title:          in.Title,
		Prompt:         in.Prompt,
		Headless:       in.Headless,
		UntrustedInput: in.UntrustedInput,
		Timeout:        in.Timeout,
	})
	if err != nil {
		return automation.RunOutput{}, err
	}
	out := automation.RunOutput{
		ConversationID:     res.ConversationID,
		AssistantMessageID: res.AssistantMessageID,
		Content:            res.Content,
		DurationMS:         res.DurationMS,
		Status:             res.Status,
		ErrorMessage:       res.ErrorMessage,
		ToolCalls:          make([]automation.RunToolCall, 0, len(res.ToolCalls)),
	}
	for _, tc := range res.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, automation.RunToolCall{Name: tc.Name, Success: tc.Success})
	}
	if res.Usage != nil {
		if raw, uerr := json.Marshal(res.Usage); uerr == nil {
			out.Usage = raw
		}
	}
	return out, nil
}

// automationNotifier 把站内通知模块的 service 适配成 automation.Notifier。
// automation 与 notify 各自定义了 NotifyInput / In，字段一一对应换算。
type automationNotifier struct{ inner *notify.Service }

// Notify 实现 automation.Notifier。发送失败由 automation 侧记进动作结果，
// 不影响运行记录的总状态。
func (g automationNotifier) Notify(ctx context.Context, userID string, in automation.NotifyInput) error {
	_, err := g.inner.Notify(ctx, userID, notify.In{
		Type:     in.Type,
		Title:    in.Title,
		Body:     in.Body,
		Data:     in.Data,
		MergeKey: in.MergeKey,
	})
	return err
}

// automationTodoCreator 把待办模块的 service 适配成 automation.TodoCreator。
// 待办服务懒构造（进程内一次）：registry/todo.go 挂载的 Handler 与周期任务
// 各自现场构造实例，服务本身除可注入的时间源外无状态，一致性由同一份数据库
// 数据保证。来源固定标为 automation（todo 模块来源枚举的合法取值）。
type automationTodoCreator struct {
	c    *app.Container
	once sync.Once
	svc  *todo.Service
}

// service 懒构造待办服务（进程内一次）。
func (g *automationTodoCreator) service() *todo.Service {
	g.once.Do(func() { g.svc = newTodoService(g.c) })
	return g.svc
}

// CreateTodo 实现 automation.TodoCreator：标题直建待办（无提醒时间与
// 截止时间），归属校验与标题校验都在待办模块完成。
func (g *automationTodoCreator) CreateTodo(ctx context.Context, userID, title string) error {
	_, err := g.service().Create(ctx, userID, todo.TaskCreateRequest{Title: title}, todo.SourceAutomation)
	return err
}

// automationEventPublisher 把会话模块的事件中枢适配成 automation.EventPublisher：
// 发布契约事件 automation.completed，数据形状与 openapi.yaml 的
// AutomationCompletedEventData 一致（成功带输出摘要，失败 summary 为 null）。
type automationEventPublisher struct{ inner chat.Events }

// PublishAutomationCompleted 实现 automation.EventPublisher。status 取契约
// 枚举：done（success）/ failed（failed、timeout 与清理的中断）。
func (p automationEventPublisher) PublishAutomationCompleted(ctx context.Context, userID string, ev automation.CompletionEvent) error {
	data := automationCompletedEvent{
		AutomationID: ev.AutomationID,
		RunID:        ev.RunID,
		Status:       "failed",
	}
	if ev.Done {
		data.Status = "done"
		data.Summary = ev.Summary
	}
	return p.inner.Publish(ctx, userID, "automation.completed", data)
}

// automationCompletedEvent 对应契约 AutomationCompletedEventData。
type automationCompletedEvent struct {
	AutomationID string  `json:"automation_id"`
	RunID        string  `json:"run_id"`
	Status       string  `json:"status"` // done / failed
	Summary      *string `json:"summary"`
}

// automationModelGateway 把渠道模块的 service 适配成 automation.ModelGateway：
// 一句话起草取用户默认对话渠道，取渠道里第一个具备对话能力的模型（选模型
// 逻辑与待办的一句话解析、标题生成保持一致）。
type automationModelGateway struct{ c *app.Container }

// DefaultChatFor 实现 automation.ModelGateway。
func (g automationModelGateway) DefaultChatFor(ctx context.Context, userID string) (automation.ParseModel, string, error) {
	prov := newProvidersService(g.c)
	r, err := prov.ResolveDefault(ctx, userID, providers.CapChat)
	if err != nil {
		return nil, "", err
	}
	modelID := firstCapabilityModel(r, providers.CapChat)
	if modelID == "" {
		return nil, "", errsModelMissing
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), prov.Observe(r.ID))
	if err != nil {
		return nil, "", err
	}
	return ad, modelID, nil
}

// errsModelMissing 是「渠道下没有可对话模型」的内部错误：automation 侧
// 归一成 503/13808（暂时无法解析），细节只进日志。
var errsModelMissing = errModelMissingDetail()

type modelMissingError struct{}

func (modelMissingError) Error() string { return "渠道下没有具备对话能力的模型" }

func errModelMissingDetail() error { return modelMissingError{} }

// automationPayloadCache 把 Redis 适配成 automation.PayloadCache：webhook
// payload 的补投缓存（键为 run ID，TTL 24 小时）。键统一经 redisx 的
// Key() 拼前缀。Redis 未接线（部分单测环境）时各方法返回错误，automation
// 侧按降级路径处理（原消息仍带 payload）。
type automationPayloadCache struct{ inner *redisx.Client }

// Save 实现 automation.PayloadCache。
func (c automationPayloadCache) Save(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if c.inner == nil {
		return errors.New("Redis 未接线")
	}
	return c.inner.Raw().Set(ctx, c.inner.Key(key), value, ttl).Err()
}

// Load 实现 automation.PayloadCache：键不存在返回 (nil, nil)。
func (c automationPayloadCache) Load(ctx context.Context, key string) ([]byte, error) {
	if c.inner == nil {
		return nil, errors.New("Redis 未接线")
	}
	raw, err := c.inner.Raw().Get(ctx, c.inner.Key(key)).Bytes()
	if err != nil {
		if errors.Is(err, goredis.Nil) {
			return nil, nil
		}
		return nil, err
	}
	return raw, nil
}

// Delete 实现 automation.PayloadCache。
func (c automationPayloadCache) Delete(ctx context.Context, key string) error {
	if c.inner == nil {
		return errors.New("Redis 未接线")
	}
	return c.inner.Raw().Del(ctx, c.inner.Key(key)).Err()
}

// automationHitCounter 把 Redis 适配成 automation.HitCounter：INCR + 过期
// 的原子计数（首次自增时设置过期——固定窗口从第一次访问起算，之后的访问
// 不刷新窗口）。Redis 未接线时返回错误，automation 侧退回数据库计数。
type automationHitCounter struct{ inner *redisx.Client }

// Increment 实现 automation.HitCounter。
func (c automationHitCounter) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	if c.inner == nil {
		return 0, errors.New("Redis 未接线")
	}
	k := c.inner.Key(key)
	n, err := c.inner.Raw().Incr(ctx, k).Result()
	if err != nil {
		return 0, err
	}
	if n == 1 {
		if err := c.inner.Raw().Expire(ctx, k, ttl).Err(); err != nil {
			return n, err
		}
	}
	return n, nil
}

// automationConversationCleaner 把会话模块的共享实例适配成
// automation.ConversationCleaner：实现侧只删带归档标记的会话（无头运行的
// 会话），用户可见的普通会话永远删不到。
type automationConversationCleaner struct{ inner *chat.Service }

// DeleteArchived 实现 automation.ConversationCleaner。
func (g automationConversationCleaner) DeleteArchived(ctx context.Context, userID, conversationID string) error {
	return g.inner.DeleteArchivedConversation(ctx, userID, conversationID)
}

// automationConversationDeliverer 把会话模块的共享实例适配成
// automation.ConversationDeliverer（主对话第二棒：运行终态回对话）。落点
// 解析（来源会话还在且未归档用来源，否则主对话）、卡片形状与幂等键都在
// chat.DeliverAutomationRun 内固定，这里只做形状换算。
type automationConversationDeliverer struct{ inner *chat.Service }

// DeliverRun 实现 automation.ConversationDeliverer。
func (g automationConversationDeliverer) DeliverRun(ctx context.Context, userID string, in automation.RunDelivery) error {
	_, err := g.inner.DeliverAutomationRun(ctx, userID, in.ConversationID, chat.AutomationRunDelivery{
		AutomationID:   in.AutomationID,
		AutomationName: in.AutomationName,
		RunID:          in.RunID,
		Status:         in.Status,
		Content:        in.Content,
	})
	return err
}

// newChatAutomationService 构造对话侧专用的自动化服务实例（进程内一次）：
// 只接对话工具路径需要的窄接口（智能体归属校验与起草解析模型）；入队
// 生产者在对话路径用不到（创建不触发运行），照装配的同一方式传入。
// registry/automation.go 挂载的 Handler / Worker / Jobs 各自现场构造实例，
// 服务本身除可注入的时间源外无状态，一致性由同一份数据库数据保证。
func newChatAutomationService(c *app.Container) *automation.Service {
	svc := automation.NewService(automation.NewRepo(c.DB), c.Codec, c.MQ, c.Logger)
	svc.SetAgentValidator(automationAgentValidator{inner: sharedAgentsService(c)})
	svc.SetModelGateway(automationModelGateway{c: c})
	return svc
}

// automationChatGateway 把自动化模块的服务适配成 chat.AutomationGateway
// （主对话第二棒：automation_manage 工具进对话运行时）。服务懒构造（进程
// 内一次，见 newChatAutomationService）。agent_id 缺省内置「通用助手」的
// 兜底在这里完成（chat 包不感知智能体模块的内置 ID）。
type automationChatGateway struct {
	c    *app.Container
	once sync.Once
	svc  *automation.Service
}

// service 懒构造自动化服务（进程内一次）。
func (g *automationChatGateway) service() *automation.Service {
	g.once.Do(func() { g.svc = newChatAutomationService(g.c) })
	return g.svc
}

// CreateFromConversation 实现 chat.AutomationGateway：入参换算后走
// automation 的「对话创建」入口（解析 + 常规创建 + 记录结果落点），
// 结果换算成对话模块的最小视图。
func (g *automationChatGateway) CreateFromConversation(ctx context.Context, userID string, in chat.AutomationCreateInput) (chat.AutomationView, error) {
	agentID := in.AgentID
	if agentID == "" {
		agentID = agents.BuiltinGeneralID
	}
	dto, err := g.service().CreateFromConversation(ctx, userID, automation.ChatCreateInput{
		Name:           in.Name,
		Prompt:         in.Prompt,
		ScheduleText:   in.ScheduleText,
		RunAt:          in.RunAt,
		AgentID:        agentID,
		ConversationID: in.ConversationID,
	})
	if err != nil {
		return chat.AutomationView{}, err
	}
	return automationView(dto), nil
}

// List 实现 chat.AutomationGateway：沿用自动化的现有列表排序（定时按
// 下次运行时间升序在前）。
func (g *automationChatGateway) List(ctx context.Context, userID string, limit int) ([]chat.AutomationView, error) {
	list, _, err := g.service().List(ctx, userID, 1, limit)
	if err != nil {
		return nil, err
	}
	out := make([]chat.AutomationView, 0, len(list))
	for _, dto := range list {
		out = append(out, automationView(dto))
	}
	return out, nil
}

// Cancel 实现 chat.AutomationGateway：取消即停用（幂等在自动化模块完成；
// 不存在或不属于本人返回 404，由对话侧按同一口径回复模型）。
func (g *automationChatGateway) Cancel(ctx context.Context, userID, automationID string) error {
	_, err := g.service().Toggle(ctx, userID, automationID, false)
	return err
}

// automationView 换算成对话模块的视图形状（时间指针按调用帧共享，双方都只读）。
func automationView(dto automation.AutomationDTO) chat.AutomationView {
	v := chat.AutomationView{
		ID:            dto.ID,
		Name:          dto.Name,
		Enabled:       dto.Enabled,
		NextRunAt:     dto.NextRunAt,
		LastRunAt:     dto.LastRunAt,
		DeliverToConv: dto.DeliverToConversation,
		Trigger:       chat.AutomationTriggerView{Type: dto.Trigger.Type},
	}
	if dto.Trigger.Cron != nil {
		v.Trigger.Cron = *dto.Trigger.Cron
	}
	v.Trigger.RunAt = dto.Trigger.RunAt
	if dto.ConversationID != nil {
		v.ConversationID = *dto.ConversationID
	}
	return v
}
