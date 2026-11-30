// monitor 模块的自我登记：管理员运行监控快照 GET /api/v1/admin/monitor。
// Order 210：排在它读取的全部业务模块之后（会话 50、生图 90、生视频 92、
// 自动化 190、自主任务 195、用量账单 200），且不与任何现有 Order 同级——
// 装配时被聚合的 service 构造入口都已可用。它只依赖各模块的 service 接口
// 与 infra 的探测入口，装配期不触库；六个失败上报器（五个业务来源加 Worker
// 运行时的失败落表）的实例是监控专用的轻量构造（各来源的 opsmon 取数只走
// 自己的表），不与挂载的 Handler 共享，也不反向注入任何网关。
package registry

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agenttask"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/automation"
	"gitee.com/poached-egg666/agentmate/server/internal/module/imagegen"
	"gitee.com/poached-egg666/agentmate/server/internal/module/monitor"
	"gitee.com/poached-egg666/agentmate/server/internal/module/videogen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "monitor",
		Order: 210,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			h := monitor.NewHandler(newMonitorService(c), authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	})
}

// newMonitorService 拼装运行监控服务：探测入口来自 Container 的原始客户端
// （redis 与 mq 的客户端自带同形方法，直接注入；database 与 minio 的
// HealthCheck 是包级函数，经 repo.go 的适配器收拢）；失败上报器按任务简报
// 给的构造入口现场构造（只带各自 repo，不接网关——取数只读各自的失败表）；
// 在途生成与对话失败共用共享会话实例（在途登记是进程内单例，必须同源）。
func newMonitorService(c *app.Container) *monitor.Service {
	return monitor.NewService(monitor.Deps{
		DBProber:    monitor.NewDBProber(c.DB),
		RedisProber: redisProberOrNil(c.Redis),
		MQProber:    mqProberOrNil(c.MQ),
		OSSProber:   monitor.NewOSSProber(c.OSS, c.Bucket),
		Queues:      queueSourceOrNil(c.MQ),
		Workers:     monitor.NewWorkerSource(c.Redis),
		Failures: []monitor.FailureSource{
			// 上报器只读各自的失败表：构造只带 repo（渠道 / 文件 / 加密 /
			// MQ / 任务限额等能力 RecentFailures 用不到，一律不接，装配
			// 不为只读取数拉起无关依赖），参照 providers.go 的最小 Deps 做法
			{Label: "生图任务", Reporter: imagegen.NewService(imagegen.NewRepo(c.DB), nil, nil, nil, c.Logger)},
			{Label: "生视频任务", Reporter: videogen.NewService(videogen.NewRepo(c.DB), nil, nil, nil, c.Logger)},
			{Label: "自动化运行", Reporter: automation.NewService(automation.NewRepo(c.DB), nil, nil, c.Logger)},
			{Label: "自主任务", Reporter: agenttask.NewService(agenttask.NewRepo(c.DB), nil, agenttask.Limits{}, c.Logger)},
			{Label: "对话生成", Reporter: sharedChatService(c)},
			// Worker 运行时的失败落表（周期任务失败 / 队列消费重试耗尽）：
			// 同一类只读 worker_failures 一张表，db 为 nil 的裸容器下方法是
			// 空操作，不 panic。这一个上报器覆盖两种 Kind（后台任务 / 队列
			// 消费），Label 没法与 Kind 一一对应，故取合并词——分区 partial
			// 时 error 会拼成「后台任务与队列消费 的失败记录没取到」，管理员
			// 能据此定位是 Worker 侧取数出了问题
			{Label: "后台任务与队列消费", Reporter: app.NewFailureLog(c.DB)},
		},
		Generations: sharedChatService(c),
		// 用户标签：auth 已有按 ID 批量取邮箱的只读方法（Provider），适配成
		// 窄接口注入；实现只转发这一个方法，只给它数据库（Redis / JWT 是
		// 登录链路的能力，这里用不到）
		UserLabels: monitorUserLabels{inner: auth.New(auth.Deps{
			Logger: c.Logger, DB: c.DB,
		}).Provider()},
		Version: app.Version(),
		Logger:  c.Logger,
	})
}

// monitorUserLabels 把认证模块的 Provider 适配成 monitor.UserLabelLookup：
// 失败记录只补一个管理员易读的邮箱标签，不暴露认证模块的其它方法。
type monitorUserLabels struct{ inner auth.Provider }

// LookupEmailsByIDs 实现 monitor.UserLabelLookup。
func (a monitorUserLabels) LookupEmailsByIDs(ctx context.Context, userIDs []string) (map[string]string, error) {
	return a.inner.LookupEmailsByIDs(ctx, userIDs)
}

// redisProberOrNil / mqProberOrNil / queueSourceOrNil 把客户端换算成探测与
// 取数入口。为什么不能直接注入客户端：指针为 nil（裸容器测试环境）时塞进
// 接口是「带类型的 nil」，service 侧的 == nil 判不穿，调用会在 mq 内部
// 起的 goroutine 里空指针崩溃（进程级，兜不住）。这里收口成「未接线」。

// redisProberOrNil 换算 Redis 探测入口。
func redisProberOrNil(c *redisx.Client) monitor.HealthProber {
	if c == nil {
		return nil
	}
	return c
}

// mqProberOrNil 换算 RabbitMQ 探测入口。
func mqProberOrNil(c *mqx.Conn) monitor.HealthProber {
	if c == nil {
		return nil
	}
	return c
}

// queueSourceOrNil 换算队列积压统计入口。
func queueSourceOrNil(c *mqx.Conn) monitor.QueueStatSource {
	if c == nil {
		return nil
	}
	return c
}

// 编译期断言：适配器实现了监控模块声明的窄接口。共享会话实例满足监控的
// GenerationStatser / FailureReporter 由 chat 包内的 opsmon.go 断言保证，
// 这里不再重复断言。
var _ monitor.UserLabelLookup = monitorUserLabels{}
