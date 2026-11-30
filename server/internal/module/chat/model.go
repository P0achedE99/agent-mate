// Package chat 是会话与消息模块：会话增删改查、消息列表、流式对话、
// 中途停止、重新生成、消息反馈、断线续传、自动起标题与双端同步通道。
// 表结构见迁移 000007_chat（conversations、messages、message_feedback）。
// 跨模块协作只经本包 Service 与 Events 的方法完成。
package chat

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 11500-11599。HTTP 状态按契约：校验类 422、
// 并发冲突 409、资源不存在用通用 404。
var (
	errInvalidConversation = errs.New(11500, http.StatusUnprocessableEntity, "请求参数不合法")
	errGenerating          = errs.New(11501, http.StatusConflict, "这个会话正在生成回答，请稍候或先停止")
	errNoChatChannel       = errs.New(11502, http.StatusUnprocessableEntity, "还没有可用的对话渠道，请先到「服务渠道」完成配置")
	// errDocAttachment（11503）已弃用：文档附件自对话文件问答（G2）起放开，
	// 类型类拒绝改用 11517。保留号位与占位文案，不再有代码路径返回它。
	errDocAttachment    = errs.New(11503, http.StatusUnprocessableEntity, "已弃用")
	errImageTooLarge    = errs.New(11504, http.StatusUnprocessableEntity, "图片太大（超过 4 MB），无法在对话中附加")
	errInvalidMessage   = errs.New(11505, http.StatusUnprocessableEntity, "消息内容与附件不能同时为空")
	errInvalidFeedback  = errs.New(11506, http.StatusUnprocessableEntity, "只能对助手消息点赞或点踩")
	errRegenerateTarget = errs.New(11507, http.StatusUnprocessableEntity, "只能对会话里的消息重新生成")
	errEditConflict     = errs.New(11508, http.StatusUnprocessableEntity, "edit_of 与 parent_message_id 只能提供一个")
	errInvalidFolder    = errs.New(11509, http.StatusUnprocessableEntity, "文件夹名称不能为空且不超过 50 个字")
	errFolderNameTaken  = errs.New(11514, http.StatusConflict, "同名文件夹已存在")
	errFolderLimit      = errs.New(11515, http.StatusUnprocessableEntity, "文件夹数量已达上限（100 个）")
	// errModelNotInChannel 渠道本身存在但智能体指定的模型不在它的模型列表
	// 里（导入的智能体常见）。与 errNoChatChannel 区分开，用户才知道要去
	// 改智能体的模型而不是去添加渠道。
	errModelNotInChannel = errs.New(11516, http.StatusUnprocessableEntity, "模型不在对话渠道的模型列表里")
	// errDocTypeUnsupported / errDocTooLarge / errDocTooMany 是文档附件的
	// 三类拒绝（对话文件问答 G2）：类型不可解析、超过单个大小上限、条数超限。
	errDocTypeUnsupported = errs.New(11517, http.StatusUnprocessableEntity, "暂不支持在对话中问答这类文档，支持的类型：pdf、docx、xlsx、pptx、txt、md、html、csv")
	errDocTooLarge        = errs.New(11518, http.StatusUnprocessableEntity, "文档太大（超过 20 MB），无法在对话中附加")
	errDocTooMany         = errs.New(11519, http.StatusUnprocessableEntity, "文档附件最多 3 个，请减少附件数量")
	// errConfirmRepeated / errConfirmGone 是敏感操作确认（F8）的两类拒绝：
	// 一次确认只能回答一次，重复回答 409；call_id 不存在、不属于该会话、
	// 确认已结束或已超时统一按「已失效」404。
	errConfirmRepeated = errs.New(11520, http.StatusConflict, "该确认已回答过，不能重复回答")
	errConfirmGone     = errs.New(11521, http.StatusNotFound, "该确认已失效")
	// errConfirmTaskExpired 是无头会话（子 agent 任务）跨进程确认的「已
	// 超时」：仅在墓碑证实「确实是任务确认且已被兜底按拒绝收口」时返回
	//（11524，全仓未占用；11522 已被主对话保护占用），其余情况保持
	// 11521 不变——交互式确认的契约口径不受任务路径影响
	errConfirmTaskExpired = errs.New(11524, http.StatusConflict, "该确认已超时，任务已按拒绝继续")
	// errMainConvProtected 是主对话保护（T1 第一棒）：删除（含批量删除）、
	// 归档、改标题、移入文件夹一律 422，具体动作在 Detail 里说明。切换
	// 智能体与记忆开关不受限。
	errMainConvProtected = errs.New(11522, http.StatusUnprocessableEntity, "主对话不能这样修改")
	// errInvalidProactive 是主动消息投递入参的校验拒绝：来源不合法、正文
	// 为空或超长、卡片超限。
	errInvalidProactive = errs.New(11523, http.StatusUnprocessableEntity, "主动消息不合法")
	// errConfirmBody 是确认接口的请求体校验：approve 缺失或不是布尔值。
	// 用通用参数码 10001，契约状态 422（不走 ErrInvalidParams 哨兵，
	// 那个映射的是 400）。
	errConfirmBody = errs.New(errs.CodeInvalidParams, http.StatusUnprocessableEntity, "请求体必须包含布尔字段 approve")

	// error 事件里的业务码：契约只要求整数，落在模块号段内。
	errCodeModel    = 11510 // 模型服务错误
	errCodeCanceled = 11511 // 生成被取消
	errCodeTimeout  = 11512 // 模型服务响应超时
	errCodeTool     = 11513 // 工具执行超时等
)

// ErrModelNotInChannel 供装配层（registry/chat.go 的渠道网关）在「模型不在
// 渠道的模型列表」时返回，resolveChatModel 靠业务码把它与「没有渠道」区分。
var ErrModelNotInChannel = errModelNotInChannel

// 消息角色与状态（迁移检查约束的同名取值）。
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"

	StatusGenerating = "generating"
	StatusCompleted  = "completed"
	StatusStopped    = "stopped"
	StatusFailed     = "failed"
)

// 消息来源（迁移 000044 的 messages.origin 检查约束同款取值）：chat 普通
// 对话；reminder 到期提醒（系统以助手身份插入）；automation 自动化结果；
// task_report 子 agent 汇报；system 系统插入。
const (
	OriginChat       = "chat"
	OriginReminder   = "reminder"
	OriginAutomation = "automation"
	OriginTask       = "task"
	OriginTaskReport = "task_report"
	OriginSystem     = "system"
)

// MainConversationTitle 是主对话的固定标题（不参与自动命名）。
const MainConversationTitle = "主对话"

// DefaultTitle 是新建会话的缺省标题，自动命名只覆盖这个值。
const DefaultTitle = "新对话"

// TitleQueue 是自动起标题任务的队列名（拓扑在 infra/mq 一次性声明）。
const TitleQueue = "agentmate.title"

// SummaryQueue 是长对话滚动摘要任务的队列名（拓扑在 infra/mq 一次性声明）。
const SummaryQueue = "agentmate.summary"

// AttachmentSummaryQueue 是大文档附件摘要任务的队列名（拓扑在 infra/mq
// 一次性声明）。摘要供提示词注入使用：大文档只注入开头与摘要，全文经
// read_attachment 工具按需读取。
const AttachmentSummaryQueue = "agentmate.attachment.summary"

// 单张图片附件的大小上限（契约之外的产品约束，见任务简报）。
const maxImageBytes = 4 << 20

// VarMap 是 conversations.variables jsonb 列的值类型：变量名到值的映射。
type VarMap map[string]string

// Value 实现 driver.Valuer。nil 映射写成 {}，与列默认值一致。
func (m VarMap) Value() (driver.Value, error) {
	if m == nil {
		return "{}", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("变量映射序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (m *VarMap) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	out := VarMap{}
	if raw != nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("变量映射反序列化失败: %w", err)
		}
	}
	if out == nil {
		out = VarMap{}
	}
	*m = out
	return nil
}

// Conversation 是 conversations 表的行模型。主键由应用层生成 uuid v7。
type Conversation struct {
	ID       string  `gorm:"column:id;type:uuid"`
	UserID   string  `gorm:"column:user_id;type:uuid"`
	AgentID  string  `gorm:"column:agent_id;type:uuid"`
	FolderID *string `gorm:"column:folder_id;type:uuid"`
	Title    string  `gorm:"column:title"`
	Pinned   bool    `gorm:"column:pinned"`
	Archived bool    `gorm:"column:archived"`
	// IsMain 标记主对话（迁移 000044）：每人至多一个（部分唯一索引兜底），
	// 删除/归档/改名/移入文件夹被拒，列表恒排第一。
	IsMain    bool   `gorm:"column:is_main"`
	Variables VarMap `gorm:"column:variables;type:jsonb"`
	// AgentMemoryEnabled 是会话所属智能体的记忆开关（非列字段）：服务层在
	// GetConversation 里从智能体网关带出，供抽取执行前复核智能体级开关；
	// nil 表示开启（网关未接线或内置智能体）。不在任何 SQL/DTO 里。
	AgentMemoryEnabled *bool `gorm:"-"`
	// 记忆挂钩（迁移 000014）：开关与抽取水位。水位字段仅供记忆模块经
	// 窄接口读写，会话接口不输出。
	MemoryEnabled               bool       `gorm:"column:memory_enabled"`
	MemoryExtractedUntil        *string    `gorm:"column:memory_extracted_until;type:uuid"`
	MemoryExtractScheduledUntil *string    `gorm:"column:memory_extract_scheduled_until;type:uuid"`
	MemoryExtractFailures       int        `gorm:"column:memory_extract_failures"`
	MemoryExtractNextAttemptAt  *time.Time `gorm:"column:memory_extract_next_attempt_at"`
	// MemoryExtractClaimedAt 是当前在途抽取任务的领取时间（迁移 000016）：
	// 卡住判定按它判断，与消息年龄无关。
	MemoryExtractClaimedAt *time.Time `gorm:"column:memory_extract_claimed_at"`
	// 滚动摘要（迁移 000018）：SummaryUptoMessageID 是覆盖点，组装上下文时
	// 只有当前父链经过覆盖点才使用摘要；SummaryClaimedAt 是在途摘要任务的
	// 领取时间（卡住判定按它）；SummaryMsgCount 是摘要落库时覆盖点在链上的
	// 序号（冗余计数，状态展示直接读会话行，列表接口不必回溯消息骨架）。
	// 四个字段仅供本模块的摘要任务读写，会话接口只输出换算后的摘要状态，
	// 不输出摘要正文。
	SummaryText          string     `gorm:"column:summary_text"`
	SummaryUptoMessageID *string    `gorm:"column:summary_upto_message_id;type:uuid"`
	SummaryClaimedAt     *time.Time `gorm:"column:summary_claimed_at"`
	SummaryMsgCount      int        `gorm:"column:summary_msg_count"`
	LastMessageAt        *time.Time `gorm:"column:last_message_at"`
	CreatedAt            time.Time  `gorm:"column:created_at"`
	UpdatedAt            time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Conversation) TableName() string { return "conversations" }

// CardMap 是 messages.card jsonb 列的值类型：操作卡片的键值对（type 为
// 必有键，如 reminder）。nil 映射写 NULL（不是 {}）：没有卡片与空卡片是
// 两回事，契约里 card 的空值语义就是 null。
type CardMap map[string]any

// Value 实现 driver.Valuer（GORM 写 jsonb 列）；nil 写 NULL。
func (m CardMap) Value() (driver.Value, error) {
	if m == nil {
		return nil, nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("卡片序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner（GORM 读 jsonb 列）；NULL 读成 nil。
func (m *CardMap) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*m = nil
		return nil
	}
	out := CardMap{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("卡片反序列化失败: %w", err)
	}
	*m = out
	return nil
}

// Folder 是 folders 表的行模型（迁移 000008）。主键由应用层生成 uuid v7；
// (user_id, name) 唯一约束由迁移建立，重名插入在服务层先查后插并映射为 409。
type Folder struct {
	ID        string    `gorm:"column:id;type:uuid"`
	UserID    string    `gorm:"column:user_id;type:uuid"`
	Name      string    `gorm:"column:name"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Folder) TableName() string { return "folders" }

// Message 是 messages 表的行模型。ID 是时间有序的 uuid v7，
// 游标分页与分支链回溯都依赖这一点。
type Message struct {
	ID               string  `gorm:"column:id;type:uuid"`
	ConversationID   string  `gorm:"column:conversation_id;type:uuid"`
	UserID           string  `gorm:"column:user_id;type:uuid"`
	ParentMessageID  *string `gorm:"column:parent_message_id;type:uuid"`
	IsRoot           bool    `gorm:"column:is_root"`
	Role             string  `gorm:"column:role"`
	Content          string  `gorm:"column:content"`
	ReasoningContent string  `gorm:"column:reasoning_content"`
	// Origin 是消息来源（迁移 000044）：普通对话恒为 chat，主动消息（提醒、
	// 自动化结果等）按插入方给定。空值在仓储层兜底为 chat（检查约束要求）。
	Origin string `gorm:"column:origin"`
	// Card 是操作卡片（提醒的完成/推迟按钮等），nil 表示没有卡片。
	Card CardMap `gorm:"column:card;type:jsonb"`
	// DedupeKey 是主动消息的幂等键（会话内唯一，部分唯一索引兜底）；普通
	// 消息为 nil。空串在仓储层兜底为 NULL，避免空串占用幂等键。
	DedupeKey    *string          `gorm:"column:dedupe_key"`
	ToolCalls    ToolCallRecords  `gorm:"column:tool_calls;type:jsonb"`
	Citations    CitationList     `gorm:"column:citations;type:jsonb"`
	Attachments  AttachmentList   `gorm:"column:attachments;type:jsonb"`
	Status       string           `gorm:"column:status"`
	Model        *string          `gorm:"column:model"`
	Usage        *MessageUsageDTO `gorm:"column:usage;type:jsonb"`
	FinishReason string           `gorm:"column:finish_reason"`
	ErrorMessage *string          `gorm:"column:error_message"`
	CreatedAt    time.Time        `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (Message) TableName() string { return "messages" }

// MessageFeedback 是 message_feedback 表的行模型，一条消息至多一条反馈。
type MessageFeedback struct {
	MessageID string    `gorm:"column:message_id;type:uuid"`
	UserID    string    `gorm:"column:user_id;type:uuid"`
	Rating    string    `gorm:"column:rating"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (MessageFeedback) TableName() string { return "message_feedback" }

// ToolCallRecord 与契约 ToolCallRecord 一致；arguments 保持原始 JSON 对象。
type ToolCallRecord struct {
	CallID        string          `json:"call_id"`
	ToolName      string          `json:"tool_name"`
	Arguments     json.RawMessage `json:"arguments"`
	Success       *bool           `json:"success"`
	ResultSummary *string         `json:"result_summary"`
}

// ToolCallRecords 是 tool_calls jsonb 列的值类型。
type ToolCallRecords []ToolCallRecord

// Value 实现 driver.Valuer。
func (r ToolCallRecords) Value() (driver.Value, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("工具调用记录序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (r *ToolCallRecords) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*r = nil
		return nil
	}
	if err := json.Unmarshal(raw, r); err != nil {
		return fmt.Errorf("工具调用记录反序列化失败: %w", err)
	}
	return nil
}

// ---- 自定义 HTTP 工具（F6）的跨模块窄接口：实现由装配层适配到 tool 模块 ----

// CustomToolSpec 是本模块视角下解析好的自定义工具元信息：只含给模型看的
// 字段。工具的 API 密钥留在 tool 模块内部解密，绝不经本结构进入对话模块。
type CustomToolSpec struct {
	ID string
	// Name 是给模型看的工具名（tool 模块已校验不与内置工具重名、用户内唯一）
	Name        string
	Description string
	// Parameters 是参数 JSON Schema（type object），由装配层按工具定义换算，
	// 本模块原样透传给运行时
	Parameters json.RawMessage
	// Sensitive 为 true 时执行前要经确认接口取得用户批准
	Sensitive bool
}

// CustomToolResult 是一次自定义工具执行的归一结果（执行器已把失败收敛成
// 中文说明；本模块据此组装给模型的文本，不透传任何原始错误串）。
type CustomToolResult struct {
	Success      bool
	StatusCode   int // 0 表示没拿到 HTTP 响应（网络、超时、SSRF 拒绝等）
	ContentType  string
	DurationMS   int64
	BodyPreview  string
	ErrorMessage string
}

// CustomToolGateway 是本模块向工具模块声明的窄接口：按 custom:<工具ID> 的
// ID 解析元信息与执行。实现由注册文件适配；为 nil 时（未接线）custom: 引用
// 被跳过。
type CustomToolGateway interface {
	// Resolve 取工具给模型看的元信息，带归属校验（非本人工具按不存在处理）。
	Resolve(ctx context.Context, userID, toolID string) (*CustomToolSpec, error)
	// Execute 执行一次工具调用（密钥解密与注入都在 tool 模块内部完成）。
	// 参数不合法返回业务错误；网络与上游失败在返回值里（Success=false 与
	// 中文说明），不作为错误。
	Execute(ctx context.Context, userID, toolID string, args json.RawMessage) (CustomToolResult, error)
}

// ---- MCP 工具（F9）与生图工具（F12）的跨模块窄接口 ----

// McpToolSpec 是 MCP 服务器已发现的一个工具（本模块视角下给模型看的元信息）。
type McpToolSpec struct {
	Name        string
	Description string
	// InputSchema 是参数 JSON Schema，mcp 模块原样保存，本模块原样透传
	InputSchema json.RawMessage
}

// McpServerSpec 是本模块视角下解析好的 MCP 服务器。鉴权头在 mcp 模块内部
// 解密，绝不经本结构进入对话模块。
type McpServerSpec struct {
	ID        string
	Name      string
	Sensitive bool // 为 true 时该服务器的所有工具按敏感工具处理（经确认流程）
	Tools     []McpToolSpec
}

// McpToolResult 是一次 MCP 工具调用的归一结果：mcp 模块已把协议结果收敛成
// 给模型的文本（带「不可信数据」防护说明并截断），本模块不再加工。
type McpToolResult struct {
	Text string
}

// McpToolGateway 是本模块向 MCP 模块声明的窄接口：按服务器 ID 解析元信息
// 与执行工具。实现由注册文件适配；为 nil 时（未接线）mcp: 引用被跳过。
type McpToolGateway interface {
	// Resolve 取服务器与其已发现的工具清单，带归属校验（非本人服务器按
	// 不存在处理）。
	Resolve(ctx context.Context, userID, serverID string) (*McpServerSpec, error)
	// Execute 执行一次工具调用（鉴权头解密与 JSON-RPC 交互都在 mcp 模块
	// 内部完成）。失败返回业务错误（中文说明，不带上游原文与鉴权头）。
	Execute(ctx context.Context, userID, serverID, toolName string, args json.RawMessage) (McpToolResult, error)
}

// ImageGenInput 是对话里发起一次生图的入参：按契约 ImageGenerateRequest 的
// 可选参数，外加会话归属信息（任务挂到本轮回答的助手消息上）。
type ImageGenInput struct {
	Prompt               string
	Size                 string
	Quality              string
	Background           string
	ReferenceImageFileID string
	// ConversationID / MessageID 是任务归属的会话与助手消息（必带，由本
	// 模块填本轮上下文），生图模块据此校验归属并落库
	ConversationID string
	MessageID      string
}

// ImageGenStatus 是一次生图任务查询的归一结果。
type ImageGenStatus struct {
	Status string // pending / running / succeeded / failed / canceled
	FileID string // 成功时的生成图文件 ID，其余为空
	ErrMsg string // 失败时的中文说明，其余为空
}

// ImageGenGateway 是本模块向生图模块声明的窄接口：创建任务与查进度。
// 实现由注册文件适配；为 nil 时（未接线）image_generation 工具不装配。
type ImageGenGateway interface {
	// Create 创建一次生图任务，返回任务 ID。渠道缺失、在途上限（429/10006）
	// 等业务失败返回带中文说明的错误。
	Create(ctx context.Context, userID string, in ImageGenInput) (jobID string, err error)
	// Get 查询任务当前状态（别人的或不存在按错误返回）。
	Get(ctx context.Context, userID, jobID string) (ImageGenStatus, error)
}

// VideoGenInput 是对话里发起一次生视频的入参：提示词与可选参数，外加会话
// 归属（任务挂到本轮回答的助手消息上，完成后由生视频的周期任务回挂成片）。
type VideoGenInput struct {
	Prompt  string
	Seconds int
	Size    string
	// ConversationID / MessageID 是任务归属的会话与助手消息（必带，由本
	// 模块填本轮上下文），生视频模块据此校验归属并落库
	ConversationID string
	MessageID      string
}

// VideoGenSubmitResult 是一次生视频提交的结果。
type VideoGenSubmitResult struct {
	JobID string
	// Created 为 false 表示命中了 60 秒同提示词去重：返回的是已有的在途
	// 任务，语义上仍是「已开始生成」，工具不需要区分。
	Created bool
}

// VideoGenGateway 是本模块向生视频模块声明的窄接口：提交任务（异步，不
// 等待）。实现由注册文件适配；为 nil 时（未接线）video_generation 工具
// 不装配。轮询进度不在本接口里：生视频一律异步回挂，对话侧不等待。
type VideoGenGateway interface {
	// Submit 提交一次生视频任务。渠道缺失（14401）、并发上限（14402）、
	// 每日上限（14403）等业务失败返回带中文说明的错误，由工具转告模型。
	Submit(ctx context.Context, userID string, in VideoGenInput) (VideoGenSubmitResult, error)
}

// Citation 与契约 Citation 一致。KnowledgeBaseID 是知识库引用的定位字段
// （客户端打开分块详情用），联网搜索的引用没有它，输出为 null。FileID 是
// 对话文档附件引用的定位字段（对话文件问答 G2：客户端打开原文件用），
// 知识库与联网搜索的引用没有它，输出为 null。
type Citation struct {
	Title           string  `json:"title"`
	URL             *string `json:"url"`
	Snippet         *string `json:"snippet"`
	PageNumber      *int    `json:"page_number"`
	DocumentID      *string `json:"document_id"`
	ChunkID         *string `json:"chunk_id"`
	KnowledgeBaseID *string `json:"knowledge_base_id"`
	FileID          *string `json:"file_id"`
}

// CitationList 是 citations jsonb 列的值类型。
type CitationList []Citation

// Value 实现 driver.Valuer。
func (l CitationList) Value() (driver.Value, error) {
	b, err := json.Marshal(l)
	if err != nil {
		return nil, fmt.Errorf("引用列表序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (l *CitationList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*l = nil
		return nil
	}
	if err := json.Unmarshal(raw, l); err != nil {
		return fmt.Errorf("引用列表反序列化失败: %w", err)
	}
	return nil
}

// Attachment 与契约 Attachment 一致，消息上的附件快照。TextStatus 等三个
// 文档字段带 omitempty：图片附件不输出这些键（契约「图片附件没有该字段」），
// 文档附件由生成流程同步提取后写回（ready / failed）。ExpiresAt 是媒体文件
// 的预计过期时刻（对话里的图片和视频只保留 7 天），随快照落库；文档附件为
// nil。Expired 在快照写入时恒为 false（文件已过期在写入前就被 410 拦住），
// 老快照反序列化缺失时同为 false。
type Attachment struct {
	FileID     string     `json:"file_id"`
	FileName   string     `json:"file_name"`
	MimeType   *string    `json:"mime_type"`
	SizeBytes  *int64     `json:"size_bytes"`
	ExpiresAt  *time.Time `json:"expires_at"`
	Expired    bool       `json:"expired"`
	TextStatus *string    `json:"text_status,omitempty"`
	PageCount  *int       `json:"page_count,omitempty"`
	CharCount  *int       `json:"char_count,omitempty"`
}

// AttachmentList 是 attachments jsonb 列的值类型。
type AttachmentList []Attachment

// Value 实现 driver.Valuer。
func (l AttachmentList) Value() (driver.Value, error) {
	b, err := json.Marshal(l)
	if err != nil {
		return nil, fmt.Errorf("附件列表序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (l *AttachmentList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*l = nil
		return nil
	}
	if err := json.Unmarshal(raw, l); err != nil {
		return fmt.Errorf("附件列表反序列化失败: %w", err)
	}
	return nil
}

// PageOffset 是提取文本分页偏移数组（attachment_texts.page_offsets）的元素：
// 页文本在归一化全文里的字符起止（rune 计，End 为开区间）。它是权威分页依据
// ——全文里的分隔标记可能恰好出现在文档正文里，不能靠重新切分还原页边界。
type PageOffset struct {
	Page  int `json:"page"`
	Start int `json:"start"`
	End   int `json:"end"`
}

// PageOffsets 是 page_offsets jsonb 列的值类型。
type PageOffsets []PageOffset

// Value 实现 driver.Valuer。
func (o PageOffsets) Value() (driver.Value, error) {
	b, err := json.Marshal(o)
	if err != nil {
		return nil, fmt.Errorf("分页偏移序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (o *PageOffsets) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*o = nil
		return nil
	}
	if err := json.Unmarshal(raw, o); err != nil {
		return fmt.Errorf("分页偏移反序列化失败: %w", err)
	}
	return nil
}

// 附件提取文本的缓存状态（attachment_texts.summary_status 的取值，迁移
// 000031）。提取行落库时恒为 AttachmentSummaryNone；首次遇到大文档时置
// pending 并投递摘要任务，消费者成功写 ready（带摘要）、连续失败写 failed。
const (
	AttachmentSummaryNone    = "none"
	AttachmentSummaryPending = "pending"
	AttachmentSummaryReady   = "ready"
	AttachmentSummaryFailed  = "failed"
)

// AttachmentText 是 attachment_texts 表的行模型（迁移 000031）：文档附件的
// 提取文本缓存，按 file_id 全库唯一——同一文件只下载解析一次，命中即复用。
type AttachmentText struct {
	// FileID 是主键：缓存按 file_id 全库唯一，gorm 标签与迁移 000031 的
	// PRIMARY KEY 对应。
	FileID    string `gorm:"column:file_id;type:uuid;primaryKey"`
	UserID    string `gorm:"column:user_id;type:uuid"`
	Kind      string `gorm:"column:kind"`
	PageCount int    `gorm:"column:page_count"`
	// CharCount 是提取到的总字符数（rune 计）：由 page_offsets 重新计数
	// 而来，不含页间分隔标记，与分页偏移的起止恒一致。
	CharCount   int         `gorm:"column:char_count"`
	Content     string      `gorm:"column:content"`
	PageOffsets PageOffsets `gorm:"column:page_offsets;type:jsonb"`
	Summary     *string     `gorm:"column:summary"`
	// SummaryStatus 本迁移只写缺省值 none，语义与流转见迁移注释（下一棒接手）。
	SummaryStatus string    `gorm:"column:summary_status"`
	CreatedAt     time.Time `gorm:"column:created_at"`
	UpdatedAt     time.Time `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (AttachmentText) TableName() string { return "attachment_texts" }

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

// ---- 传输对象（与 openapi.yaml 的 schema 一一对应） ----

// AgentBriefDTO 对应契约 AgentBrief，由智能体模块的 Brief 换算而来。
// Variables 不在契约 AgentBrief 里，仅供本模块按智能体变量过滤请求值使用，
// 用 json:- 挡在 HTTP 响应之外。
type AgentBriefDTO struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	AvatarFileID *string `json:"avatar_file_id"`
	AvatarURL    *string `json:"avatar_url"`
	// ThemeColor 是主题色（跟随头像自动提取，只读字段）：未设置头像或提取
	// 失败时为 null；智能体查不到（已删除）的兜底摘要里也是 null。
	ThemeColor *string  `json:"theme_color"`
	Variables  []string `json:"-"`
}

// RollingSummaryStateDTO 对应契约 RollingSummaryState：会话的滚动摘要状态，
// 供客户端显示。取值直接来自会话行（摘要落库时一并写入的冗余计数），
// 不回溯消息骨架；用户从更早消息分叉后、覆盖点暂时不在当前链上时，展示
// 可能滞后到下一次摘要落库，上下文组装用整条链实时判定不受影响。
// summarized_message_count 是被摘要覆盖的消息条数。
type RollingSummaryStateDTO struct {
	HasSummary             bool `json:"has_summary"`
	SummarizedMessageCount int  `json:"summarized_message_count"`
}

// ConversationDTO 对应契约 Conversation。last_message_at、folder_id 未设置时
// 为 null；variables 没有时输出 {}；rolling_summary_state 是必带字段，
// 没有摘要时两个取值都是零值。
type ConversationDTO struct {
	ID                  string                 `json:"id"`
	AgentID             string                 `json:"agent_id"`
	Agent               AgentBriefDTO          `json:"agent"`
	FolderID            *string                `json:"folder_id"`
	Title               string                 `json:"title"`
	Pinned              bool                   `json:"pinned"`
	Archived            bool                   `json:"archived"`
	IsMain              bool                   `json:"is_main"`
	MemoryEnabled       bool                   `json:"memory_enabled"`
	RollingSummaryState RollingSummaryStateDTO `json:"rolling_summary_state"`
	Variables           map[string]string      `json:"variables"`
	LastMessageAt       *time.Time             `json:"last_message_at"`
	CreatedAt           time.Time              `json:"created_at"`
	UpdatedAt           time.Time              `json:"updated_at"`
}

// FolderDTO 对应契约 Folder。conversation_count 是文件夹里未归档的会话数。
type FolderDTO struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	ConversationCount int64     `json:"conversation_count"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// FolderListDTO 对应契约 FolderList：文件夹不分页，全部返回。
type FolderListDTO struct {
	List []FolderDTO `json:"list"`
}

// BatchDeleteResultDTO 对应契约 BatchDeleteConversationsResult：
// deleted 是删除的会话数，skipped 是跳过（不存在/不属于自己/正在生成）的数量。
type BatchDeleteResultDTO struct {
	Deleted int `json:"deleted"`
	Skipped int `json:"skipped"`
}

// MessageUsageDTO 对应契约 MessageUsage，费用无法计算时 cost 为 null。
type MessageUsageDTO struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Cost         *string `json:"cost"`
}

// Value 实现 driver.Valuer（usage jsonb 列）。
func (u MessageUsageDTO) Value() (driver.Value, error) {
	b, err := json.Marshal(u)
	if err != nil {
		return nil, fmt.Errorf("用量序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner（usage jsonb 列）。
func (u *MessageUsageDTO) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, u); err != nil {
		return fmt.Errorf("用量反序列化失败: %w", err)
	}
	return nil
}

// MessageDTO 对应契约 Message。reasoning_content、model、error_message、usage
// 按契约的 null 语义输出（空/未设置时为 null）；rating 是当前用户对这条消息的
// 反馈状态（E6），用户消息恒为 none。
type MessageDTO struct {
	ID               string           `json:"id"`
	ConversationID   string           `json:"conversation_id"`
	ParentMessageID  *string          `json:"parent_message_id"`
	Role             string           `json:"role"`
	Content          string           `json:"content"`
	ReasoningContent *string          `json:"reasoning_content"`
	Origin           string           `json:"origin"`
	Card             CardMap          `json:"card"`
	ToolCalls        []ToolCallRecord `json:"tool_calls"`
	Citations        []Citation       `json:"citations"`
	Attachments      []Attachment     `json:"attachments"`
	Status           string           `json:"status"`
	Rating           string           `json:"rating"`
	Usage            *MessageUsageDTO `json:"usage"`
	Model            *string          `json:"model"`
	ErrorMessage     *string          `json:"error_message"`
	CreatedAt        time.Time        `json:"created_at"`
}

// MessagePageDTO 对应契约 MessagePage：按时间倒序返回（最新在前）。
type MessagePageDTO struct {
	List    []MessageDTO `json:"list"`
	HasMore bool         `json:"has_more"`
}

// toConversationDTO 换算会话表行；agent 摘要由调用方补齐。
// variables 保证输出 {} 而不是 null（契约定义为对象）。
func toConversationDTO(c Conversation, agent AgentBriefDTO) ConversationDTO {
	vars := c.Variables
	if vars == nil {
		vars = VarMap{}
	}
	return ConversationDTO{
		ID:            c.ID,
		AgentID:       c.AgentID,
		Agent:         agent,
		FolderID:      c.FolderID,
		Title:         c.Title,
		Pinned:        c.Pinned,
		Archived:      c.Archived,
		IsMain:        c.IsMain,
		MemoryEnabled: c.MemoryEnabled,
		Variables:     map[string]string(vars),
		LastMessageAt: c.LastMessageAt,
		CreatedAt:     c.CreatedAt,
		UpdatedAt:     c.UpdatedAt,
	}
}

// toFolderDTO 换算文件夹表行；conversation_count 由调用方按批量计数结果补齐。
func toFolderDTO(f Folder, count int64) FolderDTO {
	return FolderDTO{
		ID:                f.ID,
		Name:              f.Name,
		ConversationCount: count,
		CreatedAt:         f.CreatedAt,
		UpdatedAt:         f.UpdatedAt,
	}
}

// toMessageDTO 换算消息表行。数组字段保证输出为 [] 而不是 null；
// reasoning_content 为空时输出 null（契约：仅推理模型返回，其余为 null）；
// origin 兜底输出 chat（检查约束要求非空，迁移 000043 之前的行恒为 chat）；
// card 没有时输出 null（契约空值语义）。
func toMessageDTO(m Message) MessageDTO {
	var reasoning *string
	if m.ReasoningContent != "" {
		s := m.ReasoningContent
		reasoning = &s
	}
	origin := m.Origin
	if origin == "" {
		origin = OriginChat
	}
	toolCalls := m.ToolCalls
	if toolCalls == nil {
		toolCalls = []ToolCallRecord{}
	}
	citations := m.Citations
	if citations == nil {
		citations = []Citation{}
	}
	attachments := m.Attachments
	if attachments == nil {
		attachments = []Attachment{}
	}
	attachments = normalizeAttachments(attachments)
	return MessageDTO{
		ID:               m.ID,
		ConversationID:   m.ConversationID,
		ParentMessageID:  m.ParentMessageID,
		Role:             m.Role,
		Content:          m.Content,
		ReasoningContent: reasoning,
		Origin:           origin,
		Card:             m.Card,
		ToolCalls:        toolCalls,
		Citations:        citations,
		Attachments:      attachments,
		Status:           m.Status,
		Rating:           RatingNone, // 反馈状态由列表接口批量填充（E6），创建事件恒为 none
		Usage:            m.Usage,
		Model:            m.Model,
		ErrorMessage:     m.ErrorMessage,
		CreatedAt:        m.CreatedAt,
	}
}

// normalizeAttachments 消息输出的附件投影：媒体附件的 expired 在读取时按
// 时间推导（expires_at 已过当前时刻即为已过期）。快照里的 expired 写入时
// 恒为 false（文件已过线在写入前就被 410 拦住），「已过期」是随时间推移
// 发生的状态，只有读取时推导才能让消息不重写快照也带出 expired: true；
// 推导口径与文件接口的 410 时间闸一致（到点即过期，不等清理任务）。
// 在副本上改写，不污染存储层里的快照。
func normalizeAttachments(list AttachmentList) AttachmentList {
	out := make(AttachmentList, len(list))
	for i, att := range list {
		if att.ExpiresAt != nil && time.Now().After(*att.ExpiresAt) {
			att.Expired = true
		}
		out[i] = att
	}
	return out
}

// validUUID 判断字符串是不是合法 UUID（表列是 uuid 类型，非法值查库会报 500）。
func validUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}
