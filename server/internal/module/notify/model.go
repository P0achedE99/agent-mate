// Package notify 实现站内通知：一张通知表加一组接口。其他业务模块（提醒、
// 自动化、子 agent、预算）经 Notify 服务方法给用户发一条通知，落库后经
// 同步通道 notification.received 推给该用户在线的设备；用户侧提供分页查看、
// 标记已读、全部已读、删除与清理。设计依据 docs/规划书.md 3.5 节（离线
// 设备靠列表接口补拉，落库成功即视为送达）与 N7/T1/H2/P4 的通知投递需求。
package notify

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 字段长度上限，与迁移 000028 的列定义及契约片段一致。
const (
	// MaxTypeLen 是通知类型长度上限。
	MaxTypeLen = 32
	// MaxTitleLen 是标题长度上限。
	MaxTitleLen = 200
	// MaxBodyLen 是正文长度上限。
	MaxBodyLen = 4000
	// MaxDataBytes 是附加数据序列化后的字节数上限（8 KiB）：通知不是
	// 数据传输通道，大块内容走文件或接口，这里只放跳转参数之类的轻量附加。
	MaxDataBytes = 8 * 1024
	// MaxMergeKeyLen 是合并发送键的长度上限（按 rune 计）。
	MaxMergeKeyLen = 128
	// SoftCapPerUser 是每用户通知总量的软上限：写入时超过就删最旧的已读，
	// 给新通知腾位；全是未读时不删照常写入（通知不能因为堆积而丢未读）。
	SoftCapPerUser = 2000
	// 清理口径：已读且超过 90 天删除；超过 180 天的全部删除；已归档且
	// 超过 30 天删除（归档本身已经是「不再需要提醒」的意思）。
	retainRead     = 90 * 24 * time.Hour
	retainUnread   = 180 * 24 * time.Hour
	retainArchived = 30 * 24 * time.Hour
)

// 已知的通知类型取值。type 是开放字符串：未知类型客户端按通用样式展示，
// 已知取值写进契约片段的说明里。
const (
	TypeReminderDue        = "reminder_due"        // 提醒到点
	TypeConfirmRequired    = "confirm_required"    // 对话里的敏感工具操作等待确认
	TypeAutomationFinished = "automation_finished" // 自动化运行结束
	TypeSubagentReport     = "subagent_report"     // 子 agent 汇报
	TypeBudgetAlert        = "budget_alert"        // 预算告警
	TypeSystem             = "system"              // 系统
)

// 业务错误，号段 13900-13999（编排者分配）。
var (
	// errInvalidNotification 是用户侧接口（clear、查询参数）的参数错误。
	errInvalidNotification = errs.New(13901, http.StatusUnprocessableEntity, "请求参数不合法")
	// errInvalidNotifyPayload 是 Notify 入参错误。调用方是其他模块，错误
	// 也会出现在对方日志里，信息写明是通知内容的问题便于定位。
	errInvalidNotifyPayload = errs.New(13902, http.StatusUnprocessableEntity, "通知内容不合法（type/title/body/data 超出限制）")
	// errInboxAlreadyResolved 是对已处理通知重复执行动作的冲突错误。
	errInboxAlreadyResolved = errs.New(13903, http.StatusConflict, "该通知已处理，不能重复操作")
	// errInboxNoAction 是对没有可执行动作的通知执行动作的冲突错误（类型
	// 不支持，或 data 里缺动作需要的关联 ID）。
	errInboxNoAction = errs.New(13904, http.StatusConflict, "该通知没有可执行的动作")
	// errInboxConfirmUnwired 是确认网关未接线时的占位错误：对话侧的确认
	// 接线由后续任务完成，在那之前收件箱上的批准 / 驳回一律走到这里。
	errInboxConfirmUnwired  = errs.New(13905, http.StatusConflict, "这条确认已过期，请回到对话里重新发起")
	errNotificationNotFound = errs.ErrNotFound.WithDetail("通知不存在")
)

// Notification 是 notifications 表的行模型（迁移 000028 建表，
// 000043 加收件箱三列）。
type Notification struct {
	ID         string     `gorm:"column:id;type:uuid"`
	UserID     string     `gorm:"column:user_id;type:uuid"`
	Type       string     `gorm:"column:type"`
	Title      string     `gorm:"column:title"`
	Body       string     `gorm:"column:body"`
	Data       Payload    `gorm:"column:data;type:jsonb"`
	MergeKey   string     `gorm:"column:merge_key"`
	ReadAt     *time.Time `gorm:"column:read_at"`
	ResolvedAt *time.Time `gorm:"column:resolved_at"`
	Resolution *string    `gorm:"column:resolution"`
	ArchivedAt *time.Time `gorm:"column:archived_at"`
	CreatedAt  time.Time  `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (Notification) TableName() string { return "notifications" }

// Payload 是 data 列（JSONB 对象，可空）的行内表示。nil 写 NULL；
// JSON null 与空串读成 nil。
type Payload map[string]any

// Scan 实现 sql.Scanner。
func (p *Payload) Scan(src any) error {
	if src == nil {
		*p = nil
		return nil
	}
	// JSONB 经驱动进来是 []byte 或 string，其余类型属驱动层的意外行为
	var raw []byte
	switch v := src.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return fmt.Errorf("notifications.data 列收到了意外的驱动类型 %T", src)
	}
	if len(raw) == 0 {
		*p = nil
		return nil
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("notifications.data 列不是合法的 JSON 对象: %w", err)
	}
	*p = out
	return nil
}

// Value 实现 driver.Valuer。nil 写 NULL。
func (p Payload) Value() (driver.Value, error) {
	if p == nil {
		return nil, nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("notifications.data 序列化失败: %w", err)
	}
	return string(raw), nil
}

// NotificationDTO 对应契约片段的 Notification：通知的对外输出形状，也是
// 同步事件 notification.received 数据里的通知对象（三处保持一致）。
// data 无附加数据时输出 null。
type NotificationDTO struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Title      string         `json:"title"`
	Body       string         `json:"body"`
	Data       map[string]any `json:"data"`
	ReadAt     *time.Time     `json:"read_at"`
	ResolvedAt *time.Time     `json:"resolved_at"`
	Resolution *string        `json:"resolution"`
	ArchivedAt *time.Time     `json:"archived_at"`
	CreatedAt  time.Time      `json:"created_at"`
}

// ListResult 是列表接口的数据对象：分页信息外带 unread_count（始终是
// 该用户全部未读数，不受 unread_only 筛选影响）。
type ListResult struct {
	List        []NotificationDTO `json:"list"`
	Total       int64             `json:"total"`
	Page        int               `json:"page"`
	PageSize    int               `json:"page_size"`
	UnreadCount int64             `json:"unread_count"`
}

// In 是 Notify 的入参：其他模块发一条通知所需的最小字段集。
type In struct {
	// Type 通知类型（开放字符串，已知取值见 Type* 常量），必填、≤32 字符。
	Type string
	// Title 标题，必填、≤200 字符（按 rune 计）。
	Title string
	// Body 正文，可空、≤4000 字符（按 rune 计）。
	Body string
	// Data 附加数据对象，可空；序列化后超过 8 KiB 拒绝。只放 JSON 可
	// 表达的轻量内容，原样透传给客户端，转义由客户端负责。
	Data map[string]any
	// MergeKey 合并发送键，可空。同一用户、同一 type、同一 merge_key 下
	// 已有未读且未处理的通知时，更新那一条（标题、正文、data、created_at）
	// 而不是新插——高频定时任务的重复结果不再刷爆收件箱。
	MergeKey string
}

// ClearRequest 是清理接口的请求体：before 之前（可选）+ 只清已读（默认）。
type ClearRequest struct {
	// Before 只清理这个时刻之前创建的通知；缺省不限时间。
	Before *time.Time `json:"before" binding:"omitempty"`
	// ReadOnly 只清理已读通知，缺省 true；false 且未给 before 时拒绝
	//（不允许一键清空全部未读）。
	ReadOnly *bool `json:"read_only" binding:"omitempty"`
}

// toDTO 换算成对外输出形状。
func toDTO(n Notification) NotificationDTO {
	return NotificationDTO{
		ID:         n.ID,
		Type:       n.Type,
		Title:      n.Title,
		Body:       n.Body,
		Data:       n.Data,
		ReadAt:     n.ReadAt,
		ResolvedAt: n.ResolvedAt,
		Resolution: n.Resolution,
		ArchivedAt: n.ArchivedAt,
		CreatedAt:  n.CreatedAt,
	}
}
