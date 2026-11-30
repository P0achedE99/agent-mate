package skill

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// repo 技能包模块的数据访问（GORM）。仅本模块可用，跨模块协作走 service 接口。
type repo struct {
	db *gorm.DB
}

// NewRepo 构造数据访问，装配层（registry）调用；返回 store 接口便于测试替换。
func NewRepo(db *gorm.DB) store { return &repo{db: db} }

// errRowGone 行不存在或不属于当前用户的内部信号：上层映射为通用 404
// （越权与不存在同一响应，不泄露存在性）。
var errRowGone = errors.New("技能包不存在")

// errNameDup 同一用户下已有同名技能包（大小写不敏感）的内部信号：
// 来自迁移 000057 的 uq_skills_user_name 表达式唯一索引（23505），
// 上层映射成 422 业务错误。
var errNameDup = errors.New("已有同名技能包")

// uqSkillsUserName 是唯一索引名：并发创建撞索引的错误按重名归类，
// 其他 23505（不该出现）不误伤。
const uqSkillsUserName = "uq_skills_user_name"

// newID 生成一个应用层 ID（uuid v7 字符串）。
func newID() string { return idgen.NewID() }

// mapCreateErr 把写入错误归一：重名唯一索引 → errNameDup，其余原样上抛。
func mapCreateErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == uqSkillsUserName {
		return errNameDup
	}
	return err
}

// CreateSkill 写入一条技能包（ID 与时间戳由 service 填好）。同一用户下
// 名称唯一（大小写不敏感，uq_skills_user_name），撞索引返回 errNameDup。
func (r *repo) CreateSkill(ctx context.Context, s *Skill) error {
	if err := r.db.WithContext(ctx).Create(s).Error; err != nil {
		return mapCreateErr(err)
	}
	return nil
}

// GetSkill 按 ID 取本人技能包；非本人或不存在返回 errRowGone（上层映射
// 404，越权与不存在同一响应，不泄露存在性）。
func (r *repo) GetSkill(ctx context.Context, userID, id string) (*Skill, error) {
	var s Skill
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&s).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errRowGone
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// NameExists 判断该用户下是否已有同名（大小写不敏感）技能包；excludeID
// 非空时排除它自己（整份更新时改名重查）。
func (r *repo) NameExists(ctx context.Context, userID, name string, excludeID string) (bool, error) {
	var n int64
	q := r.db.WithContext(ctx).Model(&Skill{}).
		Where("user_id = ? AND LOWER(name) = LOWER(?)", userID, name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.Count(&n).Error
	return n > 0, err
}

// ListSkills 本人技能包分页列表：updated_at 倒序（同刻按 id 倒序稳定排序）；
// q 按名称与描述模糊匹配。
func (r *repo) ListSkills(ctx context.Context, userID, q string, page, pageSize int) ([]Skill, int64, error) {
	query := r.db.WithContext(ctx).Model(&Skill{}).Where("user_id = ?", userID)
	if q != "" {
		pat := escapeLike(q)
		query = query.Where("name ILIKE ? OR description ILIKE ?", pat, pat)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Skill
	err := query.Order("updated_at DESC, id DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).
		Find(&out).Error
	return out, total, err
}

// UpdateSkillFields 按 ID 修改本人技能包的指定列。改名列到重名时
// 返回 errNameDup（唯一索引兜底）。
func (r *repo) UpdateSkillFields(ctx context.Context, userID, id string, fields map[string]any) error {
	res := r.db.WithContext(ctx).Model(&Skill{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(fields)
	if res.Error != nil {
		return mapCreateErr(res.Error)
	}
	if res.RowsAffected == 0 {
		return errRowGone
	}
	return nil
}

// DeleteSkillWithMounts 在同一事务里先清挂载、再删技能包：两步原子完成，
// 不留「技能包已删、挂载还挂着」的悬空行（悬空挂载会让挂载清单读到
// 已删除的技能包，PutMounts 整单被 404 拒掉）。技能包行不存在（非本人
// 或已删）时返回 errRowGone，事务回滚，挂载保持原样。
func (r *repo) DeleteSkillWithMounts(ctx context.Context, userID, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("skill_id = ?", id).Delete(&AgentMount{}).Error; err != nil {
			return err
		}
		res := tx.Where("id = ? AND user_id = ?", id, userID).Delete(&Skill{})
		if res.Error != nil {
			return mapCreateErr(res.Error)
		}
		if res.RowsAffected == 0 {
			return errRowGone
		}
		return nil
	})
}

// CountSkills 统计本人的技能包总数（数量上限用）。
func (r *repo) CountSkills(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Skill{}).
		Where("user_id = ?", userID).
		Count(&n).Error
	return n, err
}

// ReplaceMounts 整体替换某智能体的挂载清单（一个事务：先清旧再按入参顺序
// 写新，position 即入参下标）。调用方已完成归属与启用校验、去重与上限检查。
func (r *repo) ReplaceMounts(ctx context.Context, agentID string, skillIDs []string, now time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("agent_id = ?", agentID).Delete(&AgentMount{}).Error; err != nil {
			return err
		}
		if len(skillIDs) == 0 {
			return nil
		}
		mounts := make([]AgentMount, 0, len(skillIDs))
		for i, id := range skillIDs {
			mounts = append(mounts, AgentMount{AgentID: agentID, SkillID: id, Position: i, MountedAt: now})
		}
		return tx.Create(&mounts).Error
	})
}

// MountIDsOfAgent 返回智能体当前挂载的技能包 ID（按挂载顺序）。
func (r *repo) MountIDsOfAgent(ctx context.Context, agentID string) ([]string, error) {
	var rows []AgentMount
	err := r.db.WithContext(ctx).
		Where("agent_id = ?", agentID).
		Order("position ASC, skill_id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.SkillID)
	}
	return out, nil
}

// EnabledMountedSkills 返回智能体挂载的「启用」技能包摘要（按挂载顺序）：
// 索引注入只用名称与描述，Select 不取 content（这是每轮对话的热路径，
// 20 个 × 2 万字正文的读放大不值得）。user_id 条件是纵深防御：挂载查询
// 永远限定在本人技能包内，不依赖调用方先做归属校验。
func (r *repo) EnabledMountedSkills(ctx context.Context, userID, agentID string) ([]Skill, error) {
	var out []Skill
	err := r.db.WithContext(ctx).
		Model(&Skill{}).
		Select("skills.id", "skills.user_id", "skills.name", "skills.description",
			"skills.triggers", "skills.enabled", "skills.created_at", "skills.updated_at").
		Joins("JOIN agent_skills ON agent_skills.skill_id = skills.id").
		Where("agent_skills.agent_id = ? AND skills.enabled = ? AND skills.user_id = ?", agentID, true, userID).
		Order("agent_skills.position ASC, skills.id ASC").
		Find(&out).Error
	return out, err
}

// MountedContentsByNames 按名称取智能体挂载且启用的技能包正文：只在本
// 智能体的挂载清单里找（别人的、未挂载的、已停用的都取不到），名称按
// 大小写不敏感匹配（模型给的名字常有大小写出入），同名不可能（同一用户
// 下名称唯一），user_id 条件是纵深防御。
func (r *repo) MountedContentsByNames(ctx context.Context, userID, agentID string, names []string) ([]Skill, error) {
	lowered := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n != "" {
			lowered = append(lowered, strings.ToLower(n))
		}
	}
	if len(lowered) == 0 {
		return nil, nil
	}
	var out []Skill
	err := r.db.WithContext(ctx).
		Joins("JOIN agent_skills ON agent_skills.skill_id = skills.id").
		Where("agent_skills.agent_id = ? AND skills.enabled = ? AND skills.user_id = ? AND LOWER(skills.name) IN ?", agentID, true, userID, lowered).
		Order("agent_skills.position ASC, skills.id ASC").
		Find(&out).Error
	return out, err
}

// UnmountAgent 解除某智能体的全部挂载（删除智能体时的关联清理），
// 返回删除的行数。
func (r *repo) UnmountAgent(ctx context.Context, agentID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("agent_id = ?", agentID).Delete(&AgentMount{})
	return res.RowsAffected, res.Error
}

// UnmountSkill 删除技能包时清理它在所有智能体上的挂载（与删除技能包
// 同事务，见 DeleteSkillWithMounts；独立入口仅供测试与兜底使用）。
func (r *repo) UnmountSkill(ctx context.Context, skillID string) error {
	return r.db.WithContext(ctx).Where("skill_id = ?", skillID).Delete(&AgentMount{}).Error
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}
