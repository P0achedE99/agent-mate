package skill

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ---- 假仓储 ----

// fakeStore 是 store 的内存实现：按用户隔离技能包，挂载清单按智能体记录。
type fakeStore struct {
	skills map[string]*Skill // id → 技能包
	mounts map[string][]AgentMount
	seq    int
}

func newFakeStore() *fakeStore {
	return &fakeStore{skills: map[string]*Skill{}, mounts: map[string][]AgentMount{}}
}

func (f *fakeStore) CreateSkill(_ context.Context, s *Skill) error {
	// 模拟 uq_skills_user_name：同一用户下重名（大小写不敏感）→ 23505
	for _, other := range f.skills {
		if other.UserID == s.UserID && strings.EqualFold(other.Name, s.Name) {
			return errNameDup
		}
	}
	cp := *s
	f.skills[s.ID] = &cp
	return nil
}

func (f *fakeStore) GetSkill(_ context.Context, userID, id string) (*Skill, error) {
	s, ok := f.skills[id]
	if !ok || s.UserID != userID {
		return nil, errRowGone
	}
	cp := *s
	return &cp, nil
}

func (f *fakeStore) ListSkills(_ context.Context, userID, q string, page, pageSize int) ([]Skill, int64, error) {
	var all []Skill
	for _, s := range f.skills {
		if s.UserID != userID {
			continue
		}
		if q != "" && !strings.Contains(s.Name, q) && !strings.Contains(s.Description, q) {
			continue
		}
		all = append(all, *s)
	}
	// 与真实 repo 同口径的稳定排序（updated_at DESC, id DESC）：map 迭代
	// 顺序随机，断言按下标取条目的用例会被顺序打乱
	sort.Slice(all, func(i, j int) bool {
		if !all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
			return all[i].UpdatedAt.After(all[j].UpdatedAt)
		}
		return all[i].ID > all[j].ID
	})
	if len(all) == 0 {
		return nil, 0, nil
	}
	lo := (page - 1) * pageSize
	if lo > len(all) {
		lo = len(all)
	}
	hi := lo + pageSize
	if hi > len(all) {
		hi = len(all)
	}
	return all[lo:hi], int64(len(all)), nil
}

func (f *fakeStore) UpdateSkillFields(_ context.Context, userID, id string, fields map[string]any) error {
	s, ok := f.skills[id]
	if !ok || s.UserID != userID {
		return errRowGone
	}
	// 模拟唯一索引：改名撞本人其他技能包的重名（大小写不敏感）→ 23505
	if v, ok := fields["name"].(string); ok && strings.EqualFold(v, s.Name) == false {
		for _, other := range f.skills {
			if other.ID != id && other.UserID == userID && strings.EqualFold(other.Name, v) {
				return errNameDup
			}
		}
		s.Name = v
	}
	if v, ok := fields["content"].(string); ok {
		s.Content = v
	}
	if v, ok := fields["description"].(string); ok {
		s.Description = v
	}
	if v, ok := fields["triggers"].(TriggerList); ok {
		s.Triggers = v
	}
	if v, ok := fields["enabled"].(bool); ok {
		s.Enabled = v
	}
	if v, ok := fields["metadata_generated"].(bool); ok {
		s.MetadataGenerated = v
	}
	if v, ok := fields["updated_at"].(time.Time); ok {
		s.UpdatedAt = v
	}
	return nil
}

func (f *fakeStore) NameExists(_ context.Context, userID, name, excludeID string) (bool, error) {
	for _, s := range f.skills {
		if s.UserID == userID && s.ID != excludeID && strings.EqualFold(s.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) DeleteSkillWithMounts(_ context.Context, userID, id string) error {
	s, ok := f.skills[id]
	if !ok || s.UserID != userID {
		// 事务语义：技能包不存在 → 回滚，挂载保持原样
		return errRowGone
	}
	// 模拟事务：先记挂载，删技能包行失败则恢复（假实现里不会失败）
	delete(f.skills, id)
	f.mounts = removeMountsFor(f.mounts, id)
	return nil
}

// removeMountsFor 从所有智能体的挂载清单里移除指定技能包（模拟同事务清理）。
func removeMountsFor(mounts map[string][]AgentMount, skillID string) map[string][]AgentMount {
	out := make(map[string][]AgentMount, len(mounts))
	for agentID, rows := range mounts {
		kept := make([]AgentMount, 0, len(rows))
		for _, m := range rows {
			if m.SkillID != skillID {
				kept = append(kept, m)
			}
		}
		out[agentID] = kept
	}
	return out
}

func (f *fakeStore) CountSkills(_ context.Context, userID string) (int64, error) {
	var n int64
	for _, s := range f.skills {
		if s.UserID == userID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ReplaceMounts(_ context.Context, agentID string, skillIDs []string, now time.Time) error {
	rows := make([]AgentMount, 0, len(skillIDs))
	for i, id := range skillIDs {
		rows = append(rows, AgentMount{AgentID: agentID, SkillID: id, Position: i, MountedAt: now})
	}
	f.mounts[agentID] = rows
	return nil
}

func (f *fakeStore) MountIDsOfAgent(_ context.Context, agentID string) ([]string, error) {
	rows := f.mounts[agentID]
	out := make([]string, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.SkillID)
	}
	return out, nil
}

func (f *fakeStore) EnabledMountedSkills(_ context.Context, userID, agentID string) ([]Skill, error) {
	var out []Skill
	for _, m := range f.mounts[agentID] {
		s, ok := f.skills[m.SkillID]
		if !ok || !s.Enabled || s.UserID != userID {
			continue
		}
		out = append(out, *s)
	}
	return out, nil
}

func (f *fakeStore) MountedContentsByNames(_ context.Context, userID, agentID string, names []string) ([]Skill, error) {
	lowered := map[string]bool{}
	for _, n := range names {
		lowered[strings.ToLower(strings.TrimSpace(n))] = true
	}
	var out []Skill
	for _, m := range f.mounts[agentID] {
		s, ok := f.skills[m.SkillID]
		if !ok || !s.Enabled || s.UserID != userID || !lowered[strings.ToLower(s.Name)] {
			continue
		}
		out = append(out, *s)
	}
	return out, nil
}

func (f *fakeStore) UnmountAgent(_ context.Context, agentID string) (int64, error) {
	n := int64(len(f.mounts[agentID]))
	delete(f.mounts, agentID)
	return n, nil
}

func (f *fakeStore) UnmountSkill(_ context.Context, skillID string) error {
	for agentID, rows := range f.mounts {
		kept := rows[:0]
		for _, m := range rows {
			if m.SkillID != skillID {
				kept = append(kept, m)
			}
		}
		f.mounts[agentID] = kept
	}
	return nil
}

func (f *fakeStore) ListForExport(_ context.Context, userID string) ([]Skill, error) {
	var out []Skill
	for _, s := range f.skills {
		if s.UserID == userID {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (f *fakeStore) MountsForExport(_ context.Context, userID string) ([]AgentMount, error) {
	var out []AgentMount
	for _, rows := range f.mounts {
		for _, m := range rows {
			if s, ok := f.skills[m.SkillID]; ok && s.UserID == userID {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func (f *fakeStore) DeleteAllByUser(_ context.Context, userID string) (int64, error) {
	deleted := int64(0)
	for id, s := range f.skills {
		if s.UserID == userID {
			delete(f.skills, id)
			deleted++
		}
	}
	for agentID := range f.mounts {
		delete(f.mounts, agentID)
	}
	return deleted, nil
}

// ---- 假网关 ----

// fakeOwnership 是 AgentOwnership 的假实现：只有 agentOwned 属于 testUserID。
type fakeOwnership struct {
	owned map[string]string // agentID → userID
	err   error
}

func (f *fakeOwnership) OwnedByUser(_ context.Context, userID, agentID string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.owned[agentID] == userID, nil
}

// fakeChat 是 ChatGateway 的假实现：可编程回复与失败。
type fakeChat struct {
	reply       string
	err         error
	calls       int
	lastContent string
}

func (f *fakeChat) Chat(_ context.Context, _, system, user string) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	// 记下最近一次收到的正文（断言「送给模型的正文已截断」用）
	f.lastContent = user
	return f.reply, nil
}

const (
	testUserID  = "00000000-0000-7000-8000-000000000001"
	testOtherID = "00000000-0000-7000-8000-000000000002"
	testAgentID = "00000000-0000-7000-8000-000000000003"
)

func newTestService(st *fakeStore, own AgentOwnership, chat ChatGateway) *Service {
	svc := NewService(st, zerolog.Nop())
	svc.SetAgentOwnership(own)
	if chat != nil {
		svc.SetChatGateway(chat)
	}
	return svc
}

// ---- CRUD 与归属 ----

func TestSkillCRUDAndOwnership(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakeOwnership{owned: map[string]string{testAgentID: testUserID}}, nil)
	ctx := context.Background()

	// 创建（元数据全给齐：无需生成，metadata_generated=true）
	desc := "家里路由器的配置步骤"
	dto, err := svc.Create(ctx, testUserID, CreateRequest{
		Name:        "路由器配置",
		Content:     "第一步：重启路由器。\n\n第二步：长按 reset。",
		Description: &desc,
		Triggers:    []string{"路由器", "wifi 密码"},
	})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if !dto.MetadataGenerated || dto.Enabled != true {
		t.Fatalf("元数据齐全时 metadata_generated 应为 true、默认启用: %+v", dto)
	}
	if len(dto.Triggers) != 2 {
		t.Fatalf("触发词不对: %+v", dto.Triggers)
	}

	// 详情
	got, err := svc.Get(ctx, testUserID, dto.ID)
	if err != nil || got.Name != "路由器配置" {
		t.Fatalf("查询失败: %v", err)
	}

	// 别人的一律 404（存在性不泄露）
	if _, err := svc.Get(ctx, testOtherID, dto.ID); errs.From(err).Code != 10004 {
		t.Fatalf("他人技能包应 404，得到 %v", err)
	}
	if _, err := svc.Get(ctx, testUserID, "not-a-uuid"); errs.From(err).Code != 10004 {
		t.Fatalf("非法 ID 应 404，得到 %v", err)
	}

	// 整份更新：name/content 必填，description/triggers/enabled 未给保持原值
	enabled := true
	up, err := svc.Update(ctx, testUserID, dto.ID, UpdateRequest{Name: "路由器配置（新）", Content: "全部重写", Enabled: &enabled})
	if err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if up.Content != "全部重写" || up.Description != "家里路由器的配置步骤" || len(up.Triggers) != 2 {
		t.Fatalf("整份更新不应清空未给字段: %+v", up)
	}

	// 列表与过滤
	list, total, err := svc.List(ctx, testUserID, ListFilter{Q: "新"}, 1, 10)
	if err != nil || total != 1 || list[0].Name != "路由器配置（新）" {
		t.Fatalf("列表不对: total=%d err=%v", total, err)
	}

	// 删除并清理挂载
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{dto.ID}); err != nil {
		t.Fatalf("挂载失败: %v", err)
	}
	if err := svc.Delete(ctx, testUserID, dto.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	ids, err := svc.MountIDs(ctx, testUserID, testAgentID)
	if err != nil || len(ids) != 0 {
		t.Fatalf("删除技能包应清理挂载: ids=%v err=%v", ids, err)
	}
}

func TestSkillValidation(t *testing.T) {
	svc := newTestService(newFakeStore(), &fakeOwnership{}, nil)
	ctx := context.Background()

	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "  ", Content: "正文"}); errs.From(err).Code != 15100 {
		t.Fatalf("空名称应 422/15100，得到 %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: " "}); errs.From(err).Code != 15100 {
		t.Fatalf("空正文应 422/15100，得到 %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: strings.Repeat("长", 61), Content: "正文"}); errs.From(err).Code != 15100 {
		t.Fatalf("超长名称应 422，得到 %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: strings.Repeat("长", 20001)}); errs.From(err).Code != 15100 {
		t.Fatalf("超长正文应 422，得到 %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: "正文", Triggers: []string{" ", ""}}); errs.From(err).Code != 15100 {
		t.Fatalf("空白触发词应 422，得到 %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: "正文", Triggers: []string{strings.Repeat("词", 31)}}); errs.From(err).Code != 15100 {
		t.Fatalf("超长触发词应 422，得到 %v", err)
	}
	// 触发词超 20 个
	many := make([]string, 21)
	for i := range many {
		many[i] = "词" + string(rune('a'+i))
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: "正文", Triggers: many}); errs.From(err).Code != 15100 {
		t.Fatalf("触发词超 20 个应 422，得到 %v", err)
	}
	// 下限：单字中文与两字母英文都会大量误命中，一律 422
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: "正文", Triggers: []string{"我"}}); errs.From(err).Code != 15100 {
		t.Fatalf("单字中文触发词应 422，得到 %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: "正文", Triggers: []string{"ai"}}); errs.From(err).Code != 15100 {
		t.Fatalf("两字母英文触发词应 422，得到 %v", err)
	}
	// Unicode 口径：全角拉丁、西里尔字母按字母计数（3 个放行）；emoji 不计
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名六", Content: "正文", Triggers: []string{"ＡＢＣ"}}); err != nil {
		t.Fatalf("全角拉丁三个字母应放行: %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名七", Content: "正文", Triggers: []string{"абс"}}); err != nil {
		t.Fatalf("西里尔三个字母应放行: %v", err)
	}
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名五", Content: "正文", Triggers: []string{"🚀🚀🚀"}}); err == nil || errs.From(err).Code != 15100 {
		t.Fatalf("emoji 不计字母，应 422，得到 %v", err)
	}
	// 下限之上放行：两字中文、三字母英文
	ok1, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: "正文", Triggers: []string{"路由"}})
	if err != nil || len(ok1.Triggers) != 1 {
		t.Fatalf("两字中文触发词应放行: %+v err=%v", ok1, err)
	}
	ok2, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名二", Content: "正文", Triggers: []string{"wifi"}})
	if err != nil || len(ok2.Triggers) != 1 {
		t.Fatalf("四字母英文触发词应放行: %+v err=%v", ok2, err)
	}
}

// ---- 同名唯一（同一用户下大小写不敏感）----

func TestSkillNameUniquePerUser(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakeOwnership{}, nil)
	ctx := context.Background()

	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "Router Setup", Content: "正文"}); err != nil {
		t.Fatalf("首次创建失败: %v", err)
	}
	// 同名 → 422/15104
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "Router Setup", Content: "正文"}); errs.From(err).Code != 15104 {
		t.Fatalf("同名创建应 422/15104，得到 %v", err)
	}
	// 大小写不同的同名 → 422/15104
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "router setup", Content: "正文"}); errs.From(err).Code != 15104 {
		t.Fatalf("大小写不同的同名应 422/15104，得到 %v", err)
	}
	// 别人的同名不受影响
	if _, err := svc.Create(ctx, testOtherID, CreateRequest{Name: "Router Setup", Content: "正文"}); err != nil {
		t.Fatalf("他人的同名技能包应放行: %v", err)
	}
	// 改名撞重名 → 422/15104（按名字定位条目，不依赖列表顺序）
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "另一个名字", Content: "正文"}); err != nil {
		t.Fatal(err)
	}
	list, _, err := svc.List(ctx, testUserID, ListFilter{}, 1, 10)
	if err != nil || len(list) < 2 {
		t.Fatalf("列表失败: %v", err)
	}
	var mover string
	for _, s := range list {
		if s.Name == "另一个名字" {
			mover = s.ID
		}
	}
	if mover == "" {
		t.Fatalf("列表里应能找到「另一个名字」: %+v", list)
	}
	if _, err := svc.Update(ctx, testUserID, mover, UpdateRequest{Name: "ROUTER SETUP", Content: "正文"}); err == nil || errs.From(err).Code != 15104 {
		t.Fatalf("改名撞重名应 422/15104，得到 %v", err)
	}
	// 改成不重名的名字放行
	if _, err := svc.Update(ctx, testUserID, mover, UpdateRequest{Name: "唯一名字", Content: "正文"}); err != nil {
		t.Fatalf("改名应放行: %v", err)
	}
}

// ---- 元数据语义：补全回 true、生成成功但触发词为空不标 false ----

func TestSkillMetadataSemantics(t *testing.T) {
	st := newFakeStore()
	// 模型解析成功但触发词给空数组：生成调用成功 → metadata_generated=true
	fc := &fakeChat{reply: `{"description": "关于路由器的说明", "triggers": []}`}
	svc := newTestService(st, &fakeOwnership{}, fc)
	ctx := context.Background()
	dto, err := svc.Create(ctx, testUserID, CreateRequest{Name: "路由器", Content: "重启即可。"})
	if err != nil {
		t.Fatal(err)
	}
	if !dto.MetadataGenerated || len(dto.Triggers) != 0 || dto.Description != "关于路由器的说明" {
		t.Fatalf("生成成功但触发词为空应标 true: %+v", dto)
	}

	// 用户整份更新同时提供 description 与 triggers → 回到 true
	desc := "用户补全的描述"
	up, err := svc.Update(ctx, testUserID, dto.ID, UpdateRequest{
		Name: "路由器", Content: "重启即可。", Description: &desc, Triggers: &[]string{"路由器"},
	})
	if err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if !up.MetadataGenerated || up.Description != desc || len(up.Triggers) != 1 {
		t.Fatalf("用户补全后 metadata_generated 应为 true: %+v", up)
	}

	// 只改正文不动元数据：保持原值（仍为 true）
	up2, err := svc.Update(ctx, testUserID, dto.ID, UpdateRequest{Name: "路由器", Content: "新正文"})
	if err != nil || !up2.MetadataGenerated {
		t.Fatalf("未提供元数据时应保持原值: %+v err=%v", up2, err)
	}
}

// ---- 元数据生成送模型的正文有截断 ----

func TestSkillMetadataContentTruncated(t *testing.T) {
	st := newFakeStore()
	fc := &fakeChat{reply: `{"description": "d", "triggers": []}`}
	svc := newTestService(st, &fakeOwnership{}, fc)
	ctx := context.Background()
	long := strings.Repeat("长", 20000)
	if _, err := svc.Create(ctx, testUserID, CreateRequest{Name: "名", Content: long}); err != nil {
		t.Fatal(err)
	}
	if len([]rune(fc.lastContent)) != metaContentMaxRunes {
		t.Fatalf("送给模型的正文应截到 %d 字，得到 %d", metaContentMaxRunes, len([]rune(fc.lastContent)))
	}
	// 数量上限已达时不发起模型调用
	for i := 0; i < maxSkillsPerUser; i++ {
		if _, err := svc.Create(ctx, testOtherID, CreateRequest{Name: fmt.Sprintf("包%03d", i), Content: "正文"}); err != nil {
			t.Fatalf("批量创建失败: %v", err)
		}
	}
	fc2 := &fakeChat{reply: `{"description": "d", "triggers": []}`}
	svc2 := newTestService(st, &fakeOwnership{}, fc2)
	if _, err := svc2.Create(ctx, testOtherID, CreateRequest{Name: "超额", Content: "正文"}); errs.From(err).Code != 15101 {
		t.Fatalf("达上限应 422/15101，得到 %v", err)
	}
	if fc2.calls != 0 {
		t.Fatalf("达上限不应发起模型调用，实际 %d 次", fc2.calls)
	}
}

// ---- 元数据自动生成：成功与回退 ----

func TestSkillMetadataGeneratedByModel(t *testing.T) {
	st := newFakeStore()
	fc := &fakeChat{reply: "这是前置说明 {\"description\": \"关于家里路由器的说明\", \"triggers\": [\"路由器\", \"WIFI\", \"wifi\"]} 这是后缀"}
	svc := newTestService(st, &fakeOwnership{}, fc)
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserID, CreateRequest{Name: "路由器", Content: "重启即可。"})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if !dto.MetadataGenerated {
		t.Fatalf("生成成功应标 true: %+v", dto)
	}
	if dto.Description != "关于家里路由器的说明" {
		t.Fatalf("描述取模型输出: %q", dto.Description)
	}
	// 触发词去重（大小写不敏感）
	if len(dto.Triggers) != 2 || dto.Triggers[0] != "路由器" {
		t.Fatalf("触发词应去重: %+v", dto.Triggers)
	}
	if fc.calls != 1 {
		t.Fatalf("模型应只调用一次: %d", fc.calls)
	}
}

func TestSkillMetadataFallbackOnFailure(t *testing.T) {
	st := newFakeStore()
	fc := &fakeChat{err: errs.ErrServiceDirty.WithDetail("渠道未配置")}
	svc := newTestService(st, &fakeOwnership{}, fc)
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserID, CreateRequest{
		Name:    "报销流程",
		Content: "公司报销需要先填申请单。\n\n然后找主管审批。",
	})
	if err != nil {
		t.Fatalf("生成失败不应阻断创建: %v", err)
	}
	if dto.MetadataGenerated {
		t.Fatalf("回退应标 false: %+v", dto)
	}
	// 描述取正文首段（剥掉 Markdown 标题记号，折成单行）
	if dto.Description != "公司报销需要先填申请单。" {
		t.Fatalf("回退描述应取正文首段: %q", dto.Description)
	}
	if len(dto.Triggers) != 0 {
		t.Fatalf("回退触发词应为空: %+v", dto.Triggers)
	}

	// 模型回复形状不对同样回退
	fc2 := &fakeChat{reply: "我不会输出 JSON"}
	svc2 := newTestService(st, &fakeOwnership{}, fc2)
	dto2, err := svc2.Create(ctx, testUserID, CreateRequest{Name: "名二", Content: "首段内容。\n\n第二段。"})
	if err != nil || dto2.MetadataGenerated || dto2.Description != "首段内容。" {
		t.Fatalf("解析失败应回退: %+v err=%v", dto2, err)
	}

	// 只缺触发词、描述给了：生成失败时保留用户描述、触发词回退为空
	fc3 := &fakeChat{err: errs.ErrInternal.WithDetail("x")}
	svc3 := newTestService(st, &fakeOwnership{}, fc3)
	desc := "用户自己写的描述"
	dto3, err := svc3.Create(ctx, testUserID, CreateRequest{Name: "名三", Content: "正文首段。\n\n更多。", Description: &desc})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto3.Description != desc || dto3.MetadataGenerated {
		t.Fatalf("用户描述应保留且回退标 false: %+v", dto3)
	}
}

// ---- 挂载：归属、上限、整体替换、停用不能挂 ----

func TestSkillMountOwnershipAndValidation(t *testing.T) {
	st := newFakeStore()
	own := &fakeOwnership{owned: map[string]string{testAgentID: testUserID}}
	svc := newTestService(st, own, nil)
	ctx := context.Background()

	mk := func(name string) string {
		dto, err := svc.Create(ctx, testUserID, CreateRequest{Name: name, Content: "正文", Description: strPtr("描述"), Triggers: []string{"触发词"}})
		if err != nil {
			t.Fatalf("创建失败: %v", err)
		}
		return dto.ID
	}
	s1, s2 := mk("技能一"), mk("技能二")

	// 智能体归属：内置/他人/不存在一律 404
	if _, err := svc.MountIDs(ctx, testUserID, "00000000-0000-7000-8000-000000000099"); errs.From(err).Code != 10004 {
		t.Fatalf("他人智能体应 404，得到 %v", err)
	}
	if _, err := svc.MountIDs(ctx, testOtherID, testAgentID); errs.From(err).Code != 10004 {
		t.Fatalf("他人访问应 404，得到 %v", err)
	}
	if _, err := svc.PutMounts(ctx, testUserID, "bad-id", nil); errs.From(err).Code != 10004 {
		t.Fatalf("非法智能体 ID 应 404，得到 %v", err)
	}

	// 挂载与整体替换（重复 ID 去重保序）
	ids, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{s2, s1, s2})
	if err != nil {
		t.Fatalf("挂载失败: %v", err)
	}
	if len(ids) != 2 || ids[0] != s2 || ids[1] != s1 {
		t.Fatalf("整体替换应去重保序: %v", ids)
	}
	// 空数组清空
	if ids, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{}); err != nil || len(ids) != 0 {
		t.Fatalf("空数组应清空挂载: %v err=%v", ids, err)
	}
	_ = ids

	// 上限 20 个
	var many []string
	for i := 0; i < 21; i++ {
		many = append(many, mk("技能"+string(rune('A'+i%26))+string(rune('0'+i/26))))
	}
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, many); errs.From(err).Code != 15102 {
		t.Fatalf("超上限应 422/15102，得到 %v", err)
	}

	// 不存在的技能包 404、停用的 422/15103
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{"00000000-0000-7000-8000-0000000000aa"}); errs.From(err).Code != 10004 {
		t.Fatalf("他人/不存在技能包应 404，得到 %v", err)
	}
	disabled := mk("停用技能")
	if err := st.UpdateSkillFields(ctx, testUserID, disabled, map[string]any{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{disabled}); errs.From(err).Code != 15103 {
		t.Fatalf("停用技能包应 422/15103，得到 %v", err)
	}

	// 已挂载后被停用的技能包：挂载记录保留（PUT 不允许新挂停用的，但
	// 停用发生在挂载之后是合法状态），不进索引、不参与命中正文
	enabled, _ := svc.Create(ctx, testUserID, CreateRequest{Name: "启用的", Content: "正文", Description: strPtr("d"), Triggers: []string{"触发词"}})
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{enabled.ID}); err != nil {
		t.Fatalf("挂载失败: %v", err)
	}
	if _, err := svc.Update(ctx, testUserID, disabled, UpdateRequest{Name: "停用技能", Content: "正文", Enabled: boolPtr(false)}); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	refs, err := svc.MountedRefs(ctx, testUserID, testAgentID)
	if err != nil || len(refs) != 1 || refs[0].Name != "启用的" {
		t.Fatalf("停用的不进索引: %+v err=%v", refs, err)
	}
	if contents, err := svc.HitContents(ctx, testUserID, testAgentID, []string{"停用技能", "启用的"}); err != nil || len(contents) != 1 || contents[0].Name != "启用的" {
		t.Fatalf("停用的取不到正文: %+v err=%v", contents, err)
	}
}

// ---- 对话运行时的读取窄接口 ----

func TestSkillRuntimeReads(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakeOwnership{owned: map[string]string{testAgentID: testUserID}}, nil)
	ctx := context.Background()
	dto, err := svc.Create(ctx, testUserID, CreateRequest{
		Name:        "路由器配置",
		Content:     "第一步：重启。",
		Description: strPtr("配置步骤"),
		Triggers:    []string{"路由器"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{dto.ID}); err != nil {
		t.Fatal(err)
	}

	refs, err := svc.MountedRefs(ctx, testUserID, testAgentID)
	if err != nil || len(refs) != 1 || refs[0].Triggers[0] != "路由器" {
		t.Fatalf("MountedRefs 不对: %+v err=%v", refs, err)
	}
	// 按名称读取（大小写不敏感）
	content, ok, err := svc.ReadContent(ctx, testUserID, testAgentID, "路由器配置")
	if err != nil || !ok || content != "第一步：重启。" {
		t.Fatalf("ReadContent 不对: %q ok=%v err=%v", content, ok, err)
	}
	if _, ok, _ := svc.ReadContent(ctx, testUserID, testAgentID, "不存在的"); ok {
		t.Fatal("不存在的名称应 ok=false")
	}
	// 未挂载到该智能体的技能包读不到（别人的技能包同口径）
	dto2, _ := svc.Create(ctx, testOtherID, CreateRequest{Name: "别人的", Content: "x", Description: strPtr("d")})
	_ = dto2
	if _, ok, _ := svc.ReadContent(ctx, testUserID, testAgentID, "别人的"); ok {
		t.Fatal("未挂载的技能包不应读到")
	}
	// UnmountAgentAll 清理挂载
	n, err := svc.UnmountAgentAll(ctx, testAgentID)
	if err != nil || n != 1 {
		t.Fatalf("UnmountAgentAll 应清 1 条: n=%d err=%v", n, err)
	}
	if ids, _ := svc.MountIDs(ctx, testUserID, testAgentID); len(ids) != 0 {
		t.Fatalf("清理后挂载应为空: %v", ids)
	}
}

func strPtr(s string) *string { return &s }

func boolPtr(b bool) *bool { return &b }
