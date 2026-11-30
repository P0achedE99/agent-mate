package imagegen

import (
	"bytes"
	"context"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/media"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// ChannelGateway 是本模块向渠道模块声明的窄接口：解析当前用户带图片生成
// 能力的渠道（含解密后的密钥）。实现由装配层适配 providers.Service。
type ChannelGateway interface {
	// ResolveImageChannel 渠道不存在时返回 ErrNoImageChannel（422），
	// 其余错误按渠道模块的原始业务错误返回。
	ResolveImageChannel(ctx context.Context, userID string) (*Channel, error)
	// ResolveImageChannelByID 提交时按 ID 校验并解析指定渠道：不存在、不属于
	// 该用户、已停用或不具备图片生成能力返回 4xx 业务错误（本模块统一转成
	// 13404，不区分原因），基础设施故障按原始错误返回。
	ResolveImageChannelByID(ctx context.Context, userID, providerID string) (*Channel, error)
	// ResolveStoredChannel 执行时按任务保存的渠道 ID 取渠道：只要求存在且
	// 属于该用户，不再校验启用与图片生成能力（提交时已校验；执行期间用户
	// 新增、停用或改默认渠道都不影响在途任务）。渠道已被删除返回 404。
	ResolveStoredChannel(ctx context.Context, userID, providerID string) (*Channel, error)
}

// FileStore 是本模块向文件模块声明的窄接口：登记服务端生成的文件、校验
// 参考图归属、生成预签名地址与删除。实现由装配层适配 file.Service。
type FileStore interface {
	// SaveBytes 把内存字节登记成 purpose 用途的文件并写入对象存储。
	SaveBytes(ctx context.Context, userID, purpose, fileName string, data []byte) (*StoredFile, error)
	// Get 按 ID 取本人文件；不存在或不是本人的返回错误。
	Get(ctx context.Context, userID, fileID string) (*StoredFile, error)
	// Presign 生成预签名 GET 地址；expiresIn <= 0 按文件模块的用途默认值。
	// 文件已过期（对话里的图片只保留 7 天）返回 HTTP 410 的业务错误。
	Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (*PresignedFile, error)
	// Delete 删除本人文件（元数据与对象）。
	Delete(ctx context.Context, userID, fileID string) error
	// CheckStorageHeadroom 只读额度预检：已用 + 估算体量超过单用户存储上限
	// 时返回 413/11310（data 带已用与上限）。上游出结果并计费之前必须调用，
	// 避免生成成功却因存不下而失败——那等于让用户先花了上游的钱再白花。
	CheckStorageHeadroom(ctx context.Context, userID string, estimateBytes int64) error
}

// UsageSink 是本模块向用量模块声明的窄接口：记录一条用量。
type UsageSink interface {
	Record(e usagex.Entry)
}

// ConversationGateway 是本模块向对话模块声明的窄接口（对话发起的生图任务
// 带会话归属时校验用）。实现由装配层适配 chat.Service，本模块不依赖其类型；
// 未注入时带 conversation_id/message_id 的提交按归属不通过拒绝（13403）。
type ConversationGateway interface {
	// AssistantMessage 归属校验：会话存在且属于该用户、消息属于该会话且
	// 是助手消息。全部满足返回 true；任一不满足返回 false（不区分原因，
	// 避免拿 ID 探测他人会话与消息的存在性）。基础设施故障返回错误。
	AssistantMessage(ctx context.Context, userID, conversationID, messageID string) (bool, error)
}

// AttachRequest 是回挂一次生成结果的入参（窄接口传输形状）：对话发起的
// 任务成功后，把登记好的生成图挂回发起的那条助手消息。文件元数据（文件名、
// MIME、大小）由适配器按文件 ID 从文件模块补齐，本模块不重复传。
type AttachRequest struct {
	UserID         string
	ConversationID string
	MessageID      string
	FileID         string
}

// ConversationAttacher 是本模块向对话模块声明的窄接口（异步回挂用）：工具
// 同步等待窗口（约 55 秒）之外完成的任务，执行成功后经它把图片挂回发起的
// 助手消息并发 message.updated。实现由装配层适配 chat.Service；未注入时
// 跳过回挂（任务记录照常，图片仍在文件模块里可查）。
type ConversationAttacher interface {
	// Attach 归属校验（会话与消息必须属于该用户、消息是助手消息）与幂等
	// （同一文件不重复挂）都在对话模块内部完成；消息不存在等情况静默返回。
	// 基础设施故障返回错误，调用方只记日志不重试。
	Attach(ctx context.Context, req AttachRequest) error
}

// AgentAvatarCompleter 是本模块向智能体模块声明的「任务完成」窄回调（可选）：
// 只对带智能体头像目标（agent_id）的任务在成功后触发，由智能体模块把产物
// 复制成头像用途的新文件、提取主题色并更新智能体。实现由装配层注入；
// 未注入时跳过（任务与生成图照常，智能体头像保持原样）。
type AgentAvatarCompleter interface {
	// AvatarJobCompleted 任务已成功落库后调用。归属（该用户拥有该智能体）
	// 在实现方复核；返回错误只用于调用方记日志，不影响任务本身。
	AvatarJobCompleted(ctx context.Context, userID, agentID, jobID, imageFileID string) error
}

// imageGateway 是生图网关的窄接口。生产实现包装 infra/media 的
// ImageClient（newMediaGateway），测试用假实现替换，不产生真实费用。
type imageGateway interface {
	Generate(ctx context.Context, req media.GenerateRequest) (*media.ImageResponse, error)
	Edit(ctx context.Context, req media.EditRequest) (*media.ImageResponse, error)
	// ImageBytes 把结果取成图片字节：地址立刻下载（上游地址有有效期），
	// base64 直接解码。
	ImageBytes(ctx context.Context, r media.ImageResult) ([]byte, error)
}

// newMediaGateway 是生产环境的网关构造：按解析出的渠道建一个图片客户端。
// Observer 不挂——用量在本模块「整条链路成功」后自己记，保证失败不计。
func newMediaGateway(ch *Channel) imageGateway {
	return media.NewImageClient(media.ImageConfig{
		BaseURL:    ch.BaseURL,
		APIKey:     ch.APIKey,
		ProviderID: ch.ID,
	}, media.Options{})
}

// storageEstimateBytes 是存储额度预检的估算量：单张生成图按本模块的成片
// 校验上限 MaxImageBytes 计（实际成片远小于它；文件模块 image 用途自己的
// 入库上限再兜一层）。每次任务固定出一张（N=1），估算即单张上限。
const storageEstimateBytes = MaxImageBytes

// Service 是图片生成的业务逻辑。
type Service struct {
	st       store
	channels ChannelGateway // 可为 nil：提交与执行返回明确错误（仅管理接口可用）
	files    FileStore      // 可为 nil：提交校验参考图与登记生成图返回明确错误
	usage    UsageSink      // 可为 nil：不计用量
	convs    ConversationGateway
	// attacher 是对话模块的回挂窄接口；nil 表示未接线（对话发起的任务成功后
	// 不回挂，图片仍可在文件与任务记录里查看）。
	attacher ConversationAttacher
	// avatarDone 是智能体模块的头像完成回调；nil 表示未接线（带头像目标的
	// 任务完成后不落头像，生成图仍可在任务记录里查看）。
	avatarDone AgentAvatarCompleter
	logger     zerolog.Logger
	now        func() time.Time // 时间源，测试注入
	// newGateway 按渠道构造网关，测试注入假实现。
	newGateway func(ch *Channel) imageGateway
	// httpCli 参考图经预签名地址回源下载用（目标是自己的 MinIO）。
	httpCli *http.Client
}

// SetConversationGateway 注入对话归属校验的窄接口实现（装配层调用）。
func (s *Service) SetConversationGateway(g ConversationGateway) { s.convs = g }

// SetConversationAttacher 注入对话回挂的窄接口实现（装配层调用）。
func (s *Service) SetConversationAttacher(g ConversationAttacher) { s.attacher = g }

// SetAgentAvatarCompleter 注入智能体头像完成回调（装配层调用）。未注入时
// 带头像目标的任务完成后不落头像。
func (s *Service) SetAgentAvatarCompleter(g AgentAvatarCompleter) { s.avatarDone = g }

// AvatarCompleterWired 报告头像完成回调是否已注入（仅装配自检与测试用：
// Worker 侧实例必须带它，否则头像任务永远落不到智能体上）。
func (s *Service) AvatarCompleterWired() bool { return s.avatarDone != nil }

// NewService 构造服务。channels/files/usage 允许为 nil：依赖缺失时对应
// 能力返回明确错误而不是 panic。
func NewService(st store, channels ChannelGateway, files FileStore, usage UsageSink, logger zerolog.Logger) *Service {
	return &Service{
		st:         st,
		channels:   channels,
		files:      files,
		usage:      usage,
		logger:     logger.With().Str("module", "imagegen").Logger(),
		now:        time.Now,
		newGateway: newMediaGateway,
		httpCli:    &http.Client{Timeout: refFetchTimeout},
	}
}

// Submit 提交一条生图请求：校验 → 解析渠道与模型 → 并发上限 → 落库排队。
// 返回 202 的任务对象（此时状态 pending）。对话运行时提交（带 conversation_id
// 与 message_id）走同一入口，归属校验见 validateConversationRef。
func (s *Service) Submit(ctx context.Context, userID string, req ImageGenerateRequest) (ImageJobDTO, error) {
	prompt := req.Prompt
	if n := utf8.RuneCountInString(prompt); n < promptMinRunes || n > promptMaxRunes {
		return ImageJobDTO{}, errInvalidRequest.WithUserMsg("prompt 长度须在 1 到 4000 字之间").
			WithDetail("prompt 字符数超界")
	}

	// 对话关联参数：必须成对出现（13400），会话归属与助手消息角色（13403）
	convID, msgID, err := s.validateConversationRef(ctx, userID, req.ConversationID, req.MessageID)
	if err != nil {
		return ImageJobDTO{}, err
	}

	// 渠道解析：带 provider_id 时校验并解析指定渠道（资格不通过统一 13404），
	// 省略时维持「默认渠道，否则最新的一个启用的」解析（没有可用渠道 13402）；
	// 模型显式指定优先，否则取渠道里第一个生图模型（生图渠道可能没有模型
	// 清单，缺失时拒绝而不是把空模型打到上游）
	ch, err := s.resolveSubmitChannel(ctx, userID, req.ProviderID)
	if err != nil {
		return ImageJobDTO{}, err
	}
	model := req.Model
	if model == "" {
		model = ch.FirstImageModel()
		if model == "" {
			return ImageJobDTO{}, errInvalidRequest.WithUserMsg(
				"渠道里没有可用的生图模型，请先在服务渠道里补充带「图片生成」能力的模型").
				WithDetail("渠道模型清单里没有带图片生成能力的模型")
		}
	}
	// 模型归属校验：显式指定的模型必须属于解析出的渠道（在清单里且带图片
	// 生成能力），否则 13404——对话里的生图工具走同一入口，自动获得这条校验
	if !ch.HasImageModel(model) {
		return ImageJobDTO{}, errModelNotInChannel
	}
	if utf8.RuneCountInString(model) > maxModelLen {
		return ImageJobDTO{}, errInvalidRequest.WithUserMsg(
			"model 超过 128 字符").WithDetail("模型为空或超长")
	}

	// 图生图：参考图必须是当前用户上传的图片文件
	refID := ""
	if req.ReferenceImageFileID != "" {
		if s.files == nil {
			return ImageJobDTO{}, errs.ErrInternal.WithDetail("文件模块网关未接线")
		}
		f, ferr := s.files.Get(ctx, userID, req.ReferenceImageFileID)
		if ferr != nil {
			// 参考图已过保留期（410/11309）是明确的到期态，原样透传，
			// 不改写成「不存在」的 422
			if errs.From(ferr).HTTP == http.StatusGone {
				return ImageJobDTO{}, ferr
			}
			return ImageJobDTO{}, errInvalidRequest.WithUserMsg(
				"参考图片不存在或不是当前用户上传的图片文件").
				WithDetail("参考图校验失败: " + errText(ferr))
		}
		if f.Purpose != "image" {
			return ImageJobDTO{}, errInvalidRequest.WithUserMsg(
				"参考图片不存在或不是当前用户上传的图片文件").
				WithDetail("参考图用途不是 image")
		}
		refID = f.ID
	}

	// 并发上限：在途（pending+running）任务达到上限即拒绝（429，沿用通用
	// 限流错误包）。排队堆积会放大按张计费的费用风险，pending 也计入。
	n, aerr := s.st.CountActive(ctx, userID)
	if aerr != nil {
		return ImageJobDTO{}, errs.ErrInternal.WithDetail("统计在途任务数失败: " + aerr.Error())
	}
	if n >= maxActiveJobsPerUser {
		return ImageJobDTO{}, errs.ErrRateLimited.WithUserMsg(
			"同时进行的生图任务已达上限，请等待已有任务完成后再提交")
	}

	// 存储额度预检（受理处第一道）：生成图落不了盘的任务不受理——不能让
	// 用户先花了上游的钱再因为存不下而失败。估算按单张上限取，实际成片
	// 远小于它；落盘时文件模块的额度闸再兜底
	if s.files != nil {
		if err := s.files.CheckStorageHeadroom(ctx, userID, storageEstimateBytes); err != nil {
			return ImageJobDTO{}, err
		}
	}

	// 渠道随任务保存（无论指定还是按默认解析出来的）：执行时按保存的渠道取
	// 用，任务执行期间用户新增、停用或改默认渠道都不影响在途任务
	providerID := ch.ID
	now := s.now().UTC()
	job := ImageJob{
		ID:         idgen.NewID(),
		UserID:     userID,
		Status:     StatusPending,
		Prompt:     prompt,
		Model:      model,
		Size:       normalizeOrDefault(req.Size),
		Quality:    normalizeOrDefault(req.Quality),
		Background: normalizeOrDefault(req.Background),
		ProviderID: &providerID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if refID != "" {
		job.ReferenceImageFileID = &refID
	}
	if convID != "" {
		job.ConversationID = &convID
		job.MessageID = &msgID
	}
	if err := s.st.Create(ctx, &job); err != nil {
		return ImageJobDTO{}, errs.ErrInternal.WithDetail("写入生图任务失败: " + err.Error())
	}
	return s.toDTO(ctx, job), nil
}

// 头像任务的构图约束：服务端在用户画面描述前后固定补齐（正方形、主体居中、
// 背景简洁、适合小尺寸展示），用户描述只提供画面内容。前后缀随任务落库
// （prompt 列存的是补齐后的完整提示词，执行即原样发上游）。
const (
	avatarPromptPrefix = "为一位 AI 智能体生成头像插画：正方形构图，主体居中突出，背景简洁干净，缩小到小尺寸（如聊天头像）依然清晰可辨。画面内容："
	avatarPromptSuffix = "。要求正方形、主体完整不出框、色彩干净、风格适合做头像。"
	// avatarTargetSize 是头像任务的固定尺寸（正方形）。
	avatarTargetSize = SizeSquare
)

// wrapAvatarPrompt 拼出头像任务的完整提示词。
func wrapAvatarPrompt(userPrompt string) string {
	return avatarPromptPrefix + userPrompt + avatarPromptSuffix
}

// SubmitForAgent 提交一个「智能体头像」目标的生图任务（迁移 000062）：不走
// HTTP 契约，调用方是智能体模块的生成编排与对话里的 agent_avatar 隐式工具
// （经装配层适配），归属校验（该用户拥有该自建智能体）由调用方完成，这里
// 防御性校验 ID 形状。用户提示词 1-4000 字（上限沿用 Submit 口径），前后补
// 固定构图约束、尺寸固定正方形；conversationID 与 messageID 同给时任务照常
// 挂到该助手消息上（对话里能看到生成图），都不给则不挂（独立接口路径）。
// 渠道解析、在途上限与任务落库与 Submit 完全同一套。
func (s *Service) SubmitForAgent(ctx context.Context, userID, agentID, prompt, conversationID, messageID string) (ImageJobDTO, error) {
	if err := parseUUID(agentID); err != nil {
		return ImageJobDTO{}, errInvalidRequest.WithUserMsg("请求参数不合法").
			WithDetail("头像任务的 agent_id 不是合法 UUID")
	}
	if n := utf8.RuneCountInString(prompt); n < promptMinRunes || n > promptMaxRunes {
		return ImageJobDTO{}, errInvalidRequest.WithUserMsg("prompt 长度须在 1 到 4000 字之间").
			WithDetail("头像任务 prompt 字符数超界")
	}
	// 对话挂载（可空）：同给才挂，归属校验与 Submit 同一入口
	convID, msgID, err := s.validateConversationRef(ctx, userID, conversationID, messageID)
	if err != nil {
		return ImageJobDTO{}, err
	}
	ch, err := s.resolveSubmitChannel(ctx, userID, "")
	if err != nil {
		return ImageJobDTO{}, err
	}
	model := ch.FirstImageModel()
	if model == "" {
		return ImageJobDTO{}, errInvalidRequest.WithUserMsg(
			"渠道里没有可用的生图模型，请先在服务渠道里补充带「图片生成」能力的模型").
			WithDetail("渠道模型清单里没有带图片生成能力的模型")
	}

	// 并发上限与 Submit 同口径：头像任务一样按张计费，一样计入在途
	n, aerr := s.st.CountActive(ctx, userID)
	if aerr != nil {
		return ImageJobDTO{}, errs.ErrInternal.WithDetail("统计在途任务数失败: " + aerr.Error())
	}
	if n >= maxActiveJobsPerUser {
		return ImageJobDTO{}, errs.ErrRateLimited.WithUserMsg(
			"同时进行的生图任务已达上限，请等待已有任务完成后再提交")
	}

	// 存储额度预检：与 Submit 同口径（受理处拦截，见那里的注释）
	if s.files != nil {
		if err := s.files.CheckStorageHeadroom(ctx, userID, storageEstimateBytes); err != nil {
			return ImageJobDTO{}, err
		}
	}

	providerID := ch.ID
	now := s.now().UTC()
	job := ImageJob{
		ID:         idgen.NewID(),
		UserID:     userID,
		Status:     StatusPending,
		Prompt:     wrapAvatarPrompt(prompt),
		Model:      model,
		Size:       avatarTargetSize,
		Quality:    QualityAuto,
		Background: BackgroundAuto,
		ProviderID: &providerID,
		AgentID:    &agentID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if convID != "" {
		job.ConversationID = &convID
		job.MessageID = &msgID
	}
	if err := s.st.Create(ctx, &job); err != nil {
		return ImageJobDTO{}, errs.ErrInternal.WithDetail("写入生图任务失败: " + err.Error())
	}
	return s.toDTO(ctx, job), nil
}

// validateConversationRef 校验对话关联参数：两者必须同给或同不给（否则
// 13400），都给了则校验会话归属与助手消息角色（13403）。返回规范化后的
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
		return "", "", errs.ErrInternal.WithDetail("校验生图任务的会话归属失败: " + errText(err))
	}
	if !ok {
		return "", "", ErrConversationScope
	}
	return conversationID, messageID, nil
}

// Get 查询单个任务；别人的（或不存在的）任务一律 404。成功任务的
// image_url 按文件模块的默认有效期现生成预签名地址。
func (s *Service) Get(ctx context.Context, userID, jobID string) (ImageJobDTO, error) {
	job, err := s.mustGet(ctx, userID, jobID)
	if err != nil {
		return ImageJobDTO{}, err
	}
	return s.toDTO(ctx, *job), nil
}

// List 分页返回当前用户的任务历史，按创建时间倒序；status 可选过滤。
func (s *Service) List(ctx context.Context, userID, status string, page, pageSize int) ([]ImageJobDTO, int64, error) {
	if status != "" && !isValidStatus(status) {
		return nil, 0, errInvalidRequest.WithUserMsg(
			"status 只允许 pending、running、succeeded、failed、canceled").
			WithDetail("status 取值不合法 " + status)
	}
	rows, total, err := s.st.List(ctx, userID, status, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询生图任务列表失败: " + err.Error())
	}
	out := make([]ImageJobDTO, 0, len(rows))
	for _, j := range rows {
		out = append(out, s.toDTO(ctx, j))
	}
	return out, total, nil
}

// Delete 删除任务：pending 直接删行；running 先标记 canceled（执行方落库前
// 检查状态，发现已取消就不写结果——已产生的费用无法挽回，这是已知限制）；
// 终态任务连同已生成的图片文件一起删。
func (s *Service) Delete(ctx context.Context, userID, jobID string) error {
	job, err := s.mustGet(ctx, userID, jobID)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	switch {
	case job.Status == StatusPending:
		if _, err := s.st.DeletePending(ctx, userID, job.ID); err != nil {
			return errs.ErrInternal.WithDetail("删除生图任务失败: " + err.Error())
		}
	case job.Status == StatusRunning:
		// 条件更新只命中仍在运行的行；没命中说明刚被并发处理，按不存在处理
		ok, cerr := s.st.CancelRunning(ctx, userID, job.ID, now)
		if cerr != nil {
			return errs.ErrInternal.WithDetail("取消生图任务失败: " + cerr.Error())
		}
		if !ok {
			return ErrJobNotFound
		}
	default:
		// 终态：先删图片文件（可能因引用冲突返回 409，此时不动任务行），
		// 再删任务行
		if job.ImageFileID != nil && s.files != nil {
			if derr := s.files.Delete(ctx, userID, *job.ImageFileID); derr != nil {
				return derr
			}
		}
		if _, derr := s.st.DeleteFinished(ctx, userID, job.ID); derr != nil {
			return errs.ErrInternal.WithDetail("删除生图任务失败: " + derr.Error())
		}
	}
	return nil
}

// RunClaimPass 是周期任务体（每 5 秒一轮）：先把超时的任务置为失败，再
// 领取一批待执行任务并发执行。多实例部署时任务间的互斥由 app.Job 的
// Redis 锁保证，任务内部的领取互斥由 ClaimBatch 的 SKIP LOCKED 保证。
func (s *Service) RunClaimPass(ctx context.Context) error {
	now := s.now()
	// 超时判定：领取超过 claimTimeout 仍未结束的任务置为失败（不自动重试，
	// 避免重复扣费）。pending 的任务不受影响。
	n, err := s.st.MarkTimeout(ctx, now.Add(-claimTimeout), timeoutMessage, now)
	if err != nil {
		s.logger.Warn().Err(err).Msg("清理处理超时的生图任务失败")
	} else if n > 0 {
		s.logger.Warn().Int64("count", n).Msg("生图任务处理超时，已置为失败（不自动重试）")
	}

	if s.channels == nil || s.files == nil {
		return errs.ErrInternal.WithDetail("生图渠道或文件模块网关未接线")
	}
	jobs, err := s.st.ClaimBatch(ctx, s.now().UTC(), claimBatchSize)
	if err != nil {
		return errs.ErrInternal.WithDetail("领取生图任务失败: " + err.Error())
	}
	if len(jobs) == 0 {
		return nil
	}
	s.logger.Info().Int("count", len(jobs)).Msg("本轮领取的生图任务数")

	// 并发执行，单轮内并发度受限（网关侧还有自身的进程内并发上限）
	sem := make(chan struct{}, executeConcurrency)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(job ImageJob) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s.execute(ctx, job)
		}(j)
	}
	wg.Wait()
	return nil
}

// execute 执行单个任务：渠道 → 参考图 → 网关 → 下载 → 校验 → 登记 → 落库。
// 全程带 executeTimeout 的上限（小于领取超时，正常路径先自己收尾）。
func (s *Service) execute(ctx context.Context, job ImageJob) {
	start := s.now()
	ctx, cancel := context.WithTimeout(ctx, executeTimeout)
	defer cancel()

	fileID, revised, ch, err := s.runJob(ctx, job)
	ms := s.now().Sub(start).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	if err != nil {
		be := errs.From(err)
		if ferr := s.st.MarkFailed(ctx, job.ID, truncateMsg(be.UserMsg), s.now().UTC()); ferr != nil {
			// 行已不是 running（被取消/删除/超时清理）：结果本来就不该写
			s.logger.Info().Str("job_id", job.ID).Msg("生图任务已不在执行中，失败结果未写入")
		}
		// 日志带底层原因；用户可见的只有中文说明
		s.logger.Warn().Err(err).Str("job_id", job.ID).
			Str("user_id", job.UserID).Int64("duration_ms", ms).
			Msg("生图任务失败")
		return
	}

	completed := s.now().UTC()
	err = s.st.MarkSucceeded(ctx, job.ID, SuccessUpdate{
		ImageFileID:   fileID,
		RevisedPrompt: revised,
		DurationMS:    ms,
		CompletedAt:   completed,
	})
	if err != nil {
		// 任务在执行期间被取消或删除：登记的文件成了孤儿，尽力回收
		s.logger.Info().Str("job_id", job.ID).Msg("生图任务已取消或删除，结果未写入，回收已登记的图片")
		if s.files != nil {
			if derr := s.files.Delete(context.WithoutCancel(ctx), job.UserID, fileID); derr != nil {
				s.logger.Warn().Err(derr).Str("job_id", job.ID).Msg("回收已登记图片失败")
			}
		}
		return
	}
	// 计量：落库成功才记 1 张，带用户归属与所用模型（统计页的「按模型」
	// 维度靠它；失败与取消不计——取消的任务结果被回收，对用户而言没有产出）
	if ch != nil && s.usage != nil {
		s.usage.Record(usagex.Entry{
			UserID:       job.UserID,
			ProviderID:   ch.ID,
			BusinessType: usagex.BizImageGeneration,
			Model:        job.Model,
			Quantity:     1,
			Unit:         usagex.UnitImages,
		})
	}
	s.logger.Info().Str("job_id", job.ID).Int64("duration_ms", ms).
		Msg("生图任务成功")
	// 对话发起的任务：把图片异步回挂到发起的那条助手消息（工具等待窗口内
	// 完成的已由对话侧挂在附件里，这里的追加按文件 ID 幂等，不会重复）。
	// 回挂失败只记警告：任务与图片记录都在，不影响生成本身。
	if job.ConversationID != nil && job.MessageID != nil && s.attacher != nil {
		aerr := s.attacher.Attach(ctx, AttachRequest{
			UserID:         job.UserID,
			ConversationID: *job.ConversationID,
			MessageID:      *job.MessageID,
			FileID:         fileID,
		})
		if aerr != nil {
			s.logger.Warn().Err(aerr).Str("job_id", job.ID).
				Str("message_id", *job.MessageID).Str("file_id", fileID).
				Msg("生图结果回挂到对话消息失败")
		}
	}
	// 智能体头像目标：交给智能体模块的窄回调（复制成头像用途的新文件、
	// 提取主题色、更新智能体并发 agent.updated）。只对带 agent_id 的任务
	// 触发；重试与补偿见 applyAvatar。
	if job.AgentID != nil && *job.AgentID != "" {
		s.applyAvatar(ctx, job, fileID)
	}
}

// 头像回调的重试口径（变量便于测试缩短）：回调跑在任务执行的 ctx 下，
// runJob 压线完成时 ctx 可能已临期——用 WithoutCancel 解除取消联动、给
// 独立超时；有界重试 3 次、间隔递增；按任务行上的 avatar_applied_at 标记
// 保证恰好落一次（别的实例/上一轮已落过就跳过）。全部失败把原因记到任务
// 行的 error_message（状态保持 succeeded），同步等待路径据此区分「还在
// 生成」与「生成成功但换不上」。
var (
	avatarApplyTimeout = 60 * time.Second
	avatarApplyRetries = 3
	avatarApplyBackoff = time.Second // 首次重试间隔，之后翻倍
)

// applyAvatar 落头像的补偿包装（见上方口径说明）。
func (s *Service) applyAvatar(ctx context.Context, job ImageJob, fileID string) {
	if s.avatarDone == nil {
		return
	}
	as, ok := any(s.st).(avatarStore)
	if !ok {
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), avatarApplyTimeout)
	defer cancel()
	var lastErr error
	for attempt := 1; attempt <= avatarApplyRetries; attempt++ {
		if attempt > 1 {
			select {
			case <-time.After(avatarApplyBackoff << (attempt - 2)):
			case <-bg.Done():
			}
		}
		// 幂等检查：标记已写（本进程上一轮或别的实例）就不再落
		if cur, gerr := s.st.GetByID(bg, job.UserID, job.ID); gerr == nil && cur != nil && cur.AvatarAppliedAt != nil {
			return
		}
		err := s.avatarDone.AvatarJobCompleted(bg, job.UserID, *job.AgentID, job.ID, fileID)
		if err == nil {
			if _, merr := as.MarkAvatarApplied(bg, job.ID, s.now().UTC()); merr != nil {
				s.logger.Warn().Err(merr).Str("job_id", job.ID).Msg("头像落库标记写入失败（头像已生效，不影响结果）")
			}
			return
		}
		lastErr = err
		s.logger.Warn().Err(err).Str("job_id", job.ID).
			Str("agent_id", *job.AgentID).Int("attempt", attempt).
			Msg("生成头像落到智能体失败，将按间隔重试")
	}
	// 重试耗尽：原因记到任务行（状态保持 succeeded），头像保持原样
	be := errs.From(lastErr)
	msg := be.UserMsg
	if msg == "" {
		msg = "换头像失败，请稍后重试或手动上传头像"
	}
	reason := "头像已生成，但没能自动换上：" + msg
	if _, serr := as.SetAvatarApplyError(bg, job.ID, truncateMsg(reason)); serr != nil {
		s.logger.Warn().Err(serr).Str("job_id", job.ID).Msg("换头像失败原因写入任务行失败")
	}
	s.logger.Warn().Err(lastErr).Str("job_id", job.ID).
		Str("agent_id", *job.AgentID).Str("file_id", fileID).
		Msg("生成头像重试耗尽，智能体保持原头像，原因已记入任务")
}

// AvatarJobState 供智能体模块的同步等待路径查询头像落库进展（不进 HTTP
// 契约）：applied = avatar_applied_at 非空（本任务产物已换上）；applyErrMsg
// = 任务已成功但标记缺失时的 error_message（即换头像失败的原因）；任务仍在
// 跑时两者皆空。
func (s *Service) AvatarJobState(ctx context.Context, userID, jobID string) (applied bool, applyErrMsg string, err error) {
	job, gerr := s.st.GetByID(ctx, userID, jobID)
	if gerr != nil {
		return false, "", errs.ErrInternal.WithDetail("查询生图任务失败: " + gerr.Error())
	}
	if job == nil {
		return false, "", ErrJobNotFound
	}
	if job.AvatarAppliedAt != nil {
		return true, "", nil
	}
	if job.Status == StatusSucceeded && job.ErrorMessage != nil && *job.ErrorMessage != "" {
		return false, *job.ErrorMessage, nil
	}
	return false, "", nil
}

// runJob 是执行的主体，返回登记后的文件 ID、上游改写提示词与所用渠道。
func (s *Service) runJob(ctx context.Context, job ImageJob) (string, *string, *Channel, error) {
	ch, err := s.resolveJobChannel(ctx, job)
	if err != nil {
		return "", nil, nil, err
	}
	gw := s.newGateway(ch)

	// 存储额度预检（执行处第二道，gw.Generate/Edit 之前）：排队期间用户可能
	// 已把额度占满，此时调上游只会白花钱——出结果必被文件模块的额度闸拒收
	if s.files != nil {
		if err := s.files.CheckStorageHeadroom(ctx, job.UserID, storageEstimateBytes); err != nil {
			return "", nil, nil, err
		}
	}

	// 图生图：取参考图片，走编辑接口；文生图：走生成接口
	var resp *media.ImageResponse
	if job.ReferenceImageFileID != nil {
		refBytes, refMIME, rerr := s.fetchReference(ctx, job.UserID, *job.ReferenceImageFileID)
		if rerr != nil {
			return "", nil, nil, rerr
		}
		resp, err = gw.Edit(ctx, media.EditRequest{
			Model:      job.Model,
			Prompt:     job.Prompt,
			Images:     [][]byte{refBytes},
			ImageMIME:  refMIME,
			N:          1,
			Size:       omitAuto(job.Size),
			Background: omitAuto(job.Background),
		})
	} else {
		resp, err = gw.Generate(ctx, media.GenerateRequest{
			Model:      job.Model,
			Prompt:     job.Prompt,
			N:          1, // 生图按张计费，每次只出一张
			Size:       omitAuto(job.Size),
			Quality:    omitAuto(job.Quality),
			Background: omitAuto(job.Background),
		})
	}
	if err != nil {
		return "", nil, nil, err
	}
	if len(resp.Data) == 0 {
		return "", nil, nil, errs.ErrServiceDirty.WithDetail("上游没有返回任何图片")
	}
	result := resp.Data[0]

	// 上游地址有有效期：拿到后立刻取字节（地址由网关下载且不带渠道密钥）
	data, err := gw.ImageBytes(ctx, result)
	if err != nil {
		return "", nil, nil, err
	}

	// 校验确实是图片（按文件头判断），大小超限拒绝
	ext, _, verr := validateImageBytes(data)
	if verr != nil {
		return "", nil, nil, verr
	}

	// 经文件模块登记成 purpose=image 的文件并写入对象存储
	if s.files == nil {
		return "", nil, nil, errs.ErrInternal.WithDetail("文件模块网关未接线")
	}
	stored, serr := s.files.SaveBytes(ctx, job.UserID, "image",
		generatedFilePrefix+job.ID+"."+ext, data)
	if serr != nil {
		return "", nil, nil, serr
	}

	var revised *string
	if result.RevisedPrompt != "" {
		rp := result.RevisedPrompt
		revised = &rp
	}
	return stored.ID, revised, ch, nil
}

// fetchReference 经文件模块的预签名地址取参考图字节（目标是自己的 MinIO）。
func (s *Service) fetchReference(ctx context.Context, userID, fileID string) ([]byte, string, error) {
	pf, err := s.files.Presign(ctx, userID, fileID, refFetchTimeout)
	if err != nil {
		return nil, "", errs.ErrInternal.WithDetail("生成参考图地址失败: " + err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pf.URL, nil)
	if err != nil {
		return nil, "", errs.ErrInternal.WithDetail("构造参考图下载请求失败")
	}
	resp, err := s.httpCli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", errs.ErrServiceDirty.WithDetail("执行被取消")
		}
		return nil, "", errs.ErrServiceDirty.WithDetail("下载参考图失败: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", errs.ErrServiceDirty.WithDetail("下载参考图失败: 状态码异常")
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(nil, resp.Body, MaxImageBytes)); err != nil {
		return nil, "", errs.ErrServiceDirty.WithDetail("读取参考图失败: " + err.Error())
	}
	f, ferr := s.files.Get(ctx, userID, fileID)
	if ferr != nil {
		return nil, "", errs.ErrInternal.WithDetail("读取参考图元数据失败: " + ferr.Error())
	}
	return buf.Bytes(), f.MimeType, nil
}

// validateImageBytes 按文件头判断内容确实是 PNG/JPEG/WebP，返回扩展名与
// MIME；大小超过 MaxImageBytes 拒绝。防的是上游地址返回了 HTML 错误页、
// 伪装成图片的其他内容。
func validateImageBytes(data []byte) (ext, mime string, err error) {
	if len(data) > MaxImageBytes {
		return "", "", errs.New(errs.CodeInvalidParams, http.StatusBadGateway,
			"生成的图片超过大小上限，无法保存")
	}
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "png", "image/png", nil
	case len(data) >= 3 && bytes.Equal(data[:3], []byte{0xFF, 0xD8, 0xFF}):
		return "jpg", "image/jpeg", nil
	case len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "webp", "image/webp", nil
	default:
		return "", "", errs.New(errs.CodeInvalidParams, http.StatusBadGateway,
			"上游返回的内容不是受支持的图片格式（PNG/JPEG/WebP）")
	}
}

// resolveChannel 解析当前用户的生图渠道；网关未接线按内部错误处理。
// 渠道模块对「没有该能力的渠道」按 404 报错，这里转成模块的 422
// （指引先配置渠道），其余错误透传。
func (s *Service) resolveChannel(ctx context.Context, userID string) (*Channel, error) {
	if s.channels == nil {
		return nil, errs.ErrInternal.WithDetail("生图渠道网关未接线")
	}
	ch, err := s.channels.ResolveImageChannel(ctx, userID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return nil, ErrNoImageChannel
		}
		return nil, err
	}
	return ch, nil
}

// resolveSubmitChannel 提交时解析生图渠道：带 providerID 时按 ID 校验并解析
// 指定渠道，资格不通过（不存在、不属于当前用户、已停用或不具备图片生成
// 能力）统一转 13404、不区分原因——避免拿 ID 探测他人渠道的存在性；
// 省略时走 resolveChannel 的默认解析（没有可用渠道 13402）。基础设施故障
// （5xx）按原始错误透传，不吞成 13404。
func (s *Service) resolveSubmitChannel(ctx context.Context, userID, providerID string) (*Channel, error) {
	if s.channels == nil {
		return nil, errs.ErrInternal.WithDetail("生图渠道网关未接线")
	}
	if providerID == "" {
		return s.resolveChannel(ctx, userID)
	}
	ch, err := s.channels.ResolveImageChannelByID(ctx, userID, providerID)
	if err != nil {
		if be := errs.From(err); be.HTTP >= 400 && be.HTTP < 500 {
			return nil, ErrInvalidProvider.WithDetail(
				"指定渠道校验未通过: provider_id=" + providerID + " 原因: " + be.UserMsg)
		}
		return nil, err
	}
	return ch, nil
}

// resolveJobChannel 执行时解析任务要用的渠道：任务保存了渠道 ID 就按它取
// （只要求存在且归属，不再校验启用与能力——提交时已校验，执行期间用户新增、
// 停用或改默认渠道都不影响在途任务）；迁移 000034 之前落库的历史任务没有
// 渠道 ID，回退按用户解析，与旧行为一致。渠道已被删除按任务失败处理。
func (s *Service) resolveJobChannel(ctx context.Context, job ImageJob) (*Channel, error) {
	if job.ProviderID == nil || *job.ProviderID == "" {
		return s.resolveChannel(ctx, job.UserID)
	}
	if s.channels == nil {
		return nil, errs.ErrInternal.WithDetail("生图渠道网关未接线")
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
func (s *Service) mustGet(ctx context.Context, userID, jobID string) (*ImageJob, error) {
	if err := parseUUID(jobID); err != nil {
		return nil, ErrJobNotFound
	}
	job, err := s.st.GetByID(ctx, userID, jobID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询生图任务失败: " + err.Error())
	}
	if job == nil {
		return nil, ErrJobNotFound
	}
	return job, nil
}

// toDTO 换算成对外输出形状；成功任务的预签名地址现生成（失败只记日志，
// image_url 保持 null，不因单张地址生成失败拖垮整个列表）。文件已过期
// （对话里的图片只保留 7 天）时不让任务查询失败：expired 置 true、
// image_url 与 expires_at 保持 null，客户端按「已过期」降级展示。
func (s *Service) toDTO(ctx context.Context, j ImageJob) ImageJobDTO {
	dto := ImageJobDTO{
		ID:                j.ID,
		Status:            j.Status,
		ConversationID:    j.ConversationID,
		MessageID:         j.MessageID,
		Prompt:            j.Prompt,
		Model:             j.Model,
		Size:              j.Size,
		Quality:           j.Quality,
		Background:        j.Background,
		HasReferenceImage: j.ReferenceImageFileID != nil,
		ErrorMessage:      j.ErrorMessage,
		ImageFileID:       j.ImageFileID,
		RevisedPrompt:     j.RevisedPrompt,
		DurationMS:        j.DurationMS,
		Attempts:          j.Attempts,
		CreatedAt:         j.CreatedAt,
		UpdatedAt:         j.UpdatedAt,
		CompletedAt:       j.CompletedAt,
	}
	if j.ImageFileID != nil && s.files != nil {
		pf, err := s.files.Presign(ctx, j.UserID, *j.ImageFileID, 0)
		switch {
		case err == nil:
			dto.ImageURL = &pf.URL
			dto.ExpiresAt = pf.ExpiresAt
		case errs.From(err).HTTP == http.StatusGone:
			dto.Expired = true
		default:
			s.logger.Warn().Err(err).Str("job_id", j.ID).Msg("生成图片预签名地址失败")
		}
	}
	return dto
}

// omitAuto 把 auto 落成空串：省略字段让上游按自己的默认处理
// （auto 与省略语义相同，但部分中转站只认省略）。
func omitAuto(v string) string {
	if v == BackgroundAuto || v == QualityAuto || v == SizeAuto {
		return ""
	}
	return v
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
