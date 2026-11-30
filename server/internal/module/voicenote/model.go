// Package voicenote 提供口述速记模块：用户口述的若干段音频按顺序转写
// 拼成一篇速记，保存原录音供回听；支持搜索、打标签、修正文字，以及把
// 速记交给助手润色或总结（V1/V2/V3 的后端）。表结构见迁移 000023_voice_notes。
//
// 转写与润色都由 Worker 的周期任务驱动（见 RunPass），领取用条件更新，
// 多实例安全；跨模块的文件读取、语音识别与对话只经本包声明的窄接口。
package voicenote

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 速记状态与润色状态的取值（与迁移的检查约束一致）。
const (
	// 速记状态：转写生命周期。
	StatusPending      = "pending"      // 待转写
	StatusTranscribing = "transcribing" // 转写中（已被周期任务领取）
	StatusReady        = "ready"        // 就绪（全部段转写完成）
	StatusFailed       = "failed"       // 失败（有待处理的用户动作：重试）

	// 润色状态。
	RefineNone       = "none"       // 未请求润色
	RefinePending    = "pending"    // 待处理
	RefineProcessing = "processing" // 处理中（已被周期任务领取）
	RefineReady      = "ready"      // 完成
	RefineFailed     = "failed"     // 失败

	// 段状态。
	SegmentPending = "pending" // 待转写
	SegmentDone    = "done"    // 完成
	SegmentFailed  = "failed"  // 失败
)

// 业务约束（任务简报的接口规格）。
const (
	maxSegments         = 20   // 一篇速记最多 20 段
	minSegments         = 1    // 至少 1 段
	maxTitleRunes       = 200  // 标题上限（字符）
	maxTextRunes        = 1e5  // 用户修正后的转写全文上限（10 万字）
	maxTextNoteRunes    = 4000 // 文字速记正文的长度上限（对话里粘贴的文字）
	maxTagRunes         = 30   // 单个标签上限（字符）
	maxTags             = 20   // 标签个数上限
	maxInstructionRunes = 500  // 润色指令上限（字符）
)

// 速记的文字来源（与迁移 000053 的检查约束一致）。
const (
	SourceAudio = "audio" // 录音转写（默认，000023 以来的唯一来源）
	SourceText  = "text"  // 直接粘贴的文字（无录音段，创建即就绪）
)

// 默认润色指令：用户调 refine 不带 instruction 时使用。
const defaultRefineInstruction = "润色并整理成条理清晰的笔记，保留原意，不添加原文没有的内容"

// MaxSegmentAudioBytes 是单段音频交给识别网关的字节防线：识别接口上限
// 8 MiB（16 kHz、16 位、单声道的 120 秒 WAV 约 3.7 MiB，正常上传到不了）。
const MaxSegmentAudioBytes = 8 << 20

// 业务错误：133xx 号段（本模块专用）。
var (
	// ErrInvalidNote 创建/修改速记的参数不合法（422）。
	ErrInvalidNote = errs.New(13301, http.StatusUnprocessableEntity, "请求参数不合法")
	// ErrNoteNotFound 速记不存在或不属于当前用户（404，越权与不存在同响应）。
	ErrNoteNotFound = errs.New(13302, http.StatusNotFound, "速记不存在")
	// ErrNoteState 当前状态不允许该操作（409，如在非失败状态重试、未就绪时润色）。
	ErrNoteState = errs.New(13303, http.StatusConflict, "速记当前状态不允许该操作")
	// ErrNoASRChannel 用户没有配置带语音识别能力的渠道（转写时失败落库的原因）。
	ErrNoASRChannel = errs.New(13304, http.StatusUnprocessableEntity,
		"还没有配置带语音识别能力的渠道，请先在设置里添加具备语音识别（ASR）能力的渠道")
	// ErrAudioDownload 音频内容下载失败（转写路径；只影响段级错误信息）。
	ErrAudioDownload = errs.New(13305, http.StatusInternalServerError, "音频下载失败，请稍后重试")
	// ErrNoChatModel 渠道下没有具备对话能力的模型（润色与纪要生成路径）。
	ErrNoChatModel = errs.New(13306, http.StatusUnprocessableEntity, "渠道下没有具备对话能力的模型，请检查渠道的模型列表")
	// ErrInvalidTextNote 文字速记的正文不合法（空或超 4000 字）（422/13307）。
	ErrInvalidTextNote = errs.New(13307, http.StatusUnprocessableEntity, "文字速记的正文不能为空，且不能超过 4000 字")
)

// VoiceNote 对应迁移 000023 的 voice_notes 表。主键由应用层生成（uuid v7）。
type VoiceNote struct {
	ID     string `gorm:"column:id"`
	UserID string `gorm:"column:user_id"`
	Title  string `gorm:"column:title"`
	Status string `gorm:"column:status"`
	// Source 是文字来源（audio 录音转写 / text 直接粘贴的文字，迁移 000053）。
	Source string `gorm:"column:source"`
	// SourceConversationID 是记下该速记的会话（对话里创建时记录，可空）。
	SourceConversationID *string `gorm:"column:source_conversation_id"`
	ErrorMessage         *string `gorm:"column:error_message"`
	SegmentCount         int     `gorm:"column:segment_count"`
	DurationMS           int64   `gorm:"column:duration_ms"`
	Text                 string  `gorm:"column:text"`
	RefinedText          *string `gorm:"column:refined_text"`
	RefineStatus         string  `gorm:"column:refine_status"`
	RefineInstruction    *string `gorm:"column:refine_instruction"`
	RefineError          *string `gorm:"column:refine_error"`
	RefineAttempts       int     `gorm:"column:refine_attempts"`
	Tags                 TagList `gorm:"column:tags"`
	// HasMinutes 是否已有会议纪要（S17）：只读投影列，查询用 EXISTS 子查询
	// 现算（voice_note_minutes 与本表无外键），写路径一律忽略该字段。
	HasMinutes      bool       `gorm:"column:has_minutes;->"`
	ClaimedAt       *time.Time `gorm:"column:claimed_at"`
	RefineClaimedAt *time.Time `gorm:"column:refine_claimed_at"`
	TranscribedAt   *time.Time `gorm:"column:transcribed_at"`
	CreatedAt       time.Time  `gorm:"column:created_at"`
	UpdatedAt       time.Time  `gorm:"column:updated_at"`
}

// TableName 供 GORM 定位表。
func (VoiceNote) TableName() string { return "voice_notes" }

// VoiceNoteSegment 对应迁移 000023 的 voice_note_segments 表。
type VoiceNoteSegment struct {
	ID           string    `gorm:"column:id"`
	VoiceNoteID  string    `gorm:"column:voice_note_id"`
	UserID       string    `gorm:"column:user_id"`
	Position     int       `gorm:"column:position"`
	FileID       string    `gorm:"column:file_id"`
	DurationMS   int64     `gorm:"column:duration_ms"`
	Status       string    `gorm:"column:status"`
	Text         string    `gorm:"column:text"`
	ErrorMessage *string   `gorm:"column:error_message"`
	CreatedAt    time.Time `gorm:"column:created_at"`
}

// TableName 供 GORM 定位表。
func (VoiceNoteSegment) TableName() string { return "voice_note_segments" }

// TagList 是 jsonb 字符串数组列的值类型（写库为 JSON 数组，读库逐元素解析）。
type TagList []string

// Value 实现 driver.Valuer。
func (t TagList) Value() (driver.Value, error) {
	if t == nil {
		t = TagList{}
	}
	b, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner：非数组的脏数据按空数组处理（列约束已挡住正常路径）。
func (t *TagList) Scan(v any) error {
	if v == nil {
		*t = TagList{}
		return nil
	}
	var raw []byte
	switch val := v.(type) {
	case []byte:
		raw = val
	case string:
		raw = []byte(val)
	default:
		return fmt.Errorf("tags 列类型不支持: %T", v)
	}
	var out TagList
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	*t = out
	return nil
}

// NoteDTO 是对外数据对象，字段与契约 VoiceNote schema 一致。
// audio_urls 按段顺序给出预签名回听地址，生成失败的段为 null。
type NoteDTO struct {
	ID                string     `json:"id"`
	Title             string     `json:"title"`
	Status            string     `json:"status"`
	Source            string     `json:"source"`
	ErrorMessage      *string    `json:"error_message"`
	SegmentCount      int        `json:"segment_count"`
	DurationMS        int64      `json:"duration_ms"`
	Text              string     `json:"text"`
	RefinedText       *string    `json:"refined_text"`
	RefineStatus      string     `json:"refine_status"`
	RefineInstruction *string    `json:"refine_instruction"`
	Tags              []string   `json:"tags"`
	HasMinutes        bool       `json:"has_minutes"`
	AudioURLs         []*string  `json:"audio_urls"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	TranscribedAt     *time.Time `json:"transcribed_at"`
}

// CreateRequest 是 POST /voice-notes 的请求体。
type CreateRequest struct {
	Segments []CreateSegment `json:"segments" binding:"required"`
	Title    *string         `json:"title"`
	Tags     []string        `json:"tags"`
}

// TextNoteCreateRequest 是 POST /voice-notes/from-text 的请求体：一段文字
// 直接存成速记（无录音段，创建即就绪）。text 不带 required：缺失与空白
// 一律走服务层的 13307（与契约的「空白或超 4000 字都是 13307」同口径）。
type TextNoteCreateRequest struct {
	Title *string  `json:"title"`
	Text  string   `json:"text"`
	Tags  []string `json:"tags"`
}

// TextNoteInput 是创建文字速记的归一入参（HTTP 与对话工具共用）：
// SourceConversationID 是记下这条速记的会话（对话工具带，HTTP 为空）。
type TextNoteInput struct {
	Title                string
	Text                 string
	Tags                 []string
	SourceConversationID string
}

// CreateSegment 是创建请求里的一段录音。
type CreateSegment struct {
	FileID     string `json:"file_id" binding:"required"`
	DurationMS int64  `json:"duration_ms"`
}

// UpdateRequest 是 PATCH /voice-notes/{noteId} 的请求体，至少一项。
type UpdateRequest struct {
	Title *string  `json:"title"`
	Text  *string  `json:"text"`
	Tags  []string `json:"tags"`
}

// RefineRequest 是 POST /voice-notes/{noteId}/refine 的请求体。
type RefineRequest struct {
	Instruction *string `json:"instruction"`
}
