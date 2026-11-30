// Package share 提供会话的只读分享链接：生成、查看状态、撤销与公开读取。
// 对应规划书 M2A B11「分享：生成只读分享链接，可设有效期、可撤销」。
// 分享在创建时把内容固化进本模块（snapshot 列）；公开读取读快照，只经窄
// 接口按创建者身份核对会话存在性（会话被删按失效处理 410），不再取消息与
// 智能体名；存量行的快照在首次公开读取时补写。本模块不访问对话模块的 repo。
package share

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"
)

// Share 是 conversation_shares 表的行模型。主键由应用层生成 uuid v7；
// token 明文只在创建响应里出现一次，库里只存它的 SHA-256 摘要（TokenHash）。
// Snapshot 是创建时（存量行为首次公开读取时）固化的内容快照；撤销时置空，
// 私有内容不在库里多留到清理期。
type Share struct {
	ID             string           `gorm:"column:id;type:uuid"`
	ConversationID string           `gorm:"column:conversation_id;type:uuid"`
	UserID         string           `gorm:"column:user_id;type:uuid"`
	TokenHash      string           `gorm:"column:token_hash;type:char(64)"`
	CreatedAt      time.Time        `gorm:"column:created_at"`
	ExpiresAt      *time.Time       `gorm:"column:expires_at"`
	RevokedAt      *time.Time       `gorm:"column:revoked_at"`
	Snapshot       *SnapshotContent `gorm:"column:snapshot;type:jsonb"`
	SnapshotAt     *time.Time       `gorm:"column:snapshot_at"`
	// MessageCount 是快照消息条数的 SQL 直读值（ActiveByConversation 用
	// jsonb_array_length 现算，见 repo.go）；`->` 只读：表里没有这个列，
	// Create/Update 必须不带它。
	MessageCount int `gorm:"column:message_count;->"`
}

// TableName 绑定表名。
func (Share) TableName() string { return "conversation_shares" }

// SnapshotContent 是固化进分享行的内容快照：标题、智能体名、会话创建时间
// 与当前分支的消息列表（已脱敏）。消息在入快照前就剥掉思考过程与工具调用
// 记录，私有数据不进快照列。
type SnapshotContent struct {
	Title     string          `json:"title"`
	AgentName string          `json:"agent_name"`
	CreatedAt time.Time       `json:"created_at"`
	Messages  []SharedMessage `json:"messages"`
}

// Value 实现 driver.Valuer（GORM 写 jsonb 列）；nil 写 NULL。
func (c *SnapshotContent) Value() (driver.Value, error) {
	if c == nil {
		return nil, nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("分享快照序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner（GORM 读 jsonb 列）；NULL 读成 nil。
func (c *SnapshotContent) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*c = SnapshotContent{}
		return nil
	}
	var out SnapshotContent
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("分享快照反序列化失败: %w", err)
	}
	*c = out
	return nil
}

// jsonbBytes 把数据库返回的 jsonb 值统一成字节切片。
func jsonbBytes(v any) ([]byte, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case []byte:
		return t, nil
	case string:
		return []byte(t), nil
	default:
		return nil, fmt.Errorf("jsonb 列返回了不支持的类型 %T", v)
	}
}

// SharePathTemplate 是契约里分享页路径模板：客户端把 {token} 替换为
// 实际 token 后作为路由。
const SharePathTemplate = "/share/{token}"

// ShareInfoDTO 是分享状态（契约 ConversationShareInfo）：不含 token，
// 无法从它拼出链接。
type ShareInfoDTO struct {
	ID string `json:"id"`
	// Path 是分享页路径模板，固定形如 /share/{token}
	Path string `json:"path"`
	// CreatedAt 是分享创建时间
	CreatedAt time.Time `json:"created_at"`
	// ExpiresAt 为 nil 表示永久有效
	ExpiresAt *time.Time `json:"expires_at"`
	// RevokedAt 为 nil 表示未撤销
	RevokedAt *time.Time `json:"revoked_at"`
	IsActive  bool       `json:"is_active"`
	// SnapshotAt 是内容固化时刻；旧分享尚未补快照时为 null
	SnapshotAt *time.Time `json:"snapshot_at"`
	// MessageCount 是快照里的消息条数；旧分享尚未补快照时为 0
	MessageCount int `json:"message_count"`
}

// ConversationShareDTO 是新创建的分享（契约 ConversationShare）：在状态之上
// 多一个 token。token 只在创建响应里明文出现一次，服务端不提供再次查看。
type ConversationShareDTO struct {
	ShareInfoDTO
	Token string `json:"token"`
}

// SharedAttachment 是分享消息里的附件（契约 SharedAttachment）：
// 只含类型与文件名，绝不下发任何文件地址（不泄露文件存储信息）。
type SharedAttachment struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// Citation 是分享消息里的引用来源（契约 SharedCitation）：只保留展示所需
// 字段，document_id / chunk_id 等内部 ID 不进分享输出。
type Citation struct {
	Title      string  `json:"title"`
	URL        *string `json:"url"`
	Snippet    *string `json:"snippet"`
	PageNumber *int    `json:"page_number"`
}

// SharedMessage 是分享里的单条消息（契约 SharedMessage）：面向访客的只读
// 内容，不含思考过程、工具调用记录、状态、反馈、用量与模型出错信息。
// parent_id 首条消息为 null，citations 没有时输出空数组。
type SharedMessage struct {
	ID          string             `json:"id"`
	ParentID    *string            `json:"parent_id"`
	Role        string             `json:"role"`
	Content     string             `json:"content"`
	Citations   []Citation         `json:"citations"`
	Attachments []SharedAttachment `json:"attachments"`
	CreatedAt   time.Time          `json:"created_at"`
}

// SharedConversation 是分享链接对应的会话只读快照（契约 SharedConversation）。
type SharedConversation struct {
	Title     string     `json:"title"`
	AgentName string     `json:"agent_name"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	// SnapshotAt 是内容固化时刻；旧分享为首次公开读取补快照的时间
	SnapshotAt *time.Time      `json:"snapshot_at"`
	Messages   []SharedMessage `json:"messages"`
}
