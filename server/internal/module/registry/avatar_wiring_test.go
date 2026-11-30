package registry

import (
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/imagegen"
	"github.com/rs/zerolog"
)

// TestAvatarWiring 头像切片装配层的接线断言（裸容器即可构造：全部跨模块
// 适配器都是懒解析，构造期不触库）：
//   - 共享智能体实例的文件网关实现了可选扩展 AvatarFileOps（主题色与
//     头像复制的生产通路）；
//   - 共享智能体实例的头像生成网关已注入（agentsAvatarGenGateway）；
//   - newImagegenService 的每个实例（Handler / Worker / 对话侧）都注入了
//     头像完成回调 completer——Worker 靠它把生成图落到智能体上；
//   - 共享智能体实例是进程内单例（两次构造同一指针）。
//
// 限速器依赖 Redis，裸容器（Redis 为 nil）下 accountdata.NewRateLimiter
// 返回 nil，属预期（生产由 c.Redis 注入），不在此断言。
func TestAvatarWiring(t *testing.T) {
	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}}

	svc := sharedAgentsService(c)
	if again := sharedAgentsService(c); again != svc {
		t.Fatal("共享智能体实例应为进程内单例")
	}

	// 编译期形状断言：registry 的适配器满足智能体模块声明的可选扩展与
	// 生成窄接口（共享实例注入的正是这两个适配器类型，字段在 agents 包
	// 内不可直接读，这里以同构实例断言形状）。保留期安排与头像引用全集
	// 是同一张头像防泄漏管线的两端，接线断言一并钉住。
	var _ agents.AvatarFileOps = agentsFileGateway{inner: file.NewService(c)}
	var _ agents.AvatarRetirement = agentsFileGateway{inner: file.NewService(c)}
	var _ agents.AvatarImageGen = (*agentsAvatarGenGateway)(nil)
	var _ imagegen.AgentAvatarCompleter = (*imagegenAvatarCompleter)(nil)
	var _ auth.AvatarExpiryScheduler = authFileGateway{}

	// 头像引用全集来源恰好两个（users.avatar_file_id 与 agents.avatar_file_id，
	// 覆盖全部头像引用点）：少一个会在换头像 / 孤儿清理时误判共用。
	srcs := avatarRefSources(c)
	if len(srcs) != 2 {
		t.Fatalf("头像引用来源应有 2 个（认证与智能体），实际 %d", len(srcs))
	}
	var _ file.AvatarRefSource = authAvatarRefSource{}
	var _ file.AvatarRefSource = agentsAvatarRefSource{}

	w := newImagegenService(c)
	if !w.AvatarCompleterWired() {
		t.Fatal("newImagegenService 构造的实例（含 Worker 周期任务用的那个）应注入头像完成回调")
	}
	w2 := newImagegenService(c)
	if !w2.AvatarCompleterWired() {
		t.Fatal("第二个实例（对话侧懒构造的那类）同样应注入头像完成回调")
	}
}
