// Package imagegen 实现图片生成的任务接口：提交生图请求（POST /images/generations）
// 后由 Worker 的周期任务异步执行——解析用户自配的生图渠道与密钥、调生图网关、
// 拿到图片地址后立刻下载、按文件头校验、经文件模块登记成 purpose=image 的文件
// 存进对象存储；用户可查进度、拿预签名图片地址、浏览与删除历史。
// 生图按张计费：每次只出一张、不自动重试、失败不计用量。
package imagegen

import (
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 任务状态的取值，与迁移 000024 的 CHECK 约束一致。
const (
	StatusPending   = "pending"   // 待执行
	StatusRunning   = "running"   // 执行中（已被周期任务领取）
	StatusSucceeded = "succeeded" // 成功
	StatusFailed    = "failed"    // 失败（终态，不自动重试）
	StatusCanceled  = "canceled"  // 已取消（终态）
)

// terminalStatuses 是终态集合，删除路径按它分流。
var terminalStatuses = map[string]struct{}{
	StatusSucceeded: {},
	StatusFailed:    {},
	StatusCanceled:  {},
}

// 参数取值，与契约一致。
const (
	SizeAuto      = "auto"
	SizeSquare    = "1024x1024"
	SizePortrait  = "1024x1536"
	SizeLandscape = "1536x1024"

	QualityAuto   = "auto"
	QualityLow    = "low"
	QualityMedium = "medium"
	QualityHigh   = "high"

	BackgroundAuto        = "auto"
	BackgroundTransparent = "transparent"
	BackgroundOpaque      = "opaque"
)

// validStatuses 供状态过滤参数校验用（错误信息逐项列出合法取值）。
var validStatuses = []string{StatusPending, StatusRunning, StatusSucceeded, StatusFailed, StatusCanceled}

// 业务约束与限额。
const (
	// promptMinRunes/promptMaxRunes 提示词长度上下限（按字符数）。
	promptMinRunes = 1
	promptMaxRunes = 4000
	// maxModelLen 与表列 model VARCHAR(128) 一致。
	maxModelLen = 128
	// MaxImageBytes 是对生成图片做文件头校验时的大小上限（任务口径 20 MiB；
	// 文件模块 image 用途自身还有 10 MB 的入库上限，超限时由它拒绝并失败）。
	MaxImageBytes = 20 << 20
	// maxActiveJobsPerUser 每用户同时在途（pending+running）的任务上限：
	// 生图按张计费，排队堆积会放大费用风险。
	maxActiveJobsPerUser = 2
	// claimBatchSize 单轮领取的任务数上限；并发度见 executeConcurrency。
	claimBatchSize = 8
	// executeConcurrency 单轮内并发执行的任务数：生图 28-43 秒出图，
	// 少量并发即可把一轮压在任务超时之内。
	executeConcurrency = 4
	// claimTimeout 领取后多久未结束判为处理超时（生图约半分钟出图，
	// 网关整体超时 120 秒，5 分钟足够宽裕）。
	claimTimeout = 5 * time.Minute
	// executeTimeout 单个任务执行的整体上限，刻意小于 claimTimeout：
	// 让任务先以明确错误收尾，而不是等超时清理兜底。
	executeTimeout = 4 * time.Minute
	// timeoutMessage 是超时清理写入 error_message 的固定文案。
	timeoutMessage = "处理超时"
	// refFetchTimeout 参考图经预签名地址回源下载的超时。
	refFetchTimeout = 30 * time.Second
	// generatedFilePrefix 生成图入库的文件名前缀，便于用户在文件列表辨认。
	generatedFilePrefix = "generated_"
)

// 业务错误，号段 13400-13499（编排者分配）。并发超限沿用通用限流错误包
// （errs.ErrRateLimited，业务码 10006）。
var (
	errInvalidRequest = errs.New(13400, http.StatusUnprocessableEntity, "请求参数不合法")
	// ErrJobNotFound 查询或删除别人的（或不存在的）任务时返回，两者不区分。
	ErrJobNotFound = errs.New(13401, http.StatusNotFound, "生图任务不存在")
	// ErrNoImageChannel 提交时用户没有带图片生成能力的渠道。
	ErrNoImageChannel = errs.New(13402, http.StatusUnprocessableEntity,
		"当前没有可用的生图渠道，请先在服务渠道里配置一个带「图片生成」能力的渠道")
	// ErrConversationScope 是对话发起的生图任务（带 conversation_id/
	// message_id）的归属拒绝：会话不是本人的，或消息不是该会话里的助手消息。
	ErrConversationScope = errs.New(13403, http.StatusUnprocessableEntity,
		"会话不存在、不属于当前用户，或该消息不是助手消息")
	// ErrInvalidProvider 提交时指定的服务渠道不可用：不存在、不属于当前用户、
	// 已停用或不具备图片生成能力。统一说明不区分原因，避免拿 ID 探测他人
	// 渠道的存在性。
	ErrInvalidProvider = errs.New(13404, http.StatusUnprocessableEntity,
		"指定的服务渠道不存在、不属于当前用户、已停用或不具备图片生成能力")
	// errModelNotInChannel 是带 model 提交但模型不属于解析出的渠道（同一
	// 业务码 13404，对外说明换成模型口径；WithUserMsg 返回副本不污染哨兵）。
	errModelNotInChannel = ErrInvalidProvider.WithUserMsg(
		"模型不属于该渠道，请改用渠道模型清单里带「图片生成」能力的模型")
)

// ImageJob 是 image_jobs 表的行模型（迁移 000024；会话关联列见迁移 000033，
// 渠道列见迁移 000034）。
type ImageJob struct {
	ID                   string  `gorm:"column:id;type:uuid"`
	UserID               string  `gorm:"column:user_id;type:uuid"`
	Status               string  `gorm:"column:status"`
	Prompt               string  `gorm:"column:prompt"`
	Model                string  `gorm:"column:model"`
	Size                 string  `gorm:"column:size"`
	Quality              string  `gorm:"column:quality"`
	Background           string  `gorm:"column:background"`
	ReferenceImageFileID *string `gorm:"column:reference_image_file_id;type:uuid"`
	ImageFileID          *string `gorm:"column:image_file_id;type:uuid"`
	// ConversationID / MessageID 是对话发起时的归属（独立生图页提交为 nil）：
	// 两者同给或同不给，归属与角色校验在提交时完成
	ConversationID *string `gorm:"column:conversation_id;type:uuid"`
	MessageID      *string `gorm:"column:message_id;type:uuid"`
	// AgentID 是「智能体头像」目标（迁移 000062；普通任务为 nil）：带值的
	// 任务完成后由 Worker 经 AgentAvatarCompleter 把产物复制成该智能体的
	// 头像。归属在回调侧按 user_id 复核；不影响会话挂载，两者可同时存在。
	AgentID *string `gorm:"column:agent_id;type:uuid"`
	// AvatarAppliedAt 是「头像已落到智能体」的标记时间（迁移 000062）：
	// NULL 表示尚未落（或落失败）。回调重试与补偿按它保证恰好落一次；
	// 落失败时任务仍是 succeeded、原因记在 error_message（见 SetAvatarApplyError）。
	AvatarAppliedAt *time.Time `gorm:"column:avatar_applied_at"`
	// ProviderID 是提交时解析并保存的服务渠道（迁移 000034）：执行时按它取
	// 渠道而不是再按用户解析，渠道变更不影响在途任务；迁移前的历史任务为 nil
	ProviderID    *string    `gorm:"column:provider_id;type:uuid"`
	RevisedPrompt *string    `gorm:"column:revised_prompt"`
	ErrorMessage  *string    `gorm:"column:error_message"`
	DurationMS    *int64     `gorm:"column:duration_ms"`
	Attempts      int        `gorm:"column:attempts"`
	ClaimedAt     *time.Time `gorm:"column:claimed_at"`
	CreatedAt     time.Time  `gorm:"column:created_at"`
	UpdatedAt     time.Time  `gorm:"column:updated_at"`
	CompletedAt   *time.Time `gorm:"column:completed_at"`
}

// TableName 绑定表名。
func (ImageJob) TableName() string { return "image_jobs" }

// ImageJobDTO 对应契约 ImageJob：image_url 每次请求时现生成预签名地址，
// has_reference_image 由参考图 ID 推导。expires_at / expired 是生成图文件
// 的 7 天保留期信息：文件已过期时 image_url 与 expires_at 为 null、expired
// 为 true（对话里的图片只保留 7 天）。
type ImageJobDTO struct {
	ID                string     `json:"id"`
	Status            string     `json:"status"`
	ConversationID    *string    `json:"conversation_id"`
	MessageID         *string    `json:"message_id"`
	Prompt            string     `json:"prompt"`
	Model             string     `json:"model"`
	Size              string     `json:"size"`
	Quality           string     `json:"quality"`
	Background        string     `json:"background"`
	HasReferenceImage bool       `json:"has_reference_image"`
	ErrorMessage      *string    `json:"error_message"`
	ImageURL          *string    `json:"image_url"`
	ImageFileID       *string    `json:"image_file_id"`
	ExpiresAt         *time.Time `json:"expires_at"`
	Expired           bool       `json:"expired"`
	RevisedPrompt     *string    `json:"revised_prompt"`
	DurationMS        *int64     `json:"duration_ms"`
	Attempts          int        `json:"attempts"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	CompletedAt       *time.Time `json:"completed_at"`
}

// PresignedFile 是 FileStore.Presign 的返回形状：地址之外带文件的预计
// 过期时刻（任务视图要把它透出给客户端）。文件已过期时 Presign 返回
// HTTP 410 的业务错误，不签名。
type PresignedFile struct {
	URL       string
	ExpiresAt *time.Time
}

// ImageGenerateRequest 对应契约 ImageGenerateRequest。ProviderID 省略时按
// 「默认渠道，否则最新的一个启用的」解析；model 省略时取解析出的渠道里排在
// 第一位的模型；size/quality/background 省略时取 auto。
// ConversationID/MessageID 从对话里触发时由对话运行时填（必须成对出现，
// 归属与角色在提交时校验）；独立生图页提交时两者都不传。
type ImageGenerateRequest struct {
	Prompt               string `json:"prompt" binding:"required,max=4000"`
	ProviderID           string `json:"provider_id" binding:"omitempty,uuid"`
	Model                string `json:"model" binding:"omitempty,max=128"`
	Size                 string `json:"size" binding:"omitempty,oneof=auto 1024x1024 1024x1536 1536x1024"`
	Quality              string `json:"quality" binding:"omitempty,oneof=auto low medium high"`
	Background           string `json:"background" binding:"omitempty,oneof=auto transparent opaque"`
	ReferenceImageFileID string `json:"reference_image_file_id" binding:"omitempty,uuid"`
	ConversationID       string `json:"conversation_id" binding:"omitempty,uuid"`
	MessageID            string `json:"message_id" binding:"omitempty,uuid"`
}

// Channel 是解析后的生图渠道（含解密后的密钥），由跨模块网关产出；
// 密钥只在内存传递，不落日志、不进响应。
type Channel struct {
	ID      string
	BaseURL string
	APIKey  string
	Models  []ChannelModel
}

// ChannelModel 是渠道模型清单里的一项。
type ChannelModel struct {
	ID           string
	Capabilities []string
}

// FirstImageModel 返回渠道里第一个带图片生成能力的模型 ID，没有则返回空串。
func (c *Channel) FirstImageModel() string {
	for _, m := range c.Models {
		for _, cap := range m.Capabilities {
			if cap == "image_generation" {
				return m.ID
			}
		}
	}
	return ""
}

// HasImageModel 判断模型 ID 是否在渠道模型清单里且具备图片生成能力：
// 显式指定 model 的提交用它校验模型归属（不在清单里或没有生图能力都算
// 「模型不属于该渠道」）。
func (c *Channel) HasImageModel(modelID string) bool {
	for _, m := range c.Models {
		if m.ID != modelID {
			continue
		}
		for _, cap := range m.Capabilities {
			if cap == "image_generation" {
				return true
			}
		}
	}
	return false
}

// StoredFile 是文件模块返回的窄信息：登记与校验只需要这几项。
type StoredFile struct {
	ID       string
	MimeType string
	Purpose  string
}

// isTerminalStatus 判断状态是否终态。
func isTerminalStatus(status string) bool {
	_, ok := terminalStatuses[status]
	return ok
}

// isValidStatus 判断状态过滤参数是否合法。
func isValidStatus(s string) bool {
	for _, v := range validStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// normalizeOrDefault 把空值落成 auto（请求体里省略与显式 auto 同义）。
func normalizeOrDefault(v string) string {
	if v == "" {
		return "auto"
	}
	return v
}
