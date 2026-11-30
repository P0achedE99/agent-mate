// Package todo 实现待办清单与准时提醒：任务数据、管理接口与到期投递。
// 设计依据 docs/规划书.md 第 4 章 H5（待办清单）与 T1（准时提醒）、3.5 节
// 「提醒的可靠性」：提醒先落库，由 Worker 周期任务按 remind_at 领取投递；
// 投递失败按退避重试；错过的提醒补发并标记为「错过」。
package todo

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 任务状态、投递状态与来源的取值，与迁移 000029 的 CHECK 约束一致。
const (
	StatusPending   = "pending"
	StatusDone      = "done"
	StatusCancelled = "cancelled"

	DeliveryNone      = "none"      // 没有提醒时间
	DeliveryScheduled = "scheduled" // 待投递
	DeliverySent      = "sent"      // 本轮已投递（重复任务会置回 scheduled）
	DeliveryFailed    = "failed"    // 投递失败，按退避重试

	SourceManual     = "manual"
	SourceAgent      = "agent"
	SourceAutomation = "automation"
	SourceSystem     = "system"
)

// validStatuses 与 validSources 供列表过滤与请求校验用。
var (
	validStatuses = []string{StatusPending, StatusDone, StatusCancelled, "all"}
	validSources  = []string{SourceManual, SourceAgent, SourceAutomation, SourceSystem}
)

// 重复频率的取值（契约 RepeatRule.freq）。
const (
	FreqDaily   = "daily"
	FreqWeekly  = "weekly"
	FreqMonthly = "monthly"
	FreqYearly  = "yearly"
)

// 业务错误，号段 13700-13799（编排者分配，13701 起）。
var (
	errInvalidTask = errs.New(13701, http.StatusUnprocessableEntity, "请求参数不合法")
	// errInvalidState 任务当前状态不允许该操作（如已完成不能再推迟）。
	errInvalidState = errs.New(13702, http.StatusConflict, "任务当前状态不允许该操作")
	// ErrParseUnavailable 一句话解析不可用：模型调用失败或未配置对话渠道。
	// 属于本模块号段，供装配层（registry）在网关适配里复用。
	ErrParseUnavailable = errs.New(13703, http.StatusServiceUnavailable, "暂时无法解析，请换个说法或手动填写")
	ErrNoParseModel     = errs.New(13704, http.StatusServiceUnavailable, "未配置对话渠道，暂时无法解析，请手动填写")
	errSnoozeNoReminder = errs.New(13705, http.StatusUnprocessableEntity, "该任务没有提醒时间，不能推迟提醒")
	errTaskNotFound     = errs.ErrNotFound.WithDetail("任务不存在")
)

// Task 是 tasks 表的行模型（迁移 000029）。
type Task struct {
	ID         string      `gorm:"column:id;type:uuid"`
	UserID     string      `gorm:"column:user_id;type:uuid"`
	Title      string      `gorm:"column:title"`
	Notes      string      `gorm:"column:notes"`
	DueAt      *time.Time  `gorm:"column:due_at"`
	RemindAt   *time.Time  `gorm:"column:remind_at"`
	RepeatRule *RepeatRule `gorm:"column:repeat_rule;type:jsonb"`
	Status     string      `gorm:"column:status"`
	// DeliveryStatus 投递状态；NextAttemptAt 为 NULL 且 failed 表示已超过
	// 自动重试上限，只能用户手动 snooze 或改时间重新触发。
	DeliveryStatus    string     `gorm:"column:delivery_status"`
	DeliveryAttempts  int        `gorm:"column:delivery_attempts"`
	NextAttemptAt     *time.Time `gorm:"column:next_attempt_at"`
	DeliveryClaimedAt *time.Time `gorm:"column:delivery_claimed_at"`
	DeliveredCount    int        `gorm:"column:delivered_count"`
	LastDeliveredAt   *time.Time `gorm:"column:last_delivered_at"`
	Source            string     `gorm:"column:source"`
	// SourceConversationID 是创建该待办的会话（迁移 000044）：提醒到点优先
	// 回到该会话，会话已删除或归档时落到用户的主对话。手动创建为 NULL。
	SourceConversationID *string    `gorm:"column:source_conversation_id;type:uuid"`
	CompletedAt          *time.Time `gorm:"column:completed_at"`
	CreatedAt            time.Time  `gorm:"column:created_at"`
	UpdatedAt            time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Task) TableName() string { return "tasks" }

// RepeatRule 对应契约 RepeatRule：重复提醒的规则。Until 与 Count 至多给一个。
// 作为 GORM 字段存 jsonb：Value 实现 driver.Valuer 与 sql.Scanner。
type RepeatRule struct {
	Freq     string     `json:"freq"`
	Interval int        `json:"interval,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
	Count    *int       `json:"count,omitempty"`
}

// 编译期保证满足 driver.Valuer：Value 的返回类型必须写成 driver.Value，写成
// any 是另一个类型、不满足接口。用指针接收者是因为模型字段是 *RepeatRule：
// 没有重复规则时是 nil 指针，值接收者会被 GORM 经 nil 指针调用而崩溃。
var _ driver.Valuer = (*RepeatRule)(nil)

// Value 实现 driver.Valuer（GORM 写 jsonb 列）；nil 表示不重复，写 NULL。
func (r *RepeatRule) Value() (driver.Value, error) {
	if r == nil {
		return nil, nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner（GORM 读 jsonb 列）。
func (r *RepeatRule) Scan(src any) error {
	if src == nil {
		return nil
	}
	var b []byte
	switch v := src.(type) {
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return errs.ErrInternal.WithDetail("repeat_rule 列的类型不是 JSON 文本")
	}
	return json.Unmarshal(b, r)
}

// normalizedInterval 补默认值并校验：interval 缺省为 1，合法范围 1-12。
func (r *RepeatRule) normalizedInterval() (int, bool) {
	n := r.Interval
	if n == 0 {
		n = 1
	}
	if n < 1 || n > 12 {
		return 0, false
	}
	return n, true
}

// valid 判断重复规则的取值是否合法：freq 合法、interval 合法、
// until 与 count 至多一个、count 在 1-365、until 不早于当前提醒时间由调用方判断。
func (r *RepeatRule) valid() bool {
	switch r.Freq {
	case FreqDaily, FreqWeekly, FreqMonthly, FreqYearly:
	default:
		return false
	}
	if _, ok := r.normalizedInterval(); !ok {
		return false
	}
	if r.Until != nil && r.Count != nil {
		return false
	}
	if r.Count != nil && (*r.Count < 1 || *r.Count > 365) {
		return false
	}
	return true
}

// flexTime 是三态时间字段：字段缺席（Set=false）/ 显式 null（Null=true）/
// 有值。创建语义里「缺席」与「null」含义不同（remind_at 缺席等于 due_at，
// 显式 null 表示不提醒），普通 *time.Time 无法区分。
type flexTime struct {
	Set   bool
	Null  bool
	Value time.Time
}

// UnmarshalJSON 记录字段是否出现、是否为 null，时间按带时区的 RFC3339 解析。
func (t *flexTime) UnmarshalJSON(b []byte) error {
	t.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		t.Null = true
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return err
	}
	t.Value = v
	return nil
}

// MarshalJSON 输出 RFC3339；没有值时输出 null。
func (t flexTime) MarshalJSON() ([]byte, error) {
	if !t.Set || t.Null {
		return []byte("null"), nil
	}
	return json.Marshal(t.Value)
}

// FlexNoRemind / FlexRemindAt 是给跨包调用方（对话工具的网关适配器）构造
// 三态提醒时间字段的导出构造器：flexTime 类型本身不导出，创建请求里
// 「显式不提醒」（区别于「缺席=提醒取 due_at」）与「在指定时刻提醒」两种
// 语义在包外无法表达。返回未导出类型是有意为之且可用：调用方不需要命名
// 或解包这个值，只要把它原样放进 TaskCreateRequest.RemindAt（同为 flexTime
// 字段）即可；Go 允许导出函数返回未导出类型。不导出类型本身是防篡改——
// 三态的内部表示（Set/Null/Value）不暴露，包外就构造不出非法形态（比如
// Set=false 却带值），合法取值全部由这两个构造器穷举。
func FlexNoRemind() flexTime { return flexTime{Set: true, Null: true} }

// FlexRemindAt 构造「在 t 时刻提醒」的三态值（为何返回未导出类型见上）。
func FlexRemindAt(t time.Time) flexTime { return flexTime{Set: true, Value: t} }

// flexString 是三态字符串：更新语义里「缺席」表示不改，「null」表示清除。
type flexString struct {
	Set   bool
	Null  bool
	Value string
}

// UnmarshalJSON 记录字段是否出现、是否为 null。
func (s *flexString) UnmarshalJSON(b []byte) error {
	s.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		s.Null = true
		return nil
	}
	return json.Unmarshal(b, &s.Value)
}

// flexRepeat 是三态重复规则：更新语义里「缺席」不改、「null」清除。
type flexRepeat struct {
	Set   bool
	Null  bool
	Value *RepeatRule
}

// UnmarshalJSON 记录字段是否出现、是否为 null。
func (r *flexRepeat) UnmarshalJSON(b []byte) error {
	r.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		r.Null = true
		return nil
	}
	var v RepeatRule
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	r.Value = &v
	return nil
}

// TaskCreateRequest 对应契约 TaskCreateRequest。RemindAt 缺席等于 DueAt，
// 显式 null 表示不提醒；RepeatRule 为 null 表示不重复。SourceConversationID
// 不是契约字段（json:"-" 不参与绑定）：只有对话工具经装配层创建时才带，
// 供提醒到点回到发起会话。
type TaskCreateRequest struct {
	Title                string      `json:"title" binding:"required,max=200"`
	Notes                string      `json:"notes" binding:"omitempty,max=2000"`
	DueAt                *time.Time  `json:"due_at"`
	RemindAt             flexTime    `json:"remind_at"`
	RepeatRule           *RepeatRule `json:"repeat_rule"`
	SourceConversationID string      `json:"-"`
}

// TaskUpdateRequest 对应契约 TaskUpdateRequest：全部字段可选，至少一项；
// 显式 null 表示清除（title 不可清除）。
type TaskUpdateRequest struct {
	Title      *string    `json:"title" binding:"omitempty,max=200"`
	Notes      flexString `json:"notes"`
	DueAt      flexTime   `json:"due_at"`
	RemindAt   flexTime   `json:"remind_at"`
	RepeatRule flexRepeat `json:"repeat_rule"`
}

// provided 判断是否至少提供了一个字段。
func (r TaskUpdateRequest) provided() bool {
	return r.Title != nil || r.Notes.Set || r.DueAt.Set || r.RemindAt.Set || r.RepeatRule.Set
}

// TaskParseRequest 对应契约的一句话解析请求。
type TaskParseRequest struct {
	Text string `json:"text" binding:"required,max=500"`
}

// TaskSnoozeRequest 对应契约的推迟请求：1 分钟到 7 天。
type TaskSnoozeRequest struct {
	Minutes int `json:"minutes" binding:"required,gte=1,lte=10080"`
}

// TaskDTO 对应契约 Task：对外输出形状。投递内部字段（attempts、
// next_attempt_at、claimed_at）不外发。
type TaskDTO struct {
	ID              string      `json:"id"`
	Title           string      `json:"title"`
	Notes           string      `json:"notes"`
	DueAt           *time.Time  `json:"due_at"`
	RemindAt        *time.Time  `json:"remind_at"`
	RepeatRule      *RepeatRule `json:"repeat_rule"`
	Status          string      `json:"status"`
	DeliveryStatus  string      `json:"delivery_status"`
	DeliveredCount  int         `json:"delivered_count"`
	LastDeliveredAt *time.Time  `json:"last_delivered_at"`
	Source          string      `json:"source"`
	CompletedAt     *time.Time  `json:"completed_at"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
}

// toDTO 换算成对外输出形状。
func toDTO(t Task) TaskDTO {
	return TaskDTO{
		ID:              t.ID,
		Title:           t.Title,
		Notes:           t.Notes,
		DueAt:           t.DueAt,
		RemindAt:        t.RemindAt,
		RepeatRule:      t.RepeatRule,
		Status:          t.Status,
		DeliveryStatus:  t.DeliveryStatus,
		DeliveredCount:  t.DeliveredCount,
		LastDeliveredAt: t.LastDeliveredAt,
		Source:          t.Source,
		CompletedAt:     t.CompletedAt,
		CreatedAt:       t.CreatedAt,
		UpdatedAt:       t.UpdatedAt,
	}
}

// isValidStatus 判断列表过滤的状态取值是否合法。
func isValidStatus(s string) bool {
	for _, v := range validStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// isValidSource 判断任务来源是否合法。
func isValidSource(s string) bool {
	for _, v := range validSources {
		if v == s {
			return true
		}
	}
	return false
}

// isValidFreq 判断重复频率是否合法。
func isValidFreq(f string) bool {
	switch f {
	case FreqDaily, FreqWeekly, FreqMonthly, FreqYearly:
		return true
	}
	return false
}

// truncateRunes 按字符数截断字符串。
func truncateRunes(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
