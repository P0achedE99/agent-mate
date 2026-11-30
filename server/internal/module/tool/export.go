// export.go 是自定义工具模块的数据导出与注销清理入口（数据自主权）。
// 导出剔除 API Key 密文（api_key_encrypted），只保留掩码。
package tool

import (
	"context"
	"errors"
	"regexp"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]Tool, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// exportedTool 是导出文档里的一个自定义工具：显式 snake_case 结构，
// API Key 密文（api_key_encrypted）从形状上就不存在，不可能漏进导出。
type exportedTool struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	DisplayName  string         `json:"display_name"`
	Description  string         `json:"description"`
	Kind         string         `json:"kind"`
	Definition   ToolDefinition `json:"definition"`
	APIKeyMasked *string        `json:"api_key_masked"`
	Sensitive    bool           `json:"sensitive"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// sensHeaderKeyRe 匹配疑似凭据的静态头 / 查询参数键名（不区分大小写）。
var sensHeaderKeyRe = regexp.MustCompile(`(?i)auth|key|token|secret|pass|cookie|sign`)

// redactedValue 是疑似凭据值在导出里的占位：只留键名，值不导出。
const redactedValue = "（已省略）"

// redactDefinition 复制工具定义并对 headers / query 里键名疑似凭据
// （auth / key / token / secret / pass / cookie / sign）的静态值打码：
// 用户手填的第三方凭据不应明文出现在导出里。其余值照常导出。
func redactDefinition(d ToolDefinition) ToolDefinition {
	out := d
	out.Headers = make([]KVPair, len(d.Headers))
	copy(out.Headers, d.Headers)
	for i := range out.Headers {
		if sensHeaderKeyRe.MatchString(out.Headers[i].Name) {
			out.Headers[i].Value = redactedValue
		}
	}
	out.Query = make([]KVPair, len(d.Query))
	copy(out.Query, d.Query)
	for i := range out.Query {
		if sensHeaderKeyRe.MatchString(out.Query[i].Name) {
			out.Query[i].Value = redactedValue
		}
	}
	return out
}

// ExportUserData 导出工具配置（显式结构，不含 API Key 密文；定义里的
// 静态凭据值打码，保留掩码与定义骨架）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("工具模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedTool, 0, len(rows))
	for _, t := range rows {
		out = append(out, exportedTool{
			ID: t.ID, Name: t.Name, DisplayName: t.DisplayName, Description: t.Description,
			Kind: t.Kind, Definition: redactDefinition(t.Definition), APIKeyMasked: t.APIKeyMasked,
			Sensitive: t.Sensitive, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		})
	}
	return out, nil
}

// PurgeUserData 注销清理：删除该用户的全部工具。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("工具模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除工具失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]Tool, error) {
	var out []Tool
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Tool{})
	return res.RowsAffected, res.Error
}

var _ userDataStore = (*Repo)(nil)
