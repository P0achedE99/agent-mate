// skill 模块的自我登记：挂 /api/v1/skills* 与 /api/v1/agents/{agentId}/skills。
// 渠道（元数据生成）与智能体（归属校验）两个跨模块依赖在本文件里适配成本
// 模块声明的窄接口，skill 包自身不导入这些模块的具体类型。反向的两条接线
// 也在本文件：agents 模块的 SkillMountGateway（对话运行时读挂载清单与删除
// 智能体时清理挂载）与 chat 模块的 SkillGateway（会话侧的技能包索引 /
// 命中注入 / skill_read 工具）。技能包服务全进程共享一个实例（sharedSkillService
// 的 sync.Once，与 sharedChatService 同一做法），归属校验网关又指回共享
// 智能体实例，两边互为依赖，构造期直接取会在 sync.Once 里重入死锁
// （kbMountGateway 同一做法）。
package registry

import (
	"context"
	"sync"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/skill"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

func init() {
	Register(Definition{
		Name:  "skill",
		Order: 66, // 依赖渠道（20）与智能体（40）之后装配；知识库（70）之前互不影响
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			h := skill.NewHandler(sharedSkillService(c), authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	})
}

// skillSvcOnce / skillSvcInst 支撑全进程唯一的技能包服务实例：HTTP 侧、
// 智能体挂载网关（对话运行时读）与删除智能体时的清理都指向同一个实例，
// 不再各自 new（服务无状态但网关注入有方向，多实例没有意义还多占连接池
// 的句柄）。
var (
	skillSvcOnce sync.Once
	skillSvcInst *skill.Service
)

// sharedSkillService 返回全进程唯一的技能包服务实例并完成窄接口适配。
// providers 的 service 无状态，按各注册文件的同一方式现场构造实例；
// 智能体归属网关懒解析共享智能体实例（互为依赖，见文件头注释）。
func sharedSkillService(c *app.Container) *skill.Service {
	skillSvcOnce.Do(func() {
		prov := newProvidersService(c)
		svc := skill.NewService(skill.NewRepo(c.DB), c.Logger)
		svc.SetAgentOwnership(&skillAgentOwnership{c: c})
		svc.SetChatGateway(skillChatGateway{prov: prov})
		skillSvcInst = svc
	})
	return skillSvcInst
}

// newSkillService 兼容旧调用名：测试与网关统一走 sharedSkillService。
func newSkillService(c *app.Container) *skill.Service {
	return sharedSkillService(c)
}

// 编译期断言：适配器满足各模块声明的窄接口。
var (
	_ skill.AgentOwnership     = (*skillAgentOwnership)(nil)
	_ skill.ChatGateway        = skillChatGateway{}
	_ agents.SkillMountGateway = (*skillMountGateway)(nil)
	_ chat.SkillGateway        = (*chatSkillGateway)(nil)
)

// ---- 智能体归属校验（skill.AgentOwnership）----

// skillAgentOwnership 把智能体模块的 service 适配成 skill.AgentOwnership：
// 挂载接口的「智能体存在且属于本人」校验。
type skillAgentOwnership struct {
	c     *app.Container
	once  sync.Once
	inner *agents.Service
}

// service 懒解析共享智能体实例（进程内一次）。
func (g *skillAgentOwnership) service() *agents.Service {
	g.once.Do(func() { g.inner = sharedAgentsService(g.c) })
	return g.inner
}

// OwnedByUser 实现 skill.AgentOwnership：转发 agents.Service.OwnedByUser
// （不存在 / 内置 / 非本人一律 false，不区分原因）。
func (g *skillAgentOwnership) OwnedByUser(ctx context.Context, userID, agentID string) (bool, error) {
	return g.service().OwnedByUser(ctx, userID, agentID)
}

// ---- 元数据生成的模型网关（skill.ChatGateway）----

// skillChatGateway 用用户的默认对话渠道与模型做非流式调用（与标题生成同
// 口径：渠道里第一个具备对话能力的模型），用量按渠道的观察者落库。
type skillChatGateway struct {
	prov *providers.Service
}

// Chat 实现 skill.ChatGateway：解析默认对话渠道 → 取第一个对话模型 →
// 非流式调用。没有可用渠道或对话模型时返回业务错误，技能包服务据此走
// 元数据回退（创建不阻断）。
func (g skillChatGateway) Chat(ctx context.Context, userID, system, user string) (string, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapChat)
	if err != nil {
		return "", err
	}
	modelID := firstCapabilityModel(r, providers.CapChat)
	if modelID == "" {
		return "", errs.ErrServiceDirty.WithDetail("渠道下没有具备对话能力的模型")
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return "", errs.ErrInternal.WithDetail("对话模型网关构造失败: " + err.Error())
	}
	reply, _, err := ad.Chat(ctx, []llmtypes.Message{
		{Role: llmtypes.RoleSystem, Content: system},
		{Role: llmtypes.RoleUser, Content: user},
	}, llmtypes.RequestOptions{Model: modelID})
	if err != nil {
		return "", err
	}
	if reply == nil {
		return "", errs.ErrInternal.WithDetail("对话模型没有返回内容")
	}
	return reply.Content, nil
}

// ---- 智能体侧的技能包挂载网关（agents.SkillMountGateway）----

// skillMountGateway 把技能包模块的 service 适配成 agents.SkillMountGateway：
// 对话运行时的挂载读取与删除智能体时的挂载清理。查询与写入都落在技能包
// 模块自己的 repo，agents 不直接碰对方的表。共享技能包实例懒解析：它的
// 归属校验网关又指回共享智能体实例，两边互为依赖。
type skillMountGateway struct {
	c     *app.Container
	once  sync.Once
	inner *skill.Service
}

// service 懒解析共享技能包实例（进程内一次）。
func (g *skillMountGateway) service() *skill.Service {
	g.once.Do(func() { g.inner = sharedSkillService(g.c) })
	return g.inner
}

// MountedSkillRefs 实现 agents.SkillMountGateway：换算成智能体视角的摘要。
func (g *skillMountGateway) MountedSkillRefs(ctx context.Context, userID, agentID string) ([]agents.SkillRef, error) {
	refs, err := g.service().MountedRefs(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	out := make([]agents.SkillRef, 0, len(refs))
	for _, r := range refs {
		triggers := append([]string(nil), r.Triggers...)
		out = append(out, agents.SkillRef{Name: r.Name, Description: r.Description, Triggers: triggers})
	}
	return out, nil
}

// SkillContents 实现 agents.SkillMountGateway：按名称清单取命中正文。
func (g *skillMountGateway) SkillContents(ctx context.Context, userID, agentID string, names []string) ([]agents.SkillContent, error) {
	contents, err := g.service().HitContents(ctx, userID, agentID, names)
	if err != nil {
		return nil, err
	}
	out := make([]agents.SkillContent, 0, len(contents))
	for _, c := range contents {
		out = append(out, agents.SkillContent{Name: c.Name, Content: c.Content})
	}
	return out, nil
}

// SkillContentByName 实现 agents.SkillMountGateway：skill_read 工具按名称读取。
func (g *skillMountGateway) SkillContentByName(ctx context.Context, userID, agentID, name string) (string, bool, error) {
	return g.service().ReadContent(ctx, userID, agentID, name)
}

// UnmountAll 实现 agents.SkillMountGateway：删除智能体时解除全部挂载。
func (g *skillMountGateway) UnmountAll(ctx context.Context, agentID string) (int64, error) {
	return g.service().UnmountAgentAll(ctx, agentID)
}

// ---- 会话侧的技能包网关（chat.SkillGateway）----

// chatSkillGateway 把共享智能体实例的技能包方法适配成 chat.SkillGateway
// （registry/chat.go 的 newChatService 注入）：对话运行时只需要读，写入
// （挂载管理）走技能包模块自己的 HTTP 接口。共享实例无状态，直接转发。
type chatSkillGateway struct {
	c *app.Container
}

// MountedSkills 实现 chat.SkillGateway：返回挂载的启用技能包摘要。
func (g *chatSkillGateway) MountedSkills(ctx context.Context, userID, agentID string) ([]chat.SkillSummary, error) {
	refs, err := sharedAgentsService(g.c).MountedSkills(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	out := make([]chat.SkillSummary, 0, len(refs))
	for _, r := range refs {
		triggers := append([]string(nil), r.Triggers...)
		out = append(out, chat.SkillSummary{Name: r.Name, Description: r.Description, Triggers: triggers})
	}
	return out, nil
}

// SkillContents 实现 chat.SkillGateway：按名称清单取命中正文。
func (g *chatSkillGateway) SkillContents(ctx context.Context, userID, agentID string, names []string) ([]chat.SkillHit, error) {
	contents, err := sharedAgentsService(g.c).SkillContents(ctx, userID, agentID, names)
	if err != nil {
		return nil, err
	}
	out := make([]chat.SkillHit, 0, len(contents))
	for _, c := range contents {
		out = append(out, chat.SkillHit{Name: c.Name, Content: c.Content})
	}
	return out, nil
}

// SkillContentByName 实现 chat.SkillGateway：skill_read 工具按名称读取。
func (g *chatSkillGateway) SkillContentByName(ctx context.Context, userID, agentID, name string) (string, bool, error) {
	return sharedAgentsService(g.c).SkillContentByName(ctx, userID, agentID, name)
}
