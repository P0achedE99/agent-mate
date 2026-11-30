// skills.go 是智能体模块面向「技能包」的窄接口实现（规划书「技能包」）：
//   - OwnedByUser 给技能包模块的挂载接口做智能体归属校验（存在、自建、
//     属于本人）——内置智能体全用户共享，不区分归属，一律返回 false；
//   - MountedSkills / SkillContents / SkillContentByName 给对话运行时读
//     「某智能体挂了哪些技能包」与命中正文（技能包数据在 skill 模块的表里，
//     agents 不直接碰对方的 repo，经 SkillMountGateway 窄接口取）；
//   - Delete 流程经同一网关调用「解除某智能体的全部挂载」，清理关联。
//
// 集中在新文件而不是改散在 service.go 的既有大段：技能包是独立切片，
// 接口声明、字段注入与 Delete 的清理接线都在这里，便于与技能包模块一起
// 评审与回滚。
package agents

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// SkillRef 是智能体视角下挂载技能包的摘要（对话运行时组装紧凑索引用，
// 不含正文；字段与 skill 模块的 SkillRef 一致，跨模块用各自包内的形状）。
type SkillRef struct {
	Name        string
	Description string
	Triggers    []string
}

// SkillContent 是一条技能包的名称与正文（触发词命中注入与 skill_read
// 工具用）。
type SkillContent struct {
	Name    string
	Content string
}

// SkillMountGateway 是本模块向技能包模块声明的能力（窄接口，可选依赖）：
// 挂载数据落在技能包模块的 agent_skills / skills 表，本模块只经它读写。
// 实现由装配层注入（registry/skill.go 的适配器，懒解析共享技能包实例）；
// nil 时挂载相关查询返回空、删除不做清理（技能包功能未就绪的降级口径）。
type SkillMountGateway interface {
	// MountedSkillRefs 返回智能体挂载的启用技能包摘要（按挂载顺序）。
	MountedSkillRefs(ctx context.Context, userID, agentID string) ([]SkillRef, error)
	// SkillContents 按名称清单取智能体挂载且启用的技能包正文（触发词
	// 命中注入用），按入参顺序返回，取不到的跳过。
	SkillContents(ctx context.Context, userID, agentID string, names []string) ([]SkillContent, error)
	// SkillContentByName 按名称读取智能体挂载且启用的技能包正文；
	// 找不到返回 ok=false。
	SkillContentByName(ctx context.Context, userID, agentID, name string) (string, bool, error)
	// UnmountAll 解除该智能体的全部挂载（删除智能体时的关联清理），
	// 返回解除的挂载行数。
	UnmountAll(ctx context.Context, agentID string) (int64, error)
}

// SetSkillMounts 注入技能包挂载网关（装配层调用）。可选能力走注入器而不是
// 构造参数：本服务的构造点很多（含其他模块的集成测试），可选项不值得为此
// 改动全部构造点。
func (s *Service) SetSkillMounts(g SkillMountGateway) { s.skills = g }

// OwnedByUser 判断自建智能体存在且属于该用户（技能包模块挂载接口的归属
// 校验）。内置智能体不属于任何人：挂载清单会跨用户互见，一律拒绝。不存在
// 与非本人都返回 false，不区分原因（避免拿 ID 探测他人智能体的存在性）。
func (s *Service) OwnedByUser(ctx context.Context, userID, agentID string) (bool, error) {
	if !validUUID(agentID) {
		return false, nil
	}
	a, err := s.Get(ctx, userID, agentID)
	if err != nil {
		// 不存在 / 非本人（含内置智能体按不存在处理）一律 false；其余
		// 错误上抛由调用方按内部错误处理
		if errs.From(err).Code == errs.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return !a.IsBuiltin && a.UserID == userID, nil
}

// MountedSkills 返回智能体挂载的启用技能包摘要（对话运行时组装索引用）。
// 网关未接线时返回空清单：技能包功能未就绪的会话照常回答（零注入）。
func (s *Service) MountedSkills(ctx context.Context, userID, agentID string) ([]SkillRef, error) {
	if s.skills == nil {
		return nil, nil
	}
	return s.skills.MountedSkillRefs(ctx, userID, agentID)
}

// SkillContents 按名称清单取智能体挂载且启用的技能包正文（触发词命中注入）。
func (s *Service) SkillContents(ctx context.Context, userID, agentID string, names []string) ([]SkillContent, error) {
	if s.skills == nil {
		return nil, nil
	}
	return s.skills.SkillContents(ctx, userID, agentID, names)
}

// SkillContentByName 按名称读取智能体挂载且启用的技能包正文（skill_read 工具）。
func (s *Service) SkillContentByName(ctx context.Context, userID, agentID, name string) (string, bool, error) {
	if s.skills == nil {
		return "", false, nil
	}
	return s.skills.SkillContentByName(ctx, userID, agentID, name)
}

// unmountAllSkills 删除智能体后清理它的全部技能包挂载：尽力而为，失败只
// 记警告不回滚删除——挂载行是关联数据，智能体行已删除后不会再被读到
// （挂载查询都先校验智能体归属），下一轮清理（删技能包时）也会兜底。
// 用 WithoutCancel 剥离请求取消（客户端断开或请求超时不该让清理半途
// 而废），再套 10 秒超时：剥离取消不能变成无限期挂起。
func (s *Service) unmountAllSkills(ctx context.Context, agentID string) {
	if s.skills == nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := s.skills.UnmountAll(cctx, agentID); err != nil {
		s.logger.Warn().Err(err).Str("agent_id", agentID).
			Msg("删除智能体后清理技能包挂载失败")
	}
}
