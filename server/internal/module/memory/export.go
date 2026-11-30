// export.go 是记忆模块的数据导出与注销清理入口（数据自主权）：memories、
// memory_settings 与 user_profiles 三张本模块的表。向量列不导出。
package memory

import (
	"context"
	"errors"
	"gorm.io/gorm"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListMemoriesForExport(ctx context.Context, userID string) ([]Memory, error)
	GetSettingsForExport(ctx context.Context, userID string) (*MemorySettings, error)
	GetProfileForExport(ctx context.Context, userID string) (*UserProfile, error)
	PurgeUserData(ctx context.Context, userID string) error
}

// exportedMemory 是导出文档里的一条记忆（不含向量与内容哈希）。
type exportedMemory struct {
	ID                   string    `json:"id"`
	AgentID              *string   `json:"agent_id"`
	Type                 string    `json:"type"`
	Content              string    `json:"content"`
	Importance           float32   `json:"importance"`
	Confidence           float32   `json:"confidence"`
	MentionCount         int       `json:"mention_count"`
	Sensitive            bool      `json:"sensitive"`
	Explicit             bool      `json:"explicit"`
	Pinned               bool      `json:"pinned"`
	Status               string    `json:"status"`
	ManuallyEdited       bool      `json:"manually_edited"`
	SourceConversationID *string   `json:"source_conversation_id"`
	SourceMessageID      *string   `json:"source_message_id"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// ExportUserData 导出记忆、记忆开关设置与画像（画像行不存在时为 null）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("记忆模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListMemoriesForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedMemory, 0, len(rows))
	for _, m := range rows {
		out = append(out, exportedMemory{
			ID: m.ID, AgentID: m.AgentID, Type: m.Type, Content: m.Content,
			Importance: m.Importance, Confidence: m.Confidence, MentionCount: m.MentionCount,
			Sensitive: m.Sensitive, Explicit: m.Explicit, Pinned: m.Pinned,
			Status: m.Status, ManuallyEdited: m.ManuallyEdited,
			SourceConversationID: m.SourceConversationID, SourceMessageID: m.SourceMessageID,
			CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
		})
	}
	settings, err := uds.GetSettingsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	profile, err := uds.GetProfileForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"memories": out, "settings": settings, "profile": profile}, nil
}

// PurgeUserData 注销清理：删除该用户的记忆、设置与画像。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("记忆模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if err := uds.PurgeUserData(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除记忆失败: " + err.Error())
	}
	return nil
}

// ListMemoriesForExport 实现 userDataStore。
func (r *Repo) ListMemoriesForExport(ctx context.Context, userID string) ([]Memory, error) {
	var out []Memory
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// GetSettingsForExport 实现 userDataStore：设置行不存在返回 nil。
func (r *Repo) GetSettingsForExport(ctx context.Context, userID string) (*MemorySettings, error) {
	var row MemorySettings
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// GetProfileForExport 实现 userDataStore：画像行不存在返回 nil。
func (r *Repo) GetProfileForExport(ctx context.Context, userID string) (*UserProfile, error) {
	var row UserProfile
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// PurgeUserData 实现 userDataStore：三张表按 user_id 全删（幂等）。
func (r *Repo) PurgeUserData(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, model := range []any{&Memory{}, &MemorySettings{}, &UserProfile{}} {
			if err := tx.Where("user_id = ?", userID).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

var _ userDataStore = (*Repo)(nil)
