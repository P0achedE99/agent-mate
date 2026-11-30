// Package videogen 实现生视频的任务接口：提交文生视频 / 图生视频请求
// （POST /videos/generations），由 Worker 的周期任务异步执行——先向上游创建
// 远端任务（创建失败不自动重试，重复提交会重复计费），再按指数退避轮询进度，
// 上游完成后立刻下载成片、按容器头校验（mp4/webm，上限 200 MiB）、经文件模块
// 登记成 purpose=video 的文件存进对象存储；用户可查进度、拿预签名视频地址、
// 取消、浏览与删除历史。
// 视频又慢又贵（Seedance 2.5 一段 5 秒 720p 约 6 分钟、约 3 MB），保护比
// 生图更严：每用户同时只有 1 个在途任务、每日 10 个、60 秒内同一提示词的
// 重复提交直接返回已有任务。用量由媒体网关的观察者在创建远端任务成功时
// 按「视频秒数」上报。
package videogen

import (
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 任务状态的取值，与迁移 000039 的 CHECK 约束一致。视频是异步轮询执行，
// 状态比生图多两段：submitted（已拿到上游任务号、上游还在排队）与
// timeout（提交上游后 30 分钟未完成）。
const (
	StatusQueued    = "queued"    // 排队中（提交后尚未被周期任务领取）
	StatusSubmitted = "submitted" // 已提交上游（拿到远端任务号，上游排队中）
	StatusRunning   = "running"   // 生成中（上游报告进行中）
	StatusSucceeded = "succeeded" // 成功
	StatusFailed    = "failed"    // 失败（终态；创建远端任务失败与轮询连续失败 5 次都不重试）
	StatusCanceled  = "canceled"  // 已取消（终态）
	StatusTimeout   = "timeout"   // 超时（终态；提交上游后 30 分钟未完成）
)

// terminalStatuses 是终态集合，删除与取消路径按它分流。
var terminalStatuses = map[string]struct{}{
	StatusSucceeded: {},
	StatusFailed:    {},
	StatusCanceled:  {},
	StatusTimeout:   {},
}

// activeStatuses 是在途状态集合（并发上限、取消与去重的口径）。
var activeStatuses = []string{StatusQueued, StatusSubmitted, StatusRunning}

// 参数默认值与上限。
const (
	// promptMaxRunes 提示词长度上限（按字符数；下限 1 由 binding required 保证）。
	promptMaxRunes = 2000
	// maxModelLen 与表列 model VARCHAR(128) 一致。
	maxModelLen = 128
	// maxSeconds 是 seconds 的本地范围校验上限：合法取值以渠道模型的能力为准，
	// 渠道元数据里没有秒数清单，这里只挡明显越界的值（1-120），上游不认的
	// 具体取值会随轮询失败进 error_message。
	defaultSeconds = 5
	minSeconds     = 1
	maxSeconds     = 120
	// maxSizeLen 与表列 size VARCHAR(32) 一致（站点自定义取值，如 720p）。
	defaultSize = "720p"
	maxSizeLen  = 32
	// MaxVideoBytes 是对成片做容器头校验时的大小上限（任务口径 200 MiB；
	// 文件模块 video 用途自身的入库上限与它一致，超限时由它拒绝并失败）。
	MaxVideoBytes = 200 << 20
	// generatedFilePrefix 生成视频入库的文件名前缀，便于用户在文件列表辨认。
	generatedFilePrefix = "generated_"
)

// 保护与节奏常量（视频贵且慢，比生图更严）。
const (
	// maxActiveJobsPerUser 每用户同时在途（queued+submitted+running）的任务
	// 上限：视频按段计费且一段要跑几分钟，排队堆积会放大费用风险，只允许 1 个。
	maxActiveJobsPerUser = 1
	// dailyLimitPerUser 每用户每天（UTC+8 日界）提交的任务数上限。
	dailyLimitPerUser = 10
	// dedupWindow 同一用户同一提示词的重复提交窗口：窗口内的重复提交直接
	// 返回已有任务而不是新建（避免等待期间手滑重复计费）。
	dedupWindow = 60 * time.Second
	// submitBatchSize 单轮向上游提交的任务数上限——全局同时向上游提交的
	// 任务数由它限制（防止中转站被同一实例打爆）。
	submitBatchSize = 2
	// pollBatchSize 单轮轮询的任务数上限。
	pollBatchSize = 4
	// createTimeout 单次创建远端任务的上限（含首帧上传；实测创建即返回排队态）。
	createTimeout = 2 * time.Minute
	// pollTimeout 单次「查进度 +（完成时）下载存储」的上限：上游地址有时效，
	// 下载与存储必须与查进度在同一轮里完成。
	pollTimeout = 3 * time.Minute
	// pollInterval 轮询的基础间隔；失败按它指数退避。
	pollInterval = 15 * time.Second
	// maxPollFailures 连续轮询失败上限：满 5 次置 failed（不重试整个任务，
	// 只对下一次轮询退避）。
	maxPollFailures = 5
	// runTimeout 提交上游后多久未完成判为 timeout。
	runTimeout = 30 * time.Minute
	// queueTimeout 排队多久未被领取判为失败（「排队超时」）。
	queueTimeout = 10 * time.Minute
	// refFetchTimeout 首帧图经预签名地址回源下载的超时。
	refFetchTimeout = 30 * time.Second
)

// timeoutMessage 是生成超时写入 error_message 的固定文案；queueTimeoutMessage
// 是排队超时的固定文案。
const (
	timeoutMessage      = "生成超时，已停止等待上游结果"
	queueTimeoutMessage = "排队超时：任务长时间未被处理，请稍后重试"
)

// 业务错误，号段 14400-14499（编排者分配）。并发与每日上限用模块自己的
// 业务码（不用通用限流 10006）：客户端要区分「等当前任务」与「等明天」。
var (
	errInvalidRequest = errs.New(14400, http.StatusUnprocessableEntity, "请求参数不合法")
	// ErrNoVideoChannel 提交时用户没有带视频生成能力的渠道。
	ErrNoVideoChannel = errs.New(14401, http.StatusUnprocessableEntity,
		"当前没有可用的生视频渠道，请先在服务渠道里配置一个带「视频生成」能力的渠道")
	// ErrConcurrentLimit 每用户同时只允许 1 个在途任务，超出拒绝。
	ErrConcurrentLimit = errs.New(14402, http.StatusTooManyRequests,
		"同时进行的生视频任务已达上限，请等待当前任务完成后再提交")
	// ErrDailyLimit 每用户每天最多 10 个，超出拒绝。
	ErrDailyLimit = errs.New(14403, http.StatusTooManyRequests,
		"今天的生视频任务已达上限（10 个），请明天再试")
	// ErrInvalidProvider 提交时指定的服务渠道不可用：不存在、不属于当前用户、
	// 已停用或不具备视频生成能力。统一说明不区分原因，避免拿 ID 探测他人
	// 渠道的存在性。
	ErrInvalidProvider = errs.New(14404, http.StatusUnprocessableEntity,
		"指定的服务渠道不存在、不属于当前用户、已停用或不具备视频生成能力")
	// errModelNotInChannel 是带 model 提交但模型不属于解析出的渠道（同一
	// 业务码 14404，对外说明换成模型口径；WithUserMsg 返回副本不污染哨兵）。
	errModelNotInChannel = ErrInvalidProvider.WithUserMsg(
		"模型不属于该渠道，请改用渠道模型清单里带「视频生成」能力的模型")
	// ErrJobNotFound 查询、取消或删除别人的（或不存在的）任务时返回，
	// 两者不区分。
	ErrJobNotFound = errs.New(14405, http.StatusNotFound, "生视频任务不存在")
	// ErrConversationScope 是对话发起的生视频任务（带 conversation_id/
	// message_id）的归属拒绝：会话不是本人的，或消息不是该会话里的助手消息。
	ErrConversationScope = errs.New(14406, http.StatusUnprocessableEntity,
		"会话不存在、不属于当前用户，或该消息不是助手消息")
	// ErrNotCancelable 对终态任务调用取消时返回。
	ErrNotCancelable = errs.New(14407, http.StatusConflict, "任务已结束，无法取消")
)

// VideoJob 是 video_jobs 表的行模型（迁移 000039）。
type VideoJob struct {
	ID               string  `gorm:"column:id;type:uuid"`
	UserID           string  `gorm:"column:user_id;type:uuid"`
	Status           string  `gorm:"column:status"`
	Prompt           string  `gorm:"column:prompt"`
	Model            string  `gorm:"column:model"`
	Seconds          int     `gorm:"column:seconds"`
	Size             string  `gorm:"column:size"`
	FirstFrameFileID *string `gorm:"column:first_frame_file_id;type:uuid"`
	VideoFileID      *string `gorm:"column:video_file_id;type:uuid"`
	// ConversationID / MessageID 是对话发起时的归属（独立提交为 nil）：
	// 两者同给或同不给，归属与角色校验在提交时完成
	ConversationID *string `gorm:"column:conversation_id;type:uuid"`
	MessageID      *string `gorm:"column:message_id;type:uuid"`
	// ProviderID 是提交时解析并保存的服务渠道：执行时按它取渠道而不是再按
	// 用户解析，渠道变更不影响在途任务
	ProviderID *string `gorm:"column:provider_id;type:uuid"`
	// RemoteJobID 是上游远端任务号；RemoteStatus 原样保留上游状态（本地不
	// 解读未知取值，便于联调排障）
	RemoteJobID  *string    `gorm:"column:remote_job_id"`
	RemoteStatus *string    `gorm:"column:remote_status"`
	Progress     *int       `gorm:"column:progress"`
	ErrorMessage *string    `gorm:"column:error_message"`
	DurationMS   *int64     `gorm:"column:duration_ms"`
	NextPollAt   *time.Time `gorm:"column:next_poll_at"`
	PollFailures int        `gorm:"column:poll_failures"`
	SubmittedAt  *time.Time `gorm:"column:submitted_at"`
	CreatedAt    time.Time  `gorm:"column:created_at"`
	UpdatedAt    time.Time  `gorm:"column:updated_at"`
	CompletedAt  *time.Time `gorm:"column:completed_at"`
}

// TableName 绑定表名。
func (VideoJob) TableName() string { return "video_jobs" }

// VideoJobDTO 对应契约 VideoJob：video_url 每次请求时现生成预签名地址。
// expires_at / expired 是成片文件的 7 天保留期信息：文件已过期时 video_url
// 与 expires_at 为 null、expired 为 true（对话里的视频只保留 7 天）。
type VideoJobDTO struct {
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	ConversationID *string    `json:"conversation_id"`
	MessageID      *string    `json:"message_id"`
	Prompt         string     `json:"prompt"`
	Model          string     `json:"model"`
	Seconds        int        `json:"seconds"`
	Size           string     `json:"size"`
	HasFirstFrame  bool       `json:"has_first_frame"`
	Progress       *int       `json:"progress"`
	RemoteStatus   *string    `json:"remote_status"`
	ErrorMessage   *string    `json:"error_message"`
	VideoURL       *string    `json:"video_url"`
	VideoFileID    *string    `json:"video_file_id"`
	ExpiresAt      *time.Time `json:"expires_at"`
	Expired        bool       `json:"expired"`
	DurationMS     *int64     `json:"duration_ms"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	CompletedAt    *time.Time `json:"completed_at"`
}

// PresignedFile 是 FileStore.Presign 的返回形状：地址之外带文件的预计
// 过期时刻（任务视图要把它透出给客户端）。文件已过期时 Presign 返回
// HTTP 410 的业务错误，不签名。
type PresignedFile struct {
	URL       string
	ExpiresAt *time.Time
}

// SubmitResult 是提交的结果：重复提交命中 60 秒去重时 Created 为 false，
// Job 是已有的在途任务（HTTP 层按它返回 200 而不是 201）。
type SubmitResult struct {
	Job     VideoJobDTO
	Created bool
}

// VideoGenerateRequest 对应契约 VideoGenerateRequest。ProviderID 省略时按
// 「默认渠道，否则最新的一个启用的」解析；model 省略时取解析出的渠道里排在
// 第一位的生视频模型；seconds 省略取 5；size 省略取 720p。
// ConversationID/MessageID 从对话里触发时由对话运行时填（必须成对出现，
// 归属与角色在提交时校验）；独立生视频页提交时两者都不传。
type VideoGenerateRequest struct {
	Prompt           string `json:"prompt" binding:"required,max=2000"`
	ProviderID       string `json:"provider_id" binding:"omitempty,uuid"`
	Model            string `json:"model" binding:"omitempty,max=128"`
	Seconds          int    `json:"seconds" binding:"omitempty,min=1,max=120"`
	Size             string `json:"size" binding:"omitempty,max=32"`
	FirstFrameFileID string `json:"first_frame_file_id" binding:"omitempty,uuid"`
	ConversationID   string `json:"conversation_id" binding:"omitempty,uuid"`
	MessageID        string `json:"message_id" binding:"omitempty,uuid"`
}

// Channel 是解析后的生视频渠道（含解密后的密钥），由跨模块网关产出；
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

// capVideoGeneration 与 providers.CapVideoGeneration 同值：模块不导入渠道
// 包的具体类型，能力名按字符串约定对齐。
const capVideoGeneration = "video_generation"

// FirstVideoModel 返回渠道里第一个带视频生成能力的模型 ID，没有则返回空串。
func (c *Channel) FirstVideoModel() string {
	for _, m := range c.Models {
		for _, cap := range m.Capabilities {
			if cap == capVideoGeneration {
				return m.ID
			}
		}
	}
	return ""
}

// HasVideoModel 判断模型 ID 是否在渠道模型清单里且具备视频生成能力：
// 显式指定 model 的提交用它校验模型归属（不在清单里或没有生视频能力都算
// 「模型不属于该渠道」）。
func (c *Channel) HasVideoModel(modelID string) bool {
	for _, m := range c.Models {
		if m.ID != modelID {
			continue
		}
		for _, cap := range m.Capabilities {
			if cap == capVideoGeneration {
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

// isActiveStatus 判断状态是否在途。
func isActiveStatus(status string) bool {
	for _, v := range activeStatuses {
		if v == status {
			return true
		}
	}
	return false
}

// isValidStatus 判断状态过滤参数是否合法。
func isValidStatus(s string) bool {
	for _, v := range activeStatuses {
		if v == s {
			return true
		}
	}
	return isTerminalStatus(s)
}

// dayStartOf 取 now 所在自然日（UTC+8，与记账模块同一日界约定）的零点。
func dayStartOf(now time.Time) time.Time {
	loc := time.FixedZone("UTC+8", 8*3600)
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}
