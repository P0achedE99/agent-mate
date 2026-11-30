// export.go 是 MCP 模块的数据导出与注销清理入口（数据自主权）。
// 导出剔除鉴权头密文（auth_header_encrypted），只保留掩码。
package mcp

import (
	"context"
	"errors"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]McpServer, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// exportedMcpServer 是导出文档里的一个 MCP 服务器：显式 snake_case 结构，
// 鉴权头密文（auth_header_encrypted）从形状上就不存在，不可能漏进导出。
type exportedMcpServer struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Description      string      `json:"description"`
	Transport        string      `json:"transport"`
	URL              string      `json:"url"`
	AuthHeaderMasked *string     `json:"auth_header_masked"`
	Sensitive        bool        `json:"sensitive"`
	Tools            McpToolList `json:"tools"`
	Status           string      `json:"status"`
	LastError        *string     `json:"last_error"`
	DiscoveredAt     *time.Time  `json:"discovered_at"`
	CreatedAt        time.Time   `json:"created_at"`
	UpdatedAt        time.Time   `json:"updated_at"`
}

// ExportUserData 导出 MCP 服务器配置（显式结构，不含鉴权头密文，保留掩码
// 与工具清单）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("MCP 模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedMcpServer, 0, len(rows))
	for _, m := range rows {
		out = append(out, exportedMcpServer{
			ID: m.ID, Name: m.Name, Description: m.Description, Transport: m.Transport,
			URL: m.URL, AuthHeaderMasked: m.AuthHeaderMasked, Sensitive: m.Sensitive,
			Tools: m.Tools, Status: m.Status, LastError: m.LastError,
			DiscoveredAt: m.DiscoveredAt, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
		})
	}
	return out, nil
}

// PurgeUserData 注销清理：删除该用户的全部 MCP 服务器。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("MCP 模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除 MCP 服务器失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]McpServer, error) {
	var out []McpServer
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&McpServer{})
	return res.RowsAffected, res.Error
}

var _ userDataStore = (*Repo)(nil)
