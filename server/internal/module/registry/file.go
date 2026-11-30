package registry

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// 文件模块注册：Order 30（编排者分配）。无引导步骤、无队列消费者；
// 登记每小时的到期媒体清理任务。
// 删除前的引用检查器由认证（用户头像）、智能体（智能体头像）、会话（消息
// 附件）三个模块各提供一个查询，在 fileCheckers 汇总注入。
func init() {
	Register(Definition{
		Name:  "file",
		Order: 30,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			// 保护路由的令牌校验：并行开发期间用不依赖认证模块的
			// DBVerifier，认证模块切片落地后可整体替换，模块不改
			verifier := authmw.NewDBVerifier(c.JWT, c.DB)
			return []module.Module{file.NewHandler(file.NewServiceWithChecks(c, fileCheckers(c)), verifier, c.Logger.With().Str("module", "file").Logger())}, nil
		},
		// 周期任务：每小时清理一轮到期媒体（对话里的图片和视频只保留 7 天，
		// 语义见 file/expire.go），同轮串跑孤儿头像清理（历史遗留的无引用
		// 头像安排进保留期，见 file/avatar_expiry.go）。长间隔任务打开
		// CatchUp：Worker 重启后若已超过间隔立即补跑（P2-2，否则清理永远
		// 轮不到的话保留期形同虚设）。
		Jobs: func(w *app.Worker) []app.Job {
			// 清理不经过删除引用检查（到期就是要清被消息引用的文件），
			// 不需要带检查器的服务构造；孤儿头像清理需要头像引用全集，
			// 经 avatarRefSources 注入
			svc := file.NewServiceWithAvatarRefs(w.C(), avatarRefSources(w.C()))
			return []app.Job{
				{Name: "file.expire_media", Every: time.Hour, Timeout: 10 * time.Minute, Run: expireMediaThenAvatarSweep(svc), CatchUp: true},
			}
		},
	})
}

// expireMediaThenAvatarSweep 把一轮任务串成「到期媒体清理 → 孤儿头像清理」：
// 同一个 job、同一把 Redis 锁，不另起任务名与队列。前者失败时不跑后者
// （下轮重试），避免在故障状态下叠加保留期写入；两者都是幂等扫描。
func expireMediaThenAvatarSweep(svc file.Service) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := svc.RunExpireMedia(ctx); err != nil {
			return err
		}
		return svc.RunAvatarOrphanSweep(ctx)
	}
}

// avatarRefSources 汇总「当前仍被引用的头像文件 ID 全集」的两个来源：认证
// （users.avatar_file_id）与智能体（agents.avatar_file_id）——全部会引用
// 头像文件的地方就这两处（迁移 000003 / 000006 的两列），给文件模块的
// ScheduleAvatarExpiry 共用核对与孤儿头像清理用。
func avatarRefSources(c *app.Container) []file.AvatarRefSource {
	authMod := auth.New(auth.Deps{Logger: c.Logger, DB: c.DB, Redis: c.Redis, JWT: c.JWT})
	return []file.AvatarRefSource{
		authAvatarRefSource{inner: authMod.Provider()},
		agentsAvatarRefSource{inner: agents.NewService(agents.NewRepo(c.DB), nil, nil, c.Logger)},
	}
}

// authAvatarRefSource 把认证模块的 Provider 适配成文件模块的 AvatarRefSource。
type authAvatarRefSource struct{ inner auth.Provider }

// ReferencedAvatarFileIDs 转发一次头像引用全集查询。
func (s authAvatarRefSource) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	return s.inner.ReferencedAvatarFileIDs(ctx)
}

// agentsAvatarRefSource 把智能体模块的头像引用全集查询适配成文件模块的
// AvatarRefSource。智能体服务按轻量方式构造（只走仓储，不带渠道 / 文件等
// 网关，与 agentsMemoryInsightGateway 同一做法）：查询只读 agents 表，不经
// 共享实例——本函数会在共享实例自身的构造链（sync.Once）里被调用，取共享
// 实例会重入死锁。
type agentsAvatarRefSource struct{ inner *agents.Service }

// ReferencedAvatarFileIDs 转发一次头像引用全集查询。
func (s agentsAvatarRefSource) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	return s.inner.AvatarFileIDsInUse(ctx)
}

// fileCheckers 汇总三个引用来源的检查器，适配成文件模块声明的窄接口。
// 认证模块实例无状态，按各注册文件的同一方式现场构造一份取其 Provider；
// 智能体与会话实例用全进程共享的那一份（见 registry/agents.go 与
// registry/chat.go），不另建。
func fileCheckers(c *app.Container) file.ReferenceCheckers {
	authMod := auth.New(auth.Deps{Logger: c.Logger, DB: c.DB, Redis: c.Redis, JWT: c.JWT})
	return file.ReferenceCheckers{
		file.ReasonUserAvatar:        userAvatarChecker{inner: authMod.Provider()},
		file.ReasonAgentAvatar:       agentAvatarChecker{inner: sharedAgentsService(c)},
		file.ReasonMessageAttachment: attachmentChecker{inner: sharedChatService(c)},
	}
}

// userAvatarChecker 把认证模块的 Provider 适配成文件模块的 ReferenceChecker
// （来源 user_avatar：文件正被该用户用作头像）。
type userAvatarChecker struct{ inner auth.Provider }

func (c userAvatarChecker) Referenced(ctx context.Context, userID, fileID string) (bool, error) {
	return c.inner.AvatarFileInUse(ctx, userID, fileID)
}

// agentAvatarChecker 把智能体模块的 service 适配成文件模块的 ReferenceChecker
// （来源 agent_avatar：文件正被该用户的智能体用作头像）。
type agentAvatarChecker struct{ inner *agents.Service }

func (c agentAvatarChecker) Referenced(ctx context.Context, userID, fileID string) (bool, error) {
	return c.inner.AvatarFileInUse(ctx, userID, fileID)
}

// attachmentChecker 把会话模块的 service 适配成文件模块的 ReferenceChecker
// （来源 message_attachment：文件出现在该用户任一消息的附件里）。
type attachmentChecker struct{ inner *chat.Service }

func (c attachmentChecker) Referenced(ctx context.Context, userID, fileID string) (bool, error) {
	return c.inner.FileAttached(ctx, userID, fileID)
}
