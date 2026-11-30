// Package mcp 是 MCP（Model Context Protocol）服务器模块：用户登记 MCP
// 服务器（只支持 Streamable HTTP 与 SSE 两种传输，不支持 stdio——连接由
// 服务端代用户发起，不能替用户在本机拉起子进程）、连接发现工具清单、
// 鉴权头加密存储读取脱敏；被智能体启用（enabled_tools 里的
// mcp:<服务器ID>:<工具名>）时删除有 409 保护与级联。
// 对话里调用这些工具由后续任务复用本包 Service 的解析入口。
package mcp

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 13600-13699。HTTP 状态按契约：校验类 422、并发超限 429、
// 引用冲突 409、主密钥未配置 500。
var (
	errInvalidServer = errs.New(13600, 422, "请求参数不合法")
	errInvalidURL    = errs.New(13600, 422, "URL 必须是 http(s) 地址")
	errNameConflict  = errs.New(13601, 422, "MCP 服务器名已存在，请换一个名字")
	errSsrfDenied    = errs.New(13602, 422, "目标地址不是公网地址，已拒绝连接")
	errDiscoverBusy  = errs.New(13603, 429, "发现请求太多，请稍后再试")
	errCodecMissing  = errs.New(13605, 500, "服务端未配置加密主密钥，MCP 鉴权头功能不可用")
)

// errServerInUse 构造「MCP 服务器仍被智能体启用」的 409 业务错误。数量出现
// 在给用户看的说明里，按数量现场构造（业务码 13604 落在本模块号段内）；
// 智能体数经统一冲突错误放进响应包的 data。
func errServerInUse(n int64) *errs.Error {
	return errs.NewConflict(13604,
		fmt.Sprintf("有 %d 个智能体正在启用这个 MCP 服务器的工具，请先在智能体设置里取消启用，或使用级联删除", n),
		McpServerInUseData{AgentCount: n})
}

// McpServerInUseData 是删除 MCP 服务器冲突（409）响应的 data：启用它的智能体数。
type McpServerInUseData struct {
	AgentCount int64 `json:"agent_count"`
}

// transport 取值（与契约 McpTransport 一致；不支持 stdio）。
const (
	TransportStreamableHTTP = "streamable_http"
	TransportSSE            = "sse"
)

// status 取值（与契约 McpServerStatus 一致）。
const (
	StatusNeverConnected = "never_connected"
	StatusOK             = "ok"
	StatusError          = "error"
)

// McpServer 是 mcp_servers 表的行模型。
type McpServer struct {
	ID                  string      `gorm:"column:id;type:uuid"`
	UserID              string      `gorm:"column:user_id;type:uuid"`
	Name                string      `gorm:"column:name"`
	Description         string      `gorm:"column:description"`
	Transport           string      `gorm:"column:transport"`
	URL                 string      `gorm:"column:url"`
	AuthHeaderEncrypted *string     `gorm:"column:auth_header_encrypted"`
	AuthHeaderMasked    *string     `gorm:"column:auth_header_masked"`
	Sensitive           bool        `gorm:"column:sensitive"`
	Tools               McpToolList `gorm:"column:tools;type:jsonb"`
	Status              string      `gorm:"column:status"`
	LastError           *string     `gorm:"column:last_error"`
	DiscoveredAt        *time.Time  `gorm:"column:discovered_at"`
	CreatedAt           time.Time   `gorm:"column:created_at"`
	UpdatedAt           time.Time   `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (McpServer) TableName() string { return "mcp_servers" }

// McpToolList 是 tools jsonb 列的值类型：发现到的工具清单（契约
// McpServerTool 数组）。工具的 name/description/input_schema 原样保存。
type McpToolList []McpServerTool

// 编译期保证本类型真的满足 driver.Valuer：Value 的返回类型必须写成
// driver.Value，写成 any 是另一个类型、不满足接口，GORM 会转而把空切片
// 写成字面量 (NULL)、把非空切片展开成元组，建服务器时非空约束直接失败。
var _ driver.Valuer = McpToolList{}

// Value 实现 driver.Valuer：tools 列存 JSON 数组。未发现过工具时是 nil，
// 也写成 []：列上有「必须是 JSON 数组」的约束，写 null 会被拒。
func (l McpToolList) Value() (driver.Value, error) {
	if l == nil {
		l = McpToolList{}
	}
	b, err := json.Marshal(l)
	if err != nil {
		return nil, fmt.Errorf("MCP 工具清单序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner。
func (l *McpToolList) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, l); err != nil {
		return fmt.Errorf("MCP 工具清单反序列化失败: %w", err)
	}
	return nil
}

// McpServerTool 是发现到的一个工具（与契约 McpServerTool 一一对应）。
type McpServerTool struct {
	Name        string          `json:"name"`
	Description *string         `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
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

// McpServerDTO 对应契约 McpServer：auth_header 是只写字段，读取只返回
// 是否已设置与掩码；明文鉴权头绝不出去。
type McpServerDTO struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Description      string      `json:"description"`
	Transport        string      `json:"transport"`
	URL              string      `json:"url"`
	HasAuthHeader    bool        `json:"has_auth_header"`
	AuthHeaderMasked *string     `json:"auth_header_masked"`
	Sensitive        bool        `json:"sensitive"`
	Tools            McpToolList `json:"tools"`
	Status           string      `json:"status"`
	LastError        *string     `json:"last_error"`
	DiscoveredAt     *time.Time  `json:"discovered_at"`
	CreatedAt        time.Time   `json:"created_at"`
	UpdatedAt        time.Time   `json:"updated_at"`
}

// McpServerCreateRequest 对应契约 McpServerCreate。
type McpServerCreateRequest struct {
	Name        string `json:"name" binding:"required,max=64"`
	Description string `json:"description" binding:"max=1024"`
	Transport   string `json:"transport" binding:"required"`
	URL         string `json:"url" binding:"required,max=2048"`
	AuthHeader  string `json:"auth_header" binding:"omitempty,max=2048"`
	Sensitive   bool   `json:"sensitive"`
}

// McpServerUpdateRequest 对应契约 McpServerUpdate：全部可选，至少出现一项；
// AuthHeader 出现（非空）即替换鉴权头。
type McpServerUpdateRequest struct {
	Name        *string `json:"name" binding:"omitempty,max=64"`
	Description *string `json:"description" binding:"omitempty,max=1024"`
	Transport   *string `json:"transport" binding:"omitempty"`
	URL         *string `json:"url" binding:"omitempty,max=2048"`
	AuthHeader  string  `json:"auth_header" binding:"omitempty,max=2048"`
	Sensitive   *bool   `json:"sensitive"`
}

// toDTO 把表模型转成传输对象；鉴权头相关字段只有掩码会出去。
func toDTO(s McpServer) McpServerDTO {
	tools := s.Tools
	if tools == nil {
		tools = McpToolList{}
	}
	return McpServerDTO{
		ID:               s.ID,
		Name:             s.Name,
		Description:      s.Description,
		Transport:        s.Transport,
		URL:              s.URL,
		HasAuthHeader:    s.AuthHeaderEncrypted != nil && *s.AuthHeaderEncrypted != "",
		AuthHeaderMasked: s.AuthHeaderMasked,
		Sensitive:        s.Sensitive,
		Tools:            tools,
		Status:           s.Status,
		LastError:        s.LastError,
		DiscoveredAt:     s.DiscoveredAt,
		CreatedAt:        s.CreatedAt,
		UpdatedAt:        s.UpdatedAt,
	}
}

// MaskAuthHeader 生成鉴权头掩码：鉴权头形如「scheme 凭证」（如 Bearer ey…），
// scheme 保留原样（用户要能认出是哪类凭证），scheme 之后的凭证只留前 3 后
// 4 个字符，中间用星号（掩码形如 Bearer ey****9x）；凭证不足 10 个字符的
// 整体打码。没有 scheme 的整串按凭证处理。一律按 rune 切（掩码会随 DTO
// 外发，不能切出半个多字节字符）；空串同样打码，避免暴露长度信息。
func MaskAuthHeader(header string) string {
	scheme, token := splitAuthScheme(header)
	rs := []rune(token)
	if len(rs) < 10 {
		return scheme + "******"
	}
	return scheme + string(rs[:3]) + "****" + string(rs[len(rs)-4:])
}

// splitAuthScheme 按 Authorization 头的「scheme 凭证」形状拆出 scheme（含
// 其后的空格，原样保留）与凭证部分；没有空格的整串视为凭证。
func splitAuthScheme(header string) (scheme, token string) {
	if i := strings.Index(header, " "); i > 0 {
		return header[:i+1], header[i+1:]
	}
	return "", header
}
