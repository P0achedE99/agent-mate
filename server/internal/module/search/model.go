// Package search 提供全局搜索模块：把各业务模块暴露的搜索窄接口聚合成
// 一个混合扁平列表（GET /api/v1/search）。本模块不拥有任何表，自己不落库、
// 不发队列；数据访问全部在来源模块（agents / knowledge / voicenote，会话
// 后续接入）。来源模块只认本包声明的 Searcher 窄接口，本包不导入任何业务
// 模块的具体类型。
package search

import (
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 可搜索的资源类型（与契约 SearchItemType 的枚举一一对应）。
const (
	TypeConversation  = "conversation"   // 会话（搜索器待 chat 模块接入，见 registry/search.go）
	TypeAgent         = "agent"          // 智能体
	TypeKnowledgeBase = "knowledge_base" // 知识库
	TypeDocument      = "document"       // 知识库文档
	TypeVoiceNote     = "voice_note"     // 速记
	TypeNote          = "note"           // 笔记
)

// 搜索口径（与契约 globalSearch 一致）。
const (
	maxQueryRunes = 200             // 查询词去首尾空白后的字符数上限
	defaultLimit  = 20              // 每类条数上限的默认值
	maxLimit      = 50              // 每类条数上限的最大值
	searchTimeout = 3 * time.Second // 单个搜索器的超时；超时按该类失败处理
)

// 业务错误：142xx 号段（本模块专用）。参数不合法（q 空白/超长、types 含
// 不支持的值、limit 越界）一律 422/14201。
var ErrInvalidParams = errs.New(14201, http.StatusUnprocessableEntity, "请求参数不合法")

// Hit 是搜索器返回的一条命中，是各来源模块命中结构换算成的统一形状。
// Snippet / KnowledgeBaseID / MessageID 用空串表示「无」；换算成对外
// Item 时按契约输出 null。
type Hit struct {
	ID              string
	Title           string
	Snippet         string // 命中片段（纯文本）；标题命中或无正文的类型为空
	KnowledgeBaseID string // 所属知识库 ID；仅 document 命中有值
	MessageID       string // 命中的消息 ID；仅会话按正文命中有值（会话搜索器接入后使用）
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Item 对应契约 SearchItem。可空字段保持指针以输出 null（不加 omitempty，
// 契约里字段恒存在、值可 null）。
type Item struct {
	Type            string     `json:"type"`
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Snippet         *string    `json:"snippet"`
	KnowledgeBaseID *string    `json:"knowledge_base_id"`
	MessageID       *string    `json:"message_id"`
	CreatedAt       *time.Time `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Result 对应契约 SearchResult。
type Result struct {
	Query   string `json:"query"`
	Results []Item `json:"results"`
}

// validType 判断 t 是否契约枚举里的资源类型。conversation 现在还没有
// 搜索器，但值本身合法（返回空结果而不是报错）。
func validType(t string) bool {
	switch t {
	case TypeConversation, TypeAgent, TypeKnowledgeBase, TypeDocument, TypeVoiceNote, TypeNote:
		return true
	}
	return false
}
