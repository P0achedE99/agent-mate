// export.go 是服务渠道模块的数据导出与注销清理入口（数据自主权）。
// 导出只给名称、接口地址、模型清单与掩码，绝不含 API Key（明文与密文都
// 不出现在导出里）。
package providers

import (
	"context"
	"errors"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]Provider, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// exportedProvider 是导出文档里的一个渠道：不含 API Key。
// speech_voice 是渠道级默认音色（非密钥设置项），一并导出。
type exportedProvider struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Type         string         `json:"type"`
	BaseURL      string         `json:"base_url"`
	APIKeyMasked string         `json:"api_key_masked"`
	Capabilities CapabilityList `json:"capabilities"`
	Models       ModelList      `json:"models"`
	SpeechVoice  *string        `json:"speech_voice"`
	IsDefault    bool           `json:"is_default"`
	Status       string         `json:"status"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// ExportUserData 导出渠道配置（名称、接口地址、模型清单；不含 API Key）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("渠道模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedProvider, 0, len(rows))
	for _, p := range rows {
		out = append(out, exportedProvider{
			ID: p.ID, Name: p.Name, Type: p.Type, BaseURL: p.BaseURL,
			APIKeyMasked: p.APIKeyMasked, Capabilities: p.Capabilities,
			Models: p.Models, SpeechVoice: p.SpeechVoice,
			IsDefault: p.IsDefault, Status: p.Status,
			CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		})
	}
	return out, nil
}

// PurgeUserData 注销清理：删除该用户的全部渠道。幂等。渠道对账的账本与
// 游标由 usagebill 模块先于本模块清理（它按渠道清单定位）。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("渠道模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除渠道失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore。条件带 user_id IS NOT NULL 只是把
// 「按用户过滤」写成显式口径（全局渠道移除后正常不再有 NULL 行，极端兜底
// 的孤儿 NULL 行不属于任何用户，同样不该出现在导出数据里）。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]Provider, error) {
	var out []Provider
	err := r.db.WithContext(ctx).
		Where("user_id IS NOT NULL AND user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore。条件带 user_id IS NOT NULL 与导出同理：
// 极端兜底留下的孤儿 NULL 行不归属任何用户，注销清理不该动它们。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).
		Where("user_id IS NOT NULL AND user_id = ?", userID).Delete(&Provider{})
	return res.RowsAffected, res.Error
}

var _ userDataStore = (*Repo)(nil)
