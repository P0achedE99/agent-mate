package videogen

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/media"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// ChannelGateway 是本模块向渠道模块声明的窄接口：解析当前用户带视频生成
// 能力的渠道（含解密后的密钥）。实现由装配层适配 providers.Service。
type ChannelGateway interface {
	// ResolveVideoChannel 渠道不存在时返回 ErrNoVideoChannel（422），
	// 其余错误按渠道模块的原始业务错误返回。
	ResolveVideoChannel(ctx context.Context, userID string) (*Channel, error)
	// ResolveVideoChannelByID 提交时按 ID 校验并解析指定渠道：不存在、不属于
	// 该用户、已停用或不具备视频生成能力返回 4xx 业务错误（本模块统一转成
	// 14404，不区分原因），基础设施故障按原始错误返回。
	ResolveVideoChannelByID(ctx context.Context, userID, providerID string) (*Channel, error)
	// ResolveStoredChannel 执行时按任务保存的渠道 ID 取渠道：只要求存在且
	// 属于该用户，不再校验启用与视频生成能力（提交时已校验；执行期间用户
	// 新增、停用或改默认渠道都不影响在途任务）。渠道已被删除返回 404。
	ResolveStoredChannel(ctx context.Context, userID, providerID string) (*Channel, error)
}

// FileStore 是本模块向文件模块声明的窄接口：登记服务端生成的视频、校验
// 首帧图归属、生成预签名地址与删除。实现由装配层适配 file.Service。
type FileStore interface {
	// SaveBytes 把内存字节登记成 purpose 用途的文件并写入对象存储。
	SaveBytes(ctx context.Context, userID, purpose, fileName string, data []byte) (*StoredFile, error)
	// Get 按 ID 取本人文件；不存在或不是本人的返回错误。
	Get(ctx context.Context, userID, fileID string) (*StoredFile, error)
	// Presign 生成预签名 GET 地址；expiresIn <= 0 按文件模块的用途默认值。
	// 文件已过期（对话里的视频只保留 7 天）返回 HTTP 410 的业务错误。
	Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (*PresignedFile, error)
	// Delete 删除本人文件（元数据与对象）。
	Delete(ctx context.Context, userID, fileID string) error
	// CheckStorageHeadroom 只读额度预检：已用 + 估算体量超过单用户存储上限
	// 时返回 413/11310（data 带已用与上限）。上游创建远端任务（创建即计费）
	// 之前必须调用，避免成片生成了却因存不下而丢弃——那等于让用户先花了
	// 上游的钱再白花。
	CheckStorageHeadroom(ctx context.Context, userID string, estimateBytes int64) error
}

// UsageSink 是本模块向用量模块声明的窄接口：记录一条用量。
type UsageSink interface {
	Record(e usagex.Entry)
}

// ConversationGateway 是本模块向对话模块声明的窄接口（对话发起的生视频任务
// 带会话归属时校验用）。实现由装配层适配 chat.Service，本模块不依赖其类型；
// 未注入时带 conversation_id/message_id 的提交按归属不通过拒绝（14406）。
type ConversationGateway interface {
	// AssistantMessage 归属校验：会话存在且属于该用户、消息属于该会话且
	// 是助手消息。全部满足返回 true；任一不满足返回 false（不区分原因，
	// 避免拿 ID 探测他人会话与消息的存在性）。基础设施故障返回错误。
	AssistantMessage(ctx context.Context, userID, conversationID, messageID string) (bool, error)
}

// AttachRequest 是回挂一次成片的入参（窄接口传输形状）：对话发起的任务
// 成功后，把登记好的视频挂回发起的那条助手消息。文件元数据（文件名、MIME、
// 大小）由适配器按文件 ID 从文件模块补齐，本模块不重复传。
type AttachRequest struct {
	UserID         string
	ConversationID string
	MessageID      string
	FileID         string
}

// ConversationAttacher 是本模块向对话模块声明的窄接口（异步回挂用）：对话
// 里发起的任务成功后经它把成片挂回发起的助手消息并发 message.updated——
// 对话里的生视频工具提交即返回（不等待），这是结果回到对话的唯一通路。
// 实现由装配层适配 chat.Service；未注入时跳过回挂（任务记录照常，视频仍可
// 经任务查询接口拿预签名地址）。
type ConversationAttacher interface {
	// Attach 归属校验（会话与消息必须属于该用户、消息是助手消息）与幂等
	// （同一文件不重复挂）都在对话模块内部完成；消息不存在等情况静默返回。
	// 基础设施故障返回错误，调用方只记日志不重试。
	Attach(ctx context.Context, req AttachRequest) error
}

// videoGateway 是生视频网关的窄接口。生产实现包装 infra/media 的
// VideoClient（newMediaGateway），测试用假实现替换，不产生真实费用。
type videoGateway interface {
	CreateJob(ctx context.Context, req media.VideoCreateRequest) (string, error)
	GetJob(ctx context.Context, jobID string) (media.VideoJob, error)
	Download(ctx context.Context, jobID string) (io.ReadCloser, error)
}

// newMediaGateway 是生产环境的网关构造：按解析出的渠道建一个视频客户端。
// 用量观察者在这里挂上——创建远端任务成功即按秒数上报（上游创建即计费），
// 之后轮询失败或本地取消都不回收这条记录。
func newMediaGateway(ch *Channel, sink UsageSink) videoGateway {
	return media.NewVideoClient(media.VideoConfig{
		BaseURL:    ch.BaseURL,
		APIKey:     ch.APIKey,
		ProviderID: ch.ID,
	}, media.Options{
		Observer: videoUsageObserver{sink: sink},
		// 传输层的透明重试必须关掉：创建远端任务的请求可能已到达上游并建了
		// 任务（响应丢失时上游按 5xx 返回），重试会重复计费。轮询与下载的
		// 重试由本模块的退避逻辑统一控制（轮询失败退避、下载失败终态）。
		MaxRetries: -1,
	})
}

// videoUsageObserver 把本模块的用量窄接口适配成媒体网关的用量观察者
// （观察者必须快速返回：转投 usagex 的异步记录器，不阻塞业务路径）。
type videoUsageObserver struct{ sink UsageSink }

// OnUsage 实现 media.UsageObserver：字段逐项搬运成 usagex.Entry 落库。
func (o videoUsageObserver) OnUsage(r media.UsageRecord) {
	if o.sink == nil {
		return
	}
	o.sink.Record(usagex.Entry{
		UserID:       r.UserID,
		ProviderID:   r.ProviderID,
		BusinessType: usagex.BusinessType(r.BusinessType),
		Model:        r.Model,
		Quantity:     r.Quantity,
		Unit:         usagex.Unit(r.Unit),
		Cost:         r.Cost,
		RequestID:    r.RequestID,
		SessionID:    r.SessionID,
	})
}

// firstFrameMaxBytes 是首帧图回源下载的大小上限（文件模块 image 用途自身
// 上限 10 MB，这里放宽到 20 MiB 防异常数据）。
const firstFrameMaxBytes = 20 << 20

// storageEstimateBytes 是存储额度预检的估算量：取本模块的成片大小上限
// MaxVideoBytes（200 MiB，即文件模块 video 用途的入库上限），成片实际大小
// 只有几 MB 到几十 MB，按上限估是最保守的口径。
const storageEstimateBytes = MaxVideoBytes

// pollBackoffFatalCap 是轮询退避的封顶间隔：连续失败时最长 10 分钟再试一次，
// 避免退避过深导致任务长时间无人问津。
const pollBackoffFatalCap = 10 * time.Minute

// Service 是生视频的业务逻辑。
type Service struct {
	st       store
	channels ChannelGateway // 可为 nil：提交与执行返回明确错误（仅管理接口可用）
	files    FileStore      // 可为 nil：提交校验首帧与登记生成视频返回明确错误
	usage    UsageSink      // 可为 nil：网关不上报用量
	convs    ConversationGateway
	// attacher 是对话模块的回挂窄接口；nil 表示未接线（对话发起的任务成功后
	// 不回挂，视频仍可经任务查询接口查看）。
	attacher ConversationAttacher
	logger   zerolog.Logger
	now      func() time.Time // 时间源，测试注入
	// newGateway 按渠道构造网关，测试注入假实现。
	newGateway func(ch *Channel) videoGateway
	// httpCli 首帧图经预签名地址回源下载用（目标是自己的 MinIO）。
	httpCli *http.Client
}

// SetConversationGateway 注入对话归属校验的窄接口实现（装配层调用）。
func (s *Service) SetConversationGateway(g ConversationGateway) { s.convs = g }

// SetConversationAttacher 注入对话回挂的窄接口实现（装配层调用）。
func (s *Service) SetConversationAttacher(g ConversationAttacher) { s.attacher = g }

// NewService 构造服务。channels/files/usage 允许为 nil：依赖缺失时对应
// 能力返回明确错误而不是 panic。
func NewService(st store, channels ChannelGateway, files FileStore, usage UsageSink, logger zerolog.Logger) *Service {
	sink := usage
	return &Service{
		st:         st,
		channels:   channels,
		files:      files,
		usage:      sink,
		logger:     logger.With().Str("module", "videogen").Logger(),
		now:        time.Now,
		newGateway: func(ch *Channel) videoGateway { return newMediaGateway(ch, sink) },
		httpCli:    &http.Client{Timeout: refFetchTimeout},
	}
}

// Submit 提交一条生视频请求：校验 → 解析渠道与模型 → 提交收口（去重、
// 每日上限、并发上限与插入在同一个事务里完成）→ 落库排队。受理返回
// Created=true 与任务对象（状态 queued）；60 秒内同一提示词的重复提交命中
// 去重时返回已有的在途任务（Created=false，HTTP 200）。对话运行时提交
// （带 conversation_id 与 message_id）走同一入口，归属校验见
// validateConversationRef。
func (s *Service) Submit(ctx context.Context, userID string, req VideoGenerateRequest) (SubmitResult, error) {
	prompt := req.Prompt
	if n := utf8.RuneCountInString(prompt); n < 1 || n > promptMaxRunes {
		return SubmitResult{}, errInvalidRequest.WithUserMsg(
			"prompt 长度须在 1 到 2000 字之间").WithDetail("prompt 字符数超界")
	}

	// 对话关联参数：必须成对出现（14400），会话归属与助手消息角色（14406）
	convID, msgID, err := s.validateConversationRef(ctx, userID, req.ConversationID, req.MessageID)
	if err != nil {
		return SubmitResult{}, err
	}

	// 渠道解析：带 provider_id 时校验并解析指定渠道（资格不通过统一 14404），
	// 省略时维持「默认渠道，否则最新的一个启用的」解析（没有可用渠道 14401）；
	// 模型显式指定优先，否则取渠道里第一个生视频模型（渠道可能没有模型清单，
	// 缺失时拒绝而不是把空模型打到上游）
	ch, err := s.resolveSubmitChannel(ctx, userID, req.ProviderID)
	if err != nil {
		return SubmitResult{}, err
	}
	model := req.Model
	if model == "" {
		model = ch.FirstVideoModel()
		if model == "" {
			return SubmitResult{}, errInvalidRequest.WithUserMsg(
				"渠道里没有可用的生视频模型，请先在服务渠道里补充带「视频生成」能力的模型").
				WithDetail("渠道模型清单里没有带视频生成能力的模型")
		}
	}
	// 模型归属校验：显式指定的模型必须属于解析出的渠道（在清单里且带视频
	// 生成能力），否则 14404——对话里的生视频工具走同一入口，自动获得这条校验
	if !ch.HasVideoModel(model) {
		return SubmitResult{}, errModelNotInChannel
	}
	if utf8.RuneCountInString(model) > maxModelLen {
		return SubmitResult{}, errInvalidRequest.WithUserMsg("model 超过 128 字符").
			WithDetail("模型为空或超长")
	}

	// seconds/size：省略取默认；seconds 本地只做 1-120 的范围校验（合法取值
	// 以渠道模型的能力为准，上游不认的具体取值会随轮询失败进 error_message）
	seconds := req.Seconds
	if seconds == 0 {
		seconds = defaultSeconds
	}
	if seconds < minSeconds || seconds > maxSeconds {
		return SubmitResult{}, errInvalidRequest.WithUserMsg(
			"seconds 须在 1 到 120 之间").WithDetail("seconds 越界")
	}
	size := trimSpaces(req.Size)
	if size == "" {
		size = defaultSize
	}
	if utf8.RuneCountInString(size) > maxSizeLen {
		return SubmitResult{}, errInvalidRequest.WithUserMsg("size 超过 32 字符").
			WithDetail("size 超长")
	}

	// 图生视频：首帧必须是当前用户上传的图片文件
	firstFrameID := ""
	if req.FirstFrameFileID != "" {
		if s.files == nil {
			return SubmitResult{}, errs.ErrInternal.WithDetail("文件模块网关未接线")
		}
		f, ferr := s.files.Get(ctx, userID, req.FirstFrameFileID)
		if ferr != nil {
			// 首帧已过保留期（410/11309）是明确的到期态，原样透传，
			// 不改写成「不存在」的 422
			if errs.From(ferr).HTTP == http.StatusGone {
				return SubmitResult{}, ferr
			}
			return SubmitResult{}, errInvalidRequest.WithUserMsg(
				"首帧图片不存在或不是当前用户上传的图片文件").
				WithDetail("首帧校验失败: " + errText(ferr))
		}
		if f.Purpose != "image" {
			return SubmitResult{}, errInvalidRequest.WithUserMsg(
				"首帧图片不存在或不是当前用户上传的图片文件").
				WithDetail("首帧用途不是 image")
		}
		firstFrameID = f.ID
	}

	// 提交收口：60 秒去重、每日上限、并发上限的计数与插入在同一个事务里
	// 完成（同一用户由 advisory lock 串行化）——「先查后插」的并发窗口关掉，
	// 并发请求不再能同时通过产生重复付费任务
	now := s.now().UTC()
	providerID := ch.ID
	job := VideoJob{
		ID:         idgen.NewID(),
		UserID:     userID,
		Status:     StatusQueued,
		Prompt:     prompt,
		Model:      model,
		Seconds:    seconds,
		Size:       size,
		ProviderID: &providerID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if firstFrameID != "" {
		job.FirstFrameFileID = &firstFrameID
	}
	if convID != "" {
		job.ConversationID = &convID
		job.MessageID = &msgID
	}
	// 存储额度预检（受理处第一道）：成片落不了盘的任务不受理——上游创建
	// 即计费，不能让用户先花了钱再因为存不下而丢成片。估算按单条成片上限，
	// 实际成片远小于它；落盘时文件模块的额度闸再兜底
	if s.files != nil {
		if err := s.files.CheckStorageHeadroom(ctx, userID, storageEstimateBytes); err != nil {
			return SubmitResult{}, err
		}
	}
	res, cerr := s.st.CreateJob(ctx, &job, dayStartOf(s.now()), now.Add(-dedupWindow))
	if cerr != nil {
		switch {
		case errors.Is(cerr, errDailyLimitReached):
			return SubmitResult{}, ErrDailyLimit
		case errors.Is(cerr, errActiveLimitReached):
			return SubmitResult{}, ErrConcurrentLimit
		}
		return SubmitResult{}, errs.ErrInternal.WithDetail("写入生视频任务失败: " + cerr.Error())
	}
	if res.Duplicate != nil {
		return SubmitResult{Job: s.toDTO(ctx, *res.Duplicate), Created: false}, nil
	}
	return SubmitResult{Job: s.toDTO(ctx, job), Created: true}, nil
}

// validateConversationRef 校验对话关联参数：两者必须同给或同不给（否则
// 14400），都给了则校验会话归属与助手消息角色（14406）。返回规范化后的
// 两个 ID（都给时），省略时返回空串。
func (s *Service) validateConversationRef(ctx context.Context, userID, conversationID, messageID string) (string, string, error) {
	if conversationID == "" && messageID == "" {
		return "", "", nil
	}
	if conversationID == "" || messageID == "" {
		return "", "", errInvalidRequest.WithUserMsg(
			"conversation_id 与 message_id 必须同时提供或同时省略").
			WithDetail("对话关联参数只提供了一个")
	}
	if s.convs == nil {
		return "", "", ErrConversationScope.WithDetail("ConversationGateway 能力接口未注入")
	}
	ok, err := s.convs.AssistantMessage(ctx, userID, conversationID, messageID)
	if err != nil {
		return "", "", errs.ErrInternal.WithDetail("校验生视频任务的会话归属失败: " + errText(err))
	}
	if !ok {
		return "", "", ErrConversationScope
	}
	return conversationID, messageID, nil
}

// Get 查询单个任务；别人的（或不存在的）任务一律 404。成功任务的
// video_url 按文件模块的默认有效期现生成预签名地址。
func (s *Service) Get(ctx context.Context, userID, jobID string) (VideoJobDTO, error) {
	job, err := s.mustGet(ctx, userID, jobID)
	if err != nil {
		return VideoJobDTO{}, err
	}
	return s.toDTO(ctx, *job), nil
}

// List 分页返回当前用户的任务历史，按创建时间倒序；status 可选过滤。
func (s *Service) List(ctx context.Context, userID, status string, page, pageSize int) ([]VideoJobDTO, int64, error) {
	if status != "" && !isValidStatus(status) {
		return nil, 0, errInvalidRequest.WithUserMsg(
			"status 只允许 queued、submitted、running、succeeded、failed、canceled、timeout").
			WithDetail("status 取值不合法 " + status)
	}
	rows, total, err := s.st.List(ctx, userID, status, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询生视频任务列表失败: " + err.Error())
	}
	out := make([]VideoJobDTO, 0, len(rows))
	for _, j := range rows {
		out = append(out, s.toDTO(ctx, j))
	}
	return out, total, nil
}

// Cancel 取消任务：排队中的直接置 canceled；已提交上游的同样置 canceled
// （上游没有提供取消远端任务的接口，取消只能做本地标记：上游任务会继续
// 跑完、费用已产生，但结果不再写入也不再展示——写结果的两个条件更新都以
// 在途状态为前提，canceled 行不会被命中）。终态任务返回 409/14407。
func (s *Service) Cancel(ctx context.Context, userID, jobID string) (VideoJobDTO, error) {
	job, err := s.mustGet(ctx, userID, jobID)
	if err != nil {
		return VideoJobDTO{}, err
	}
	now := s.now().UTC()
	var ok bool
	switch {
	case job.Status == StatusQueued:
		ok, err = s.st.CancelQueued(ctx, userID, job.ID, now)
	case job.Status == StatusSubmitted || job.Status == StatusRunning:
		ok, err = s.st.CancelActive(ctx, userID, job.ID, now)
	default:
		return VideoJobDTO{}, ErrNotCancelable
	}
	if err != nil {
		return VideoJobDTO{}, errs.ErrInternal.WithDetail("取消生视频任务失败: " + err.Error())
	}
	if !ok {
		// 条件更新没命中：任务刚被并发取消、删除或超时清理——已不在可取消
		// 的状态，按冲突处理（409/14407），不再误报 404
		return VideoJobDTO{}, ErrNotCancelable
	}
	fresh, err := s.st.GetByID(ctx, userID, job.ID)
	if err != nil {
		return VideoJobDTO{}, errs.ErrInternal.WithDetail("查询取消后的任务失败: " + err.Error())
	}
	if fresh == nil {
		return VideoJobDTO{}, ErrJobNotFound
	}
	return s.toDTO(ctx, *fresh), nil
}

// Delete 删除任务：queued 直接删行；submitted/running 先标记 canceled（执行
// 方落库前检查状态，发现已取消就不写结果——已产生的上游费用无法挽回，这是
// 已知限制）再删行；终态任务连同已生成的视频文件一起删。
func (s *Service) Delete(ctx context.Context, userID, jobID string) error {
	job, err := s.mustGet(ctx, userID, jobID)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	switch {
	case job.Status == StatusQueued:
		ok, derr := s.st.DeleteQueued(ctx, userID, job.ID)
		if derr != nil {
			return errs.ErrInternal.WithDetail("删除生视频任务失败: " + derr.Error())
		}
		if !ok {
			// 条件删除没命中：任务刚被周期任务领取（马上要向上游提交）——
			// 此时删行会丢掉已付费的任务，拒绝并指引用户走取消
			return ErrNotCancelable.WithUserMsg("任务已开始执行，请先取消")
		}
	case job.Status == StatusSubmitted || job.Status == StatusRunning:
		// 条件更新只命中仍在途的行；没命中说明刚被并发处理，按不存在处理
		ok, cerr := s.st.CancelActive(ctx, userID, job.ID, now)
		if cerr != nil {
			return errs.ErrInternal.WithDetail("取消生视频任务失败: " + cerr.Error())
		}
		if !ok {
			return ErrJobNotFound
		}
		if _, derr := s.st.DeleteFinished(ctx, userID, job.ID); derr != nil {
			return errs.ErrInternal.WithDetail("删除生视频任务失败: " + derr.Error())
		}
	default:
		// 终态：先删视频文件（可能因引用冲突返回 409，此时不动任务行），
		// 再删任务行
		if job.VideoFileID != nil && s.files != nil {
			if derr := s.files.Delete(ctx, userID, *job.VideoFileID); derr != nil {
				// 成片文件已经不在（会话删掉后被单独清理过等）：删除文件的
				// 目的本就已达成，继续删任务行——否则这条任务永远删不掉
				if errs.From(derr).Code != errs.CodeNotFound {
					return derr
				}
			}
		}
		if _, derr := s.st.DeleteFinished(ctx, userID, job.ID); derr != nil {
			return errs.ErrInternal.WithDetail("删除生视频任务失败: " + derr.Error())
		}
	}
	return nil
}

// RunPass 是周期任务体（每 10 秒一轮）：先处理「该轮询的」，再处理「该
// 提交的」，最后处理超时。多实例部署时轮次间的互斥由 app.Job 的 Redis 锁
// 保证（同一时刻只有一个实例在跑一轮），任务内部的领取互斥由 ClaimQueued
// 的 SKIP LOCKED 保证；轮询本身幂等，重复轮询只是多查一次上游。
func (s *Service) RunPass(ctx context.Context) error {
	if s.channels == nil || s.files == nil {
		return errs.ErrInternal.WithDetail("生视频渠道或文件模块网关未接线")
	}

	// 1. 轮询：到期的 submitted/running 任务查上游进度；上游完成的在同一轮
	// 里下载、校验、登记、落库（上游地址有时效，不能拆到下一轮）
	due, err := s.st.DuePolls(ctx, s.now().UTC(), pollBatchSize)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询待轮询任务失败: " + err.Error())
	}
	for _, j := range due {
		s.pollOne(ctx, j)
	}

	// 2. 提交：原子领取一批排队任务（全局同时向上游提交的任务数由批量大小
	// 限制）逐个创建远端任务；排队超时边缘的行不领，留给下一步的超时清理
	claimed, err := s.st.ClaimQueued(ctx, s.now().UTC(), s.now().UTC().Add(-queueTimeout), submitBatchSize)
	if err != nil {
		return errs.ErrInternal.WithDetail("领取生视频任务失败: " + err.Error())
	}
	if len(due)+len(claimed) > 0 {
		s.logger.Info().Int("polled", len(due)).Int("claimed", len(claimed)).Msg("本轮处理的生视频任务数")
	}
	for _, j := range claimed {
		s.submitOne(ctx, j)
	}

	// 3. 超时：排队超时的置失败，生成超时的置 timeout
	s.enforceTimeouts(ctx)
	return nil
}

// pollOne 轮询单个任务：查上游进度 → 分类推进。GetJob 的传输类失败按指数
// 退避（poll_failures 累计，满 5 次置 failed）；上游明确报告失败/取消的立即
// 置 failed；上游完成的在同一轮里下载、校验、登记、落库。
func (s *Service) pollOne(ctx context.Context, job VideoJob) {
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	ch, err := s.resolveJobChannel(ctx, job)
	if err != nil {
		s.recordPollError(ctx, job, err)
		return
	}
	if job.RemoteJobID == nil || *job.RemoteJobID == "" {
		// submitted 必有远端任务号，走到这说明状态被外力改过；按退避处理
		s.recordPollError(ctx, job, errs.ErrServiceDirty.WithDetail("任务缺少远端任务号"))
		return
	}
	gw := s.newGateway(ch)
	remote, err := gw.GetJob(ctx, *job.RemoteJobID)
	if err != nil {
		s.recordPollError(ctx, job, err)
		return
	}
	now := s.now().UTC()
	remoteStatus := remote.Status
	switch remoteStatus {
	case media.VideoStatusCompleted:
		s.complete(ctx, job, gw, remoteStatus, now)
	case media.VideoStatusFailed, media.VideoStatusCancelled:
		// 上游明确报告失败/取消：终态，不重试（上游已为这段生成计费）
		msg := remote.Failure
		if remoteStatus == media.VideoStatusCancelled && msg == "" {
			msg = "上游已取消该视频任务"
		}
		if msg == "" {
			msg = "上游报告视频生成失败"
		}
		if ferr := s.st.MarkPollFailed(ctx, job.ID, remoteStatus, truncateMsg(msg), now); ferr != nil {
			s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，上游失败结果未写入")
		}
		s.logger.Warn().Str("job_id", job.ID).Str("remote_status", remoteStatus).
			Str("user_id", job.UserID).Msg("生视频任务被上游报告失败")
	default:
		// queued 维持 submitted、in_progress 置 running；未知状态保持本地状态
		// 原样推进（remote_status 原样保留，真实上游的状态取值以联调为准）
		next := job.Status
		if remoteStatus == media.VideoStatusInProgress {
			next = StatusRunning
		}
		var prog *int
		if remote.Progress > 0 {
			p := int(remote.Progress + 0.5)
			if p > 100 {
				p = 100
			}
			prog = &p
		}
		if perr := s.st.RecordPollProgress(ctx, job.ID, next, remoteStatus, prog, now.Add(s.pollDelay(0)), now); perr != nil {
			s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，轮询进度未写入")
		}
	}
}

// downloadMaxAttempts 是成片下载的最大尝试次数，downloadRetryDelay 是两次
// 尝试的间隔：上游任务已完成且已计费，传输抖动直接终态会丢掉付费成片，
// 先重试几次再置失败（包级变量便于测试缩短等待）。
var downloadRetryDelay = 15 * time.Second

const downloadMaxAttempts = 3

// complete 处理上游已完成的任务：下载 → 校验 → 登记 → 落库。下载与存储
// 必须与查进度在同一轮里完成（上游地址有时效）。下载传输失败最多重试
// 3 次（成片已付费，不能因为一次抖动就丢）；内容校验不过（不是视频、超
// 大小上限）不重试——再下载大概率还是坏结果。
func (s *Service) complete(ctx context.Context, job VideoJob, gw videoGateway, remoteStatus string, now time.Time) {
	var data []byte
	for attempt := 1; ; attempt++ {
		rc, err := gw.Download(ctx, *job.RemoteJobID)
		if err == nil {
			var buf bytes.Buffer
			_, rerr := buf.ReadFrom(io.LimitReader(rc, MaxVideoBytes+1))
			_ = rc.Close()
			if rerr == nil {
				data = buf.Bytes()
				break
			}
			err = rerr
		}
		if attempt >= downloadMaxAttempts || ctx.Err() != nil {
			s.failTerminal(ctx, job, remoteStatus, err, "下载生成视频失败")
			return
		}
		s.logger.Warn().Err(err).Str("job_id", job.ID).Int("attempt", attempt).
			Msg("下载生成视频失败，稍后重试")
		select {
		case <-time.After(downloadRetryDelay):
		case <-ctx.Done():
			s.failTerminal(ctx, job, remoteStatus, ctx.Err(), "下载生成视频失败")
			return
		}
	}
	if len(data) > MaxVideoBytes {
		s.failTerminal(ctx, job, remoteStatus, errs.New(errs.CodeInvalidParams, http.StatusBadGateway,
			"生成的视频超过大小上限（200 MiB），无法保存"), "")
		return
	}
	ext, _, verr := validateVideoBytes(data)
	if verr != nil {
		s.failTerminal(ctx, job, remoteStatus, verr, "")
		return
	}
	if s.files == nil {
		s.failTerminal(ctx, job, remoteStatus, errs.ErrInternal.WithDetail("文件模块网关未接线"), "")
		return
	}
	stored, serr := s.files.SaveBytes(ctx, job.UserID, "video",
		generatedFilePrefix+job.ID+"."+ext, data)
	if serr != nil {
		s.failTerminal(ctx, job, remoteStatus, serr, "保存生成视频失败")
		return
	}

	start := job.CreatedAt
	if job.SubmittedAt != nil {
		start = *job.SubmittedAt
	}
	ms := now.Sub(start).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	serr = s.st.MarkSucceeded(ctx, job.ID, SuccessUpdate{
		VideoFileID:  stored.ID,
		RemoteStatus: remoteStatus,
		DurationMS:   ms,
		CompletedAt:  now,
	})
	if serr != nil {
		if errors.Is(serr, errRowGone) {
			// 任务确认已不在途（被取消 / 删除 / 超时清理）：刚保存的成片
			// 成了孤儿，回收它；结果不写也不展示
			s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已取消或删除，结果未写入，回收已登记的视频")
			if s.files != nil {
				if derr := s.files.Delete(context.WithoutCancel(ctx), job.UserID, stored.ID); derr != nil {
					s.logger.Warn().Err(derr).Str("job_id", job.ID).Msg("回收已登记视频失败")
				}
			}
			return
		}
		// 数据库瞬时错误：不把它当成「已取消」，保留成片与文件，任务留在
		// 在途状态，下一轮轮询重试收尾
		s.logger.Warn().Err(serr).Str("job_id", job.ID).
			Msg("生视频任务成功落库失败（数据库瞬时错误），保留成片等下一轮重试收尾")
		return
	}
	s.logger.Info().Str("job_id", job.ID).Int64("duration_ms", ms).
		Str("user_id", job.UserID).Msg("生视频任务成功")
	// 对话发起的任务：把成片异步回挂到发起的那条助手消息并发 message.updated
	//（对话里的生视频工具提交即返回，这是结果回到对话的唯一通路）。
	// 回挂失败只记警告：任务与视频记录都在，可经任务查询接口拿地址。
	if job.ConversationID != nil && job.MessageID != nil && s.attacher != nil {
		aerr := s.attacher.Attach(ctx, AttachRequest{
			UserID:         job.UserID,
			ConversationID: *job.ConversationID,
			MessageID:      *job.MessageID,
			FileID:         stored.ID,
		})
		if aerr != nil {
			s.logger.Warn().Err(aerr).Str("job_id", job.ID).
				Str("message_id", *job.MessageID).Str("file_id", stored.ID).
				Msg("生视频成片回挂到对话消息失败")
		}
	} else if job.ConversationID != nil && job.MessageID != nil {
		// 对话发起的任务却没接回挂能力（装配遗漏）：成片回不到对话，必须
		// 留痕；独立提交的任务没有会话归属，走到这里是正常的
		s.logger.Warn().Str("job_id", job.ID).Str("message_id", *job.MessageID).
			Msg("对话发起的生视频任务成功，但回挂能力未接线，成片没有回到对话")
	}
}

// failTerminal 把下载/存储阶段失败的任务置为 failed。userPrefix 非空时作为
// 对用户说明的前缀（底层原因只进日志）。
func (s *Service) failTerminal(ctx context.Context, job VideoJob, remoteStatus string, err error, userPrefix string) {
	be := errs.From(err)
	msg := be.UserMsg
	if userPrefix != "" {
		msg = userPrefix + "，请稍后重试"
	}
	if ferr := s.st.MarkPollFailed(ctx, job.ID, remoteStatus, truncateMsg(msg), s.now().UTC()); ferr != nil {
		s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，失败结果未写入")
	}
	// 业务错误的 Detail 含上游状态码与响应片段（如文件保存的底层原因），只进日志
	s.logger.Warn().Err(err).Str("detail", be.Detail()).Str("remote_status", remoteStatus).
		Str("job_id", job.ID).Str("user_id", job.UserID).
		Msg("生视频任务收尾失败")
}

// recordPollError 处理一次轮询失败：连续失败按指数退避，满 5 次置 failed
// （不重试整个任务——上游已按创建计费，重试只会更贵）。
func (s *Service) recordPollError(ctx context.Context, job VideoJob, err error) {
	failures := job.PollFailures + 1
	now := s.now().UTC()
	if failures >= maxPollFailures {
		if ferr := s.st.MarkPollFailed(ctx, job.ID, "", truncateMsg(errs.From(err).UserMsg), now); ferr != nil {
			s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，轮询失败结果未写入")
		}
		s.logger.Warn().Err(err).Str("job_id", job.ID).Int("failures", failures).
			Msg("生视频任务连续轮询失败，已置为失败")
		return
	}
	if rerr := s.st.RecordPollFailure(ctx, job.ID, failures, now.Add(s.pollDelay(failures)), now); rerr != nil {
		s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，轮询退避未写入")
	}
	s.logger.Warn().Err(err).Str("job_id", job.ID).Int("failures", failures).
		Msg("轮询生视频任务失败，已按指数退避")
}

// pollDelay 第 failures 次连续失败后的退避间隔：15s、30s、60s、120s…封顶
// 10 分钟；failures 为 0 表示正常轮询间隔。
func (s *Service) pollDelay(failures int) time.Duration {
	d := pollInterval
	for i := 1; i < failures && d < pollBackoffFatalCap; i++ {
		d *= 2
	}
	if d > pollBackoffFatalCap {
		d = pollBackoffFatalCap
	}
	return d
}

// createRetryDelay 是「请求未发出」重试的间隔（包级变量便于测试缩短等待）；
// createMaxAttempts 是最大尝试次数（1 次原始 + 2 次重试）。
var createRetryDelay = 3 * time.Second

const createMaxAttempts = 3

// submitOne 把本轮领取的任务向上游提交：创建远端任务、保存任务号并排第一
// 次轮询。创建失败不自动重试——重复向上游提交会重复计费（一段视频的费用
// 远高于一张图）——唯一例外是「请求未发出」的失败（连接、TLS 握手等阶段
// 就断了，请求体没到上游，上游不可能已建任务），重试没有计费风险，见
// createRemoteJob。失败即终态，原因写进 error_message。
func (s *Service) submitOne(ctx context.Context, job VideoJob) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()

	// 存储额度预检（提交处第二道，远端提交之前）：排队期间用户可能已把额度
	// 占满，此时创建远端任务（创建即计费）只会白花钱——成片必被文件模块的
	// 额度闸拒收。预检失败按提交失败终态（上游还没建任务，没有计费损失）
	if s.files != nil {
		if perr := s.files.CheckStorageHeadroom(ctx, job.UserID, storageEstimateBytes); perr != nil {
			be := errs.From(perr)
			if ferr := s.st.MarkSubmitFailed(ctx, job.ID, truncateMsg(be.UserMsg), s.now().UTC()); ferr != nil {
				s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，提交失败结果未写入")
			}
			s.logger.Warn().Err(perr).Str("job_id", job.ID).Str("user_id", job.UserID).
				Msg("生视频任务提交前存储额度预检未通过，任务置为失败")
			return
		}
	}

	remoteID, attempts, err := s.createRemoteJob(ctx, job)
	now := s.now().UTC()
	if err != nil {
		be := errs.From(err)
		if ferr := s.st.MarkSubmitFailed(ctx, job.ID, truncateMsg(be.UserMsg), now); ferr != nil {
			s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已不在执行中，提交失败结果未写入")
		}
		// 日志带底层原因（业务错误的 Detail 含上游状态码与响应片段，只进日志）
		// 与尝试次数；用户可见的只有中文说明
		s.logger.Warn().Err(err).Str("detail", be.Detail()).Str("job_id", job.ID).
			Str("user_id", job.UserID).Int("attempts", attempts).
			Msg("创建远端视频任务失败")
		return
	}
	ok, serr := s.st.SetRemoteJob(ctx, job.ID, remoteID, now.Add(s.pollDelay(0)), now)
	if serr != nil {
		s.logger.Error().Err(serr).Str("job_id", job.ID).Str("remote_job_id", remoteID).
			Msg("保存远端任务号失败")
		return
	}
	if !ok {
		// 任务在提交期间被取消：远端任务已在跑（费用已产生），本地不再展示
		s.logger.Info().Str("job_id", job.ID).Msg("生视频任务已取消，远端任务号未写入")
		return
	}
	s.logger.Info().Str("job_id", job.ID).Str("remote_job_id", remoteID).
		Msg("远端视频任务已创建")
}

// createRemoteJob 创建远端任务，返回任务号、尝试次数与最后一次的错误。只有
// media.RequestNotSent 成立（请求未完整写出，上游不可能已建任务）才重试，
// 最多 createMaxAttempts 次；重试期间任务仍是 submitted、尚无 remote_job_id，
// SetRemoteJob 的条件更新保证任务号只写一次，用量上报只在成功路径发生一次。
// 整体受 createTimeout 约束：context 结束就按当前失败收尾。其它任何错误
// （HTTP 408/429/5xx、业务错误、请求已写出后的网络错误）一律不重试。
func (s *Service) createRemoteJob(ctx context.Context, job VideoJob) (string, int, error) {
	ch, err := s.resolveJobChannel(ctx, job)
	if err != nil {
		return "", 0, err
	}
	req, err := s.buildCreateRequest(ctx, job)
	if err != nil {
		return "", 0, err
	}
	gw := s.newGateway(ch)
	for attempt := 1; ; attempt++ {
		remoteID, cerr := gw.CreateJob(ctx, req)
		if cerr == nil {
			return remoteID, attempt, nil
		}
		// 重试条件不满足（含重试已用尽、context 已结束）就按本次失败收尾：
		// 错误原样返回，终态与不重试时完全一致
		if !media.RequestNotSent(cerr) || attempt >= createMaxAttempts || ctx.Err() != nil {
			return "", attempt, cerr
		}
		s.logger.Warn().Err(cerr).Str("job_id", job.ID).Int("attempt", attempt).
			Msg("创建远端视频任务的请求未送达上游，稍后重试")
		select {
		case <-time.After(createRetryDelay):
		case <-ctx.Done():
			return "", attempt, cerr
		}
	}
}

// buildCreateRequest 组装创建远端任务的请求；图生视频先回源取首帧字节
// （multipart 直传字节，首帧内容不出本进程）。
func (s *Service) buildCreateRequest(ctx context.Context, job VideoJob) (media.VideoCreateRequest, error) {
	req := media.VideoCreateRequest{
		Model:     job.Model,
		Prompt:    job.Prompt,
		Seconds:   strconv.Itoa(job.Seconds),
		Size:      job.Size,
		UserID:    job.UserID,
		RequestID: job.ID,
	}
	if job.ConversationID != nil {
		req.SessionID = *job.ConversationID
	}
	if job.FirstFrameFileID != nil {
		data, mime, err := s.fetchFirstFrame(ctx, job.UserID, *job.FirstFrameFileID)
		if err != nil {
			return req, err
		}
		req.InputReference = data
		req.ReferenceMIME = mime
	}
	return req, nil
}

// fetchFirstFrame 经文件模块的预签名地址取首帧图字节（目标是自己的 MinIO）。
func (s *Service) fetchFirstFrame(ctx context.Context, userID, fileID string) ([]byte, string, error) {
	pf, err := s.files.Presign(ctx, userID, fileID, refFetchTimeout)
	if err != nil {
		return nil, "", errs.ErrInternal.WithDetail("生成首帧地址失败: " + err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pf.URL, nil)
	if err != nil {
		return nil, "", errs.ErrInternal.WithDetail("构造首帧下载请求失败")
	}
	resp, err := s.httpCli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", errs.ErrServiceDirty.WithDetail("执行被取消")
		}
		return nil, "", errs.ErrServiceDirty.WithDetail("下载首帧失败: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", errs.ErrServiceDirty.WithDetail("下载首帧失败: 状态码异常")
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(nil, resp.Body, firstFrameMaxBytes)); err != nil {
		return nil, "", errs.ErrServiceDirty.WithDetail("读取首帧失败: " + err.Error())
	}
	f, ferr := s.files.Get(ctx, userID, fileID)
	if ferr != nil {
		return nil, "", errs.ErrInternal.WithDetail("读取首帧元数据失败: " + ferr.Error())
	}
	return buf.Bytes(), f.MimeType, nil
}

// validateVideoBytes 按容器头判断内容确实是 MP4/WebM，返回扩展名与 MIME；
// 大小超过 MaxVideoBytes 拒绝（调用方已先查）。防的是上游地址返回了 HTML
// 错误页、空文件与伪装成视频的其他内容。
func validateVideoBytes(data []byte) (ext, mime string, err error) {
	if len(data) == 0 {
		return "", "", errs.New(errs.CodeInvalidParams, http.StatusBadGateway,
			"上游返回的视频内容为空")
	}
	if len(data) > MaxVideoBytes {
		return "", "", errs.New(errs.CodeInvalidParams, http.StatusBadGateway,
			"生成的视频超过大小上限（200 MiB），无法保存")
	}
	switch {
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")):
		return "mp4", "video/mp4", nil
	case len(data) >= 4 && bytes.Equal(data[:4], []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return "webm", "video/webm", nil
	default:
		return "", "", errs.New(errs.CodeInvalidParams, http.StatusBadGateway,
			"上游返回的内容不是受支持的视频格式（MP4/WebM）")
	}
}

// enforceTimeouts 清理两类超时：排队超过 queueTimeout 仍未被领取的置失败
// （「排队超时」）；提交上游超过 runTimeout 仍未完成的置 timeout（只做本地
// 标记：网关没有取消上游任务的接口，上游任务会继续跑完、费用已产生）。
func (s *Service) enforceTimeouts(ctx context.Context) {
	now := s.now().UTC()
	if n, err := s.st.MarkQueueTimeout(ctx, now.Add(-queueTimeout), queueTimeoutMessage, now); err != nil {
		s.logger.Warn().Err(err).Msg("清理排队超时的生视频任务失败")
	} else if n > 0 {
		s.logger.Warn().Int64("count", n).Msg("生视频任务排队超时，已置为失败")
	}
	if n, err := s.st.MarkRunTimeout(ctx, now.Add(-runTimeout), timeoutMessage, now); err != nil {
		s.logger.Warn().Err(err).Msg("清理生成超时的生视频任务失败")
	} else if n > 0 {
		s.logger.Warn().Int64("count", n).Msg("生视频任务生成超时，已置为 timeout（仅本地标记，上游无法取消）")
	}
}

// resolveSubmitChannel 提交时解析生视频渠道：带 providerID 时按 ID 校验并
// 解析指定渠道，资格不通过（不存在、不属于当前用户、已停用或不具备视频
// 生成能力）统一转 14404、不区分原因——避免拿 ID 探测他人渠道的存在性；
// 省略时走默认解析（没有可用渠道 14401）。基础设施故障（5xx）按原始错误
// 透传，不吞成 14404。
func (s *Service) resolveSubmitChannel(ctx context.Context, userID, providerID string) (*Channel, error) {
	if s.channels == nil {
		return nil, errs.ErrInternal.WithDetail("生视频渠道网关未接线")
	}
	if providerID == "" {
		return s.resolveChannel(ctx, userID)
	}
	ch, err := s.channels.ResolveVideoChannelByID(ctx, userID, providerID)
	if err != nil {
		if be := errs.From(err); be.HTTP >= 400 && be.HTTP < 500 {
			return nil, ErrInvalidProvider.WithDetail(
				"指定渠道校验未通过: provider_id=" + providerID + " 原因: " + be.UserMsg)
		}
		return nil, err
	}
	return ch, nil
}

// resolveChannel 解析当前用户的生视频渠道；网关未接线按内部错误处理。
// 渠道模块对「没有该能力的渠道」按 404 报错，这里转成模块的 422
// （指引先配置渠道），其余错误透传。
func (s *Service) resolveChannel(ctx context.Context, userID string) (*Channel, error) {
	if s.channels == nil {
		return nil, errs.ErrInternal.WithDetail("生视频渠道网关未接线")
	}
	ch, err := s.channels.ResolveVideoChannel(ctx, userID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return nil, ErrNoVideoChannel
		}
		return nil, err
	}
	return ch, nil
}

// resolveJobChannel 执行时解析任务要用的渠道：任务保存了渠道 ID 就按它取
// （只要求存在且归属，不再校验启用与能力——提交时已校验，执行期间用户新增、
// 停用或改默认渠道都不影响在途任务）。渠道已被删除按任务失败处理。
func (s *Service) resolveJobChannel(ctx context.Context, job VideoJob) (*Channel, error) {
	if job.ProviderID == nil || *job.ProviderID == "" {
		return s.resolveChannel(ctx, job.UserID)
	}
	if s.channels == nil {
		return nil, errs.ErrInternal.WithDetail("生视频渠道网关未接线")
	}
	ch, err := s.channels.ResolveStoredChannel(ctx, job.UserID, *job.ProviderID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return nil, errs.ErrServiceDirty.WithUserMsg(
				"任务使用的服务渠道已被删除，无法继续执行")
		}
		return nil, err
	}
	return ch, nil
}

// mustGet 取当前用户的任务，不存在（含别人的）返回 404。
// 路径参数先校验 UUID 格式，不合法直接 404，不打到数据库。
func (s *Service) mustGet(ctx context.Context, userID, jobID string) (*VideoJob, error) {
	if err := parseUUID(jobID); err != nil {
		return nil, ErrJobNotFound
	}
	job, err := s.st.GetByID(ctx, userID, jobID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询生视频任务失败: " + err.Error())
	}
	if job == nil {
		return nil, ErrJobNotFound
	}
	return job, nil
}

// toDTO 换算成对外输出形状；成功任务的预签名地址现生成（失败只记日志，
// video_url 保持 null，不因单个地址生成失败拖垮整个列表）。文件已过期
// （对话里的视频只保留 7 天）时不让任务查询失败：expired 置 true、
// video_url 与 expires_at 保持 null，客户端按「已过期」降级展示。
func (s *Service) toDTO(ctx context.Context, j VideoJob) VideoJobDTO {
	dto := VideoJobDTO{
		ID:             j.ID,
		Status:         j.Status,
		ConversationID: j.ConversationID,
		MessageID:      j.MessageID,
		Prompt:         j.Prompt,
		Model:          j.Model,
		Seconds:        j.Seconds,
		Size:           j.Size,
		HasFirstFrame:  j.FirstFrameFileID != nil,
		Progress:       j.Progress,
		RemoteStatus:   j.RemoteStatus,
		ErrorMessage:   j.ErrorMessage,
		VideoFileID:    j.VideoFileID,
		DurationMS:     j.DurationMS,
		CreatedAt:      j.CreatedAt,
		UpdatedAt:      j.UpdatedAt,
		CompletedAt:    j.CompletedAt,
	}
	if j.VideoFileID != nil && s.files != nil {
		pf, err := s.files.Presign(ctx, j.UserID, *j.VideoFileID, 0)
		switch {
		case err == nil:
			dto.VideoURL = &pf.URL
			dto.ExpiresAt = pf.ExpiresAt
		case errs.From(err).HTTP == http.StatusGone:
			dto.Expired = true
		default:
			s.logger.Warn().Err(err).Str("job_id", j.ID).Msg("生成视频预签名地址失败")
		}
	}
	return dto
}

// trimSpaces 去掉首尾空白（size 允许站点自定义取值，只做长度与空白约束）。
func trimSpaces(v string) string {
	start, end := 0, len(v)
	for start < end && (v[start] == ' ' || v[start] == '\t' || v[start] == '\n' || v[start] == '\r') {
		start++
	}
	for end > start && (v[end-1] == ' ' || v[end-1] == '\t' || v[end-1] == '\n' || v[end-1] == '\r') {
		end--
	}
	return v[start:end]
}

// truncateMsg 限制落库的错误信息长度（列宽 varchar(1024)）。
func truncateMsg(msg string) string {
	rs := []rune(msg)
	if len(rs) > 1000 {
		return string(rs[:1000])
	}
	return msg
}

// errText 把 error 转成日志用的文本；nil 安全。
func errText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

// parseUUID 校验字符串是合法 UUID（uuid 包的薄封装）。
func parseUUID(s string) error {
	_, err := uuid.Parse(s)
	return err
}
