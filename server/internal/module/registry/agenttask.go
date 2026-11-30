// agenttask 模块的自我登记：挂 /api/v1/agent-tasks 六个操作；登记队列
// agentmate.agenttask 的消费者与周期任务 agenttask.schedule（30 秒一轮：
// 补投滞留 queued、清理中断的任务、敏感确认超时兜底，见 agenttask/worker.go）。
//
// 跨模块依赖在本文件里适配成 agenttask 包声明的窄接口：派发资格校验
// （智能体必须是本人的自建智能体且 allow_subagent = true，内置不可用）、
// 无头运行（chat 共享实例，带步骤 / 用量 / 确认回调）、会话存在性、
// agent_task.progress 同步事件（chat.Events）、敏感确认卡片与终态汇报
// （chat）、站内通知（notify）。反向的接线（chat 的派发工具与确认续跑
// 回调落到本模块）也在这里完成，两个模块互不导入对方的具体类型。
package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agenttask"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(agenttaskDefinition())
}

// agenttaskDefinition 组装 agenttask 模块的装配定义。独立成函数便于注册
// 测试在清空注册表后验证收录与排序（包内测试会重置全局注册表）。
func agenttaskDefinition() Definition {
	return Definition{
		Name:  "agenttask", // 依赖智能体（40）、会话（60）与通知（130）之后装配
		Order: 195,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newAgenttaskService(c)
			h := agenttask.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 队列消费者：子 agent 任务的执行。
		Worker: func(w *app.Worker) map[string]app.ConsumerFunc {
			svc := newAgenttaskService(w.C())
			return map[string]app.ConsumerFunc{
				agenttask.TaskQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleTaskDelivery(ctx, d.Body)
				},
			}
		},
		// 周期任务：30 秒一轮（补投滞留 queued、僵尸回收、确认超时兜底）。
		// 打开 CatchUp：Worker 重启后立即补跑一轮。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newAgenttaskService(w.C())
			return []app.Job{
				{Name: "agenttask.schedule", Every: 30 * time.Second, Timeout: 60 * time.Second, CatchUp: true, Run: svc.RunSchedulePass},
				// 汇报重投独立作业：每条重投带 3 分钟预算，不能与补投 /
				// 僵尸回收 / 确认兜底同作业互相阻塞（门槛不小于首投预算，
				// 按尝试次数退避，超限落 failed 终态）
				{Name: "agenttask.report", Every: time.Minute, Timeout: 2 * time.Minute, CatchUp: true, Run: svc.HandleReportSweep},
			}
		},
	}
}

// newAgenttaskService 构造服务并接上全部跨模块窄接口。接口服务与 Worker
// 各自构造实例、共用同一份适配器实现（sharedChatService / sharedAgentsService
// 的懒构造共享）；一致性由同一份数据库数据保证。
func newAgenttaskService(c *app.Container) *agenttask.Service {
	svc := agenttask.NewService(agenttask.NewRepo(c.DB), c.MQ, agenttask.Limits{
		DefaultMaxRounds: c.Cfg.Agent.SubagentMaxRounds,
		// 确认等待上限与 chat 共用同一值：进程内等待 / 凭据 TTL / 任务侧
		// 兜底扫描三处口径一致
		ConfirmWait: sharedChatService(c).ConfirmWait(),
	}, c.Logger)
	svc.SetSubagentValidator(agenttaskAgentValidator{inner: sharedAgentsService(c)})
	svc.SetRunner(agenttaskRunner{inner: sharedChatService(c)})
	svc.SetConversationLookup(agenttaskConversationLookup{inner: sharedChatService(c)})
	// 实时进度 / 敏感确认 / 终态汇报的落点（chat 与 notify 的共享实例）
	svc.SetProgressPublisher(agenttaskProgressPublisher{inner: sharedChatService(c).Events()})
	// 费用上限的台账（按无头会话聚合的已对账费用）与确认等待上限（与
	// chat 的凭据 TTL 共用同一值）
	svc.SetUsageLedger(agenttaskUsageLedger{db: c.DB})
	svc.SetConfirmAsker(agenttaskConfirmAsker{inner: sharedChatService(c)})
	svc.SetReportGateway(agenttaskReportGateway{inner: sharedChatService(c)})
	svc.SetNotifier(agenttaskNotifier{c: c})
	svc.SetConfirmTombstone(agenttaskConfirmTombstone{inner: sharedChatService(c)})
	// 反向接线：chat 的 task_dispatch 工具落到本模块（派发任务）
	sharedChatService(c).SetTaskTools(agenttaskDispatchGateway{svc: svc})
	// chat 的确认接口回答跨进程待确认项后续跑本模块的任务（带超时的独立
	// ctx：回调发生在请求路径上，不允许无上限挂起）
	sharedChatService(c).SetConfirmResolved(func(userID, conversationID, callID string, approved bool) error {
		// 错误透传到确认接口响应（P2-D）：晚到的批准得到明确的「已超时」，
		// 数据库故障也不会被吞成 200
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return newAgenttaskService(c).ResumeAfterConfirm(ctx, userID, conversationID, callID, approved)
	})
	return svc
}

// 编译期断言：适配器实现了 agenttask 与 chat 声明的窄接口。
var (
	_ agenttask.SubagentValidator  = agenttaskAgentValidator{}
	_ agenttask.TaskRunner         = agenttaskRunner{}
	_ agenttask.ConversationLookup = agenttaskConversationLookup{}
	_ agenttask.ProgressPublisher  = agenttaskProgressPublisher{}
	_ agenttask.ConfirmAsker       = agenttaskConfirmAsker{}
	_ agenttask.ReportGateway      = agenttaskReportGateway{}
	_ agenttask.Notifier           = agenttaskNotifier{}
	_ agenttask.ConfirmTombstone   = agenttaskConfirmTombstone{}
	_ chat.TaskDispatchGateway     = agenttaskDispatchGateway{}
)

// agenttaskAgentValidator 把智能体模块的 service 适配成
// agenttask.SubagentValidator：派发资格比自动化的选智能体更严——必须是
// 本人的自建智能体（内置智能体不可用）且 allow_subagent = true，否则
// 由 agenttask 侧归一成 422/14101。
type agenttaskAgentValidator struct{ inner *agents.Service }

// ValidateSubagent 实现 agenttask.SubagentValidator。
func (g agenttaskAgentValidator) ValidateSubagent(ctx context.Context, userID, agentID string) error {
	a, err := g.inner.Get(ctx, userID, agentID)
	if err != nil {
		return err
	}
	if a.IsBuiltin || !a.AllowSubagent {
		// HTTP 状态 422 让 agenttask 侧归一成 422/14101（业务码不外发）
		return errs.New(errsCodeAgentTaskAgentNotAllowed, http.StatusUnprocessableEntity, "该智能体不允许派发子任务")
	}
	return nil
}

// errsCodeAgentTaskAgentNotAllowed 是资格不足错误的业务码占位：与
// agenttask.errAgentNotAllowed 同号（14101），错误不出本装配层——
// service 侧按 HTTP 状态归一成自己的业务错误。
const errsCodeAgentTaskAgentNotAllowed = 14101

// agenttaskRunner 把会话模块的共享实例适配成 agenttask.TaskRunner：无头
// 运行的入参换算在这里完成（标题由 agenttask 侧拼好；无头开关、任务模式
// 与三个回调逐字段对应；回调把 chat 的形状折回 agenttask 的形状）。
type agenttaskRunner struct{ inner *chat.Service }

// runInputToHeadlessInput 是 agenttask.RunInput → chat.HeadlessRunInput 的
// 纯映射（适配器同款字段换算，单测直接覆盖）。逐字段对应缺一不可：
// MaxRounds（任务约束扣除已用轮数后的剩余上限）漏传会让会话侧退回默认 8
// 轮——联调暴露的「max_rounds 从未生效」正是这里。
func runInputToHeadlessInput(in agenttask.RunInput) chat.HeadlessRunInput {
	hin := chat.HeadlessRunInput{
		AgentID:              in.AgentID,
		Title:                in.Title,
		Prompt:               in.Prompt,
		Headless:             in.Headless,
		Confirmable:          in.Confirmable,
		Timeout:              in.Timeout,
		MaxRounds:            in.MaxRounds,
		ResumeConversationID: in.ResumeConversationID,
		StepOffset:           in.StepOffset,
	}
	if in.ExecApproved != nil {
		hin.ExecApproved = &chat.ExecApprovedCall{
			ToolName: in.ExecApproved.ToolName,
			ArgsJSON: in.ExecApproved.ArgsJSON,
			Summary:  in.ExecApproved.Summary,
		}
	}
	if in.OnConversation != nil {
		hin.OnStart = func(conversationID string) { in.OnConversation(conversationID) }
	}
	if in.OnStep != nil {
		hin.OnStep = func(st chat.HeadlessStep) {
			in.OnStep(agenttask.RunStep{
				Index:         st.Index,
				Type:          st.Type,
				Title:         st.Title,
				InputSummary:  st.InputSummary,
				OutputSummary: st.OutputSummary,
				Status:        st.Status,
				DurationMS:    st.DurationMS,
			})
		}
	}
	if in.OnUsage != nil {
		hin.OnUsage = func(u chat.HeadlessUsage) {
			in.OnUsage(agenttask.RunUsage{
				Round:        u.Round,
				InputTokens:  u.InputTokens,
				OutputTokens: u.OutputTokens,
			})
		}
	}
	if in.OnCheckpoint != nil {
		hin.OnCheckpoint = func() bool { return in.OnCheckpoint() }
	}
	if in.OnConfirmRequired != nil {
		hin.OnConfirmRequired = func(rc chat.HeadlessConfirm) error {
			return in.OnConfirmRequired(agenttask.RunConfirm{
				ConversationID: rc.ConversationID,
				CallID:         rc.CallID,
				ToolName:       rc.ToolName,
				Summary:        rc.Summary,
				ArgsDigest:     rc.ArgsDigest,
				ArgsJSON:       rc.ArgsJSON,
			})
		}
	}
	return hin
}

// RunHeadless 实现 agenttask.TaskRunner。用量是不透明 JSON，换算后原样
// 透传；状态与结束原因原样带回，任务侧据此收口。
func (g agenttaskRunner) RunHeadless(ctx context.Context, userID string, in agenttask.RunInput) (agenttask.RunOutput, error) {
	res, err := g.inner.RunHeadless(ctx, userID, runInputToHeadlessInput(in))
	if err != nil {
		return agenttask.RunOutput{}, err
	}
	return headlessResultToRunOutput(res), nil
}

// headlessResultToRunOutput 是 chat 无头运行结果 → agenttask.RunOutput 的
// 纯映射（适配器同款字段换算，单测直接覆盖——保证 ElapsedMS 这类字段在
// 生产适配路径上真的被映射，而不是只在假运行器上填好）。
func headlessResultToRunOutput(res chat.HeadlessRunResult) agenttask.RunOutput {
	out := agenttask.RunOutput{
		ConversationID:     res.ConversationID,
		AssistantMessageID: res.AssistantMessageID,
		Content:            res.Content,
		DurationMS:         res.DurationMS,
		ElapsedMS:          res.DurationMS, // 本次运行实际耗时：runtime_ms 累计的依据
		Status:             res.Status,
		ErrorMessage:       res.ErrorMessage,
		FinishReason:       res.FinishReason,
		// 总结轮不计入 rounds_used（口径：已用轮数不超过上限），运行器按
		// 工具轮数单独给出
		Rounds: res.ToolRounds,
	}
	if res.PausedForConfirm != nil {
		out.PausedForConfirm = &agenttask.RunConfirm{
			ConversationID: res.PausedForConfirm.ConversationID,
			CallID:         res.PausedForConfirm.CallID,
			ToolName:       res.PausedForConfirm.ToolName,
			Summary:        res.PausedForConfirm.Summary,
			ArgsDigest:     res.PausedForConfirm.ArgsDigest,
		}
	}
	if res.Usage != nil {
		if raw, uerr := json.Marshal(res.Usage); uerr == nil {
			out.Usage = raw
		}
	}
	return out
}

// agenttaskConversationLookup 把会话模块的共享实例适配成
// agenttask.ConversationLookup：创建时校验关联会话是否还在（会话已删除
// 拒绝挂汇报）。只判存在性，会话内容不出模块。
type agenttaskConversationLookup struct{ inner *chat.Service }

// ConversationExists 实现 agenttask.ConversationLookup。
func (g agenttaskConversationLookup) ConversationExists(ctx context.Context, userID, conversationID string) (bool, error) {
	if _, err := g.inner.Get(ctx, userID, conversationID); err != nil {
		if errs.HTTPStatus(err) == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// agenttaskProgressPublisher 把会话模块的事件中枢适配成
// agenttask.ProgressPublisher：agent_task.progress 事件经用户的同步通道
// 下发（在线设备实时收到，离线上线补拉）。
type agenttaskProgressPublisher struct{ inner chat.Events }

// Publish 实现 agenttask.ProgressPublisher。
func (p agenttaskProgressPublisher) Publish(ctx context.Context, userID, event string, data any) error {
	return p.inner.Publish(ctx, userID, event, data)
}

// agenttaskConfirmAsker 把会话模块适配成 agenttask.ConfirmAsker：敏感确认
// 询问以 origin=task 的主动消息（task_confirm 卡片）落在发起任务的对话。
type agenttaskConfirmAsker struct{ inner *chat.Service }

// PostTaskConfirm 实现 agenttask.ConfirmAsker。
func (g agenttaskConfirmAsker) PostTaskConfirm(ctx context.Context, userID string, in agenttask.ConfirmCard) error {
	_, err := g.inner.PostTaskConfirm(ctx, userID, chat.TaskConfirmRequest{
		TaskID:               in.TaskID,
		ConversationID:       in.ConversationID,
		CallID:               in.CallID,
		ToolName:             in.ToolName,
		Summary:              in.Summary,
		TargetConversationID: in.TargetConversationID,
		ExpiresAt:            in.ExpiresAt,
	})
	return err
}

// agenttaskReportGateway 把会话模块适配成 agenttask.ReportGateway：终态
// 汇报（总结 + task 卡片 + 幂等键）在 chat 侧完成，这里只传要素。
type agenttaskReportGateway struct{ inner *chat.Service }

// DeliverTaskReport 实现 agenttask.ReportGateway。
func (g agenttaskReportGateway) DeliverTaskReport(ctx context.Context, userID, conversationID string, in agenttask.ReportInput) (string, error) {
	return g.inner.DeliverTaskReport(ctx, userID, conversationID, chat.TaskReportRequest{
		TaskID:  in.TaskID,
		Status:  in.Status,
		Goal:    in.Goal,
		Result:  in.Result,
		AgentID: in.AgentID,
	})
}

// agenttaskNotifier 把通知模块适配成 agenttask.Notifier。通知服务无状态
// （除注入的网关外），现场构造与 newNotifyService 同一配置；构造成本低，
// 不为它维护一套共享懒构造。
type agenttaskNotifier struct{ c *app.Container }

// NotifyTask 实现 agenttask.Notifier。
func (g agenttaskNotifier) NotifyTask(ctx context.Context, userID string, in agenttask.NoticeInput) error {
	_, err := newNotifyService(g.c).Notify(ctx, userID, notify.In{
		Type:  in.Type,
		Title: in.Title,
		Body:  in.Body,
		Data:  in.Data,
	})
	return err
}

// agenttaskConfirmTombstone 把会话模块的 Redis 登记适配成
// agenttask.ConfirmTombstone：兜底按拒绝收口时留下「这确实是任务确认且
// 已超时」的凭据，晚到回答据此得到明确答复。
type agenttaskConfirmTombstone struct{ inner *chat.Service }

// MarkConfirmExpired 实现 agenttask.ConfirmTombstone。
func (g agenttaskConfirmTombstone) MarkConfirmExpired(ctx context.Context, userID, conversationID, callID string) error {
	return g.inner.MarkTaskConfirmExpired(ctx, userID, conversationID, callID)
}

// agenttaskDispatchGateway 把本模块的 service 适配成 chat.TaskDispatchGateway：
// 主 agent 的派发工具落到 CreateDispatched（带派发消息 ID 与发起会话）。
type agenttaskDispatchGateway struct{ svc *agenttask.Service }

// agenttaskUsageLedger 把 usagex 的只读查询适配成 agenttask.UsageLedger：
// 按无头会话聚合该任务已对账的费用（渠道金额事后落库，有对账延迟——
// 查不到时不因费用暂停）。
type agenttaskUsageLedger struct{ db *gorm.DB }

// BilledCostCents 实现 agenttask.UsageLedger。金额是定点数字字符串
// （元），不经 float64 中转直接折「分」。
func (g agenttaskUsageLedger) BilledCostCents(ctx context.Context, userID, sessionID string) (int64, bool, error) {
	cost, err := usagex.NewReader(g.db).SessionCost(ctx, userID, sessionID)
	if err != nil {
		return 0, false, err
	}
	if cost == "" {
		return 0, false, nil // 尚无对账金额：不判定
	}
	cents, ok := agenttask.CostToCents(cost)
	return cents, ok, nil
}

// Dispatch 实现 chat.TaskDispatchGateway。
func (g agenttaskDispatchGateway) Dispatch(ctx context.Context, userID, conversationID, agentID, dispatchMessageID string, in chat.TaskDispatchInput) (string, error) {
	dto, err := g.svc.CreateDispatched(ctx, userID, agenttask.CreateRequest{
		AgentID:        agentID,
		ConversationID: conversationID,
		Goal:           in.Goal,
		Context:        in.Context,
		Constraints: &agenttask.ConstraintsInput{
			MaxRounds:        in.MaxRounds,
			TimeLimitMinutes: in.TimeLimitMinutes,
			CostLimit:        in.CostLimit,
		},
	}, dispatchMessageID)
	if err != nil {
		return "", err
	}
	return dto.ID, nil
}
