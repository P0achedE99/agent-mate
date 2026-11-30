// Package agenttask 是子 agent 任务模块（规划书 3.9 / M3 的 T3–T6）：
// 用户直接下达一个目标或主 agent 派发一个任务（派发工具由后续里程碑接入），
// 任务入队后由 Worker 经会话模块的无头运行入口执行，结果、用量与耗时
// 回填到任务记录。本包覆盖接口（创建 / 列表 / 详情 / 步骤 / 暂停 / 恢复 /
// 取消）与消费骨架；对话运行时的改造（实时步骤、派发工具、汇报排队、
// 暂停后恢复的上下文接续）由后续里程碑接入。
package agenttask

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 14100-14199（138xx 已被自动化占用，141xx 由编排者分配给
// 子 agent 任务）。14103（任务不存在）预留未用：与全站一致统一返回通用
// 404，不暴露「任务是否存在」的额外口径。HTTP 状态按契约：校验类 422、
// 并发与每日上限 429、状态机冲突 409。
var (
	errInvalidRequest   = errs.New(14100, http.StatusUnprocessableEntity, "请求参数不合法")
	errAgentNotAllowed  = errs.New(14101, http.StatusUnprocessableEntity, "该智能体不允许派发子任务")
	errConcurrencyLimit = errs.New(14102, http.StatusTooManyRequests, "进行中的任务已达上限，请等已有任务完成后再试")
	errStateNotAllowed  = errs.NewConflict(14104, "任务当前状态不允许该操作", nil)
	errDailyLimit       = errs.New(14105, http.StatusTooManyRequests, "已达今天的创建上限，请明天再试")
	// 14106 与 14107 已退休：第二棒接上了逐轮的暂停收口与轮数 / 费用判定
	// 后，运行中的任务可以暂停（置请求标记，轮间生效），max_rounds 与
	// cost_limit 也真实生效，两个错误不再返回（号码不复用，避免旧客户端
	// 按旧语义解读新错误）。
)

// 任务状态（与契约 AgentTask.status、迁移 000036 的 CHECK 一致）。
const (
	TaskStatusQueued    = "queued"
	TaskStatusRunning   = "running"
	TaskStatusPaused    = "paused"
	TaskStatusCompleted = "completed"
	TaskStatusFailed    = "failed"
	TaskStatusCancelled = "cancelled"
	TaskStatusTimeout   = "timeout"
)

// 暂停原因（与契约 pause_reason 枚举一致）。user 由暂停接口或执行侧轮间
// 收口写入；confirm（敏感确认）与 limit（轮数 / 费用上限）由执行侧写入；
// error 预留。
const (
	PauseReasonUser    = "user"
	PauseReasonConfirm = "confirm"
	PauseReasonLimit   = "limit"
	PauseReasonError   = "error"
)

// 汇报状态（与契约 report_status 枚举一致）：终态汇报发出后由汇报网关
// 回填 reported。
const (
	ReportStatusPending  = "pending"
	ReportStatusReported = "reported"
	ReportStatusSkipped  = "skipped"
	ReportStatusFailed   = "failed" // 重投超限的终态（000056）
)

// 步骤类型与状态（与契约 TaskStep / 迁移 CHECK 一致）。
const (
	StepTypeThink   = "think"
	StepTypeTool    = "tool"
	StepTypeMessage = "message"

	StepStatusRunning = "running"
	StepStatusDone    = "done"
	StepStatusFailed  = "failed"
	StepStatusSkipped = "skipped"
)

// 约束的合法取值与缺省（契约 AgentTaskConstraints）。max_rounds 缺省取
// 服务端配置 agent.subagent_max_rounds（registry 接线时传入）；时长缺省
// 90 分钟（编排者拍板：原 30 分钟作废）。
const (
	maxRoundsLimit       = 100
	timeLimitMinutesMax  = 480
	defaultTimeLimitMin  = 90
	goalMaxRunes         = 4000
	contextMaxRunes      = 4000
	guidanceMaxRunes     = 2000
	titleGoalPrefixRunes = 20 // 无头会话标题「子任务 ·」后带的目标截断长度
	summaryMaxRunes      = 200
	resultMaxBytes       = 64 << 10
	guidanceSep          = "\n"
)

// TaskQueue 是子 agent 任务的消息队列名。队列拓扑（主队列 / 死信 / 重试
// 四件套）已在 internal/infra/mq 一次声明齐全，名字直接取其导出常量，
// 发布与消费两侧和声明侧共用同一个字面量来源。
const TaskQueue = mqx.AgentTaskQueue

// Constraints 是 constraints jsonb 列的值类型（契约 AgentTaskConstraints）：
// 三个键全部可选，nil 键表示用服务端缺省；整列为 NULL 表示用户没有提约束。
type Constraints struct {
	MaxRounds        *int   `json:"max_rounds,omitempty"`
	TimeLimitMinutes *int   `json:"time_limit_minutes,omitempty"`
	CostLimit        *int64 `json:"cost_limit,omitempty"`
}

// anyConstraint 是否至少显式给了一个约束（决定列写 NULL 还是对象）。
func (c Constraints) anyConstraint() bool {
	return c.MaxRounds != nil || c.TimeLimitMinutes != nil || c.CostLimit != nil
}

// 编译期保证满足 driver.Valuer：Value 的返回类型必须写成 driver.Value。
var _ driver.Valuer = Constraints{}

// Value 实现 driver.Valuer：没有任何显式约束写 NULL，否则存对象。
func (c Constraints) Value() (driver.Value, error) {
	if !c.anyConstraint() {
		return nil, nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("约束序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner：NULL 收成全零值。
func (c *Constraints) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*c = Constraints{}
		return nil
	}
	if err := json.Unmarshal(raw, c); err != nil {
		return fmt.Errorf("约束反序列化失败: %w", err)
	}
	return nil
}

// AgentTask 是 agent_tasks 表的行模型。
type AgentTask struct {
	ID                string      `gorm:"column:id;type:uuid"`
	UserID            string      `gorm:"column:user_id;type:uuid"`
	ConversationID    *string     `gorm:"column:conversation_id;type:uuid"`
	AgentID           string      `gorm:"column:agent_id;type:uuid"`
	Goal              string      `gorm:"column:goal"`
	Context           *string     `gorm:"column:context"`
	Constraints       Constraints `gorm:"column:constraints;type:jsonb"`
	Status            string      `gorm:"column:status"`
	PauseReason       *string     `gorm:"column:pause_reason"`
	UserGuidance      *string     `gorm:"column:user_guidance"`
	Plan              JSONRaw     `gorm:"column:plan;type:jsonb"`
	RoundsUsed        int         `gorm:"column:rounds_used"`
	Usage             JSONRaw     `gorm:"column:usage;type:jsonb"`
	CostAmount        *int64      `gorm:"column:cost_amount"`
	Result            *string     `gorm:"column:result"`
	ErrorMessage      *string     `gorm:"column:error_message"`
	ReportStatus      string      `gorm:"column:report_status"`
	DispatchMessageID *string     `gorm:"column:dispatch_message_id;type:uuid"`
	ReportMessageID   *string     `gorm:"column:report_message_id;type:uuid"`
	StartedAt         *time.Time  `gorm:"column:started_at"`
	FinishedAt        *time.Time  `gorm:"column:finished_at"`
	// LastEnqueuedAt 最近一次消息发布到队列的时刻（迁移 000050）：补投
	// 节流用，NULL 按创建时间计。
	LastEnqueuedAt *time.Time `gorm:"column:last_enqueued_at"`
	// InterruptedCount 因服务重启被中断的累计次数（迁移 000050）：累计
	// 3 次后不再重新排队，按失败收口。
	InterruptedCount int `gorm:"column:interrupted_count"`
	// ResumeConversationID 是断点续跑的无头会话 ID（迁移 000056）：首次
	// 认领后由执行侧回填，恢复时在此会话上追加指示继续跑，已完成步骤保留。
	ResumeConversationID *string `gorm:"column:resume_conversation_id;type:uuid"`
	// PendingConfirm 是待确认的敏感工具调用（迁移 000056）：pause_reason=
	// confirm 时有值，批准 / 驳回 / 超时后清除。
	PendingConfirm JSONRaw `gorm:"column:pending_confirm;type:jsonb"`
	// PauseRequested 是运行中请求暂停的标记（迁移 000056）：置位后状态仍
	// 是 running，执行侧在下一轮开始前收尾成 paused（pause_reason=user）。
	PauseRequested bool `gorm:"column:pause_requested"`
	// RuntimeMs 是跨暂停 / 恢复累计的实际运行时长毫秒（迁移 000056）：时长
	// 上限按「时限 - 已运行」的剩余量执行（started_at 每次认领都重置，
	// 单看它会低估已消耗的时限）。
	RuntimeMs int64 `gorm:"column:runtime_ms"`
	// ReportAttempts 是终态汇报的重投尝试次数（迁移 000056）：按次数退避，
	// 超过上限置 report_status=failed 停止重试。
	ReportAttempts int       `gorm:"column:report_attempts"`
	CreatedAt      time.Time `gorm:"column:created_at"`
	UpdatedAt      time.Time `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (AgentTask) TableName() string { return "agent_tasks" }

// TaskStep 是 agent_task_steps 表的行模型。
type TaskStep struct {
	ID            string    `gorm:"column:id;type:uuid"`
	TaskID        string    `gorm:"column:task_id;type:uuid"`
	Seq           int       `gorm:"column:seq"`
	Type          string    `gorm:"column:type"`
	Title         string    `gorm:"column:title"`
	InputSummary  *string   `gorm:"column:input_summary"`
	OutputSummary *string   `gorm:"column:output_summary"`
	Status        string    `gorm:"column:status"`
	DurationMs    *int64    `gorm:"column:duration_ms"`
	CreatedAt     time.Time `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (TaskStep) TableName() string { return "agent_task_steps" }

// JSONRaw 是可空 jsonb 列的值类型（agent_tasks 的 plan 与 usage）：nil/空
// 写成 SQL NULL，读回时保留原始 JSON 字节。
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

// validUUID 判断字符串是否是合法 UUID（路径参数与查询参数的形状校验，
// 非法形状不打到数据库）。
func validUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// ---- 请求与传输对象（与契约 schema 一一对应） ----

// ConstraintsInput 对应契约 AgentTaskConstraints 的请求形状。
type ConstraintsInput struct {
	MaxRounds        *int   `json:"max_rounds" binding:"omitempty,min=1,max=100"`
	TimeLimitMinutes *int   `json:"time_limit_minutes" binding:"omitempty,min=1,max=480"`
	CostLimit        *int64 `json:"cost_limit" binding:"omitempty,min=0"`
}

// CreateRequest 对应契约 AgentTaskCreate。
type CreateRequest struct {
	AgentID        string            `json:"agent_id" binding:"required,uuid"`
	ConversationID string            `json:"conversation_id" binding:"omitempty,uuid"`
	Goal           string            `json:"goal" binding:"required,max=4000"`
	Context        string            `json:"context" binding:"omitempty,max=4000"`
	Constraints    *ConstraintsInput `json:"constraints"`
}

// ActionRequest 对应契约 AgentTaskAction：暂停与恢复共用。guidance 两处
// 通用；max_rounds / cost_limit 只在恢复时生效（放宽上限后续跑）。
type ActionRequest struct {
	Guidance  string `json:"guidance" binding:"omitempty,max=2000"`
	MaxRounds *int   `json:"max_rounds" binding:"omitempty,min=1,max=100"`
	CostLimit *int64 `json:"cost_limit" binding:"omitempty,min=0"`
}

// PendingConfirm 是 pending_confirm jsonb 列的值类型（执行侧内部形状：
// 确认卡片、站内通知与恢复指引都从这里取要素）。
type PendingConfirm struct {
	ConversationID string    `json:"conversation_id"` // 待确认调用所在的无头会话
	CallID         string    `json:"call_id"`
	ToolName       string    `json:"tool_name"`
	Summary        *string   `json:"summary"`
	Args           *string   `json:"args,omitempty"`        // 原始参数 JSON（服务端按它执行已批准的调用）
	ArgsDigest     string    `json:"args_digest,omitempty"` // 参数规范化摘要（校验凭证与暂停时那次调用一致）
	Approved       bool      `json:"approved,omitempty"`    // true = 用户已批准（一次性放行凭证）
	RequestedAt    time.Time `json:"requested_at"`
}

// ConstraintsDTO 对应契约 AgentTaskConstraints 的响应形状。
type ConstraintsDTO struct {
	MaxRounds        *int   `json:"max_rounds,omitempty"`
	TimeLimitMinutes *int   `json:"time_limit_minutes,omitempty"`
	CostLimit        *int64 `json:"cost_limit,omitempty"`
}

// StepDTO 对应契约 AgentTaskStep（字段名与事件步骤结构 TaskStep 对齐：
// 数据库列是 seq，对外统一叫 index）。
type StepDTO struct {
	Index         int       `json:"index"`
	Type          string    `json:"type"`
	Title         string    `json:"title"`
	InputSummary  *string   `json:"input_summary"`
	OutputSummary *string   `json:"output_summary"`
	Status        string    `json:"status"`
	DurationMs    *int64    `json:"duration_ms"`
	CreatedAt     time.Time `json:"created_at"`
}

// TaskDTO 对应契约 AgentTask。
type TaskDTO struct {
	ID             string         `json:"id"`
	ConversationID *string        `json:"conversation_id"`
	AgentID        string         `json:"agent_id"`
	Goal           string         `json:"goal"`
	Context        *string        `json:"context"`
	Constraints    ConstraintsDTO `json:"constraints"`
	Status         string         `json:"status"`
	PauseReason    *string        `json:"pause_reason"`
	Guidance       *string        `json:"guidance"`
	RoundsUsed     int            `json:"rounds_used"`
	// InterruptedCount 因服务重启被中断的累计次数（迁移 000050）。
	// StepsTotal 是已落库的步骤总数（只读；详情接口回填，列表不查）。
	StepsTotal       int     `json:"steps_total"`
	InterruptedCount int     `json:"interrupted_count"`
	DurationMs       *int64  `json:"duration_ms"`
	Usage            JSONRaw `json:"usage"`
	CostAmount       *int64  `json:"cost_amount"`
	Result           *string `json:"result"`
	ErrorMessage     *string `json:"error_message"`
	ReportStatus     string  `json:"report_status"`
	// DispatchMessageID / ReportMessageID 与契约 AgentTask 一致（只读回显：
	// 主 agent 派发时的消息 ID 与终态汇报的消息 ID；列表与详情都返回）。
	DispatchMessageID *string    `json:"dispatch_message_id"`
	ReportMessageID   *string    `json:"report_message_id"`
	StartedAt         *time.Time `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// TaskDetailDTO 对应契约 AgentTaskDetail：任务之外内嵌全部步骤（升序）。
type TaskDetailDTO struct {
	TaskDTO
	Steps []StepDTO `json:"steps"`
}
