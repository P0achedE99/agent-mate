// Package tool 是自定义 HTTP 工具模块：用户定义「调用外部 HTTP 接口」的
// 工具——请求方法、地址、请求头、查询参数、请求体模板、鉴权方式与参数清单，
// 密钥加密保存；支持解析 OpenAPI 文档批量生成工具草稿、一次性的试调。
// 对话运行时执行这些工具复用本包 Service.ExecuteHTTP。
package tool

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 13100-13199。HTTP 状态按契约：校验类 422、资源不存在用
// 通用 404（10004）、通用参数绑定失败沿用通用 422（10001，说明里指出字段名）。
var (
	errInvalidTool   = errs.New(13100, 422, "请求参数不合法")
	errNameConflict  = errs.New(13101, 422, "工具名已存在，请换一个名字")
	errBuiltinName   = errs.New(13102, 422, "工具名与内置工具重名，请换一个名字")
	errCodecMissing  = errs.New(13103, 500, "服务端未配置加密主密钥，工具密钥功能不可用")
	errImportInvalid = errs.New(13105, 422, "文档不是合法的 OpenAPI 定义")
	errTooManyCands  = errs.New(13106, 422, "一个文档最多生成 50 个工具候选")
	errParamMismatch = errs.New(13107, 422, "参数校验失败")
	errTestBusy      = errs.New(13108, 429, "试调请求太多，请稍后再试")
)

// errToolInUse 构造「工具仍被智能体启用」的 409 业务错误。数量出现在给用户
// 看的说明里，错误提示在构造时固定，按数量现场构造（业务码 13104 落在本模块
// 号段内）；智能体数经统一冲突错误放进响应包的 data。
func errToolInUse(n int64) *errs.Error {
	return errs.NewConflict(13104,
		fmt.Sprintf("有 %d 个智能体正在启用这个工具，请先在智能体设置里取消启用，或使用级联删除", n),
		ToolInUseData{AgentCount: n})
}

// ToolInUseData 是删除工具冲突（409）响应的 data：启用了它的智能体数。
type ToolInUseData struct {
	AgentCount int64 `json:"agent_count"`
}

// 工具类别与取值常量（与契约一致）。
const (
	KindHTTP = "http"
)

// ToolDefinition 的字段取值。
const (
	MethodGet    = "GET"
	MethodPost   = "POST"
	MethodPut    = "PUT"
	MethodPatch  = "PATCH"
	MethodDelete = "DELETE"

	BodyTypeNone = "none"
	BodyTypeJSON = "json"
	BodyTypeForm = "form"

	AuthNone   = "none"
	AuthBearer = "bearer"
	AuthHeader = "header"
	AuthQuery  = "query"

	InPath   = "path"
	InQuery  = "query"
	InHeader = "header"
	InBody   = "body"

	ParamString  = "string"
	ParamNumber  = "number"
	ParamInteger = "integer"
	ParamBoolean = "boolean"
)

// defaultTimeoutMS 是 timeout_ms 未提供时的默认值。
const defaultTimeoutMS = 10000

// builtinToolNames 是内置工具名集合：与 agents.KnownTools（对话模块的
// 工具注册清单）保持一致。本模块不导入 agents 包，字符串清单照渠道模块的
// 先例保持同步；对话模块增删内置工具时这里要跟着改。三份清单的一致性由
// registry 包的一致性测试钉住（BuiltinToolNames 供它读取本清单）。
var builtinToolNames = map[string]struct{}{
	"web_search":       {},
	"fetch_url":        {},
	"get_current_time": {},
	"calculator":       {},
	"get_weather":      {},
	"knowledge_search": {},
	"image_generation": {},
	"video_generation": {},
	"todo_manage":      {},
	"expense_manage":   {},
}

// BuiltinToolNames 返回内置工具名的稳定排序清单。仅供 registry 包的
// 「三份清单一致性」测试比对（agents.KnownTools / 本清单 / chat 的清单
// 不能互相 import，靠测试防漂移）；业务逻辑一律用 builtinToolNames。
func BuiltinToolNames() []string {
	out := make([]string, 0, len(builtinToolNames))
	for name := range builtinToolNames {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Tool 是 tools 表的行模型。
type Tool struct {
	ID              string         `gorm:"column:id;type:uuid"`
	UserID          string         `gorm:"column:user_id;type:uuid"`
	Name            string         `gorm:"column:name"`
	DisplayName     string         `gorm:"column:display_name"`
	Description     string         `gorm:"column:description"`
	Kind            string         `gorm:"column:kind"`
	Definition      ToolDefinition `gorm:"column:definition;type:jsonb"`
	APIKeyEncrypted *string        `gorm:"column:api_key_encrypted"`
	APIKeyMasked    *string        `gorm:"column:api_key_masked"`
	Sensitive       bool           `gorm:"column:sensitive"`
	CreatedAt       time.Time      `gorm:"column:created_at"`
	UpdatedAt       time.Time      `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (Tool) TableName() string { return "tools" }

// ToolDefinition 是工具的请求定义（definition jsonb 列的值类型，
// 与契约 ToolDefinition 一一对应）。
type ToolDefinition struct {
	BaseURL   string          `json:"base_url"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Headers   []KVPair        `json:"headers"`
	Query     []KVPair        `json:"query"`
	Body      BodySpec        `json:"body"`
	Auth      AuthSpec        `json:"auth"`
	Params    []ToolParameter `json:"parameters"`
	TimeoutMS int             `json:"timeout_ms"`
}

// KVPair 是请求头/查询参数的键值对，value 可含 {{参数名}} 模板。
type KVPair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// BodySpec 是请求体定义：type 为 none 时 template 必须为空。
type BodySpec struct {
	Type     string `json:"type"`
	Template string `json:"template"`
}

// AuthSpec 是鉴权定义。type 为 header/query 时必须给对应参数名。
type AuthSpec struct {
	Type       string `json:"type"`
	HeaderName string `json:"header_name,omitempty"`
	QueryName  string `json:"query_name,omitempty"`
}

// ToolParameter 是工具的参数声明。
type ToolParameter struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
	In          string `json:"in"`
	Default     any    `json:"default,omitempty"`
}

// 编译期保证满足 driver.Valuer：Value 的返回类型必须写成 driver.Value，写成
// any 是另一个类型、不满足接口（此前只是碰巧被驱动按结构体序列化）。
var _ driver.Valuer = ToolDefinition{}

// Value 实现 driver.Valuer：definition 列存 JSON 对象。
func (d ToolDefinition) Value() (driver.Value, error) {
	b, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("工具定义序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (d *ToolDefinition) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, d); err != nil {
		return fmt.Errorf("工具定义反序列化失败: %w", err)
	}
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

// ToolDTO 对应契约 Tool：api_key 是只写字段，读取只返回掩码。
type ToolDTO struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	DisplayName  string         `json:"display_name"`
	Description  string         `json:"description"`
	Kind         string         `json:"kind"`
	Definition   ToolDefinition `json:"definition"`
	HasAPIKey    bool           `json:"has_api_key"`
	APIKeyMasked *string        `json:"api_key_masked"`
	Sensitive    bool           `json:"sensitive"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// ToolCreateRequest 对应契约 ToolCreateRequest。
type ToolCreateRequest struct {
	Name        string         `json:"name" binding:"required,max=64"`
	DisplayName string         `json:"display_name" binding:"required,max=128"`
	Description string         `json:"description" binding:"max=1024"`
	Kind        string         `json:"kind" binding:"required"`
	Definition  ToolDefinition `json:"definition" binding:"required"`
	APIKey      string         `json:"api_key"`
	Sensitive   bool           `json:"sensitive"`
}

// ToolUpdateRequest 对应契约 ToolUpdateRequest：全部可选，至少出现一项；
// APIKey 出现（非空）即替换。
type ToolUpdateRequest struct {
	Name        *string         `json:"name" binding:"omitempty,max=64"`
	DisplayName *string         `json:"display_name" binding:"omitempty,max=128"`
	Description *string         `json:"description" binding:"omitempty,max=1024"`
	Kind        *string         `json:"kind" binding:"omitempty"`
	Definition  *ToolDefinition `json:"definition"`
	APIKey      string          `json:"api_key"`
	Sensitive   *bool           `json:"sensitive"`
}

// ToolTestRequest 对应契约的试调请求体：参数名到值的映射。
type ToolTestRequest struct {
	Arguments map[string]any `json:"arguments"`
}

// ToolTestResult 对应契约 ToolTestResult：上游失败不影响 HTTP 状态码。
type ToolTestResult struct {
	Success      bool    `json:"success"`
	StatusCode   *int    `json:"status_code"`
	DurationMS   int64   `json:"duration_ms"`
	ContentType  *string `json:"content_type"`
	BodyPreview  string  `json:"body_preview"`
	ErrorMessage *string `json:"error_message"`
}

// ToolCandidate 对应契约 ToolCandidate：OpenAPI 导入出的工具草稿。
type ToolCandidate struct {
	Name        string         `json:"name"`
	DisplayName string         `json:"display_name"`
	Description string         `json:"description"`
	Definition  ToolDefinition `json:"definition"`
}

// ToolImportOpenAPIRequest 对应契约的导入请求体。
type ToolImportOpenAPIRequest struct {
	Document string `json:"document" binding:"required"`
}

// toDTO 把表模型转成传输对象；密钥相关字段只有掩码会出去。
func toDTO(t Tool) ToolDTO {
	return ToolDTO{
		ID:           t.ID,
		Name:         t.Name,
		DisplayName:  t.DisplayName,
		Description:  t.Description,
		Kind:         t.Kind,
		Definition:   t.Definition,
		HasAPIKey:    t.APIKeyEncrypted != nil && *t.APIKeyEncrypted != "",
		APIKeyMasked: t.APIKeyMasked,
		Sensitive:    t.Sensitive,
		CreatedAt:    t.CreatedAt,
		UpdatedAt:    t.UpdatedAt,
	}
}

// MaskKey 生成脱敏掩码：保留前 3 位和后 4 位，中间用省略号；长度不足 10 的
// 整体打码。空串同样打码，避免暴露长度信息。与渠道模块的做法一致。
func MaskKey(key string) string {
	if len(key) >= 10 {
		return key[:3] + "..." + key[len(key)-4:]
	}
	return "******"
}
