// Package note 提供笔记收藏模块（I2）：用户把对话里的回答或片段存成
// 笔记，打标签，之后按标签 / 关键词查找。从消息收藏时保留来源
// （会话 ID 与消息 ID）供客户端跳回原对话。表结构见迁移 000042_notes。
//
// 本模块只拥有 notes 一张表；跨模块只通过窄接口读取对话消息（见
// ConversationSource，实现由装配层适配），不直接访问对方 repo。
// Get 是给后续模块按 ID 取笔记内容的导出入口。
package note

import (
	"database/sql/driver"
	"net/http"
	"time"

	"github.com/lib/pq"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务约束（任务简报的接口规格）。
const (
	maxTitleRunes         = 200    // 标题上限（按字符数，即 rune 数）
	maxContentRunes       = 100000 // 正文上限（字符）
	maxExcerptRunes       = 2000   // 从源消息截取片段的上限（字符）
	maxTagsPerNote        = 10     // 每条笔记的标签个数上限
	maxTagRunes           = 20     // 单个标签的字数上限
	maxNotesPerUser       = 2000   // 每个用户的笔记总数上限
	maxQRunes             = 100    // 列表搜索关键词上限（字符）
	titleFromContentRunes = 40     // 未给标题时取正文前多少字
	defaultSearchLimit    = 20     // 全局搜索每类条数上限的默认值
	maxQueryRunes         = 200    // 全局搜索查询词上限（与 search 模块一致）
)

// 业务错误：150xx 号段（本模块专用）。资源不存在统一走通用 404
// （会话 / 消息归属校验对不上也按 404，不区分原因、不泄露存在性）。
var (
	// ErrInvalidNote 参数不合法（422）：标题/正文缺失或超长、标签个数
	// 超限或空白或超长、excerpt 空白或超长、ID 形状不对等。
	ErrInvalidNote = errs.New(15000, http.StatusUnprocessableEntity, "请求参数不合法")
	// ErrNoteLimit 笔记数量达到每用户上限（422）。
	ErrNoteLimit = errs.New(15001, http.StatusUnprocessableEntity,
		"笔记数量已达上限（2000 条），请先删除一些再试")
	// ErrSourceInvalid 源消息不合法（422）：源消息正文为空、excerpt
	// 不是该消息正文的子串等（归属对不上不走这里，走通用 404）。
	ErrSourceInvalid = errs.New(15002, http.StatusUnprocessableEntity, "源消息不合法")
)

// Note 对应迁移 000042 的 notes 表。主键由应用层生成（uuid v7）；
// tags 列是 text[]，经 TagList 做数组字面量与参数的互转。
type Note struct {
	ID                   string    `gorm:"column:id"`
	UserID               string    `gorm:"column:user_id"`
	Title                string    `gorm:"column:title"`
	Content              string    `gorm:"column:content"`
	Tags                 TagList   `gorm:"column:tags;type:text[]"`
	SourceConversationID *string   `gorm:"column:source_conversation_id"`
	SourceMessageID      *string   `gorm:"column:source_message_id"`
	SourceExcerpt        *string   `gorm:"column:source_excerpt"`
	CreatedAt            time.Time `gorm:"column:created_at"`
	UpdatedAt            time.Time `gorm:"column:updated_at"`
}

// TableName 供 GORM 定位表。
func (Note) TableName() string { return "notes" }

// TagList 是 tags 列（text[]）的值类型：数组字面量的转义与解析复用
// lib/pq 的 StringArray（标签里可能出现逗号、引号等字符）。GORM 的字段
// 解析器只认带显式 driver.Valuer / sql.Scanner 的具名类型，所以要在这
// 里包一层具名类型，不能直接用别名。
type TagList []string

// Value 实现 driver.Valuer：按 PostgreSQL 数组字面量编码。
func (t TagList) Value() (driver.Value, error) {
	return pq.StringArray(t).Value()
}

// Scan 实现 sql.Scanner：解析 PostgreSQL 数组字面量；NULL 按空数组处理
// （列有 NOT NULL DEFAULT '{}'，正常路径不会遇到）。
func (t *TagList) Scan(v any) error {
	var a pq.StringArray
	if err := a.Scan(v); err != nil {
		return err
	}
	*t = TagList(a)
	return nil
}

// NoteSourceDTO 是笔记的来源定位（从对话消息收藏时非空），前端用来
// 跳回原对话。
type NoteSourceDTO struct {
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
}

// NoteDTO 是对外数据对象，字段与契约 Note schema 一致。source 为 null
// 表示手工创建；tags 恒为数组（无标签输出空数组）。
type NoteDTO struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	Content   string         `json:"content"`
	Tags      []string       `json:"tags"`
	Source    *NoteSourceDTO `json:"source"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// NoteTagDTO 是标签清单里的一项：标签名与该标签下的笔记数（侧栏用）。
type NoteTagDTO struct {
	Tag       string `json:"tag"`
	NoteCount int64  `json:"note_count"`
}

// CreateRequest 是 POST /notes 的请求体。长度类校验在 service 做
// （去首尾空白后再判空判长，binding 的 min 挡不住纯空白）。
type CreateRequest struct {
	Title   string   `json:"title" binding:"required,max=200"`
	Content string   `json:"content" binding:"required,max=100000"`
	Tags    []string `json:"tags"`
}

// UpdateRequest 是 PATCH /notes/{id} 的请求体，只更新出现的字段，至少
// 出现一项。Tags 是两态：未出现（或 null）不变、数组值整组替换（空数组
// 清空全部标签）。
type UpdateRequest struct {
	Title   *string   `json:"title"`
	Content *string   `json:"content"`
	Tags    *[]string `json:"tags"`
}

// ListFilter 是 GET /notes 的过滤条件。
type ListFilter struct {
	Tag string // 精确匹配一个标签；空串不过滤
	Q   string // 标题与正文模糊匹配；空串不过滤
}

// FromMessageRequest 是 POST /notes/from-message 的请求体。归属校验
// （会话与消息都属于本人、消息是该会话里的助手消息）经窄接口完成，
// 对不上返回 404；excerpt 必须是消息正文的子串，不给就存整条回答。
type FromMessageRequest struct {
	ConversationID string   `json:"conversation_id" binding:"required"`
	MessageID      string   `json:"message_id" binding:"required"`
	Excerpt        *string  `json:"excerpt"`
	Title          *string  `json:"title"`
	Tags           []string `json:"tags"`
}

// NoteSearchHit 是全局搜索的一条命中（registry 的适配器与集成测试用）。
// Snippet 为 nil 表示标题命中（按契约不给片段）。
type NoteSearchHit struct {
	ID        string
	Title     string
	Snippet   *string
	CreatedAt time.Time
	UpdatedAt time.Time
}
