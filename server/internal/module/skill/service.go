package skill

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// store 是 service 依赖的数据访问接口（repo 实现，测试里可用假实现替换）。
type store interface {
	CreateSkill(ctx context.Context, s *Skill) error
	GetSkill(ctx context.Context, userID, id string) (*Skill, error)
	// NameExists 同一用户下是否已有同名（大小写不敏感）技能包；
	// excludeID 非空时排除它自己（整份更新改名用）。
	NameExists(ctx context.Context, userID, name string, excludeID string) (bool, error)
	ListSkills(ctx context.Context, userID, q string, page, pageSize int) ([]Skill, int64, error)
	UpdateSkillFields(ctx context.Context, userID, id string, fields map[string]any) error
	// DeleteSkillWithMounts 同一事务里先清挂载再删技能包（原子，不留悬空挂载）。
	DeleteSkillWithMounts(ctx context.Context, userID, id string) error
	CountSkills(ctx context.Context, userID string) (int64, error)
	ReplaceMounts(ctx context.Context, agentID string, skillIDs []string, now time.Time) error
	MountIDsOfAgent(ctx context.Context, agentID string) ([]string, error)
	EnabledMountedSkills(ctx context.Context, userID, agentID string) ([]Skill, error)
	MountedContentsByNames(ctx context.Context, userID, agentID string, names []string) ([]Skill, error)
	UnmountAgent(ctx context.Context, agentID string) (int64, error)
	UnmountSkill(ctx context.Context, skillID string) error
}

// AgentOwnership 是本模块向智能体模块声明的窄接口：挂载接口校验智能体
// 存在且属于当前用户（内置智能体不属于任何人，返回 false）。实现由装配层
// 适配（registry/skill.go），本包不导入智能体模块的类型。
type AgentOwnership interface {
	// OwnedByUser 判断自建智能体存在且属于该用户；不存在、是内置智能体
	// 或不属于该用户一律 false，不区分原因（避免拿 ID 探测他人智能体的
	// 存在性）；基础设施故障返回错误。
	OwnedByUser(ctx context.Context, userID, agentID string) (bool, error)
}

// ChatGateway 是本模块向渠道模块声明的模型窄接口：元数据自动生成用（缺
// 描述或触发词时跑一次单轮补全）。实现按用户解析默认对话渠道与模型（与
// 标题生成同口径），走非流式调用并挂用量记录。实现由装配层适配；
// 为 nil 时跳过生成，直接走回退（创建不因模型不可用而失败）。
type ChatGateway interface {
	// Chat 一次非流式调用，返回模型回复文本。
	Chat(ctx context.Context, userID, system, user string) (string, error)
}

// Service 是技能包模块的业务逻辑：HTTP 层只做协议转换；字段校验、触发词
// 规整、元数据生成与回退、挂载的整体替换语义都在这里收敛。
type Service struct {
	st        store
	agentOwn  AgentOwnership // nil 时挂载接口报「能力未接线」（绝不当作校验通过）
	chat      ChatGateway    // nil 时元数据跳过生成直接回退
	log       zerolog.Logger
	now       func() time.Time
	genParsed func(reply string) (metaDraft, bool) // 测试替换的解析钩子（默认 parseMetaReply）
}

// NewService 构造服务。
func NewService(st store, logger zerolog.Logger) *Service {
	return &Service{
		st:        st,
		log:       logger.With().Str("module", "skill").Logger(),
		now:       time.Now,
		genParsed: parseMetaReply,
	}
}

// withNow 覆盖时钟（测试用）。
func (s *Service) withNow(now func() time.Time) *Service {
	s.now = now
	return s
}

// SetAgentOwnership 注入智能体归属校验的窄接口实现（装配层调用）。
func (s *Service) SetAgentOwnership(g AgentOwnership) { s.agentOwn = g }

// SetChatGateway 注入元数据生成的模型窄接口实现（装配层调用）。
func (s *Service) SetChatGateway(g ChatGateway) { s.chat = g }

// errNotFound 资源不存在（越权与不存在同一响应）：本模块统一走通用 404。
func errNotFound() error { return errs.ErrNotFound }

// mapRowGone 把仓储层的「行不存在」信号映射成通用 404；其余错误按内部
// 错误处理（细节只进日志）。
func mapRowGone(err error) error {
	if err == errRowGone {
		return errNotFound()
	}
	return errs.ErrInternal.WithDetail("技能包读写失败: " + err.Error())
}

// ---- 增删改查 ----

// Create 新建技能包：name 与 content 必填；description / triggers 缺省时由
// 对话模型生成一次（≤10 个触发词 + 一句话描述，提示词只放正文前若干字）。
// 生成失败不阻断创建：回退为「描述取正文首段、触发词为空」，metadata_generated
// 标 false 提示用户自行补全。同一用户下名称唯一（大小写不敏感）。
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (*SkillDTO, error) {
	name, err := validateName(req.Name)
	if err != nil {
		return nil, err
	}
	content, err := validateContent(req.Content)
	if err != nil {
		return nil, err
	}
	// 数量上限先查：已达上限时不再发起模型调用（生成是便利功能，
	// 不能让用户为一次注定失败的创建白付一次模型费用）
	if err := s.checkLimit(ctx, userID); err != nil {
		return nil, err
	}
	// 同名预查（唯一索引兜底并发窗口），重名直接 422
	if dup, err := s.st.NameExists(ctx, userID, name, ""); err != nil {
		return nil, errs.ErrInternal.WithDetail("技能包重名检查失败: " + err.Error())
	} else if dup {
		return nil, ErrNameDup
	}
	// 显式给到的元数据直接采用；没给到的（nil 或空白/空数组）视为缺失，
	// 走自动生成
	desc := ""
	descMissing := true
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
		if utf8.RuneCountInString(desc) > maxDescriptionRunes {
			return nil, ErrInvalidSkill.WithUserMsg("描述不能超过 200 个字")
		}
		descMissing = desc == ""
	}
	triggers := TriggerList{}
	triggersMissing := true
	if req.Triggers != nil {
		triggers, err = normalizeTriggers(req.Triggers)
		if err != nil {
			return nil, err
		}
		triggersMissing = len(triggers) == 0
	}

	// metadata_generated 口径：元数据齐全（无需生成）或生成调用本身成功
	// （解析出描述或触发词，哪怕模型决定触发词为空）都算 true；只有生成
	// 失败走了「首段回退」才是 false——false 的语义是「请用户补全」
	metadataOK := !descMissing && !triggersMissing
	if descMissing || triggersMissing {
		if s.chat != nil {
			gdesc, gtriggers, ok := s.generateMetadata(ctx, userID, content)
			if ok {
				if descMissing && gdesc != "" {
					desc = gdesc
					descMissing = false
				}
				if triggersMissing {
					triggers = gtriggers
					triggersMissing = false
				}
				metadataOK = true
			}
		}
		if !metadataOK {
			// 生成失败（未接线、调用失败、回复解析失败）：走回退并标 false
			if descMissing {
				desc = firstParagraph(content, maxDescriptionRunes)
			}
			if triggersMissing {
				triggers = TriggerList{}
			}
			metadataOK = false
		}
	}
	now := s.now().UTC()
	sk := &Skill{
		ID:                newID(),
		UserID:            userID,
		Name:              name,
		Description:       desc,
		Content:           content,
		Triggers:          triggers,
		Enabled:           true,
		MetadataGenerated: metadataOK,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := s.st.CreateSkill(ctx, sk); err != nil {
		// 并发窗口撞唯一索引：按重名的业务错误响应（与预查同一口径）
		if err == errNameDup {
			return nil, ErrNameDup
		}
		return nil, errs.ErrInternal.WithDetail("技能包写入失败: " + err.Error())
	}
	return toDTO(sk), nil
}

// List 技能包分页列表：updated_at 倒序；q 按名称与描述模糊匹配，可选过滤。
func (s *Service) List(ctx context.Context, userID string, f ListFilter, page, pageSize int) ([]*SkillDTO, int64, error) {
	q := strings.TrimSpace(f.Q)
	if utf8.RuneCountInString(q) > maxQueryRunes {
		return nil, 0, ErrInvalidSkill.WithUserMsg("q 不能超过 100 个字")
	}
	rows, total, err := s.st.ListSkills(ctx, userID, q, page, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("技能包列表查询失败: " + err.Error())
	}
	out := make([]*SkillDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toDTO(&rows[i]))
	}
	return out, total, nil
}

// Get 取本人技能包；别人的或不存在的一律 404。
func (s *Service) Get(ctx context.Context, userID, id string) (*SkillDTO, error) {
	if !isUUID(id) {
		return nil, errNotFound()
	}
	sk, err := s.st.GetSkill(ctx, userID, id)
	if err != nil {
		return nil, mapRowGone(err)
	}
	return toDTO(sk), nil
}

// Update 整份更新（PUT 语义）：name 与 content 必填；description /
// triggers / enabled 未出现时保持原值。description 与 triggers 同时出现
// 视为用户补全了元数据，metadata_generated 回到 true；改名撞重名 422。
func (s *Service) Update(ctx context.Context, userID, id string, req UpdateRequest) (*SkillDTO, error) {
	if !isUUID(id) {
		return nil, errNotFound()
	}
	name, err := validateName(req.Name)
	if err != nil {
		return nil, err
	}
	content, err := validateContent(req.Content)
	if err != nil {
		return nil, err
	}
	if _, err := s.st.GetSkill(ctx, userID, id); err != nil {
		return nil, mapRowGone(err)
	}
	// 改名后与本人其他技能包重名 → 422（唯一索引兜底并发窗口）
	if dup, err := s.st.NameExists(ctx, userID, name, id); err != nil {
		return nil, errs.ErrInternal.WithDetail("技能包重名检查失败: " + err.Error())
	} else if dup {
		return nil, ErrNameDup
	}
	fields := map[string]any{"name": name, "content": content, "updated_at": s.now().UTC()}
	if req.Description != nil {
		desc := strings.TrimSpace(*req.Description)
		if utf8.RuneCountInString(desc) > maxDescriptionRunes {
			return nil, ErrInvalidSkill.WithUserMsg("描述不能超过 200 个字")
		}
		fields["description"] = desc
	}
	if req.Triggers != nil {
		triggers, err := normalizeTriggers(*req.Triggers)
		if err != nil {
			return nil, err
		}
		fields["triggers"] = triggers
	}
	if req.Enabled != nil {
		fields["enabled"] = *req.Enabled
	}
	// 用户同时补全了描述与触发词：元数据不再缺，回到「已生成」口径
	if req.Description != nil && req.Triggers != nil {
		fields["metadata_generated"] = true
	}
	if err := s.st.UpdateSkillFields(ctx, userID, id, fields); err != nil {
		if err == errNameDup {
			return nil, ErrNameDup
		}
		return nil, mapRowGone(err)
	}
	return s.Get(ctx, userID, id)
}

// Delete 删除本人的一条技能包：挂载清理与技能包删除在同一事务里
// （先清挂载再删技能包），第二步失败整体回滚，不留悬空挂载。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	if !isUUID(id) {
		return errNotFound()
	}
	if err := s.st.DeleteSkillWithMounts(ctx, userID, id); err != nil {
		return mapRowGone(err)
	}
	return nil
}

// ---- 挂载（GET / PUT /agents/{agentId}/skills）----

// MountIDs 查看智能体的挂载清单（按挂载顺序）。智能体不存在、是内置
// 智能体或不属于当前用户一律 404（不泄露存在性）。
func (s *Service) MountIDs(ctx context.Context, userID, agentID string) ([]string, error) {
	if !isUUID(agentID) {
		return nil, errNotFound()
	}
	if err := s.mustOwnAgent(ctx, userID, agentID); err != nil {
		return nil, err
	}
	ids, err := s.st.MountIDsOfAgent(ctx, agentID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("挂载清单查询失败: " + err.Error())
	}
	return ids, nil
}

// PutMounts 整体替换智能体的挂载清单：去重保序、上限 20 个；每个技能包
// 必须属于本人且未停用。清单里任一 ID 不存在 / 不属于本人 → 整单 404、
// 原清单保持不变（整体替换语义：要么全部成功要么不变）；停用的 → 整单
// 422/15103（响应文案带技能包名）。返回替换后的清单（按挂载顺序）。
func (s *Service) PutMounts(ctx context.Context, userID, agentID string, skillIDs []string) ([]string, error) {
	if !isUUID(agentID) {
		return nil, errNotFound()
	}
	if err := s.mustOwnAgent(ctx, userID, agentID); err != nil {
		return nil, err
	}
	// 去重保序：重复的 ID 只保留第一次出现
	seen := make(map[string]struct{}, len(skillIDs))
	ordered := make([]string, 0, len(skillIDs))
	for _, id := range skillIDs {
		if !isUUID(id) {
			// 不合法的 ID 与「不存在的技能包」同一响应，不泄露存在性
			return nil, errNotFound()
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ordered = append(ordered, id)
	}
	if len(ordered) > maxMountPerAgent {
		return nil, ErrMountLimit
	}
	for _, id := range ordered {
		sk, err := s.st.GetSkill(ctx, userID, id)
		if err != nil {
			return nil, mapRowGone(err)
		}
		if !sk.Enabled {
			return nil, ErrMountDisabled.WithUserMsg("技能包「" + sk.Name + "」已停用，请先启用后再挂载").
				WithDetail("技能包 " + sk.Name + " 已停用")
		}
	}
	if err := s.st.ReplaceMounts(ctx, agentID, ordered, s.now().UTC()); err != nil {
		return nil, errs.ErrInternal.WithDetail("挂载清单写入失败: " + err.Error())
	}
	return ordered, nil
}

// mustOwnAgent 校验智能体归属：能力未接线时报内部错误（绝不当作通过），
// 不存在 / 内置 / 非本人返回 404。
func (s *Service) mustOwnAgent(ctx context.Context, userID, agentID string) error {
	if s.agentOwn == nil {
		return errs.ErrInternal.WithDetail("AgentOwnership 能力接口未注入")
	}
	owned, err := s.agentOwn.OwnedByUser(ctx, userID, agentID)
	if err != nil {
		return errs.ErrInternal.WithDetail("校验智能体归属失败: " + err.Error())
	}
	if !owned {
		return errNotFound()
	}
	return nil
}

// ---- 对话运行时的窄接口（registry 适配给 agents 模块与 chat 模块）----

// MountedRefs 返回智能体挂载的启用技能包摘要（按挂载顺序）：会话模块组装
// 系统提示词的紧凑索引用，不含正文。userID 一并下发到查询（纵深防御：
// 挂载读取永远限定在本人技能包内）。
func (s *Service) MountedRefs(ctx context.Context, userID, agentID string) ([]SkillRef, error) {
	rows, err := s.st.EnabledMountedSkills(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	out := make([]SkillRef, 0, len(rows))
	for i := range rows {
		triggers := []string(rows[i].Triggers)
		out = append(out, SkillRef{
			Name:        rows[i].Name,
			Description: rows[i].Description,
			Triggers:    triggers,
		})
	}
	return out, nil
}

// HitContents 按名称清单取智能体挂载且启用的技能包正文（触发词命中注入
// 用）：按入参顺序返回，取不到的（未挂载 / 已停用 / 已删除）跳过。
// userID 一并下发到查询（纵深防御）。
func (s *Service) HitContents(ctx context.Context, userID, agentID string, names []string) ([]SkillContent, error) {
	rows, err := s.st.MountedContentsByNames(ctx, userID, agentID, names)
	if err != nil {
		return nil, err
	}
	// 同一用户下名称唯一（uq_skills_user_name），map 不会覆盖；这里仍按
	// 「先到先得」写入，命中注入的顺序与触发词匹配结果（挂载顺序）一致
	byLower := make(map[string]SkillContent, len(rows))
	for i := range rows {
		key := strings.ToLower(rows[i].Name)
		if _, dup := byLower[key]; dup {
			continue // 防御：库里有历史重名时取挂载顺序第一个
		}
		byLower[key] = SkillContent{Name: rows[i].Name, Content: rows[i].Content}
	}
	out := make([]SkillContent, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, n := range names {
		key := strings.ToLower(strings.TrimSpace(n))
		if c, ok := byLower[key]; ok {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, c)
		}
	}
	return out, nil
}

// ReadContent 按名称读取智能体挂载且启用的技能包正文（skill_read 工具用）：
// 找不到返回 ok=false，由调用方决定给模型的说明。
func (s *Service) ReadContent(ctx context.Context, userID, agentID, name string) (string, bool, error) {
	contents, err := s.HitContents(ctx, userID, agentID, []string{name})
	if err != nil {
		return "", false, err
	}
	if len(contents) == 0 {
		return "", false, nil
	}
	return contents[0].Content, true, nil
}

// UnmountAgentAll 解除某智能体的全部挂载（删除智能体时的关联清理，
// 装配层经 agents 模块的窄接口调用），返回解除的挂载行数。
func (s *Service) UnmountAgentAll(ctx context.Context, agentID string) (int64, error) {
	return s.st.UnmountAgent(ctx, agentID)
}

// ---- 内部辅助 ----

// checkLimit 检查每用户 200 个的数量上限。
func (s *Service) checkLimit(ctx context.Context, userID string) error {
	count, err := s.st.CountSkills(ctx, userID)
	if err != nil {
		return errs.ErrInternal.WithDetail("技能包计数失败: " + err.Error())
	}
	if count >= maxSkillsPerUser {
		return ErrSkillLimit
	}
	return nil
}

// validateName 去首尾空白后校验名称（非空、不超长）。
func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ErrInvalidSkill.WithUserMsg("名称不能为空")
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return "", ErrInvalidSkill.WithUserMsg("名称不能超过 60 个字")
	}
	return name, nil
}

// validateContent 去首尾空白后校验正文（非空、不超长）。Markdown 纯文本
// 原样存储，不做格式校验。
func validateContent(content string) (string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", ErrInvalidSkill.WithUserMsg("正文不能为空")
	}
	if utf8.RuneCountInString(content) > maxContentRunes {
		return "", ErrInvalidSkill.WithUserMsg("正文不能超过 20000 个字")
	}
	return content, nil
}

// hasCJKWord 判断词里是否含中日韩字符（汉字、假名、谚文）：这类触发词
// 按子串匹配（中文没有词边界），拉丁触发词按词边界匹配——匹配规则见
// chat 模块 matchSkillTriggers，两边的「是否 CJK」判定必须同口径。
func hasCJKWord(word string) bool {
	for _, r := range word {
		switch {
		case r >= 0x2E80 && r <= 0x2EFF: // 部首扩展
			return true
		case r >= 0x3000 && r <= 0x30FF: // 标点、平假名、片假名
			return true
		case r >= 0x3130 && r <= 0x318F: // 谚文兼容字母
			return true
		case r >= 0x3400 && r <= 0x4DBF: // 汉字扩展 A
			return true
		case r >= 0x4E00 && r <= 0x9FFF: // 汉字
			return true
		case r >= 0xAC00 && r <= 0xD7AF: // 谚文音节
			return true
		case r >= 0xF900 && r <= 0xFAFF: // 汉字兼容
			return true
		}
	}
	return false
}

// validTriggerWord 校验单个触发词的下限：空白不行；含中日韩字符的至少
// 2 个字（「我」这种单字几乎每轮都命中）；纯英文 / 数字的至少 3 个字母或
// 数字——按 Unicode 字母与数字计数（全角拉丁、西里尔、希腊都算），emoji
// 与标点符号不计（「ＡＢＣ」有效、「🚀🚀🚀」无效）。「ai」这类短词会命中
// email、said 里的子串所以拒绝。超长与个数上限由调用方检查。
func validTriggerWord(t string) bool {
	n := utf8.RuneCountInString(t)
	if n == 0 {
		return false
	}
	if hasCJKWord(t) {
		return n >= 2
	}
	letters := 0
	for _, r := range t {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			letters++
		}
	}
	return letters >= 3
}

// normalizeTriggers 校验并归一触发词（用户输入，严格模式）：去首尾空白、
// 去重（大小写不敏感——触发词匹配本身不区分大小写，重复的变体没有意义）、
// 逐项限长限个数、下限（中文 ≥2 字、拉丁 ≥3 字母）不满足报 422。
func normalizeTriggers(in []string) (TriggerList, error) {
	if len(in) > maxTriggers {
		return nil, ErrInvalidSkill.WithUserMsg("触发词最多 20 个")
	}
	seen := make(map[string]struct{}, len(in))
	out := make(TriggerList, 0, len(in))
	for _, t := range in {
		t = strings.TrimSpace(t)
		n := utf8.RuneCountInString(t)
		if n == 0 {
			return nil, ErrInvalidSkill.WithUserMsg("触发词不能是空白")
		}
		if n > maxTriggerRunes {
			return nil, ErrInvalidSkill.WithUserMsg("单个触发词不能超过 30 个字")
		}
		if !validTriggerWord(t) {
			return nil, ErrInvalidSkill.WithUserMsg("触发词太短：含中文的至少 2 个字；纯英文 / 数字的至少 3 个字母或数字（太短会大量误命中）")
		}
		key := strings.ToLower(t)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

// firstParagraph 取正文首个非空段落并折成单行、截到 limit 字（元数据
// 回退用：描述是一句话，多行正文折成一行才进得了索引行）。
func firstParagraph(content string, limit int) string {
	for _, para := range strings.Split(content, "\n") {
		line := strings.TrimSpace(para)
		// Markdown 标题行当描述会变成「# 家里路由器…」的形状，剥掉井号
		line = strings.TrimLeft(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		return truncateRunes(line, limit)
	}
	return ""
}

// truncateRunes 按字符数截断字符串（中文按一个字符算）。
func truncateRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}

// metaDraft 是元数据生成的一次解析结果。
type metaDraft struct {
	description string
	triggers    []string
}

// metaSystemPrompt 是元数据生成的系统提示词：只约定输出形状，正文放在
// 用户消息里（提示词里只有技能包内容，不带任何密钥）。
const metaSystemPrompt = "你在为一份用户编写的技能包说明生成元数据。技能包正文在用户消息里。" +
	"请输出一个 JSON 对象（不要输出其他文字、不要用代码块包裹），含两个字段：" +
	"\"description\"：一句话描述这份说明讲什么（不超过 60 个字，中文）；" +
	"\"triggers\"：最多 10 个触发词的数组，每个不超过 20 个字，是用户提问里" +
	"容易出现、能代表这份说明主题的词或短语（中文为主，可为英文单词，" +
	"含中文的至少 2 个字，纯英文至少 3 个字母）。"

// metaContentMaxRunes 是送给模型的正文截断上限（按字符计）：正文上限
// 20000 字，全量发送一次创建要多付数倍 token；前几千字足够模型概括主题
// 与挑触发词，元数据是便利功能不值得全额成本。
const metaContentMaxRunes = 6000

// generateMetadata 用对话模型为正文生成一次元数据（≤10 个触发词 + 一句话
// 描述）。解析失败、字段不合法都按失败处理，由调用方走回退——生成只是
// 便利功能，不能阻断创建。
func (s *Service) generateMetadata(ctx context.Context, userID, content string) (string, []string, bool) {
	reply, err := s.chat.Chat(ctx, userID, metaSystemPrompt, truncateRunes(content, metaContentMaxRunes))
	if err != nil {
		s.log.Warn().Err(err).Str("detail", errs.From(err).Detail()).
			Str("user_id", userID).Msg("技能包元数据生成失败，创建走回退")
		return "", nil, false
	}
	draft, ok := s.genParsed(reply)
	if !ok {
		s.log.Warn().Str("user_id", userID).Msg("技能包元数据回复解析失败，创建走回退")
		return "", nil, false
	}
	if utf8.RuneCountInString(draft.description) > maxDescriptionRunes {
		draft.description = truncateRunes(draft.description, maxDescriptionRunes)
	}
	// 模型给的清单不直接信任：按宽松口径规整（去空白、去重、限长、限量），
	// 不满足下限（单字中文、两字母英文）的直接丢弃而不是报错——生成是
	// 便利功能，坏词丢掉就好，不能让它阻断创建
	triggers := filterTriggers(draft.triggers)
	if len(triggers) > maxGenTriggers {
		triggers = triggers[:maxGenTriggers]
	}
	return draft.description, []string(triggers), true
}

// filterTriggers 是 normalizeTriggers 的宽松版（模型输出用）：同样去空白、
// 去重、限长限个数、按下限过滤，但不报错——不合规的词直接丢弃。
func filterTriggers(in []string) TriggerList {
	seen := make(map[string]struct{}, len(in))
	out := make(TriggerList, 0, len(in))
	for _, t := range in {
		t = strings.TrimSpace(t)
		if !validTriggerWord(t) || utf8.RuneCountInString(t) > maxTriggerRunes {
			continue
		}
		key := strings.ToLower(t)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
		if len(out) >= maxTriggers {
			break
		}
	}
	return out
}

// maxGenTriggers 是自动生成触发词的个数上限（模型侧约定 10 个，比用户
// 手填的 20 个紧——生成的词只是提示，多了会把索引撑大）。
const maxGenTriggers = 10

// parseMetaReply 解析模型回复里的 JSON 元数据：容忍代码围栏与前后缀，
// 抓第一段完整 JSON 对象解析；形状不对（缺字段、类型不对）按失败处理。
func parseMetaReply(reply string) (metaDraft, bool) {
	start := strings.IndexByte(reply, '{')
	if start < 0 {
		return metaDraft{}, false
	}
	end := strings.LastIndexByte(reply, '}')
	if end <= start {
		return metaDraft{}, false
	}
	var raw struct {
		Description *string   `json:"description"`
		Triggers    *[]string `json:"triggers"`
	}
	if err := json.Unmarshal([]byte(reply[start:end+1]), &raw); err != nil {
		return metaDraft{}, false
	}
	if raw.Description == nil || raw.Triggers == nil {
		return metaDraft{}, false
	}
	desc := strings.TrimSpace(*raw.Description)
	if desc == "" {
		return metaDraft{}, false
	}
	return metaDraft{description: desc, triggers: *raw.Triggers}, true
}
