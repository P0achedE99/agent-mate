// syssettings 模块的自我登记：系统设置的挂载与全进程共享实例。
// Order 15 排在 providers（20）之前：引导阶段（Order 更小的先执行）也可能
// 读设置。渠道相关的两个开关已随全局渠道功能移除，这里只剩共享实例。
package registry

import (
	"sync"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/syssettings"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(app.Definition{
		Name:  "syssettings",
		Order: 15,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			h := syssettings.NewHandler(sharedSyssettingsService(c), authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	})
}

// syssettings 服务实例在进程内只构造一次：providers 等模块的设置窄接口
// 与挂载的 syssettings 模块共用它（缓存才有意义——分散构造会让每个实例
// 各自缓存、写后失效只影响一个副本）。参照 sharedAgentsService 的做法。
var (
	syssettingsSvcOnce sync.Once
	syssettingsSvcInst *syssettings.Service
)

// sharedSyssettingsService 返回全进程唯一的系统设置服务实例。
func sharedSyssettingsService(c *app.Container) *syssettings.Service {
	syssettingsSvcOnce.Do(func() {
		syssettingsSvcInst = syssettings.NewService(c.DB, c.Logger)
	})
	return syssettingsSvcInst
}
