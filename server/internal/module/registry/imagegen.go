// imagegen 模块的自我登记：挂 /api/v1/images/generations*，登记每 5 秒
// 一轮的生图任务领取与执行周期任务。渠道与文件两个跨模块依赖在本文件里
// 适配成 imagegen 声明的窄接口，imagegen 包自身不导入这些模块的具体类型
// （生图网关由 imagegen 直接构造 infra/media 的客户端，密钥经窄接口传入）。
package registry

import (
	"context"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/imagegen"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "imagegen",
		Order: 90, // 依赖渠道（20）、文件（30）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newImagegenService(c)
			// 会话归属网关与对话侧实例同一份适配器（registry/chat.go）：不注入
			// 的话，经 HTTP 带 conversation_id/message_id 的提交全部「网关未注入」
			svc.SetConversationGateway(imagegenConversationGateway{inner: sharedChatService(c)})
			h := imagegen.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：每 5 秒一轮——先置失败超时任务，再领取待执行任务并发执行。
		// 单轮上限由 executeTimeout（小于领取超时）与批量大小约束；互斥由
		// app.Job 的 Redis 锁（实例间）与领取的条件更新（任务间）保证。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newImagegenService(w.C())
			return []app.Job{
				{Name: "imagegen.claim", Every: 5 * time.Second, Timeout: 12 * time.Minute, Run: svc.RunClaimPass},
			}
		},
	})
}

// newImagegenService 构造生图模块服务并完成窄接口适配。providers 与 file
// 的 service 无状态，按各注册文件的同一方式现场构造实例（文件模块不挂
// 引用检查器：这里只登记生成图与删除本人文件，不走上传接口的引用校验）。
// 对话回挂窄接口指向共享会话实例：Worker 侧构造的服务（周期任务）也带它，
// 等待窗口外完成的对话生图才有回挂通路。
func newImagegenService(c *app.Container) *imagegen.Service {
	prov := newProvidersService(c)
	files := file.NewService(c)
	svc := imagegen.NewService(
		imagegen.NewRepo(c.DB),
		imagegenChannelGateway{inner: prov},
		imagegenFileStore{inner: files},
		imagegenUsageSink{inner: c.Usage},
		c.Logger,
	)
	svc.SetConversationAttacher(imagegenChatAttacher{inner: sharedChatService(c), files: files})
	// 智能体头像完成回调（迁移 000062）：带头像目标（agent_id）的任务成功后，
	// 由智能体模块把产物复制成头像、提取主题色并更新智能体。懒解析共享智能体
	// 实例（它的头像生成网关又指回本包的构造函数，构造期直接取会重入死锁）。
	svc.SetAgentAvatarCompleter(&imagegenAvatarCompleter{c: c})
	return svc
}

// imagegenAvatarCompleter 把智能体模块的落头像能力适配成 imagegen
// .AgentAvatarCompleter：任务成功后按任务带的 user_id / agent_id 复核归属
// 并落头像。适配放在注册文件，imagegen 包不导入 agents 包。
type imagegenAvatarCompleter struct {
	c     *app.Container
	once  sync.Once
	inner *agents.Service
}

// service 懒解析共享智能体实例（进程内一次）。
func (g *imagegenAvatarCompleter) service() *agents.Service {
	g.once.Do(func() { g.inner = sharedAgentsService(g.c) })
	return g.inner
}

// AvatarJobCompleted 实现 imagegen.AgentAvatarCompleter（指针接收者：结构体
// 带 sync.Once，按值传递会复制锁）。
func (g *imagegenAvatarCompleter) AvatarJobCompleted(ctx context.Context, userID, agentID, jobID, imageFileID string) error {
	return g.service().ApplyGeneratedAvatar(ctx, userID, agentID, jobID, imageFileID)
}

// imagegenChannelGateway 把渠道模块的 service 适配成 imagegen.ChannelGateway。
type imagegenChannelGateway struct{ inner *providers.Service }

// ResolveImageChannel 解析该用户带图片生成能力的渠道（含解密后的密钥）。
// 错误透传（「没有该能力的渠道」的 404 由 imagegen 模块自己转成 422）。
func (g imagegenChannelGateway) ResolveImageChannel(ctx context.Context, userID string) (*imagegen.Channel, error) {
	r, err := g.inner.ResolveDefault(ctx, userID, providers.CapImageGeneration)
	if err != nil {
		return nil, err
	}
	models := make([]imagegen.ChannelModel, 0, len(r.Models))
	for _, m := range r.Models {
		models = append(models, imagegen.ChannelModel{ID: m.ID, Capabilities: m.Capabilities})
	}
	return &imagegen.Channel{ID: r.ID, BaseURL: r.BaseURL, APIKey: r.APIKey, Models: models}, nil
}

// ResolveImageChannelByID 提交时按 ID 校验并解析指定渠道：ResolveEnabled
// 把「不存在、不是本人、已停用」按 404、「缺能力」按 11202 报出，imagegen
// 模块统一转成 13404（不区分原因）。
func (g imagegenChannelGateway) ResolveImageChannelByID(ctx context.Context, userID, providerID string) (*imagegen.Channel, error) {
	r, err := g.inner.ResolveEnabled(ctx, userID, providerID, providers.CapImageGeneration)
	if err != nil {
		return nil, err
	}
	return resolvedImageChannel(r), nil
}

// ResolveStoredChannel 执行时按任务保存的渠道 ID 取渠道：走 Resolve（要求
// 存在且归属并解密密钥，不校验启用与能力；本人渠道任何状态可解析，全局
// 渠道停用后不可解析）——任务受理时的渠道变更不影响
// 在途任务；渠道被删除的 404 由 imagegen 模块转成任务失败。
func (g imagegenChannelGateway) ResolveStoredChannel(ctx context.Context, userID, providerID string) (*imagegen.Channel, error) {
	r, err := g.inner.Resolve(ctx, userID, providerID)
	if err != nil {
		return nil, err
	}
	return resolvedImageChannel(r), nil
}

// resolvedImageChannel 把渠道模块的解析结果换算成 imagegen.Channel（模型
// 清单只保留窄接口需要的两个字段）。
func resolvedImageChannel(r *providers.Resolved) *imagegen.Channel {
	models := make([]imagegen.ChannelModel, 0, len(r.Models))
	for _, m := range r.Models {
		models = append(models, imagegen.ChannelModel{ID: m.ID, Capabilities: m.Capabilities})
	}
	return &imagegen.Channel{ID: r.ID, BaseURL: r.BaseURL, APIKey: r.APIKey, Models: models}
}

// imagegenFileStore 把文件模块的 service 适配成 imagegen.FileStore。
type imagegenFileStore struct{ inner file.Service }

// SaveBytes 实现 imagegen.FileStore。
func (s imagegenFileStore) SaveBytes(ctx context.Context, userID, purpose, fileName string, data []byte) (*imagegen.StoredFile, error) {
	f, err := s.inner.SaveBytes(ctx, userID, purpose, fileName, data)
	if err != nil {
		return nil, err
	}
	return &imagegen.StoredFile{ID: f.ID, MimeType: f.MimeType, Purpose: f.Purpose}, nil
}

// Get 实现 imagegen.FileStore。
func (s imagegenFileStore) Get(ctx context.Context, userID, fileID string) (*imagegen.StoredFile, error) {
	f, err := s.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &imagegen.StoredFile{ID: f.ID, MimeType: f.MimeType, Purpose: f.Purpose}, nil
}

// Presign 实现 imagegen.FileStore。expiresIn <= 0 按文件模块的用途默认值
// （图片 1 小时），imagegen 的历史查询沿用这一约定。地址之外带回文件的
// 预计过期时刻（任务视图透出）；文件已过期时错误原样透传（HTTP 410）。
func (s imagegenFileStore) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (*imagegen.PresignedFile, error) {
	info, err := s.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return nil, err
	}
	return &imagegen.PresignedFile{URL: info.URL, ExpiresAt: info.MediaExpiresAt}, nil
}

// Delete 实现 imagegen.FileStore。
func (s imagegenFileStore) Delete(ctx context.Context, userID, fileID string) error {
	return s.inner.Delete(ctx, userID, fileID)
}

// CheckStorageHeadroom 实现 imagegen.FileStore：只读转发存储额度预检
// （上游出结果并计费之前按估算量拦截，落盘时的额度闸保留兜底）。
func (s imagegenFileStore) CheckStorageHeadroom(ctx context.Context, userID string, estimateBytes int64) error {
	return s.inner.CheckStorageHeadroom(ctx, userID, estimateBytes)
}

// imagegenChatAttacher 把对话模块的回挂能力适配成 imagegen
// .ConversationAttacher：对话发起的生图任务在工具等待窗口（约 55 秒）外
// 完成时，把图片挂回发起的助手消息并广播 message.updated。文件元数据按
// 文件 ID 从文件模块补齐；归属校验与幂等都在 chat.Service.AttachGeneratedFile
// 内部完成。
type imagegenChatAttacher struct {
	inner *chat.Service
	files file.Service
}

// Attach 实现 imagegen.ConversationAttacher。
func (a imagegenChatAttacher) Attach(ctx context.Context, req imagegen.AttachRequest) error {
	fi, err := a.files.Get(ctx, req.UserID, req.FileID)
	if err != nil {
		return err
	}
	return a.inner.AttachGeneratedFile(ctx, chat.AttachGeneratedFileInput{
		UserID:         req.UserID,
		ConversationID: req.ConversationID,
		MessageID:      req.MessageID,
		File: chat.GeneratedFileMeta{
			FileID:    fi.ID,
			FileName:  fi.FileName,
			MimeType:  fi.MimeType,
			Size:      fi.SizeBytes,
			Purpose:   fi.Purpose,
			ExpiresAt: fi.ExpiresAt,
		},
	})
}

// 编译期断言：适配器的字段换算与 imagegen 声明的窄接口一致。
var (
	_ imagegen.ChannelGateway       = imagegenChannelGateway{}
	_ imagegen.FileStore            = imagegenFileStore{}
	_ imagegen.UsageSink            = imagegenUsageSink{}
	_ imagegen.ConversationAttacher = imagegenChatAttacher{}
	_ imagegen.AgentAvatarCompleter = (*imagegenAvatarCompleter)(nil)
)

// imagegenUsageSink 把共享的用量记录器适配成 imagegen.UsageSink
// （Record 不需要调用方 context：记录器内部异步落库）。
type imagegenUsageSink struct{ inner *usagex.Recorder }

// RecordEntry 实现 imagegen.UsageSink。
func (s imagegenUsageSink) Record(e usagex.Entry) {
	if s.inner == nil {
		return
	}
	s.inner.Record(context.Background(), e)
}
