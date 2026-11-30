// Package agents 是智能体模块：人设与提示词、模型参数、内置智能体预设。
// 用户自建的智能体落库（迁移 000006 的 agents 表）；内置智能体由代码定义、
// 不落库，读取时在服务层拼装。跨模块协作只经本包 Service 的方法完成。
package agents

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/replytone"
)

// 业务错误码号段 11400-11499。HTTP 状态按契约：校验类 422、
// 内置智能体的写操作 403、资源不存在用通用 404。
var (
	errInvalidAgent       = errs.New(11400, http.StatusUnprocessableEntity, "请求参数不合法")
	errBuiltinImmutable   = errs.New(11401, http.StatusForbidden, "内置智能体不可修改，可克隆后使用")
	errBuiltinUndeletab   = errs.New(11402, http.StatusForbidden, "内置智能体不可删除")
	errNoChatChannel      = errs.New(11403, http.StatusUnprocessableEntity, "还没有可用的对话渠道，请先到「服务渠道」完成配置")
	errChannelInvalid     = errs.New(11404, http.StatusUnprocessableEntity, "模型配置引用的渠道不存在或不具备对话能力")
	errUnknownTool        = errs.New(11405, http.StatusUnprocessableEntity, "包含不支持的工具")
	errAvatarInvalid      = errs.New(11406, http.StatusUnprocessableEntity, "头像文件不存在、不属于当前用户或不是以头像用途上传的文件")
	errInvalidPlaceholder = errs.New(11407, http.StatusUnprocessableEntity, "系统提示词里的变量占位符格式不正确")
	// errKnowledgeUnavailable 知识库模块尚未接线（能力接口未注入）时挂载知识库
	// 的明确报错；接线后此错误不再出现。
	errKnowledgeUnavailable = errs.New(11410, http.StatusUnprocessableEntity, "知识库功能尚未就绪，暂时不能挂载知识库")
	// errKnowledgeInaccessible 接线后挂载了不可访问（不存在或无权限）的知识库。
	errKnowledgeInaccessible = errs.New(11412, http.StatusUnprocessableEntity, "挂载的知识库不存在或没有访问权限")
	// errExportDocInvalid 导入文档的 format/version 与受支持版本不匹配。
	errExportDocInvalid = errs.New(11411, http.StatusUnprocessableEntity, "导入的文件不是受支持的智能体导出文档")
	// errToolUnavailable 自定义工具模块尚未接线（ToolAccess 未注入）时引用
	// 自定义工具的明确报错；接线后此错误不再出现。
	errToolUnavailable = errs.New(11413, http.StatusUnprocessableEntity, "自定义工具功能尚未就绪，暂时不能引用自定义工具")
	// errAvatarGenUnavailable 头像生成网关未接线（装配不完整，生产不会出现）
	// 时的拒绝口径：文案与服务渠道缺失一致，避免向用户暴露装配细节。
	errAvatarGenUnavailable = errs.New(11414, http.StatusUnprocessableEntity, "该能力还没有可用的服务渠道")
)

// errAgentConversationsInUse 构造「有会话在用」的 409 业务错误。数量要出现在
// 给用户看的说明里，而错误提示在构造时固定，这里按数量现场构造
// （业务码 11408 落在本模块号段 11400-11499 内）；会话数经统一冲突错误
// 放进响应包的 data。
func errAgentConversationsInUse(n int64) *errs.Error {
	return errs.NewConflict(11408,
		fmt.Sprintf("有 %d 个会话正在使用这个智能体。可以删除这些会话后再试，或选择连同会话一起删除", n),
		AgentInUseData{ConversationCount: n})
}

// errAgentConversationsGenerating 构造「强制删除被生成中的会话拦下」的 409
// 业务错误（业务码 11409），data 带正在生成的会话数。
func errAgentConversationsGenerating(n int64) *errs.Error {
	return errs.NewConflict(11409,
		fmt.Sprintf("有 %d 个会话正在生成回答，请等生成完成或先停止生成，再删除这个智能体", n),
		AgentInUseData{ConversationCount: n})
}

// AgentInUseData 是删除智能体冲突（409）响应的 data：引用它的会话数。
type AgentInUseData struct {
	ConversationCount int64 `json:"conversation_count"`
}

// 本模块开放给智能体启用的全部工具标识。清单由本模块导出，
// 运行时按这里的名字装配实现。与 tool 模块 builtinToolNames 是同一份清单
// 的两份拷贝（两个包不能互相 import），两处必须同步修改。
const (
	ToolWebSearch       = "web_search"
	ToolFetchURL        = "fetch_url"
	ToolGetCurrentTime  = "get_current_time"
	ToolCalculator      = "calculator"
	ToolGetWeather      = "get_weather"
	ToolKnowledgeSearch = "knowledge_search"
	ToolImageGeneration = "image_generation"
	ToolVideoGeneration = "video_generation"
	ToolTodoManage      = "todo_manage"
	ToolExpenseManage   = "expense_manage"
)

// toolRefPrefix 是 enabled_tools 里自定义工具引用的格式前缀，格式由工具
// 模块约定（tool 包 service.go 的 toolRefPrefix，两份拷贝必须同步）。
const toolRefPrefix = "custom:"

// KnownTools 是全部已知工具名的常量切片，校验 enabled_tools 用。
var KnownTools = []string{ToolWebSearch, ToolFetchURL, ToolGetCurrentTime, ToolCalculator, ToolGetWeather, ToolKnowledgeSearch, ToolImageGeneration, ToolVideoGeneration, ToolTodoManage, ToolExpenseManage}

// capabilityChat 与渠道模块的能力标识一致（本模块只关心对话能力）。
const capabilityChat = "chat"

// 智能体记忆范围的取值，与迁移 000038 的 CHECK 约束一致。
const (
	// MemoryScopeGlobal 全局记忆池（默认；内置智能体恒为 global）。
	MemoryScopeGlobal = "global"
	// MemoryScopeIsolated 智能体独立记忆池：抽取只写自己池、召回只读自己池。
	MemoryScopeIsolated = "isolated"
)

// memoryScopeOrDefault 把空串兜底为 global（兼容旧数据或测试直接构造的结构体）。
func memoryScopeOrDefault(scope string) string {
	if scope == "" {
		return MemoryScopeGlobal
	}
	return scope
}

// 智能体回复语气的取值：定义在 internal/pkg/replytone（agents/auth/chat
// 三处共用的单一来源），这里按包内惯用名引用；与迁移 000059 的 CHECK
// 约束一致。
const (
	// ToneAuto 自适应：按用户消息透出的状态换语气（用户级偏好的默认值）。
	ToneAuto = replytone.Auto
	// ToneWarm 温暖亲切。
	ToneWarm = replytone.Warm
	// ToneProfessional 专业严谨。
	ToneProfessional = replytone.Professional
	// ToneConcise 简洁直接。
	ToneConcise = replytone.Concise
	// TonePlayful 轻松幽默。
	TonePlayful = replytone.Playful
	// ToneGentle 温柔耐心。
	ToneGentle = replytone.Gentle
	// ToneCustom 自定义：按 tone_custom 的自由文本描述回复。
	ToneCustom = replytone.Custom
)

// maxToneCustomRunes 是自定义语气描述的长度上限（清洗并去首尾空白后按
// 字符数计），与迁移 000059 的 ck_agents_tone_custom_len 和契约 maxLength
// 一致。
const maxToneCustomRunes = replytone.MaxCustomRunes

// isKnownTone 判断取值是否在语气枚举内。
func isKnownTone(t string) bool {
	return replytone.IsKnown(t)
}

// normalizeToneCustom 校验并规范化自定义语气描述：先剔除不可见字符
// （NUL 等控制字符与零宽/bidi 格式字符，见 replytone.StripInvisible——
// 原样落库要么写失败变成 500，要么进响应与系统提示词），再去首尾空白、
// 限长 100 字。只做文本本身的校验；「tone != custom 时归一为空串、
// tone == custom 时不许空（剔除后为空同样算空）」的组合规则在服务层
// 组合两个字段时统一执行（applyToneInvariant）。
func normalizeToneCustom(text string) (string, error) {
	text = strings.TrimSpace(replytone.StripInvisible(text))
	if utf8.RuneCountInString(text) > maxToneCustomRunes {
		return "", errInvalidAgent.WithUserMsg("tone_custom 清洗后不能超过 100 字").
			WithDetail("tone_custom 超过 100 字")
	}
	return text, nil
}

// applyToneInvariant 落库前把「tone 与 tone_custom 的组合不变式」归一：
// tone 不是 custom 时 tone_custom 一律空串（不报错）；tone 是 custom 而描述
// 为空返回 422。toneIn 为空串表示「跟随用户偏好」，落库为 NULL；非空时落库
// 为该枚举值。返回归一后的 (tone 落库值, tone_custom)。toneIn 必须已过枚举
// 校验，customIn 必须已过 normalizeToneCustom。
func applyToneInvariant(toneIn, customIn string) (*string, string, error) {
	if toneIn != "" && toneIn != ToneCustom {
		v := toneIn
		return &v, "", nil
	}
	if toneIn == ToneCustom {
		if customIn == "" {
			return nil, "", errInvalidAgent.WithUserMsg("tone 为 custom 时必须提供 tone_custom 描述").
				WithDetail("tone=custom 而 tone_custom 为空")
		}
		v := toneIn
		return &v, customIn, nil
	}
	return nil, "", nil
}

// FileMeta 是本模块视角下的文件元数据：头像校验只关心用途标签。
type FileMeta struct {
	Purpose string
}

// FileGateway 是本模块向文件模块声明的能力（窄接口）：头像文件的归属校验
// 与预签名展示地址。实现由装配层注入，本模块不依赖文件包的具体类型。
type FileGateway interface {
	// Get 按 ID 取文件元数据（带用户校验，非本人文件按不存在处理）。
	Get(ctx context.Context, userID, fileID string) (*FileMeta, error)
	// Presign 生成预签名下载地址；expiresIn<=0 时由文件模块按用途取默认有效期。
	Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error)
}

// Agent 是 agents 表的行模型。内置智能体不落库，由 builtin.go 拼装成同构对象。
type Agent struct {
	ID                 string      `gorm:"column:id;type:uuid"`
	UserID             string      `gorm:"column:user_id;type:uuid"`
	Name               string      `gorm:"column:name"`
	Description        string      `gorm:"column:description"`
	AvatarFileID       *string     `gorm:"column:avatar_file_id;type:uuid"`
	SystemPrompt       string      `gorm:"column:system_prompt"`
	ModelConfig        ModelConfig `gorm:"column:model_config;type:jsonb"`
	Greeting           string      `gorm:"column:greeting"`
	SuggestedQuestions StringList  `gorm:"column:suggested_questions;type:jsonb"`
	EnabledTools       StringList  `gorm:"column:enabled_tools;type:jsonb"`
	KnowledgeBaseIDs   StringList  `gorm:"column:knowledge_base_ids;type:jsonb"`
	MemoryEnabled      bool        `gorm:"column:memory_enabled"`
	MemoryScope        string      `gorm:"column:memory_scope"`
	AllowSubagent      bool        `gorm:"column:allow_subagent"`
	// Tone 是回复语气设置：NULL 表示「跟随用户偏好」（内置智能体恒为 NULL），
	// 非空时在迁移 000059 的枚举 CHECK 内。
	Tone *string `gorm:"column:tone"`
	// ToneCustom 是 tone=custom 时的自定义语气描述；应用层保证非 custom 时
	// 恒为空串（见 applyToneInvariant）。
	ToneCustom string `gorm:"column:tone_custom"`
	// ThemeColor 是主题色（#rrggbb 小写，迁移 000062 的 CHECK）：只跟随头像
	// 自动提取，不收用户输入——设置头像时算出来存这里，清头像时置空，
	// 提取失败时也置空（错误只记日志，不影响请求）。NULL 用 nil 表示。
	ThemeColor *string   `gorm:"column:theme_color"`
	IsBuiltin  bool      `gorm:"column:is_builtin"`
	CreatedAt  time.Time `gorm:"column:created_at"`
	UpdatedAt  time.Time `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Agent) TableName() string { return "agents" }

// ModelConfig 是 model_config jsonb 列的值类型，形状与契约 AgentModelConfig 一致。
// provider_id 为空串表示使用用户的默认对话渠道（内置智能体固定如此）。
type ModelConfig struct {
	ProviderID      string  `json:"provider_id"`
	ModelID         string  `json:"model_id"`
	Temperature     float64 `json:"temperature"`
	TopP            float64 `json:"top_p"`
	MaxOutputTokens int     `json:"max_output_tokens"`
}

// DefaultModelConfig 是新建智能体未提供 model_config 时的默认值，
// 与迁移列默认值和契约里的 default 一致。
func DefaultModelConfig() ModelConfig {
	return ModelConfig{Temperature: 0.7, TopP: 1, MaxOutputTokens: 4096}
}

// Value 实现 driver.Valuer。
func (m ModelConfig) Value() (driver.Value, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("模型配置序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (m *ModelConfig) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*m = DefaultModelConfig()
		return nil
	}
	if err := json.Unmarshal(raw, m); err != nil {
		return fmt.Errorf("模型配置反序列化失败: %w", err)
	}
	return nil
}

// StringList 是 jsonb 字符串数组列（suggested_questions、enabled_tools）的值类型。
type StringList []string

// Value 实现 driver.Valuer。
func (s StringList) Value() (driver.Value, error) {
	if s == nil {
		return "[]", nil
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("字符串数组序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (s *StringList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*s = nil
		return nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("字符串数组反序列化失败: %w", err)
	}
	*s = out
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

// ---- 传输对象（与 openapi.yaml 的 schema 一一对应） ----

// ModelConfigDTO 对应契约 AgentModelConfig（响应用的输出形状）。
type ModelConfigDTO struct {
	ProviderID      string  `json:"provider_id"`
	ModelID         string  `json:"model_id"`
	Temperature     float64 `json:"temperature"`
	TopP            float64 `json:"top_p"`
	MaxOutputTokens int     `json:"max_output_tokens"`
}

// modelConfigIn 是请求体里的模型配置（创建/修改共用）：provider_id 与
// model_id 必填；三个采样参数可省略并取契约默认值，用指针区分「没传」与
// 「传了 0」（温度 0 与核采样 0 是合法值，不能当缺省处理）。
type modelConfigIn struct {
	ProviderID      string   `json:"provider_id"`
	ModelID         string   `json:"model_id" binding:"omitempty,max=128"`
	Temperature     *float64 `json:"temperature" binding:"omitempty,gte=0,lte=2"`
	TopP            *float64 `json:"top_p" binding:"omitempty,gte=0,lte=1"`
	MaxOutputTokens *int     `json:"max_output_tokens" binding:"omitempty,gte=1"`
}

// AgentDTO 对应契约 Agent。avatar_file_id 与 tone 保持指针以便未设置时输出
// null（tone 为 null 即「跟随用户偏好」）；variables 由服务端从 system_prompt
// 解析，只读不存储。
type AgentDTO struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	Description        string         `json:"description"`
	AvatarFileID       *string        `json:"avatar_file_id"`
	AvatarURL          *string        `json:"avatar_url"`
	Variables          []string       `json:"variables"`
	SystemPrompt       string         `json:"system_prompt"`
	ModelConfig        ModelConfigDTO `json:"model_config"`
	Greeting           string         `json:"greeting"`
	SuggestedQuestions []string       `json:"suggested_questions"`
	EnabledTools       []string       `json:"enabled_tools"`
	KnowledgeBaseIDs   []string       `json:"knowledge_base_ids"`
	MemoryEnabled      bool           `json:"memory_enabled"`
	MemoryScope        string         `json:"memory_scope"`
	AllowSubagent      bool           `json:"allow_subagent"`
	Tone               *string        `json:"tone"`
	ToneCustom         string         `json:"tone_custom"`
	// ThemeColor 是主题色（跟随头像自动提取，只读字段）：未设置头像或提取
	// 失败时为 null。契约上不允许手动设置，创建/修改请求体里没有这个字段。
	ThemeColor *string   `json:"theme_color"`
	IsBuiltin  bool      `json:"is_builtin"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// AgentBriefDTO 对应契约 AgentBrief，会话列表等展示场景用。
// variables 不在契约 AgentBrief 里，仅供会话模块建会话时按智能体变量
// 过滤请求值使用，用 json:- 挡在 HTTP 响应之外。
type AgentBriefDTO struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	AvatarFileID *string `json:"avatar_file_id"`
	AvatarURL    *string `json:"avatar_url"`
	// ThemeColor 是主题色（跟随头像自动提取，只读字段）：未设置头像或提取
	// 失败时为 null，与完整 AgentDTO 的同名字段同一来源。
	ThemeColor *string  `json:"theme_color"`
	Variables  []string `json:"-"`
}

// maxKnowledgeBaseIDs 是挂载知识库的数量上限（去重后计）。
const maxKnowledgeBaseIDs = 20

// CreateRequest 对应契约 AgentCreateRequest：除名称外均可省略并取默认值。
// knowledge_base_ids、memory_enabled、allow_subagent 是能力配置：列表去重
// 与上限在服务层校验；两个开关用指针区分「没传」（取默认值）与「传了值」。
// tone 用指针区分「没传 / null」（跟随用户偏好）与「传了取值」，枚举校验
// 在服务层做（单测不经过 binding，与 memory_scope 同一口径）。
type CreateRequest struct {
	Name               string         `json:"name" binding:"required,max=64"`
	Description        string         `json:"description" binding:"omitempty,max=200"`
	AvatarFileID       *string        `json:"avatar_file_id"`
	SystemPrompt       string         `json:"system_prompt"`
	ModelConfig        *modelConfigIn `json:"model_config"`
	Greeting           string         `json:"greeting"`
	SuggestedQuestions []string       `json:"suggested_questions"`
	EnabledTools       []string       `json:"enabled_tools"`
	KnowledgeBaseIDs   []string       `json:"knowledge_base_ids"`
	MemoryEnabled      *bool          `json:"memory_enabled"`
	MemoryScope        string         `json:"memory_scope" binding:"omitempty,oneof=global isolated"`
	AllowSubagent      *bool          `json:"allow_subagent"`
	Tone               *string        `json:"tone"`
	ToneCustom         string         `json:"tone_custom"`
}

// PatchString 是修改请求里可三态出现的字符串字段：未出现、显式 null、字符串值。
// 契约里 avatar_file_id「传 null 表示清除头像」，普通指针区分不了 null 与未出现。
type PatchString struct {
	Set   bool   // 字段是否出现在请求体里
	Null  bool   // 是否显式 null（清除语义）
	Value string // 非 null 时的字符串值
}

// UnmarshalJSON 实现三态解析。
func (p *PatchString) UnmarshalJSON(b []byte) error {
	p.Set = true
	if string(b) == "null" {
		p.Null = true
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	p.Value = s
	return nil
}

// MarshalJSON 便于把三态字段写回普通字符串或 null（本模块主要用解析方向）。
func (p PatchString) MarshalJSON() ([]byte, error) {
	if p.Null {
		return []byte("null"), nil
	}
	return json.Marshal(p.Value)
}

// UpdateRequest 对应契约 AgentUpdateRequest：只更新出现的字段，至少出现一项。
// tone 沿用 PatchString 的三态语义：未出现 = 不修改、显式 null = 改回
// 「跟随用户偏好」、字符串值 = 设置该语气；tone_custom 用指针表达两态。
type UpdateRequest struct {
	Name               *string        `json:"name" binding:"omitempty,min=1,max=64"`
	Description        *string        `json:"description" binding:"omitempty,max=200"`
	AvatarFileID       PatchString    `json:"avatar_file_id"`
	SystemPrompt       *string        `json:"system_prompt"`
	ModelConfig        *modelConfigIn `json:"model_config"`
	Greeting           *string        `json:"greeting"`
	SuggestedQuestions *[]string      `json:"suggested_questions"`
	EnabledTools       *[]string      `json:"enabled_tools"`
	KnowledgeBaseIDs   *[]string      `json:"knowledge_base_ids"`
	MemoryEnabled      *bool          `json:"memory_enabled"`
	MemoryScope        *string        `json:"memory_scope" binding:"omitempty,oneof=global isolated"`
	AllowSubagent      *bool          `json:"allow_subagent"`
	Tone               PatchString    `json:"tone"`
	ToneCustom         *string        `json:"tone_custom"`
}

// CloneRequest 对应契约 AgentCloneRequest：body 可省略。
type CloneRequest struct {
	Name string `json:"name" binding:"omitempty,min=1,max=64"`
}

// toDTO 把表模型转成传输对象。variables 由 system_prompt 现场解析；
// avatar_url 是要调文件模块的展示字段，由服务层方法按需补齐。
func toDTO(a Agent) AgentDTO {
	return AgentDTO{
		ID:                 a.ID,
		Name:               a.Name,
		Description:        a.Description,
		AvatarFileID:       a.AvatarFileID,
		Variables:          ParseVariables(a.SystemPrompt),
		SystemPrompt:       a.SystemPrompt,
		ModelConfig:        toModelConfigDTO(a.ModelConfig),
		Greeting:           a.Greeting,
		SuggestedQuestions: nonNilStrings(a.SuggestedQuestions),
		EnabledTools:       nonNilStrings(a.EnabledTools),
		KnowledgeBaseIDs:   nonNilStrings(a.KnowledgeBaseIDs),
		MemoryEnabled:      a.MemoryEnabled,
		MemoryScope:        memoryScopeOrDefault(a.MemoryScope),
		AllowSubagent:      a.AllowSubagent,
		Tone:               a.Tone,
		ToneCustom:         a.ToneCustom,
		ThemeColor:         a.ThemeColor,
		IsBuiltin:          a.IsBuiltin,
		CreatedAt:          a.CreatedAt,
		UpdatedAt:          a.UpdatedAt,
	}
}

// toModelConfigDTO 换算模型配置。
func toModelConfigDTO(m ModelConfig) ModelConfigDTO {
	return ModelConfigDTO{
		ProviderID:      m.ProviderID,
		ModelID:         m.ModelID,
		Temperature:     m.Temperature,
		TopP:            m.TopP,
		MaxOutputTokens: m.MaxOutputTokens,
	}
}

// nonNilStrings 保证数组字段输出为 [] 而不是 null（契约定义为数组）。
func nonNilStrings(s StringList) []string {
	out := make([]string, 0, len(s))
	return append(out, s...)
}

// ---- 导入导出文档（AgentExportDocument / AgentExportData）----

// 导出文档的固定标识与版本：format 不匹配或 version 更高都拒绝导入（422）。
const (
	ExportFormat  = "agentmate.agent"
	ExportVersion = 1
)

// AgentExportDocument 是导出文件的顶层结构，也是导入接口的请求体。
// 与记忆导出同一做法：文件体不是统一响应包，就是这份文档本身。
type AgentExportDocument struct {
	Format     string          `json:"format"`
	Version    int             `json:"version"`
	ExportedAt ExportTime      `json:"exported_at"`
	Agent      AgentExportData `json:"agent"`
}

// AgentExportData 是文档里携带的智能体内容：覆盖全部用户可编辑内容。
// 字段名沿用契约 Agent 的叫法；模型设置不含渠道 ID（导入后渠道留空，
// 运行时取用户默认对话渠道）；knowledge_base_names 只是被挂载知识库的
// 名称提示，导入时不恢复挂载；头像不属于用户可编辑内容，不进文档。
// system_prompt 与两个能力开关用指针：契约把 system_prompt 列为必填、
// 两个开关缺省要回落创建接口的默认值（true/false），普通零值区分不了
// 「文档里没写」与「写的就是假值」。
type AgentExportData struct {
	Name               string            `json:"name"`
	Description        string            `json:"description"`
	SystemPrompt       *string           `json:"system_prompt"`
	Greeting           string            `json:"greeting"`
	SuggestedQuestions []string          `json:"suggested_questions"`
	Variables          []string          `json:"variables"`
	ModelConfig        ExportModelConfig `json:"model_config"`
	EnabledTools       []string          `json:"enabled_tools"`
	KnowledgeBaseNames []string          `json:"knowledge_base_names"`
	MemoryEnabled      *bool             `json:"memory_enabled"`
	MemoryScope        string            `json:"memory_scope,omitempty"`
	AllowSubagent      *bool             `json:"allow_subagent"`
	// Tone 是回复语气：「跟随我的设置」时不出现（omitempty），旧文档没有
	// 本字段，导入按「跟随 / 空」处理；tone_custom 同理。
	Tone       string `json:"tone,omitempty"`
	ToneCustom string `json:"tone_custom,omitempty"`
}

// ExportTime 是导出文档的 exported_at：包一层 time.Time 以区分「字段缺失」
// 「值不是合法时间」与合法时间。契约三者都按导入文档无效（11411）拒绝并
// 指出字段名，不能让解析层先把非法值拦成参数错误（11400）；故解析失败
// 只记下标记，交给业务层判断。
type ExportTime struct {
	time.Time
	invalid bool
}

// UnmarshalJSON 解析 RFC3339 时间；值缺失、类型不对或格式不合法都不中断
// 整体解析，只留下标记由导入校验统一拒绝。
func (t *ExportTime) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		t.invalid = true
		return nil
	}
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.invalid = true
		return nil
	}
	t.Time = parsed
	return nil
}

// MarshalJSON 按标准 time.Time 形状输出，导出文档与此前保持一致。
func (t ExportTime) MarshalJSON() ([]byte, error) { return t.Time.MarshalJSON() }

// ExportModelConfig 是文档里的模型设置（契约 AgentModelConfig 去掉
// provider_id）。采样参数沿用创建接口的做法：指针区分「没传」与「传了 0」，
// 省略时导入取契约默认值，取值范围与创建接口同一套校验。
type ExportModelConfig struct {
	ModelID         string   `json:"model_id" binding:"omitempty,max=128"`
	Temperature     *float64 `json:"temperature" binding:"omitempty,gte=0,lte=2"`
	TopP            *float64 `json:"top_p" binding:"omitempty,gte=0,lte=1"`
	MaxOutputTokens *int     `json:"max_output_tokens" binding:"omitempty,gte=1"`
}
