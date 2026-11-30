// Package providers 是服务渠道模块：用户自配的外部模型服务接入。
// 密钥只在写入时出现（契约 api_key 为只写字段），入库前 AES-GCM 加密，
// 读取一律只返回脱敏掩码；跨模块经本包 Service 的 Resolve/ResolveDefault
// 拿解密后的调用端点，解密结果只在内存传递，不落日志与响应。
package providers

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 11200-11299。HTTP 状态按契约：校验类 422、
// 渠道不存在用通用 404、服务端配置缺失 500。
var (
	errInvalidProvider = errs.New(11200, 422, "请求参数不合法")
	errNameConflict    = errs.New(11201, 422, "渠道名称已存在，请换一个名字")
	errCapabilityMiss  = errs.New(11202, 422, "能力或模型不在该渠道的配置中")
	errCodecMissing    = errs.New(11203, 500, "服务端未配置加密主密钥，渠道密钥功能不可用")
	// errNoProvider 用户没有任何可用渠道（全局兜底已移除，调用只解析本人
	// 渠道）。404 让后台任务按「资源不在」安静跳过，前台入口则原样透出
	// 文案引导用户去配置渠道。
	errNoProvider = errs.New(11205, 404, "还没有可用的模型渠道，请先到「服务渠道」完成配置")
	// errSpeechVoiceNeedsTTS 渠道没有语音合成能力却配置了默认音色：校验类
	// 422。去掉 tts 能力而音色还在的更新同样落在这里，提示要求一并清掉。
	errSpeechVoiceNeedsTTS = errs.New(11211, 422, "speech_voice 仅适用于具备语音合成能力的渠道")
)

// IsNoProvider 判断 err 是否为「用户还没有可用的模型渠道」（errNoProvider，
// 业务码 11205）：配置缺口不会随时间自愈，各消费模块（knowledge、finance、
// automation 等）按它把「稍后重试」的文案换成引导配置。导出判定函数而不导出
// 哨兵本身，避免调用方拿到哨兵后绕过本模块的文案口径。
func IsNoProvider(err error) bool {
	return errs.From(err).Code == errNoProvider.Code
}

// errProviderInUse 构造「渠道被智能体引用」的 409 业务错误。数量要出现在给
// 用户看的说明里，而错误提示在构造时固定，这里按数量现场构造
// （业务码 11206 落在本模块号段 11200-11299 内）；智能体数经统一冲突错误
// 放进响应包的 data。
func errProviderInUse(n int64) *errs.Error {
	return errs.NewConflict(11206,
		fmt.Sprintf("有 %d 个智能体正在使用这个渠道，请先修改它们的模型配置", n),
		ProviderInUseData{AgentCount: n})
}

// ProviderInUseData 是删除渠道冲突（409）响应的 data：引用它的智能体数。
type ProviderInUseData struct {
	AgentCount int64 `json:"agent_count"`
}

// 渠道能力，与契约 ProviderCapability 一致（共十种）。
const (
	CapChat            = "chat"
	CapEmbedding       = "embedding"
	CapRerank          = "rerank"
	CapASR             = "asr"
	CapTTS             = "tts"
	CapSearch          = "search"
	CapFetch           = "fetch"
	CapOCR             = "ocr"
	CapImageGeneration = "image_generation"
	CapVideoGeneration = "video_generation"
)

// allCapabilities 是全部合法能力集合，校验用。
var allCapabilities = map[string]struct{}{
	CapChat:            {},
	CapEmbedding:       {},
	CapRerank:          {},
	CapASR:             {},
	CapTTS:             {},
	CapSearch:          {},
	CapFetch:           {},
	CapOCR:             {},
	CapImageGeneration: {},
	CapVideoGeneration: {},
}

// 渠道状态取值（迁移 CHECK 约束）。
const (
	statusEnabled  = "enabled"
	statusDisabled = "disabled"
)

// 渠道级默认音色的合法取值，与契约 SpeechSynthesisRequest.voice 的枚举一致
// （上游只有 stella / tide 两种音色）。与 voice 模块各持一份常量是为守住
// 模块边界（跨模块只经 service 窄接口）。
const (
	VoiceStella = "stella"
	VoiceTide   = "tide"
)

// Provider 是 providers 表的行模型。UserID 恒非空（全局渠道概念已移除，
// 存量全局行由迁移 000068 归还给其创建者管理员）。
type Provider struct {
	ID              string         `gorm:"column:id;type:uuid"`
	UserID          *string        `gorm:"column:user_id;type:uuid"`
	Name            string         `gorm:"column:name"`
	Type            string         `gorm:"column:type"`
	BaseURL         string         `gorm:"column:base_url"`
	APIKeyEncrypted string         `gorm:"column:api_key_encrypted"`
	APIKeyMasked    string         `gorm:"column:api_key_masked"`
	Capabilities    CapabilityList `gorm:"column:capabilities;type:jsonb"`
	Models          ModelList      `gorm:"column:models;type:jsonb"`
	SpeechVoice     *string        `gorm:"column:speech_voice"`
	IsDefault       bool           `gorm:"column:is_default"`
	Status          string         `gorm:"column:status"`
	CreatedAt       time.Time      `gorm:"column:created_at"`
	UpdatedAt       time.Time      `gorm:"column:updated_at"`
}

// userIDPtr 生成用户渠道的归属指针。
func userIDPtr(id string) *string { return &id }

// TableName 绑定表名。
func (Provider) TableName() string { return "providers" }

// CapabilityList 是 jsonb 字符串数组列的值类型。
type CapabilityList []string

// Value 实现 driver.Valuer。
func (c CapabilityList) Value() (driver.Value, error) {
	if c == nil {
		return "[]", nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("能力列表序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (c *CapabilityList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*c = nil
		return nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("能力列表反序列化失败: %w", err)
	}
	*c = out
	return nil
}

// ModelRecord 是 models jsonb 列里的对象，形状与迁移列注释一致：
// 每项含 id（模型 ID）、label（显示名）、capabilities（该模型支持的能力）。
type ModelRecord struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Capabilities []string `json:"capabilities"`
}

// ModelList 是 jsonb 对象数组列的值类型。
type ModelList []ModelRecord

// Value 实现 driver.Valuer。
func (m ModelList) Value() (driver.Value, error) {
	if m == nil {
		return "[]", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("模型列表序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (m *ModelList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		*m = nil
		return nil
	}
	var out []ModelRecord
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("模型列表反序列化失败: %w", err)
	}
	*m = out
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

// ModelDTO 对应契约 ProviderModel。
type ModelDTO struct {
	ModelID      string   `json:"model_id"`
	DisplayName  string   `json:"display_name"`
	Capabilities []string `json:"capabilities"`
}

// ProviderDTO 对应契约 Provider：api_key 是只写字段，读取只返回掩码
// （自己的渠道是首 3 尾 4 的掩码）。is_default、status 供前端区分默认
// 标记与启停；speech_voice 为 null 表示该渠道未配置默认音色。
type ProviderDTO struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Type         string     `json:"type"`
	BaseURL      string     `json:"base_url"`
	APIKeyMasked string     `json:"api_key_masked"`
	Capabilities []string   `json:"capabilities"`
	Models       []ModelDTO `json:"models"`
	SpeechVoice  *string    `json:"speech_voice"`
	IsDefault    bool       `json:"is_default"`
	Status       string     `json:"status"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// CreateRequest 对应契约 ProviderCreateRequest（六项全必填）。
type CreateRequest struct {
	Name         string     `json:"name" binding:"required,max=64"`
	Type         string     `json:"type" binding:"required"`
	BaseURL      string     `json:"base_url" binding:"required,url"`
	APIKey       string     `json:"api_key" binding:"required"`
	Capabilities []string   `json:"capabilities" binding:"required,min=1"`
	Models       []ModelDTO `json:"models"`
	SpeechVoice  string     `json:"speech_voice" binding:"omitempty,oneof=stella tide"`
}

// clearableString 是三态字符串：字段缺席（Set=false）不改、显式 null
// （Null=true）清除、有值则更新。普通 *string 无法区分「缺席」与「显式
// null」（两者解出来都是 nil），而契约约定渠道默认音色要支持显式 null
// 清除，与 todo 模块的 flexString 同一款做法。
type clearableString struct {
	Set   bool
	Null  bool
	Value string
}

// UnmarshalJSON 记录字段是否出现、是否为 null。每次调用先重置 Null：
// 同一结构体被复用解析多个报文时（测试夹具），上一轮的标志不得残留。
func (s *clearableString) UnmarshalJSON(b []byte) error {
	s.Set = true
	s.Null = false
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		s.Null = true
		return nil
	}
	return json.Unmarshal(b, &s.Value)
}

// UpdateRequest 对应契约 ProviderUpdateRequest：只更新出现的字段，
// APIKey 为空表示不修改密钥。至少出现一项，否则 422。
// status 是启停开关（enabled/disabled）；is_default 为 true 时设为本人的
// 默认渠道——每用户至多一个默认，设置新的会清除本人其它渠道（不限能力）
// 的默认标记；speech_voice 字段出现才更新，显式 null 表示清除默认音色。
type UpdateRequest struct {
	Name         *string         `json:"name" binding:"omitempty,min=1,max=64"`
	Type         *string         `json:"type" binding:"omitempty"`
	BaseURL      *string         `json:"base_url" binding:"omitempty,url"`
	APIKey       string          `json:"api_key"`
	Capabilities *[]string       `json:"capabilities" binding:"omitempty,min=1"`
	Models       *[]ModelDTO     `json:"models"`
	SpeechVoice  clearableString `json:"speech_voice"`
	Status       *string         `json:"status" binding:"omitempty"`
	IsDefault    *bool           `json:"is_default"`
}

// TestRequest 对应契约 ProviderTestRequest。ModelID 可以为空：
// 为空时取该渠道下第一个具备该能力的模型；工具型渠道没有模型列表，留空即可。
type TestRequest struct {
	Capability string `json:"capability" binding:"required"`
	ModelID    string `json:"model_id" binding:"max=128"`
}

// TestResultDTO 对应契约 ProviderTestResult：上游失败不影响 HTTP 状态码。
type TestResultDTO struct {
	Success      bool      `json:"success"`
	Capability   string    `json:"capability"`
	ModelID      string    `json:"model_id"`
	DurationMS   int64     `json:"duration_ms"`
	ErrorMessage *string   `json:"error_message"`
	TestedAt     time.Time `json:"tested_at"`
}

// toDTO 把表模型转成传输对象；密钥相关字段只有掩码会出去。
func toDTO(p Provider) ProviderDTO {
	models := make([]ModelDTO, 0, len(p.Models))
	for _, m := range p.Models {
		models = append(models, ModelDTO{ModelID: m.ID, DisplayName: m.Label, Capabilities: m.Capabilities})
	}
	caps := make([]string, 0, len(p.Capabilities))
	caps = append(caps, p.Capabilities...)
	return ProviderDTO{
		ID:           p.ID,
		Name:         p.Name,
		Type:         p.Type,
		BaseURL:      p.BaseURL,
		APIKeyMasked: p.APIKeyMasked,
		Capabilities: caps,
		Models:       models,
		SpeechVoice:  p.SpeechVoice,
		IsDefault:    p.IsDefault,
		Status:       p.Status,
		CreatedAt:    p.CreatedAt,
		UpdatedAt:    p.UpdatedAt,
	}
}

// MaskKey 生成脱敏掩码：保留前 3 位和后 4 位，中间用省略号；
// 长度不足 10 的整体打码。空串同样打码，避免暴露长度信息。
func MaskKey(key string) string {
	if len(key) >= 10 {
		return key[:3] + "..." + key[len(key)-4:]
	}
	return "******"
}

// validateCapabilities 校验能力数组：非空、都在十种之内、无重复。
func validateCapabilities(caps []string) error {
	seen := make(map[string]struct{}, len(caps))
	for _, c := range caps {
		if _, ok := allCapabilities[c]; !ok {
			return errInvalidProvider.WithUserMsg("capabilities 里有不支持的取值").WithDetail("未知能力 " + c)
		}
		if _, dup := seen[c]; dup {
			return errInvalidProvider.WithUserMsg("capabilities 里有重复的能力").WithDetail("能力 " + c + " 重复")
		}
		seen[c] = struct{}{}
	}
	if len(caps) == 0 {
		return errInvalidProvider.WithUserMsg("capabilities 不能为空").WithDetail("capabilities 不能为空")
	}
	return nil
}

// validateModels 校验模型列表：model_id 非空且不超长、display_name 不超长、
// 每个模型的能力合法且无重复、模型 ID 不重复。
func validateModels(models []ModelDTO) error {
	seen := make(map[string]struct{}, len(models))
	for _, m := range models {
		if m.ModelID == "" {
			return errInvalidProvider.WithUserMsg("models 里有 model_id 为空的数据").WithDetail("模型 model_id 不能为空")
		}
		if len(m.ModelID) > 128 {
			return errInvalidProvider.WithUserMsg("models 里有 model_id 超过 128 字符的数据").WithDetail("模型 model_id 超过 128 字符")
		}
		if len(m.DisplayName) > 64 {
			return errInvalidProvider.WithUserMsg("models 里有 display_name 超过 64 字符的数据").WithDetail("模型 display_name 超过 64 字符")
		}
		if _, dup := seen[m.ModelID]; dup {
			return errInvalidProvider.WithUserMsg("models 里有重复的 model_id").WithDetail("模型 " + m.ModelID + " 重复")
		}
		seen[m.ModelID] = struct{}{}
		if err := validateCapabilities(m.Capabilities); err != nil {
			return errInvalidProvider.WithUserMsg("models 里有能力列表不合法的数据").WithDetail("模型 " + m.ModelID + " 的能力列表不合法")
		}
	}
	return nil
}

// validateType 校验渠道类型在契约四种之内。
func validateType(t string) error {
	switch t {
	case "openai_compatible", "anthropic", "gemini", "deepseek_tools":
		return nil
	}
	return errInvalidProvider.WithUserMsg("type 取值不合法").WithDetail("未知渠道类型 " + t)
}

// validateStatus 校验渠道启停取值（与迁移 CHECK 约束一致）。
func validateStatus(s string) error {
	switch s {
	case statusEnabled, statusDisabled:
		return nil
	}
	return errInvalidProvider.WithUserMsg("status 只允许 enabled 或 disabled").WithDetail("未知渠道状态 " + s)
}

// validateSpeechVoice 校验渠道默认音色取值：空值合法（未配置），
// 非空必须在枚举内（与迁移 CHECK 约束一致）。
func validateSpeechVoice(v string) error {
	switch v {
	case "", VoiceStella, VoiceTide:
		return nil
	}
	return errInvalidProvider.WithUserMsg("speech_voice 只允许 stella 或 tide").WithDetail("未知音色 " + v)
}

// validateSpeechVoiceUpdate 校验更新请求里的音色：显式 null 已在调用处
// 区分，有值时必须在枚举内；空串不在契约枚举内（清除请传 null），拒绝。
func validateSpeechVoiceUpdate(v string) error {
	if v == "" {
		return errInvalidProvider.WithUserMsg("speech_voice 只允许 stella 或 tide，清除请传 null").WithDetail("speech_voice 不允许空串")
	}
	return validateSpeechVoice(v)
}

// checkSpeechVoiceCapability 校验音色与能力匹配：渠道默认音色只在具备
// 语音合成（tts）能力时有意义，非空音色配上没有 tts 的渠道要 422。
// 更新路径在字段合并完之后调用，天然覆盖「后来去掉 tts 能力而音色还在」
// 的场景——一并清掉音色或补回能力才能通过。
func checkSpeechVoiceCapability(voice *string, caps []string) error {
	if voice == nil || *voice == "" {
		return nil
	}
	if hasCapability(caps, CapTTS) {
		return nil
	}
	return errSpeechVoiceNeedsTTS
}
