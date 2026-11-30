// videogen 模块的自我登记：挂 /api/v1/videos/generations*，登记每 10 秒
// 一轮的生视频任务处理周期任务（轮询 → 提交 → 超时清理）。渠道与文件两个
// 跨模块依赖在本文件里适配成 videogen 声明的窄接口，videogen 包自身不导入
// 这些模块的具体类型（生视频网关由 videogen 直接构造 infra/media 的客户端，
// 密钥经窄接口传入；用量由网关的观察者在创建远端任务成功时经本文件的
// UsageSink 适配器按秒数上报）。
package registry

import (
	"context"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/videogen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(Definition{
		Name:  "videogen",
		Order: 92, // 依赖渠道（20）、文件（30）之后装配；与生图（90）互不影响
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newVideogenService(c)
			// 会话归属网关与对话侧实例同一份适配器（registry/chat.go）：不注入
			// 的话，经 HTTP 带 conversation_id/message_id 的提交全部「网关未注入」
			svc.SetConversationGateway(videogenConversationGateway{inner: sharedChatService(c)})
			h := videogen.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：每 10 秒一轮——先轮询到期的在途任务（上游完成的在同一轮
		// 里下载、校验、登记、落库），再原子领取一批排队任务向上游提交（全局
		// 同时提交数由批量大小限制），最后清理排队超时与生成超时。单轮上限由
		// 各阶段的批量大小与单任务超时约束（合计刻意小于任务 Timeout）；互斥
		// 由 app.Job 的 Redis 锁（实例间）与领取的条件更新（任务间）保证。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newVideogenService(w.C())
			return []app.Job{
				{Name: "videogen.process", Every: 10 * time.Second, Timeout: 18 * time.Minute, Run: svc.RunPass},
			}
		},
	})
}

// newVideogenService 构造生视频模块服务并完成窄接口适配。providers 与 file
// 的 service 无状态，按各注册文件的同一方式现场构造实例（文件模块不挂
// 引用检查器：这里只登记生成视频与删除本人文件，不走上传接口的引用校验）。
// 对话回挂窄接口指向共享会话实例：Worker 侧构造的服务（周期任务）也带它，
// 对话发起的任务成功后成片才有回到对话的通路。
func newVideogenService(c *app.Container) *videogen.Service {
	prov := newProvidersService(c)
	files := file.NewService(c)
	svc := videogen.NewService(
		videogen.NewRepo(c.DB),
		videogenChannelGateway{inner: prov},
		videogenFileStore{inner: files},
		videogenUsageSink{inner: c.Usage},
		c.Logger,
	)
	svc.SetConversationAttacher(videogenChatAttacher{inner: sharedChatService(c), files: files})
	return svc
}

// videogenChannelGateway 把渠道模块的 service 适配成 videogen.ChannelGateway。
type videogenChannelGateway struct{ inner *providers.Service }

// ResolveVideoChannel 解析该用户带视频生成能力的渠道（含解密后的密钥）。
// 错误透传（「没有该能力的渠道」的 404 由 videogen 模块自己转成 422）。
func (g videogenChannelGateway) ResolveVideoChannel(ctx context.Context, userID string) (*videogen.Channel, error) {
	r, err := g.inner.ResolveDefault(ctx, userID, providers.CapVideoGeneration)
	if err != nil {
		return nil, err
	}
	return resolvedVideoChannel(r), nil
}

// ResolveVideoChannelByID 提交时按 ID 校验并解析指定渠道：ResolveEnabled
// 把「不存在、不是本人、已停用」按 404、「缺能力」按 11202 报出，videogen
// 模块统一转成 14404（不区分原因）。
func (g videogenChannelGateway) ResolveVideoChannelByID(ctx context.Context, userID, providerID string) (*videogen.Channel, error) {
	r, err := g.inner.ResolveEnabled(ctx, userID, providerID, providers.CapVideoGeneration)
	if err != nil {
		return nil, err
	}
	return resolvedVideoChannel(r), nil
}

// ResolveStoredChannel 执行时按任务保存的渠道 ID 取渠道：走 Resolve（要求
// 存在且归属并解密密钥，不校验启用与能力；本人渠道任何状态可解析，全局
// 渠道停用后不可解析）——任务受理时的渠道变更不影响
// 在途任务；渠道被删除的 404 由 videogen 模块转成任务失败。
func (g videogenChannelGateway) ResolveStoredChannel(ctx context.Context, userID, providerID string) (*videogen.Channel, error) {
	r, err := g.inner.Resolve(ctx, userID, providerID)
	if err != nil {
		return nil, err
	}
	return resolvedVideoChannel(r), nil
}

// resolvedVideoChannel 把渠道模块的解析结果换算成 videogen.Channel（模型
// 清单只保留窄接口需要的两个字段）。
func resolvedVideoChannel(r *providers.Resolved) *videogen.Channel {
	models := make([]videogen.ChannelModel, 0, len(r.Models))
	for _, m := range r.Models {
		models = append(models, videogen.ChannelModel{ID: m.ID, Capabilities: m.Capabilities})
	}
	return &videogen.Channel{ID: r.ID, BaseURL: r.BaseURL, APIKey: r.APIKey, Models: models}
}

// videogenFileStore 把文件模块的 service 适配成 videogen.FileStore。
type videogenFileStore struct{ inner file.Service }

// SaveBytes 实现 videogen.FileStore。
func (s videogenFileStore) SaveBytes(ctx context.Context, userID, purpose, fileName string, data []byte) (*videogen.StoredFile, error) {
	f, err := s.inner.SaveBytes(ctx, userID, purpose, fileName, data)
	if err != nil {
		return nil, err
	}
	return &videogen.StoredFile{ID: f.ID, MimeType: f.MimeType, Purpose: f.Purpose}, nil
}

// Get 实现 videogen.FileStore。
func (s videogenFileStore) Get(ctx context.Context, userID, fileID string) (*videogen.StoredFile, error) {
	f, err := s.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &videogen.StoredFile{ID: f.ID, MimeType: f.MimeType, Purpose: f.Purpose}, nil
}

// Presign 实现 videogen.FileStore。expiresIn <= 0 按文件模块的用途默认值
// （视频 10 分钟），videogen 的历史查询沿用这一约定。地址之外带回成片的
// 预计过期时刻（任务视图透出）；文件已过期时错误原样透传（HTTP 410）。
func (s videogenFileStore) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (*videogen.PresignedFile, error) {
	info, err := s.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return nil, err
	}
	return &videogen.PresignedFile{URL: info.URL, ExpiresAt: info.MediaExpiresAt}, nil
}

// Delete 实现 videogen.FileStore。
func (s videogenFileStore) Delete(ctx context.Context, userID, fileID string) error {
	return s.inner.Delete(ctx, userID, fileID)
}

// CheckStorageHeadroom 实现 videogen.FileStore：只读转发存储额度预检
// （远端提交与成片登记之前按估算量拦截，落盘时的额度闸保留兜底）。
func (s videogenFileStore) CheckStorageHeadroom(ctx context.Context, userID string, estimateBytes int64) error {
	return s.inner.CheckStorageHeadroom(ctx, userID, estimateBytes)
}

// videogenConversationGateway 把对话模块的 service 适配成 videogen
// .ConversationGateway：带归属校验的消息查询由 chat.Service.Message 完成
// （404 视为不通过，其余错误上抛），写法与 imagegen 的适配器一致（见
// chat.go 的 imagegenConversationGateway）。
type videogenConversationGateway struct{ inner *chat.Service }

// AssistantMessage 实现 videogen.ConversationGateway。不存在/不属于本人/
// 不在该会话里：按不通过处理，不区分原因（避免拿 ID 探测他人会话与消息的
// 存在性）。
func (g videogenConversationGateway) AssistantMessage(ctx context.Context, userID, conversationID, messageID string) (bool, error) {
	m, err := g.inner.Message(ctx, userID, conversationID, messageID)
	if err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return m.Role == chat.RoleAssistant, nil
}

// videogenChatAttacher 把对话模块的回挂能力适配成 videogen
// .ConversationAttacher：对话发起的生视频任务成功后，把成片挂回发起的
// 助手消息并广播 message.updated。文件元数据按文件 ID 从文件模块补齐；
// 归属校验与幂等都在 chat.Service.AttachGeneratedFile 内部完成。
type videogenChatAttacher struct {
	inner *chat.Service
	files file.Service
}

// Attach 实现 videogen.ConversationAttacher。
func (a videogenChatAttacher) Attach(ctx context.Context, req videogen.AttachRequest) error {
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

// chatVideoGenGateway 把生视频模块的 service 适配成 chat.VideoGenGateway
// （video_generation 工具进对话运行时：提交即返回，不等待）。生视频服务
// 懒构造（进程内一次）：registry/videogen.go 挂载的 Handler 与 Worker 各自
// 现场构造实例，服务本身无状态，一致性由同一份数据库数据保证；对话侧实例
// 在构造时注入会话归属校验网关（见 videogenConversationGateway）。
type chatVideoGenGateway struct {
	c    *app.Container
	once sync.Once
	svc  *videogen.Service
}

// service 懒构造对话侧专用的生视频服务实例（进程内一次）。
func (g *chatVideoGenGateway) service() *videogen.Service {
	g.once.Do(func() {
		svc := newVideogenService(g.c)
		svc.SetConversationGateway(videogenConversationGateway{inner: sharedChatService(g.c)})
		g.svc = svc
	})
	return g.svc
}

// Submit 提交一次生视频任务：换算参数并带上会话归属（任务挂到本轮回答的
// 助手消息上），返回任务 ID。归属校验与全部计费保护都在生视频模块完成。
func (g *chatVideoGenGateway) Submit(ctx context.Context, userID string, in chat.VideoGenInput) (chat.VideoGenSubmitResult, error) {
	res, err := g.service().Submit(ctx, userID, videogen.VideoGenerateRequest{
		Prompt:         in.Prompt,
		Seconds:        in.Seconds,
		Size:           in.Size,
		ConversationID: in.ConversationID,
		MessageID:      in.MessageID,
	})
	if err != nil {
		return chat.VideoGenSubmitResult{}, err
	}
	return chat.VideoGenSubmitResult{JobID: res.Job.ID, Created: res.Created}, nil
}

// 编译期断言：适配器的字段换算与 videogen 声明的窄接口一致。
var (
	_ videogen.ChannelGateway       = videogenChannelGateway{}
	_ videogen.FileStore            = videogenFileStore{}
	_ videogen.UsageSink            = videogenUsageSink{}
	_ videogen.ConversationGateway  = videogenConversationGateway{}
	_ videogen.ConversationAttacher = videogenChatAttacher{}
)

// videogenUsageSink 把共享的用量记录器适配成 videogen.UsageSink
// （Record 不需要调用方 context：记录器内部异步落库）。
type videogenUsageSink struct{ inner *usagex.Recorder }

// Record 实现 videogen.UsageSink。
func (s videogenUsageSink) Record(e usagex.Entry) {
	if s.inner == nil {
		return
	}
	s.inner.Record(context.Background(), e)
}
