// notify 模块的自我登记：挂 /api/v1/notifications* 与 /api/v1/inbox*，登记
// 每日清理任务。同步事件经会话模块的全进程共享事件中枢发布（见
// registry/chat.go 的 sharedChatService，这里只取用不改），适配器写在本
// 文件——notify 包自身不导入对话模块的具体类型。收件箱的动作网关里，提醒
// 落到待办模块（本文件适配）；待确认落到对话模块的接线由对话侧的后续任务
// 完成，先不注入（act 对 confirm_required 返回 409/13905 的过渡态提示）。
package registry

import (
	"context"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	todo "gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "notify",
		Order: 130,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newNotifyService(c)
			h := notify.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：每天清理过期通知（已读超 90 天、全部超 180 天、已归档
		// 超 30 天）。长间隔任务打开 CatchUp：Worker 重启后若已超过间隔立即
		// 补跑，否则每次更新脚本重启都会让清理永远轮不到（同 memory.tidy）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newNotifyService(w.C())
			return []app.Job{
				{Name: "notify.cleanup", Every: 24 * time.Hour, Timeout: 10 * time.Minute, Run: svc.RunDailyCleanup, CatchUp: true},
			}
		},
	})
}

// newNotifyService 构造通知模块服务。Repo 无状态，接口服务与 Worker 各自
// 现场构造；同步事件发布器把会话模块的事件中枢适配成 notify.EventPublisher，
// 收件箱的提醒动作经待办网关落到待办模块的 service。
func newNotifyService(c *app.Container) *notify.Service {
	svc := notify.NewService(notify.NewRepo(c.DB), notifyEventPublisher{inner: sharedChatService(c).Events()}, c.Logger)
	svc.SetReminderGateway(&notifyTodoGateway{c: c})
	// 收件箱的「待确认」动作接到对话模块既有的确认接口（无头会话 ID +
	// call_id）：子 agent 的敏感确认与对话里的敏感确认走同一个接口，
	// 批准 / 驳回的决定再经 chat 的续跑回调转交任务模块
	svc.SetConfirmGateway(notifyConfirmGateway{inner: sharedChatService(c)})
	return svc
}

// 编译期断言：适配器实现了 notify 包声明的窄接口。
var (
	_ notify.EventPublisher  = notifyEventPublisher{}
	_ notify.ReminderGateway = (*notifyTodoGateway)(nil)
	_ notify.ConfirmGateway  = notifyConfirmGateway{}
)

// notifyConfirmGateway 把对话模块的 ConfirmToolCall 适配成
// notify.ConfirmGateway：收件箱上的批准 / 驳回落到对话里挂起的
// confirm.required（含子 agent 任务的跨进程确认，续跑由对话侧的回调
// 转交任务模块）。
type notifyConfirmGateway struct{ inner *chat.Service }

// Confirm 实现 notify.ConfirmGateway。
func (g notifyConfirmGateway) Confirm(ctx context.Context, userID, conversationID, callID string, approve bool) error {
	return g.inner.ConfirmToolCall(ctx, userID, conversationID, callID, approve)
}

// 编译期断言：适配器实现了 notify 包声明的窄接口。
var (
	_ notify.EventPublisher  = notifyEventPublisher{}
	_ notify.ReminderGateway = (*notifyTodoGateway)(nil)
)

// notifyEventPublisher 把会话模块的事件中枢适配成 notify.EventPublisher：
// 发布契约事件 notification.received，数据形状与 openapi.yaml 的
// NotificationReceivedEventData 一致（{"notification": <通知对象>}）。
type notifyEventPublisher struct{ inner chat.Events }

// PublishNotificationReceived 实现 notify.EventPublisher。
func (p notifyEventPublisher) PublishNotificationReceived(ctx context.Context, userID string, n notify.NotificationDTO) error {
	return p.inner.Publish(ctx, userID, "notification.received", notificationReceivedEvent{Notification: n})
}

// notificationReceivedEvent 对应契约 NotificationReceivedEventData。
type notificationReceivedEvent struct {
	Notification notify.NotificationDTO `json:"notification"`
}

// notifyTodoGateway 把待办模块的 service 适配成 notify.ReminderGateway：
// 收件箱上提醒的「完成待办」「推迟提醒」两个动作落到待办模块的现有方法
// （与对话工具、待办自己的接口同一语义，幂等与校验都在待办模块完成）。
// 待办服务懒构造（进程内一次）：registry/todo.go 挂载的 Handler 与周期任务
// 各自现场构造实例，服务本身除可注入的时间源外无状态，一致性由同一份
// 数据库数据保证。
type notifyTodoGateway struct {
	c    *app.Container
	once sync.Once
	svc  *todo.Service
}

// service 懒构造待办服务（进程内一次）。
func (g *notifyTodoGateway) service() *todo.Service {
	g.once.Do(func() { g.svc = newTodoService(g.c) })
	return g.svc
}

// CompleteTask 实现 notify.ReminderGateway：完成一条待办。
func (g *notifyTodoGateway) CompleteTask(ctx context.Context, userID, taskID string) error {
	_, err := g.service().Complete(ctx, userID, taskID)
	return err
}

// SnoozeReminder 实现 notify.ReminderGateway：推迟提醒（minutes 1-10080，
// 越界校验在待办模块）。
func (g *notifyTodoGateway) SnoozeReminder(ctx context.Context, userID, taskID string, minutes int) error {
	_, err := g.service().Snooze(ctx, userID, taskID, minutes)
	return err
}
