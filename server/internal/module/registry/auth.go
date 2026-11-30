// auth 模块的自我登记：接口服务装配与「创建管理员」引导步骤。
package registry

import (
	"context"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(Definition{
		Name:  "auth",
		Order: 10,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			m := auth.New(auth.Deps{Logger: c.Logger, DB: c.DB, Redis: c.Redis, JWT: c.JWT,
				// 网页端刷新令牌的 Cookie 属性与 Origin 白名单从既有配置投影
				Cfg: c.Cfg,
				// PATCH /users/me 的头像文件归属与用途校验走文件模块（窄接口
				// 适配见 authFileGateway）；旧头像的保留期安排走同一网关，
				// 构造时带头像引用全集来源（共用核对在文件模块做）
				Files: authFileGateway{inner: file.NewServiceWithAvatarRefs(c, avatarRefSources(c))},
				// 设备被下线的同步事件经会话模块的全进程共享事件中枢发布
				//（见 registry/chat.go 的 sharedChatService，这里只取用不改）
				Events: authEventPublisher{inner: sharedChatService(c).Events()}})
			return []module.Module{m}, nil
		},
		Bootstrap: func(a *app.App) []app.BootstrapStep {
			return []app.BootstrapStep{{Name: "auth.create_admin", Fn: createAdminStep(a)}}
		},
		// 周期任务：每天一次清理已失效（已登出或已过期超过 30 天）的登录
		// 设备行，devices 表行只增不减会无限膨胀。长间隔任务打开 CatchUp
		//（同 memory.tidy / notify.cleanup：Worker 重启后若已超过间隔立即
		// 补跑）；超时显式给 10 分钟，不设会按间隔一半（12 小时）虚高。
		// 多实例互斥由 app.Job 的 Redis 锁保证。
		Jobs: func(w *app.Worker) []app.Job {
			m := auth.New(auth.Deps{Logger: w.C().Logger, DB: w.C().DB, Redis: w.C().Redis, JWT: w.C().JWT})
			return []app.Job{
				{Name: "auth.prune_devices", Every: 24 * time.Hour, Timeout: 10 * time.Minute, Run: m.RunDevicePrune, CatchUp: true},
			}
		},
	})
}

// authEventPublisher 把会话模块的事件中枢适配成 auth.DeviceEventPublisher：
// 发布契约事件 device.revoked（数据形状与 openapi.yaml 的
// DeviceRevokedEventData 一致，附加 reason 标注下线原因）。
type authEventPublisher struct{ inner chat.Events }

// PublishDeviceRevoked 实现 auth.DeviceEventPublisher。
func (p authEventPublisher) PublishDeviceRevoked(ctx context.Context, userID, deviceID, reason string) error {
	return p.inner.Publish(ctx, userID, "device.revoked", deviceRevokedEvent{
		DeviceID:  deviceID,
		RevokedAt: time.Now().UTC(),
		Reason:    reason,
	})
}

// deviceRevokedEvent 对应契约 DeviceRevokedEventData；reason 是契约尚缺的
// 附加字段（枚举见 auth 包的 RevokeReason* 常量），契约侧补齐前客户端会
// 忽略未知字段，不影响既有解析。
type deviceRevokedEvent struct {
	DeviceID  string    `json:"device_id"`
	RevokedAt time.Time `json:"revoked_at"`
	Reason    string    `json:"reason"`
}

// authFileGateway 把文件模块的 service 适配成 auth.AvatarFileChecker：
// 头像必须是当前用户自己的、以 avatar 用途上传的文件。
type authFileGateway struct{ inner file.Service }

// CheckAvatarFile 实现 auth.AvatarFileChecker。不存在或不属于当前用户统一按
// 「不可用作头像」处理（422，不区分两种情况，避免拿文件 ID 探测他人文件）；
// 其余错误（数据库/存储故障）透传，按内部错误处理。
func (g authFileGateway) CheckAvatarFile(ctx context.Context, userID, fileID string) (bool, error) {
	fi, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return fi.Purpose == "avatar", nil
}

// ScheduleAvatarExpiry 实现 auth.AvatarExpiryScheduler：把被换下的旧头像安排
// 进保留期。归属 / 用途 / 共用引用的核对都在文件模块（引用全集来源见
// avatarRefSources），这里只转发。
func (g authFileGateway) ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error {
	return g.inner.ScheduleAvatarExpiry(ctx, userID, fileID)
}

// createAdminStep 返回幂等的建管理员步骤函数：配置里 bootstrap.admin_email
// 对应的用户已存在则跳过；密码仍是模板占位值时报错并指明字段（不回显值）。
func createAdminStep(a *app.App) func(context.Context) error {
	return func(ctx context.Context) error {
		c := a.C()
		m := auth.New(auth.Deps{Logger: c.Logger, DB: c.DB, Redis: c.Redis, JWT: c.JWT})
		return m.CreateAdminOnce(ctx, c.Cfg.Bootstrap.AdminEmail, c.Cfg.Bootstrap.AdminPassword)
	}
}
