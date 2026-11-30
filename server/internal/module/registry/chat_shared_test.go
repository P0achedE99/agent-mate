package registry

import (
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// 装配层面断言：会话服务在进程内只构造一次。挂载的 chat 模块、智能体模块
// 的会话网关与文件模块的附件检查器都经 sharedChatService 取用，必须拿到
// 同一个实例——实例唯一才能共享进程内的「生成中登记」与事件中枢，
// 避免重复订阅 Redis 频道、也让强制删除智能体能在本进程识别生成中的会话。
func TestSharedChatServiceSameInstance(t *testing.T) {
	// 最小容器：只填 chat 服务构造路径会用到的字段（不连任何真实依赖）。
	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}}

	a := sharedChatService(c)
	if a == nil {
		t.Fatal("会话服务实例不应为 nil")
	}
	// 模拟不同装配点的重复取用（file 的 Server 先于 chat/agents 的 Server
	// 执行，谁先取用都一样）：恒为同一实例。
	for i := 0; i < 3; i++ {
		if got := sharedChatService(c); got != a {
			t.Fatal("两个入口应拿到同一个会话服务实例")
		}
	}
}
