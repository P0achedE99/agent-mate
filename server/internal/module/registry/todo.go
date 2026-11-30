// todo 模块的自我登记：挂 /api/v1/tasks*，登记每 10 秒一轮的到期投递
// 周期任务。通知与模型两个跨模块依赖在本文件里适配成 todo 包声明的窄
// 接口：Notifier 适配站内通知模块的 service（两个包各自声明的
// NotificationIn 在这一层换算，落库成功即送达）；模型网关取用户默认对话
// 渠道。
package registry

import (
	"context"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	todo "gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "todo",
		Order: 120, // 依赖渠道（20）与智能体（40）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newTodoService(c)
			h := todo.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：每 10 秒领取到期任务并投递提醒。打开 CatchUp：
		// Worker 重启后立即补跑一轮，不要把首投延后整整一个抖动间隔。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newTodoService(w.C())
			return []app.Job{
				{Name: "todo.deliver", Every: 10 * time.Second, Timeout: 30 * time.Second, CatchUp: true, Run: svc.RunDeliveryPass},
			}
		},
	})
}

// newTodoService 构造待办模块服务。providers 与 notify 的 service 无状态，
// 按各注册文件的同一方式现场构造；提醒回对话的窄接口指向共享会话实例
// （懒构造，与 todoChatGateway 互为依赖但不循环——两边都是用的时候才建）。
func newTodoService(c *app.Container) *todo.Service {
	prov := newProvidersService(c)
	svc := todo.NewService(todo.NewRepo(c.DB), todoNotifyGateway{inner: newNotifyService(c)},
		todoModelGateway{prov: prov}, c.Logger)
	svc.SetProactive(todoProactiveGateway{chat: sharedChatService(c)})
	return svc
}

// 编译期断言：适配器实现了 todo 声明的窄接口。
var _ todo.Notifier = todoNotifyGateway{}

// todoNotifyGateway 把站内通知模块的 service 适配成 todo.Notifier。
// todo 与 notify 各自定义了 NotificationIn / In，字段一一对应，在这里换算。
type todoNotifyGateway struct{ inner *notify.Service }

// Notify 转发一条提醒通知。返回错误时投递记为失败，按退避重试，任务不丢。
func (g todoNotifyGateway) Notify(ctx context.Context, userID string, in todo.NotificationIn) error {
	_, err := g.inner.Notify(ctx, userID, notify.In{
		Type:  in.Type,
		Title: in.Title,
		Body:  in.Body,
		Data:  in.Data,
	})
	return err
}

// 编译期断言：适配器实现了 todo 声明的提醒回对话窄接口（T1）。
var _ todo.ProactiveGateway = (*todoProactiveGateway)(nil)

// todoProactiveGateway 把会话模块的 service 适配成 todo.ProactiveGateway：
// 提醒到点后作为主动消息（origin=reminder，带提醒卡片）送回对话。落点
// 解析在会话模块的 ResolveReminderTarget（源会话可用用源会话，否则主对话）。
type todoProactiveGateway struct{ chat *chat.Service }

// Post 投递一条提醒消息。解析或写入失败都原样返回错误——投递成败以站内
// 通知为准，调用方只记日志不重试。
func (g todoProactiveGateway) Post(ctx context.Context, userID string, in todo.ProactiveMessage) error {
	target, err := g.chat.ResolveReminderTarget(ctx, userID, in.ConversationID)
	if err != nil {
		return err
	}
	_, err = g.chat.PostProactive(ctx, userID, target, chat.ProactiveInput{
		Origin:    chat.OriginReminder,
		Content:   in.Content,
		Card:      in.Card,
		DedupeKey: in.DedupeKey,
	})
	return err
}

// todoModelGateway 把渠道模块的 service 适配成 todo.ModelGateway：
// 一句话解析取用户默认对话渠道，取渠道里第一个具备对话能力的模型
// （选模型逻辑与标题生成保持一致）。编译期断言保证接口一致。
var _ todo.ModelGateway = todoModelGateway{}

type todoModelGateway struct{ prov *providers.Service }

// DefaultChatFor 返回该用户默认对话渠道的模型实现与模型 ID。
func (g todoModelGateway) DefaultChatFor(ctx context.Context, userID string) (todo.ChatModel, string, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapChat)
	if err != nil {
		return nil, "", err
	}
	modelID := firstCapabilityModel(r, providers.CapChat)
	if modelID == "" {
		return nil, "", todo.ErrNoParseModel.WithDetail("渠道下没有具备对话能力的模型")
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return nil, "", err
	}
	return ad, modelID, nil
}

// 编译期断言：适配器实现了 chat 声明的待办窄接口（F7：待办工具进对话
// 运行时）。
var _ chat.TodoGateway = (*todoChatGateway)(nil)

// todoChatGateway 把待办模块的 service 适配成 chat.TodoGateway。待办服务
// 懒构造（进程内一次）：registry/todo.go 挂载的 Handler 与周期任务各自现场
// 构造实例，服务本身除可注入的时间源外无状态，一致性由同一份数据库数据
// 保证。全部调用按 userID 隔离（越权与非存在同口径 404，在待办模块完成）。
type todoChatGateway struct {
	c    *app.Container
	once sync.Once
	svc  *todo.Service
}

// service 懒构造待办服务（进程内一次）。
func (g *todoChatGateway) service() *todo.Service {
	g.once.Do(func() { g.svc = newTodoService(g.c) })
	return g.svc
}

// Create 创建一条待办（来源记为 agent）：提醒三态经导出构造器换算成创建
// 请求的 remind_at 语义；「没有提醒时间不能带重复规则」等校验沿用待办模块
// 的现有规则，不在对话侧复刻。SourceConversationID 带上发起会话，提醒到点
// 回到该会话（无头运行为空，落回主对话）。
func (g *todoChatGateway) Create(ctx context.Context, userID string, in chat.TodoCreateInput) (chat.TodoTaskView, error) {
	req := todo.TaskCreateRequest{
		Title:                in.Title,
		Notes:                in.Notes,
		DueAt:                in.DueAt,
		RepeatRule:           chatRepeatToTodo(in.RepeatRule),
		SourceConversationID: in.SourceConversationID,
	}
	switch {
	case in.RemindNull:
		req.RemindAt = todo.FlexNoRemind()
	case in.RemindSet:
		req.RemindAt = todo.FlexRemindAt(in.RemindAt)
	}
	dto, err := g.service().Create(ctx, userID, req, todo.SourceAgent)
	if err != nil {
		return chat.TodoTaskView{}, err
	}
	return todoTaskView(dto), nil
}

// List 按状态过滤返回至多 limit 条与总数（排序沿用待办模块的现有顺序）。
func (g *todoChatGateway) List(ctx context.Context, userID, status string, limit int) ([]chat.TodoTaskView, int64, error) {
	list, total, err := g.service().List(ctx, userID, todo.ListTasksFilter{Status: status}, 1, limit)
	if err != nil {
		return nil, 0, err
	}
	out := make([]chat.TodoTaskView, 0, len(list))
	for _, t := range list {
		out = append(out, todoTaskView(t))
	}
	return out, total, nil
}

// Complete 完成一条待办（幂等在待办模块完成）。
func (g *todoChatGateway) Complete(ctx context.Context, userID, taskID string) (chat.TodoTaskView, error) {
	dto, err := g.service().Complete(ctx, userID, taskID)
	if err != nil {
		return chat.TodoTaskView{}, err
	}
	return todoTaskView(dto), nil
}

// todoTaskView 换算成对话模块的视图形状（时间指针按调用帧共享，双方都只读）。
func todoTaskView(dto todo.TaskDTO) chat.TodoTaskView {
	return chat.TodoTaskView{
		ID:          dto.ID,
		Title:       dto.Title,
		Notes:       dto.Notes,
		DueAt:       dto.DueAt,
		RemindAt:    dto.RemindAt,
		RepeatRule:  todoRepeatToChat(dto.RepeatRule),
		Status:      dto.Status,
		CompletedAt: dto.CompletedAt,
	}
}

// chatRepeatToTodo / todoRepeatToChat 互换重复规则在两个包各自声明的形状
// （chat 不导入 todo，两个结构体字段一一对应）。
func chatRepeatToTodo(r *chat.TodoRepeatRule) *todo.RepeatRule {
	if r == nil {
		return nil
	}
	return &todo.RepeatRule{Freq: r.Freq, Interval: r.Interval, Until: r.Until, Count: r.Count}
}

func todoRepeatToChat(r *todo.RepeatRule) *chat.TodoRepeatRule {
	if r == nil {
		return nil
	}
	return &chat.TodoRepeatRule{Freq: r.Freq, Interval: r.Interval, Until: r.Until, Count: r.Count}
}
