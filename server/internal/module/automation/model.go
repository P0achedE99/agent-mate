// Package automation 是自动化模块：定时（cron，UTC+8）或入站 Webhook
// 触发一个智能体运行，并按顺序执行动作（站内通知 / 创建待办 / 外部
// Webhook）。本包覆盖契约、增删改查、开关、运行记录查询、定时表达式
// 解析与入队；真正的执行（无头运行智能体、执行动作、回写结果）由
// Worker 侧的调度器与消费者完成（后续里程碑，复用本包的 repo 与
// NextRunAfter）。
package automation

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 13800-13899（136xx 已被 MCP 服务器占用、137xx 是待办与
// 提醒，138xx 由编排者分配给自动化）。HTTP 状态按契约：校验类 422、
// 入站触发限流 429、手动重复运行 409、主密钥未配置 500、起草暂不可用 503。
var (
	errInvalidAutomation = errs.New(13800, http.StatusUnprocessableEntity, "请求参数不合法")
	errNameConflict      = errs.New(13801, http.StatusUnprocessableEntity, "自动化名称已存在，请换一个名字")
	errInvalidCron       = errs.New(13802, http.StatusUnprocessableEntity, "定时表达式不合法")
	errTriggerLimited    = errs.New(13803, http.StatusTooManyRequests, "触发太频繁了，请稍后再试")
	errUnsupported       = errs.New(13804, http.StatusUnprocessableEntity, "不支持的动作或触发器类型")
	errRunInProgress     = errs.NewConflict(13805, "该自动化已有一次运行在进行中，请等它结束后再试", nil)
	errAgentInvalid      = errs.New(13806, http.StatusUnprocessableEntity, "智能体不存在或不可用")
	errCodecMissing      = errs.New(13807, http.StatusInternalServerError, "服务端未配置加密主密钥，Webhook 密钥功能不可用")
	errParseUnavailable  = errs.New(13808, http.StatusServiceUnavailable, "暂时无法解析，请换个说法或手动填写")
	errAutomationLimit   = errs.New(13809, http.StatusUnprocessableEntity, "自动化的数量已达上限")
)

// 触发器取值（与契约 AutomationTrigger 一致）。
const (
	TriggerSchedule = "schedule"
	TriggerWebhook  = "webhook"
	// TriggerOnce 是「指定时间只跑一次」的触发器：run_at 列有值，到点触发
	// 一次后自动化自动停用（enabled=false、next_run_at 清空）。
	TriggerOnce = "once"
)

// 运行记录状态与触发来源（与契约 AutomationRun 一致）。
const (
	RunStatusQueued    = "queued"
	RunStatusRunning   = "running"
	RunStatusSuccess   = "success"
	RunStatusFailed    = "failed"
	RunStatusTimeout   = "timeout"
	RunStatusSkipped   = "skipped"
	RunTriggerSchedule = "schedule"
	RunTriggerWebhook  = "webhook"
	RunTriggerManual   = "manual"
)

// 动作类型取值（与契约 AutomationAction 一致）。「存为笔记」依赖笔记模块
// （规划书 M4），本期不提供。
const (
	ActionNotify     = "notify"
	ActionCreateTodo = "create_todo"
	ActionWebhook    = "webhook"
)

// Automation 是 automations 表的行模型。
type Automation struct {
	ID          string        `gorm:"column:id;type:uuid"`
	UserID      string        `gorm:"column:user_id;type:uuid"`
	Name        string        `gorm:"column:name"`
	Description string        `gorm:"column:description"`
	Enabled     bool          `gorm:"column:enabled"`
	AgentID     string        `gorm:"column:agent_id;type:uuid"`
	Prompt      string        `gorm:"column:prompt"`
	Trigger     TriggerColumn `gorm:"column:trigger;type:jsonb"`
	Actions     ActionList    `gorm:"column:actions;type:jsonb"`
	// RunAt 是 once 触发器的运行时刻（迁移 000054）：只对 once 类型有值。
	RunAt *time.Time `gorm:"column:run_at"`
	// ConversationID / DeliverToConversation 是「结果回到对话」的落点
	// （迁移 000044 预留、本棒接线）：对话里创建时记发起会话并打开投递。
	ConversationID        *string    `gorm:"column:conversation_id;type:uuid"`
	DeliverToConversation bool       `gorm:"column:deliver_to_conversation"`
	WebhookTokenHash      *string    `gorm:"column:webhook_token_hash"`
	NextRunAt             *time.Time `gorm:"column:next_run_at"`
	LastRunAt             *time.Time `gorm:"column:last_run_at"`
	CreatedAt             time.Time  `gorm:"column:created_at"`
	UpdatedAt             time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Automation) TableName() string { return "automations" }

// AutomationRun 是 automation_runs 表的行模型。
type AutomationRun struct {
	ID             string     `gorm:"column:id;type:uuid"`
	AutomationID   string     `gorm:"column:automation_id;type:uuid"`
	UserID         string     `gorm:"column:user_id;type:uuid"`
	Status         string     `gorm:"column:status"`
	TriggerType    string     `gorm:"column:trigger_type"`
	StartedAt      *time.Time `gorm:"column:started_at"`
	FinishedAt     *time.Time `gorm:"column:finished_at"`
	DurationMs     *int64     `gorm:"column:duration_ms"`
	Output         *string    `gorm:"column:output"`
	ErrorMessage   *string    `gorm:"column:error_message"`
	Usage          JSONRaw    `gorm:"column:usage;type:jsonb"`
	ConversationID *string    `gorm:"column:conversation_id;type:uuid"`
	ActionResults  JSONRaw    `gorm:"column:action_results;type:jsonb"`
	CreatedAt      time.Time  `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (AutomationRun) TableName() string { return "automation_runs" }

// TriggerColumn 是 trigger jsonb 列的值类型：触发器对象（契约
// AutomationTrigger）。schedule 带 cron，webhook 无额外字段。
type TriggerColumn struct {
	Type string `json:"type"`
	Cron string `json:"cron,omitempty"`
}

// 编译期保证满足 driver.Valuer：Value 的返回类型必须写成 driver.Value
// （写成 any 是另一个类型、不满足接口，GORM 会把结构体转成别的东西）。
var _ driver.Valuer = TriggerColumn{}

// Value 实现 driver.Valuer：trigger 列存 JSON 对象。
func (t TriggerColumn) Value() (driver.Value, error) {
	b, err := json.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("触发器序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (t *TriggerColumn) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, t); err != nil {
		return fmt.Errorf("触发器反序列化失败: %w", err)
	}
	return nil
}

// StoredAction 是 actions jsonb 数组里的一个动作（存储形态）。webhook 动作
// 的 secret 只存密文与掩码：密文经 AES-GCM（AAD=自动化 ID）加密，掩码仅
// 供展示。这两个字段绝不进任何 API 响应——对外走 ActionDTO。
type StoredAction struct {
	Type            string  `json:"type"`
	TitleTemplate   *string `json:"title_template,omitempty"`   // create_todo：标题模板，可用 {{output}}
	URL             *string `json:"url,omitempty"`              // webhook：目标地址
	SecretEncrypted *string `json:"secret_encrypted,omitempty"` // webhook：密钥密文（只写不读）
	SecretMasked    *string `json:"secret_masked,omitempty"`    // webhook：密钥掩码（仅展示）
}

// ActionList 是 actions jsonb 列的值类型：动作数组（0-5 个，按顺序执行）。
type ActionList []StoredAction

// 编译期保证本类型真的满足 driver.Valuer：nil 切片也写成 []，列上有
// 「必须是 JSON 数组」的约束，写 null 会被拒。
var _ driver.Valuer = ActionList{}

// Value 实现 driver.Valuer：actions 列存 JSON 数组。
func (l ActionList) Value() (driver.Value, error) {
	if l == nil {
		l = ActionList{}
	}
	b, err := json.Marshal(l)
	if err != nil {
		return nil, fmt.Errorf("动作序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (l *ActionList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, l); err != nil {
		return fmt.Errorf("动作反序列化失败: %w", err)
	}
	return nil
}

// JSONRaw 是可空 jsonb 列的值类型（automation_runs 的 usage 与
// action_results）：nil/空写成 SQL NULL，读回时保留原始 JSON 字节。
type JSONRaw json.RawMessage

// Value 实现 driver.Valuer：空值写 NULL，非空原样写 JSON 文本。
func (j JSONRaw) Value() (driver.Value, error) {
	if len(j) == 0 {
		return nil, nil
	}
	return string(j), nil
}

// Scan 实现 sql.Scanner。
func (j *JSONRaw) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*j = nil
		return nil
	}
	cp := make(JSONRaw, len(raw))
	copy(cp, raw)
	*j = cp
	return nil
}

// MarshalJSON 原样输出；空值输出 null。
func (j JSONRaw) MarshalJSON() ([]byte, error) {
	if len(j) == 0 {
		return []byte("null"), nil
	}
	return json.RawMessage(j).MarshalJSON()
}

// UnmarshalJSON 原样收下；null 收成空值。
func (j *JSONRaw) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*j = nil
		return nil
	}
	cp := make(JSONRaw, len(b))
	copy(cp, b)
	*j = cp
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

// ---- 传输对象（与契约 schema 一一对应） ----

// TriggerDTO 对应契约 AutomationTrigger：schedule 带 cron，once 带 run_at，
// webhook 无额外字段。
type TriggerDTO struct {
	Type  string     `json:"type"`
	Cron  *string    `json:"cron,omitempty"`
	RunAt *time.Time `json:"run_at,omitempty"`
}

// ActionDTO 对应契约 AutomationAction：webhook 动作的 secret 只写不读，
// 读取只返回是否已设置与掩码；密文不出模块。
type ActionDTO struct {
	Type          string  `json:"type"`
	TitleTemplate *string `json:"title_template,omitempty"`
	URL           *string `json:"url,omitempty"`
	SecretSet     bool    `json:"secret_set"`
	SecretMasked  *string `json:"secret_masked,omitempty"`
}

// AutomationDTO 对应契约 Automation：不含令牌明文与哈希，只带
// webhook_token_set 布尔（UI 据此展示「已配置触发令牌」）；带
// deliver_to_conversation 与 conversation_id（「回到对话」开关与落点）。
type AutomationDTO struct {
	ID                    string      `json:"id"`
	Name                  string      `json:"name"`
	Description           string      `json:"description"`
	Enabled               bool        `json:"enabled"`
	AgentID               string      `json:"agent_id"`
	Prompt                string      `json:"prompt"`
	Trigger               TriggerDTO  `json:"trigger"`
	Actions               []ActionDTO `json:"actions"`
	WebhookTokenSet       bool        `json:"webhook_token_set"`
	DeliverToConversation bool        `json:"deliver_to_conversation"`
	ConversationID        *string     `json:"conversation_id"`
	NextRunAt             *time.Time  `json:"next_run_at"`
	LastRunAt             *time.Time  `json:"last_run_at"`
	CreatedAt             time.Time   `json:"created_at"`
	UpdatedAt             time.Time   `json:"updated_at"`
}

// RunDTO 对应契约 AutomationRun：output 截到 64 KiB；usage 与
// action_results 是执行方回填的不透明 JSON，未回填为 null。
type RunDTO struct {
	ID             string     `json:"id"`
	AutomationID   string     `json:"automation_id"`
	Status         string     `json:"status"`
	TriggerType    string     `json:"trigger_type"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	DurationMs     *int64     `json:"duration_ms"`
	Output         *string    `json:"output"`
	ErrorMessage   *string    `json:"error_message"`
	Usage          JSONRaw    `json:"usage"`
	ConversationID *string    `json:"conversation_id"`
	ActionResults  JSONRaw    `json:"action_results"`
	CreatedAt      time.Time  `json:"created_at"`
}

// AutomationMutationDTO 是创建 / 修改的响应体：AutomationDTO 之外附带
// webhook_token——只在这次操作新生成了触发令牌时才有值（创建 webhook
// 触发器、修改时把触发器改成 webhook），明文只出现这一次，客户端要自己
// 保存；其余情况该字段不出现。
type AutomationMutationDTO struct {
	AutomationDTO
	WebhookToken *string `json:"webhook_token,omitempty"`
}

// RotateTokenDTO 对应契约 WebhookTokenRotate：新令牌明文只在这里出现一次，
// 库里只存 SHA-256。
type RotateTokenDTO struct {
	WebhookToken string `json:"webhook_token"`
}

// TriggerInput 对应契约 AutomationTriggerInput。run_at 只对 once 触发器
// 有值（指针区分「未提供」；RFC3339 由绑定层解析）。
type TriggerInput struct {
	Type  string     `json:"type" binding:"required"`
	Cron  string     `json:"cron" binding:"omitempty,max=128"`
	RunAt *time.Time `json:"run_at"`
}

// ActionInput 对应契约 AutomationActionInput。secret 只写不读：更新时
// 省略表示按类型继承原 webhook 动作的密钥（见 buildStoredActions）。
type ActionInput struct {
	Type          string  `json:"type" binding:"required"`
	TitleTemplate *string `json:"title_template" binding:"omitempty,max=500"`
	URL           *string `json:"url" binding:"omitempty,max=2048"`
	Secret        string  `json:"secret" binding:"omitempty,max=1024"`
}

// AutomationCreateRequest 对应契约 AutomationCreate。enabled 缺省 true。
type AutomationCreateRequest struct {
	Name        string        `json:"name" binding:"required,max=64"`
	Description string        `json:"description" binding:"max=1024"`
	Enabled     *bool         `json:"enabled"`
	AgentID     string        `json:"agent_id" binding:"required,uuid"`
	Prompt      string        `json:"prompt" binding:"required,max=8000"`
	Trigger     TriggerInput  `json:"trigger"`
	Actions     []ActionInput `json:"actions" binding:"omitempty,max=5"`
}

// AutomationUpdateRequest 对应契约 AutomationUpdate：全部可选，至少一项；
// actions 出现即整体替换；enabled 不在这里——开关走 toggle 端点。
// deliver_to_conversation 是「结果回到对话」的开关（落点会话由服务端记录）。
type AutomationUpdateRequest struct {
	Name                  *string        `json:"name" binding:"omitempty,max=64"`
	Description           *string        `json:"description" binding:"omitempty,max=1024"`
	DeliverToConversation *bool          `json:"deliver_to_conversation"`
	AgentID               *string        `json:"agent_id" binding:"omitempty,uuid"`
	Prompt                *string        `json:"prompt" binding:"omitempty,max=8000"`
	Trigger               *TriggerInput  `json:"trigger"`
	Actions               *[]ActionInput `json:"actions" binding:"omitempty,max=5"`
}

// AutomationToggleRequest 对应契约 AutomationToggle。
type AutomationToggleRequest struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

// ---- 第二棒（执行）新增的形状 ----

// ActionResult 是单个动作的执行结果（契约 action_results 数组的一项）：
// type 动作类型、ok 是否成功、error 失败的中文原因（不含密钥材料）、
// status_code 仅 webhook 动作带 HTTP 状态码。
type ActionResult struct {
	Type       string `json:"type"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	StatusCode *int   `json:"status_code,omitempty"`
}

// ActionResults 是 action_results jsonb 列的值类型：按顺序执行的动作结果数组。
type ActionResults []ActionResult

// Value 实现 driver.Valuer：nil 写 NULL（未回填），非空写 JSON 数组。
func (r ActionResults) Value() (driver.Value, error) {
	if len(r) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("动作结果序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (r *ActionResults) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*r = nil
		return nil
	}
	if err := json.Unmarshal(raw, r); err != nil {
		return fmt.Errorf("动作结果反序列化失败: %w", err)
	}
	return nil
}

// AutomationParseRequest 对应契约 AutomationParseRequest（自然语言起草）。
type AutomationParseRequest struct {
	Text string `json:"text" binding:"required,max=500"`
}

// DraftTriggerDTO 对应契约 AutomationDraft.trigger：cron / run_at 可空且
// 显式输出 null（草稿里「解析不出」与「没有该字段」是同一回事，客户端都按
// 待补填处理，但不缺字段，前端表单绑定简单些）。once 触发器带 run_at。
type DraftTriggerDTO struct {
	Type  string     `json:"type"`
	Cron  *string    `json:"cron"`
	RunAt *time.Time `json:"run_at"`
}

// DraftActionDTO 对应契约 AutomationDraftAction：webhook 动作不带 url 与
// secret（解析不出，用户自行填写）。
type DraftActionDTO struct {
	Type          string  `json:"type"`
	TitleTemplate *string `json:"title_template,omitempty"`
}

// DraftDTO 对应契约 AutomationDraft：不落库的创建表单预填草稿。
type DraftDTO struct {
	Name    string           `json:"name"`
	Trigger DraftTriggerDTO  `json:"trigger"`
	Prompt  string           `json:"prompt"`
	Actions []DraftActionDTO `json:"actions"`
}

// toAutomationDTO 把表模型转成传输对象：令牌与密钥材料不出模块，
// 只有「是否已设置」与掩码会出去。
func toAutomationDTO(a Automation) AutomationDTO {
	actions := make([]ActionDTO, 0, len(a.Actions))
	for _, act := range a.Actions {
		dto := ActionDTO{Type: act.Type}
		switch act.Type {
		case ActionCreateTodo:
			dto.TitleTemplate = act.TitleTemplate
		case ActionWebhook:
			dto.URL = act.URL
			dto.SecretSet = act.SecretEncrypted != nil && *act.SecretEncrypted != ""
			dto.SecretMasked = act.SecretMasked
		}
		actions = append(actions, dto)
	}
	trigger := TriggerDTO{Type: a.Trigger.Type}
	switch a.Trigger.Type {
	case TriggerSchedule:
		cron := a.Trigger.Cron
		trigger.Cron = &cron
	case TriggerOnce:
		trigger.RunAt = a.RunAt
	}
	var convID *string
	if a.ConversationID != nil && *a.ConversationID != "" {
		convID = a.ConversationID
	}
	return AutomationDTO{
		ID:                    a.ID,
		Name:                  a.Name,
		Description:           a.Description,
		Enabled:               a.Enabled,
		AgentID:               a.AgentID,
		Prompt:                a.Prompt,
		Trigger:               trigger,
		Actions:               actions,
		WebhookTokenSet:       a.WebhookTokenHash != nil && *a.WebhookTokenHash != "",
		DeliverToConversation: a.DeliverToConversation,
		ConversationID:        convID,
		NextRunAt:             a.NextRunAt,
		LastRunAt:             a.LastRunAt,
		CreatedAt:             a.CreatedAt,
		UpdatedAt:             a.UpdatedAt,
	}
}

// toRunDTO 把运行记录转成传输对象：output 超长截断（防御性，写入方也应截）。
func toRunDTO(r AutomationRun) RunDTO {
	dto := RunDTO{
		ID:             r.ID,
		AutomationID:   r.AutomationID,
		Status:         r.Status,
		TriggerType:    r.TriggerType,
		StartedAt:      r.StartedAt,
		FinishedAt:     r.FinishedAt,
		DurationMs:     r.DurationMs,
		Output:         r.Output,
		ErrorMessage:   r.ErrorMessage,
		Usage:          r.Usage,
		ConversationID: r.ConversationID,
		ActionResults:  r.ActionResults,
		CreatedAt:      r.CreatedAt,
	}
	if r.Output != nil && len(*r.Output) > maxOutputBytes {
		dto.Output = truncateUTF8(*r.Output, maxOutputBytes)
	}
	return dto
}
