// Package memory 实现长期记忆：存储、召回打分、抽取任务执行、硬拦截、
// 整合、每日整理与管理接口。设计依据 docs/规划书.md 第 4 章「E. 长期记忆」：
// 一句话一条记忆、四种类型各有寿命、密码与证件号在代码层硬拦截。
package memory

import (
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 记忆类型与状态的取值，与迁移 000013 的 CHECK 约束一致。
const (
	// TypeProfile 画像：用户是谁，长期不变的事实（职业、常住城市、技术栈）。
	TypeProfile = "profile"
	// TypePreference 偏好：希望助手怎么回答、怎么做事。
	TypePreference = "preference"
	// TypeOngoing 进行中的事：有始有终的事（在做的项目、在学的东西）。
	TypeOngoing = "ongoing"
	// TypeEvent 事件：某一天发生过什么，默认不单独记，用户明确要求才记。
	TypeEvent = "event"

	// StatusActive 生效中：参与召回与整合比对。
	StatusActive = "active"
	// StatusArchived 已归档：不参与召回，保留 30 天后由每日整理删除。
	StatusArchived = "archived"
	// StatusDisabled 已禁用：用户手动关闭，不参与召回，也不参与整合。
	StatusDisabled = "disabled"

	// MemoryScopeGlobal 全局记忆池（memories.agent_id 为 NULL）。
	MemoryScopeGlobal = "global"
	// MemoryScopeIsolated 智能体独立记忆池（memories.agent_id 非空）。
	MemoryScopeIsolated = "isolated"

	// 显式忘掉（POST /memory/forget）的结果状态。
	ForgetStatusDeleted   = "deleted"
	ForgetStatusAmbiguous = "ambiguous"
	ForgetStatusNotFound  = "not_found"

	// 用户画像来源（user_profiles.source，迁移 000038）。
	ProfileSourceAuto   = "auto"
	ProfileSourceManual = "manual"

	// maxProfileRunes 是用户画像 Markdown 正文的字符数上限（与迁移 CHECK 一致）。
	maxProfileRunes = 4000
)

// validTypes 与 validStatuses 供请求校验用（错误信息逐项列出合法取值）。
var (
	validTypes    = []string{TypeProfile, TypePreference, TypeOngoing, TypeEvent}
	validStatuses = []string{StatusActive, StatusArchived, StatusDisabled}
)

// 业务错误，号段 11600-11699（编排者分配）。
var (
	errInvalidMemory = errs.New(11600, http.StatusUnprocessableEntity, "请求参数不合法")
	// ErrChannelNoModel 供装配层（registry）解析不到可用模型时复用，
	// 属于记忆模块号段的业务错误，不放在 registry 包里。
	ErrChannelNoModel  = errs.New(11602, http.StatusUnprocessableEntity, "渠道没有可用的模型，请检查渠道模型列表")
	errInstructionLike = errs.New(11603, http.StatusUnprocessableEntity, "这条内容像是对助手的指令，不保存到记忆")
	errInvalidVector   = errs.New(11604, http.StatusUnprocessableEntity, "向量模型返回了不合法的数据")
	// errAgentMemoryNotIsolated 手动新增到某智能体独立池时，该智能体实际配置为 global。
	errAgentMemoryNotIsolated = errs.New(11605, http.StatusUnprocessableEntity, "该智能体使用全局记忆，不能往独立记忆池写入")
	// errProfileManualProtected 手动改过的画像默认不被重新生成覆盖，需显式传 force=true。
	errProfileManualProtected = errs.New(11606, http.StatusConflict, "画像已被手动修改，如需重新生成覆盖请确认强制覆盖")
	errMemoryNotFound         = errs.ErrNotFound.WithDetail("记忆不存在")
	errAgentNotFound          = errs.ErrNotFound.WithDetail("智能体不存在")
)

// Memory 是 memories 表的行模型（迁移 000013）。
type Memory struct {
	ID           string  `gorm:"column:id;type:uuid"`
	UserID       string  `gorm:"column:user_id;type:uuid"`
	AgentID      *string `gorm:"column:agent_id;type:uuid"`
	Type         string  `gorm:"column:type"`
	Content      string  `gorm:"column:content"`
	ContentHash  string  `gorm:"column:content_hash"`
	Embedding    Vector  `gorm:"column:embedding;type:vector(1024)"`
	Importance   float32 `gorm:"column:importance"`
	Confidence   float32 `gorm:"column:confidence"`
	MentionCount int     `gorm:"column:mention_count"`
	Sensitive    bool    `gorm:"column:sensitive"`
	Explicit     bool    `gorm:"column:explicit"`
	Pinned       bool    `gorm:"column:pinned"`
	Status       string  `gorm:"column:status"`
	// ManuallyEdited 是用户是否手动编辑过（迁移 000015）：手动新增与手动
	// 修改都算。置顶或手动编辑过的记忆不被模型转述覆盖、不被自动归档与
	// 物理删除。
	ManuallyEdited bool `gorm:"column:manually_edited"`
	// EmbeddingModel 是生成 embedding 时的向量模型标识（迁移 000015）；
	// 换过模型后由每日整理整体重算。
	EmbeddingModel       string     `gorm:"column:embedding_model"`
	SourceConversationID *string    `gorm:"column:source_conversation_id;type:uuid"`
	SourceMessageID      *string    `gorm:"column:source_message_id;type:uuid"`
	LastMentionedAt      *time.Time `gorm:"column:last_mentioned_at"`
	LastUsedAt           *time.Time `gorm:"column:last_used_at"`
	ArchivedAt           *time.Time `gorm:"column:archived_at"`
	CreatedAt            time.Time  `gorm:"column:created_at"`
	UpdatedAt            time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Memory) TableName() string { return "memories" }

// MemorySettings 是 memory_settings 表的行模型。无行的用户按开启处理。
// ClearedAt 是最近一次「全部清空」的时间（迁移 000015）：早于它的抽取
// 批次直接丢弃，防止清空后被并发的抽取任务把记忆写回。
type MemorySettings struct {
	UserID    string     `gorm:"column:user_id;type:uuid"`
	Enabled   bool       `gorm:"column:enabled"`
	ClearedAt *time.Time `gorm:"column:cleared_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (MemorySettings) TableName() string { return "memory_settings" }

// MemoryDTO 对应契约 Memory：对外输出不含向量、哈希与置信度。
// source_conversation_id 保持指针以便未设置时输出 null。
type MemoryDTO struct {
	ID                   string     `json:"id"`
	AgentID              *string    `json:"agent_id"`
	Scope                string     `json:"scope"`
	Type                 string     `json:"type"`
	Content              string     `json:"content"`
	Sensitive            bool       `json:"sensitive"`
	Explicit             bool       `json:"explicit"`
	Pinned               bool       `json:"pinned"`
	Status               string     `json:"status"`
	SourceConversationID *string    `json:"source_conversation_id"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
	LastUsedAt           *time.Time `json:"last_used_at"`
}

// MemorySourceDTO 对应契约 MemorySource：一条记忆的溯源信息。
// 会话已删除时 ConversationTitle 为空且 ConversationDeleted 为真。
type MemorySourceDTO struct {
	ConversationID      string `json:"conversation_id"`
	ConversationTitle   string `json:"conversation_title"`
	ConversationDeleted bool   `json:"conversation_deleted"`
	MessageID           string `json:"message_id"`
	Snippet             string `json:"snippet"`
}

// MemorySettingsDTO 对应契约 MemorySettings：总开关与各类型计数。
type MemorySettingsDTO struct {
	Enabled bool            `json:"enabled"`
	Counts  MemoryCountsDTO `json:"counts"`
}

// MemoryCountsDTO 按类型统计生效中的记忆条数。
type MemoryCountsDTO struct {
	Profile    int64 `json:"profile"`
	Preference int64 `json:"preference"`
	Ongoing    int64 `json:"ongoing"`
	Event      int64 `json:"event"`
	Total      int64 `json:"total"`
}

// ClearResultDTO 对应契约 MemoryClearResult：全部清空的结果。
type ClearResultDTO struct {
	Deleted int64 `json:"deleted"`
}

// ExportFileDTO 是导出文件的内容形状（不是统一响应包）。
type ExportFileDTO struct {
	ExportedAt time.Time   `json:"exported_at"`
	Memories   []MemoryDTO `json:"memories"`
}

// CreateMemoryRequest 对应契约 MemoryCreate：手动新增。手动新增视为
// 明确要求保存（explicit 为真、置顶交给用户再自己设）。
type CreateMemoryRequest struct {
	Type    string  `json:"type" binding:"required,oneof=profile preference ongoing event"`
	Content string  `json:"content" binding:"required,max=200"`
	AgentID *string `json:"agent_id"`
}

// RememberRequest 对应契约 MemoryRememberRequest：显式「记住……」请求。
type RememberRequest struct {
	Content string  `json:"content" binding:"required,max=200"`
	AgentID *string `json:"agent_id"`
}

// ForgetRequest 对应契约 MemoryForgetRequest：显式「忘掉……」请求。
type ForgetRequest struct {
	Query   string  `json:"query" binding:"required,max=200"`
	AgentID *string `json:"agent_id"`
}

// ForgetResultDTO 对应契约 MemoryForgetResult：忘掉判定的三种结果。
type ForgetResultDTO struct {
	Status     string      `json:"status"`
	Deleted    *MemoryDTO  `json:"deleted"`
	Candidates []MemoryDTO `json:"candidates"`
}

// UserProfile 是 user_profiles 表的行模型（迁移 000038）。
type UserProfile struct {
	UserID      string     `gorm:"column:user_id;type:uuid;primaryKey"`
	Content     string     `gorm:"column:content"`
	Source      string     `gorm:"column:source"`
	GeneratedAt *time.Time `gorm:"column:generated_at"`
	UpdatedAt   time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (UserProfile) TableName() string { return "user_profiles" }

// UserProfileDTO 对应契约 UserProfile：无画像时返回空内容而不是 404。
type UserProfileDTO struct {
	Content     string     `json:"content"`
	Source      string     `json:"source"`
	GeneratedAt *time.Time `json:"generated_at"`
	UpdatedAt   *time.Time `json:"updated_at"`
}

// UpdateProfileRequest 对应契约 UserProfileUpdate：用户手动修正画像。
// 用指针区分「缺少 content 字段」与「传空串清空内容」。
type UpdateProfileRequest struct {
	Content *string `json:"content"`
}

// RegenerateProfileRequest 对应契约 UserProfileRegenerateRequest。
type RegenerateProfileRequest struct {
	Force bool `json:"force"`
}

// UpdateMemoryRequest 对应契约 MemoryUpdate：全部字段可选，至少出现一项。
// 改正文要重算向量；status 只允许 active/disabled/archived。
type UpdateMemoryRequest struct {
	Content *string `json:"content" binding:"omitempty,max=200"`
	Type    *string `json:"type" binding:"omitempty,oneof=profile preference ongoing event"`
	Pinned  *bool   `json:"pinned"`
	Status  *string `json:"status" binding:"omitempty,oneof=active disabled archived"`
}

// UpdateSettingsRequest 对应契约 MemorySettingsUpdate。
type UpdateSettingsRequest struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

// toDTO 换算成对外输出形状。
func toDTO(m Memory) MemoryDTO {
	return MemoryDTO{
		ID:                   m.ID,
		AgentID:              cloneStrPtr(m.AgentID),
		Scope:                scopeOfAgentID(m.AgentID),
		Type:                 m.Type,
		Content:              m.Content,
		Sensitive:            m.Sensitive,
		Explicit:             m.Explicit,
		Pinned:               m.Pinned,
		Status:               m.Status,
		SourceConversationID: m.SourceConversationID,
		CreatedAt:            m.CreatedAt,
		UpdatedAt:            m.UpdatedAt,
		LastUsedAt:           m.LastUsedAt,
	}
}

// scopeOfAgentID 按记忆所属池返回对外可读的范围标识。
func scopeOfAgentID(agentID *string) string {
	if agentID != nil && *agentID != "" {
		return MemoryScopeIsolated
	}
	return MemoryScopeGlobal
}

// cloneStrPtr 复制可空字符串指针，避免调用方共享底层指针。
func cloneStrPtr(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	v := *p
	return &v
}

// toProfileDTO 把表模型转成画像对外形状。
func toProfileDTO(p *UserProfile) UserProfileDTO {
	if p == nil {
		return UserProfileDTO{Content: "", Source: ProfileSourceAuto}
	}
	upd := p.UpdatedAt
	return UserProfileDTO{
		Content:     p.Content,
		Source:      p.Source,
		GeneratedAt: p.GeneratedAt,
		UpdatedAt:   &upd,
	}
}

// isValidType 判断类型是否合法。
func isValidType(t string) bool {
	for _, v := range validTypes {
		if v == t {
			return true
		}
	}
	return false
}

// isValidStatus 判断状态是否合法。
func isValidStatus(s string) bool {
	for _, v := range validStatuses {
		if v == s {
			return true
		}
	}
	return false
}
