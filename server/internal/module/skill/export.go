// export.go 是技能包模块的数据导出与注销清理入口（数据自主权）。数据访问
// 经独立小接口由本模块的 repo 实现，不动 repo.go 的既有 store 接口；registry
// 侧的数据自主权接线只依赖 Service 上的 ExportUserData / PurgeUserData 两个
// 方法名（与其它模块同一签名）。
package skill

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*repo 实现）。
type userDataStore interface {
	// ListForExport 该用户的全部技能包（创建时间正序，导出文档稳定）。
	ListForExport(ctx context.Context, userID string) ([]Skill, error)
	// MountsForExport 该用户的全部挂载关系（经技能包归属关联：用户的技能
	// 包只能被本人挂载，按 skills.user_id 过滤即覆盖全部）。
	MountsForExport(ctx context.Context, userID string) ([]AgentMount, error)
	// DeleteAllByUser 注销清理：同一事务先删该用户的全部挂载、再删全部
	// 技能包；已为空时幂等成功。返回删除的技能包行数。
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// exportedSkill 是导出文档里的一份技能包。
type exportedSkill struct {
	ID                string      `json:"id"`
	Name              string      `json:"name"`
	Description       string      `json:"description"`
	Content           string      `json:"content"`
	Triggers          TriggerList `json:"triggers"`
	Enabled           bool        `json:"enabled"`
	MetadataGenerated bool        `json:"metadata_generated"`
	CreatedAt         time.Time   `json:"created_at"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

// exportedMount 是导出文档里的一条挂载关系。
type exportedMount struct {
	AgentID   string    `json:"agent_id"`
	SkillID   string    `json:"skill_id"`
	Position  int       `json:"position"`
	MountedAt time.Time `json:"mounted_at"`
}

// exportedUserData 是技能包模块的导出文档：全部技能包与挂载关系。
type exportedUserData struct {
	Skills []exportedSkill `json:"skills"`
	Mounts []exportedMount `json:"mounts"`
}

// ExportUserData 导出该用户的全部技能包（含名称、描述、正文、触发词、
// 启用状态、元数据标记与时间）与挂载关系（agent_id → skill_id、position）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("技能包模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("导出技能包失败: " + err.Error())
	}
	mounts, err := uds.MountsForExport(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("导出技能包挂载关系失败: " + err.Error())
	}
	out := exportedUserData{
		Skills: make([]exportedSkill, 0, len(rows)),
		Mounts: make([]exportedMount, 0, len(mounts)),
	}
	for _, r := range rows {
		triggers := r.Triggers
		if triggers == nil {
			triggers = TriggerList{}
		}
		out.Skills = append(out.Skills, exportedSkill{
			ID: r.ID, Name: r.Name, Description: r.Description, Content: r.Content,
			Triggers: triggers, Enabled: r.Enabled, MetadataGenerated: r.MetadataGenerated,
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		})
	}
	for _, m := range mounts {
		out.Mounts = append(out.Mounts, exportedMount{
			AgentID: m.AgentID, SkillID: m.SkillID, Position: m.Position, MountedAt: m.MountedAt,
		})
	}
	return out, nil
}

// PurgeUserData 注销清理：删除该用户的全部挂载关系与技能包（先删挂载再删
// 技能包，同一事务；幂等）。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("技能包模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("清理技能包失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore（*repo，NewRepo 返回 store 接口的动态类型）。
func (r *repo) ListForExport(ctx context.Context, userID string) ([]Skill, error) {
	var out []Skill
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC, id ASC").Find(&out).Error
	return out, err
}

// MountsForExport 实现 userDataStore：挂载表本身不带用户列，按技能包归属
// 关联过滤（用户只能挂自己的技能包，覆盖即完整）。
func (r *repo) MountsForExport(ctx context.Context, userID string) ([]AgentMount, error) {
	var out []AgentMount
	err := r.db.WithContext(ctx).
		Joins("JOIN skills ON skills.id = agent_skills.skill_id").
		Where("skills.user_id = ?", userID).
		Order("agent_skills.agent_id ASC, agent_skills.position ASC").
		Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore：一个事务里先删挂载（按技能包归属）
// 再删技能包，两步原子完成；用户没有数据时同样成功（幂等）。
func (r *repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	var deleted int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("skill_id IN (?)",
			tx.Model(&Skill{}).Select("id").Where("user_id = ?", userID),
		).Delete(&AgentMount{}).Error; err != nil {
			return err
		}
		res := tx.Where("user_id = ?", userID).Delete(&Skill{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected
		return nil
	})
	return deleted, err
}
