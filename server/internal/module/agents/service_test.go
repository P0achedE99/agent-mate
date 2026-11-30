package agents

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ---- 假实现 ----

// fakeStore 内存仓储，覆盖 service 层单测（不必连数据库）。
type fakeStore struct {
	items   map[string]*Agent
	created int
	nextAt  time.Time
}

func newFakeStore() *fakeStore {
	return &fakeStore{items: map[string]*Agent{}, nextAt: time.Now().UTC().Add(-time.Hour)}
}

func (f *fakeStore) Create(_ context.Context, a *Agent) error {
	f.created++
	if a.ID == "" {
		// 与表列类型一致，假 ID 也是合法形状的 UUID（列是 uuid 类型）
		a.ID = "01970000-0000-7000-8000-" + fmt.Sprintf("%012x", f.created)
	}
	f.nextAt = f.nextAt.Add(time.Minute)
	if a.CreatedAt.IsZero() {
		a.CreatedAt = f.nextAt
	}
	a.UpdatedAt = a.CreatedAt
	cp := *a
	f.items[a.ID] = &cp
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Agent, error) {
	a, ok := f.items[id]
	if !ok || a.UserID != userID {
		return nil, nil
	}
	cp := *a
	return &cp, nil
}

func (f *fakeStore) GetByIDAny(_ context.Context, id string) (*Agent, error) {
	a, ok := f.items[id]
	if !ok {
		return nil, nil
	}
	cp := *a
	return &cp, nil
}

func (f *fakeStore) Save(_ context.Context, a *Agent) error {
	if _, ok := f.items[a.ID]; !ok {
		return nil // 与真实 Repo 一致：条件不匹配时静默 0 行
	}
	cp := *a
	f.items[a.ID] = &cp
	return nil
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	a, ok := f.items[id]
	if !ok || a.UserID != userID {
		return false, nil
	}
	delete(f.items, id)
	return true, nil
}

func (f *fakeStore) CountByProvider(_ context.Context, userID, providerID string) (int64, error) {
	var n int64
	for _, a := range f.items {
		if a.UserID == userID && a.ModelConfig.ProviderID == providerID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) AvatarFileInUse(_ context.Context, userID, fileID string) (bool, error) {
	for _, a := range f.items {
		if a.UserID == userID && a.AvatarFileID != nil && *a.AvatarFileID == fileID {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) List(_ context.Context, userID string, offset, limit int) ([]Agent, int64, error) {
	var mine []Agent
	for _, a := range f.items {
		if a.UserID == userID {
			mine = append(mine, *a)
		}
	}
	// 创建时间倒序，与真实 Repo 一致
	for i := 0; i < len(mine); i++ {
		for j := i + 1; j < len(mine); j++ {
			if mine[j].CreatedAt.After(mine[i].CreatedAt) {
				mine[i], mine[j] = mine[j], mine[i]
			}
		}
	}
	if offset >= len(mine) || limit <= 0 {
		return nil, int64(len(mine)), nil
	}
	end := offset + limit
	if end > len(mine) {
		end = len(mine)
	}
	return mine[offset:end], int64(len(mine)), nil
}

// ---- 主题色 / 头像落库的内存实现（themeStore）：让 any(store) 的断言在
// 单测里也成立，回调落头像与回填补算的行为可测。----

// ListMissingThemeColors 实现 themeStore：头像非空且主题色为空的行。
func (f *fakeStore) ListMissingThemeColors(context.Context) ([]Agent, error) {
	var out []Agent
	for _, a := range f.items {
		if a.AvatarFileID != nil && *a.AvatarFileID != "" && a.ThemeColor == nil {
			out = append(out, *a)
		}
	}
	return out, nil
}

// UpdateThemeColor 实现 themeStore：只改主题色、不动 updated_at（与真 Repo
// 同口径）。
func (f *fakeStore) UpdateThemeColor(_ context.Context, agentID string, theme *string) (bool, error) {
	a, ok := f.items[agentID]
	if !ok {
		return false, nil
	}
	cp := *a
	cp.ThemeColor = theme
	f.items[agentID] = &cp
	return true, nil
}

// SetAvatar 实现 themeStore：带归属过滤，只改头像与主题色两列（与真 Repo
// 同口径），命中与否即回调侧「智能体还在不在」的判定。
func (f *fakeStore) SetAvatar(_ context.Context, userID, agentID, fileID string, theme *string) (bool, error) {
	a, ok := f.items[agentID]
	if !ok || a.UserID != userID {
		return false, nil
	}
	cp := *a
	cp.AvatarFileID = &fileID
	cp.ThemeColor = theme
	f.items[agentID] = &cp
	return true, nil
}

// ---- 汇合接线新增方法的内存实现（与真实 Repo 的 jsonb 语义一致）----

// containsString 判断 jsonb 字符串数组（StringList）里是否含目标值。
func containsString(list StringList, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func (f *fakeStore) CountKBMounts(_ context.Context, knowledgeBaseID string) (int64, error) {
	var n int64
	for _, a := range f.items {
		if containsString(a.KnowledgeBaseIDs, knowledgeBaseID) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) UnmountKB(_ context.Context, knowledgeBaseID string) (int64, error) {
	var n int64
	for id, a := range f.items {
		if !containsString(a.KnowledgeBaseIDs, knowledgeBaseID) {
			continue
		}
		out := make(StringList, 0, len(a.KnowledgeBaseIDs))
		for _, s := range a.KnowledgeBaseIDs {
			if s != knowledgeBaseID {
				out = append(out, s)
			}
		}
		a.KnowledgeBaseIDs = out
		f.items[id] = a
		n++
	}
	return n, nil
}

func (f *fakeStore) CountToolRefs(_ context.Context, userID, toolRef string) (int64, error) {
	var n int64
	for _, a := range f.items {
		if a.UserID == userID && containsString(a.EnabledTools, toolRef) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) UnreferenceTool(_ context.Context, userID, toolRef string) (int64, error) {
	var n int64
	for id, a := range f.items {
		if a.UserID != userID || !containsString(a.EnabledTools, toolRef) {
			continue
		}
		out := make(StringList, 0, len(a.EnabledTools))
		for _, s := range a.EnabledTools {
			if s != toolRef {
				out = append(out, s)
			}
		}
		a.EnabledTools = out
		f.items[id] = a
		n++
	}
	return n, nil
}

// UnreferenceMcp 与真实 Repo 同口径：按前缀移除该用户启用清单里的 MCP
// 工具引用，返回受影响的智能体数。
func (f *fakeStore) UnreferenceMcp(_ context.Context, userID, prefix string) (int64, error) {
	var n int64
	for id, a := range f.items {
		if a.UserID != userID || !hasMcpRef(a.EnabledTools, prefix) {
			continue
		}
		out := make(StringList, 0, len(a.EnabledTools))
		for _, s := range a.EnabledTools {
			if !strings.HasPrefix(s, prefix) {
				out = append(out, s)
			}
		}
		a.EnabledTools = out
		f.items[id] = a
		n++
	}
	return n, nil
}

func (f *fakeStore) ListMemoryDisabledIDs(_ context.Context) ([]string, error) {
	var ids []string
	for _, a := range f.items {
		if !a.MemoryEnabled {
			ids = append(ids, a.ID)
		}
	}
	return ids, nil
}

// fakeChannels 是 ChatChannels 的假实现：按预设返回结果或错误。
type fakeChannels struct {
	resolveResult        *Channel
	resolveErr           error
	resolveDefaultResult *Channel
	resolveDefaultErr    error
}

func (f *fakeChannels) Resolve(_ context.Context, _, _ string) (*Channel, error) {
	return f.resolveResult, f.resolveErr
}

func (f *fakeChannels) ResolveDefault(_ context.Context, _, _ string) (*Channel, error) {
	return f.resolveDefaultResult, f.resolveDefaultErr
}

// ---- 测试环境 ----

const (
	userA = "01960000-0000-7000-8000-00000000000a"
	userB = "01960000-0000-7000-8000-00000000000b"
)

type testEnv struct {
	st       *fakeStore
	channels *fakeChannels
	svc      *Service
}

func newTestEnv() *testEnv {
	st := newFakeStore()
	ch := &fakeChannels{}
	return &testEnv{
		st:       st,
		channels: ch,
		svc:      NewService(st, ch, nil, zerolog.Nop()),
	}
}

// okChannel 是一个属于当前用户、具备对话能力的渠道假象。
func chatChannel(providerID, modelID string) *Channel {
	return &Channel{
		ID:           providerID,
		Capabilities: []string{capabilityChat},
		Models:       []ChannelModel{{ID: modelID, Capabilities: []string{capabilityChat}}},
	}
}

// codeOf 取业务错误码，nil 返回 0。
func codeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	return errs.From(err).Code
}

// seedAgent 直接往假仓储塞一条自建智能体。
func seedAgent(t *testing.T, e *testEnv, userID, name string) Agent {
	t.Helper()
	a := Agent{
		UserID:      userID,
		Name:        name,
		Description: "测试智能体",
		ModelConfig: ModelConfig{ProviderID: "p-1", ModelID: "m-1", Temperature: 0.5, TopP: 0.9, MaxOutputTokens: 1024},
	}
	if err := e.st.Create(context.Background(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// ---- 各业务用例 ----

// TestServiceCreateDefaults 未提供 model_config 时落默认值；字段按请求保存。
func TestServiceCreateDefaults(t *testing.T) {
	e := newTestEnv()
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "我的智能体",
		SystemPrompt: "你是测试用助手。",
	})
	if err != nil {
		t.Fatalf("创建应成功: %v", err)
	}
	if dto.IsBuiltin {
		t.Fatal("自建智能体 is_builtin 应为 false")
	}
	if dto.ModelConfig.ProviderID != "" || dto.ModelConfig.ModelID != "" {
		t.Fatalf("未提供模型配置应落空渠道: %+v", dto.ModelConfig)
	}
	if dto.ModelConfig.Temperature != 0.7 || dto.ModelConfig.TopP != 1 || dto.ModelConfig.MaxOutputTokens != 4096 {
		t.Fatalf("未提供模型配置应取默认参数: %+v", dto.ModelConfig)
	}
	if dto.SuggestedQuestions == nil || dto.EnabledTools == nil {
		t.Fatal("数组字段应输出为空数组而不是 null")
	}
}

// TestServiceCreateValidates 渠道校验、模型校验与工具校验。
func TestServiceCreateValidates(t *testing.T) {
	e := newTestEnv()
	e.channels.resolveResult = chatChannel("prov-1", "glm-x")

	mc := func() *modelConfigIn {
		return &modelConfigIn{ProviderID: "prov-1", ModelID: "glm-x"}
	}

	// 合法配置 → 成功，渠道信息原样落库
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "带渠道", ModelConfig: mc()})
	if err != nil {
		t.Fatalf("合法配置应成功: %v", err)
	}
	if dto.ModelConfig.ProviderID != "prov-1" || dto.ModelConfig.ModelID != "glm-x" {
		t.Fatalf("模型配置没落库: %+v", dto.ModelConfig)
	}

	// 渠道不存在或不属于用户（Resolve 报 404）→ 422/11404
	e.channels.resolveResult, e.channels.resolveErr = nil, errs.ErrNotFound
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "坏渠道", ModelConfig: mc()}); codeOf(t, err) != 11404 {
		t.Fatalf("渠道不可用应 11404: %v", err)
	}

	// 渠道没有 chat 能力 → 422/11404
	e.channels.resolveErr = nil
	e.channels.resolveResult = &Channel{ID: "prov-1", Capabilities: []string{"embedding"},
		Models: []ChannelModel{{ID: "glm-x", Capabilities: []string{"embedding"}}}}
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "无对话", ModelConfig: mc()}); codeOf(t, err) != 11404 {
		t.Fatalf("渠道无对话能力应 11404: %v", err)
	}

	// 模型不在渠道列表 → 422/11404
	e.channels.resolveResult = chatChannel("prov-1", "glm-x")
	bad := mc()
	bad.ModelID = "nope"
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "坏模型", ModelConfig: bad}); codeOf(t, err) != 11404 {
		t.Fatalf("模型不在列表应 11404: %v", err)
	}

	// model_config 里缺 provider_id → 422/11400
	noProv := mc()
	noProv.ProviderID = ""
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "缺渠道", ModelConfig: noProv}); codeOf(t, err) != 11400 {
		t.Fatalf("缺 provider_id 应 11400: %v", err)
	}

	// 未知工具 → 422/11405
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "坏工具", EnabledTools: []string{"weather"}}); codeOf(t, err) != 11405 {
		t.Fatalf("未知工具应 11405: %v", err)
	}

	// 已知工具 → 通过
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "好工具", EnabledTools: []string{ToolWebSearch, ToolCalculator}}); err != nil {
		t.Fatalf("已知工具应通过: %v", err)
	}

	// 空白名称 → 422/11400
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "   "}); codeOf(t, err) != 11400 {
		t.Fatalf("空白名称应 11400: %v", err)
	}

	// 描述超长 → 422/11400
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "长描述", Description: strings.Repeat("字", 201)}); codeOf(t, err) != 11400 {
		t.Fatalf("超长描述应 11400: %v", err)
	}
}

// TestServiceGetOwnership 详情：自建的只能取自己的，内置的谁都能取。
func TestServiceGetOwnership(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "我的")

	// 自己能取
	a, err := e.svc.Get(context.Background(), userA, own.ID)
	if err != nil {
		t.Fatalf("取自己的应成功: %v", err)
	}
	if a.Name != "我的" {
		t.Fatalf("取到的名称不对: %s", a.Name)
	}

	// 别人取不到
	if _, err := e.svc.Get(context.Background(), userB, own.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("取别人的应 404: %v", err)
	}

	// 内置谁都能取
	a, err = e.svc.Get(context.Background(), userB, BuiltinDebaterID)
	if err != nil {
		t.Fatalf("取内置的应成功: %v", err)
	}
	if !a.IsBuiltin {
		t.Fatal("内置智能体 is_builtin 应为 true")
	}

	// 未知与非法 ID → 404
	if _, err := e.svc.Get(context.Background(), userA, "01960000-0000-7000-8000-0000000000ff"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("未知 ID 应 404: %v", err)
	}
	if _, err := e.svc.Get(context.Background(), userA, "not-a-uuid"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("非法 ID 应 404: %v", err)
	}
}

// TestServiceUpdatePartial 部分更新语义：只动出现的字段。
func TestServiceUpdatePartial(t *testing.T) {
	e := newTestEnv()
	e.channels.resolveResult = chatChannel("prov-1", "glm-x")
	own := seedAgent(t, e, userA, "原名")
	avatar := "01960000-0000-7000-8000-00000000f001"
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "带头像", AvatarFileID: &avatar, Greeting: "你好",
	}); err != nil {
		t.Fatal(err)
	}
	avatarID := mustFind(t, e.st, "带头像").ID

	// 只改名称，其他字段不动
	dto, err := e.svc.Update(context.Background(), userA, avatarID, UpdateRequest{
		Name: strPtr("新名"),
	})
	if err != nil {
		t.Fatalf("更新应成功: %v", err)
	}
	if dto.Name != "新名" {
		t.Fatalf("名称没更新: %s", dto.Name)
	}
	if dto.Greeting != "你好" {
		t.Fatalf("未出现的字段不应变化: %s", dto.Greeting)
	}
	if dto.AvatarFileID == nil || *dto.AvatarFileID != avatar {
		t.Fatalf("未出现的头像字段不应变化: %v", dto.AvatarFileID)
	}

	// avatar_file_id 传 null → 清除
	dto, err = e.svc.Update(context.Background(), userA, avatarID, UpdateRequest{AvatarFileID: PatchString{Set: true, Null: true}})
	if err != nil {
		t.Fatalf("清除头像应成功: %v", err)
	}
	if dto.AvatarFileID != nil {
		t.Fatalf("头像应被清除: %v", dto.AvatarFileID)
	}

	// model_config 整体替换 + 重新校验
	newTemp := 0.9
	dto, err = e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{
		ModelConfig: &modelConfigIn{ProviderID: "prov-1", ModelID: "glm-x", Temperature: &newTemp},
	})
	if err != nil {
		t.Fatalf("换模型配置应成功: %v", err)
	}
	if dto.ModelConfig.ProviderID != "prov-1" || dto.ModelConfig.Temperature != 0.9 {
		t.Fatalf("模型配置应整体替换: %+v", dto.ModelConfig)
	}
	if dto.ModelConfig.TopP != 1 || dto.ModelConfig.MaxOutputTokens != 4096 {
		t.Fatalf("未提供的参数应取默认: %+v", dto.ModelConfig)
	}

	// 换成坏渠道 → 422/11404，且原值保留
	e.channels.resolveResult, e.channels.resolveErr = nil, errs.ErrNotFound
	if _, err := e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{
		ModelConfig: &modelConfigIn{ProviderID: "prov-1", ModelID: "glm-x"},
	}); codeOf(t, err) != 11404 {
		t.Fatalf("坏渠道应 11404: %v", err)
	}
	if got := mustFind(t, e.st, "原名").ModelConfig.ProviderID; got != "prov-1" {
		t.Fatalf("校验失败不应改动存量配置: %s", got)
	}

	// 空请求 → 422/11400
	if _, err := e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{}); codeOf(t, err) != 11400 {
		t.Fatalf("空修改应 11400: %v", err)
	}
}

// TestServiceUpdateBuiltinProtected 内置智能体不可修改（403/11401）。
func TestServiceUpdateBuiltinProtected(t *testing.T) {
	e := newTestEnv()
	dto, err := e.svc.Update(context.Background(), userA, BuiltinGeneralID, UpdateRequest{Name: strPtr("改名")})
	if errs.From(err).Code != 11401 || errs.From(err).HTTP != http.StatusForbidden {
		t.Fatalf("改内置应 403/11401: %d %v", codeOf(t, err), err)
	}
	if dto.ID != "" {
		t.Fatal("失败时不应返回数据")
	}
}

// TestServiceDeleteRules 删除：自己的可以删，内置的 403/11402，别人的 404。
func TestServiceDeleteRules(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "待删")

	if err := e.svc.Delete(context.Background(), userA, BuiltinWriterID, false); errs.From(err).Code != 11402 {
		t.Fatalf("删内置应 11402: %v", err)
	}
	if errs.From(e.svc.Delete(context.Background(), userB, own.ID, false)).HTTP != http.StatusNotFound {
		t.Fatal("删别人的应 404")
	}
	if err := e.svc.Delete(context.Background(), userA, own.ID, false); err != nil {
		t.Fatalf("删自己的应成功: %v", err)
	}
	if errs.From(e.svc.Delete(context.Background(), userA, own.ID, false)).HTTP != http.StatusNotFound {
		t.Fatal("重复删除应 404")
	}
}

// TestServiceCloneOwn 普通克隆：复制到当前用户名下，缺省名「原名 - 副本」。
func TestServiceCloneOwn(t *testing.T) {
	e := newTestEnv()
	own := seedAgent(t, e, userA, "源智能体")

	dto, err := e.svc.Clone(context.Background(), userA, own.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆应成功: %v", err)
	}
	if dto.IsBuiltin {
		t.Fatal("克隆出的不是内置智能体")
	}
	if dto.Name != "源智能体 - 副本" {
		t.Fatalf("缺省名应为「源智能体 - 副本」: %s", dto.Name)
	}
	if dto.ID == own.ID {
		t.Fatal("克隆应有新 ID")
	}
	if dto.SystemPrompt != own.SystemPrompt || dto.ModelConfig.ModelID != own.ModelConfig.ModelID {
		t.Fatalf("克隆应复制内容与配置: %+v", dto)
	}

	// 指定名称
	dto, err = e.svc.Clone(context.Background(), userA, own.ID, CloneRequest{Name: "自定义名"})
	if err != nil {
		t.Fatalf("指定名克隆应成功: %v", err)
	}
	if dto.Name != "自定义名" {
		t.Fatalf("指定名没生效: %s", dto.Name)
	}

	// 克隆别人的 → 404（克隆先取详情，带归属校验）
	if _, err := e.svc.Clone(context.Background(), userB, own.ID, CloneRequest{}); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("克隆别人的应 404: %v", err)
	}
	// 克隆未知智能体 → 404
	if _, err := e.svc.Clone(context.Background(), userB, "01960000-0000-7000-8000-0000000000ff", CloneRequest{}); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("克隆未知智能体应 404: %v", err)
	}
}

// TestServiceCloneBuiltin 克隆内置：模型配置落到默认对话渠道与第一个对话模型。
func TestServiceCloneBuiltin(t *testing.T) {
	e := newTestEnv()
	e.channels.resolveDefaultResult = &Channel{
		ID:           "prov-default",
		Capabilities: []string{capabilityChat, "embedding"},
		Models: []ChannelModel{
			{ID: "emb-1", Capabilities: []string{"embedding"}},
			{ID: "chat-1", Capabilities: []string{capabilityChat}},
		},
	}

	dto, err := e.svc.Clone(context.Background(), userA, BuiltinSocraticID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆内置应成功: %v", err)
	}
	if dto.IsBuiltin {
		t.Fatal("克隆出的智能体 is_builtin 应为 false")
	}
	if dto.Name != "苏格拉底模式 - 副本" {
		t.Fatalf("克隆名不对: %s", dto.Name)
	}
	if dto.ModelConfig.ProviderID != "prov-default" {
		t.Fatalf("克隆内置应落默认渠道: %+v", dto.ModelConfig)
	}
	if dto.ModelConfig.ModelID != "chat-1" {
		t.Fatalf("model_id 应是第一个对话模型: %+v", dto.ModelConfig)
	}
	if dto.ModelConfig.Temperature != 0.6 || dto.ModelConfig.MaxOutputTokens != 2048 {
		t.Fatalf("采样参数应沿用内置预设: %+v", dto.ModelConfig)
	}
}

// TestServiceCloneBuiltinNoChannel 没有任何对话渠道时的明确业务错误。
func TestServiceCloneBuiltinNoChannel(t *testing.T) {
	e := newTestEnv()
	e.channels.resolveDefaultErr = errs.New(11205, http.StatusNotFound, "该能力还没有可用的服务渠道")

	_, err := e.svc.Clone(context.Background(), userA, BuiltinGhostwriterID, CloneRequest{})
	be := errs.From(err)
	if be.Code != 11403 || be.HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("无对话渠道应 422/11403: %v", err)
	}
	if !strings.Contains(be.UserMsg, "对话渠道") {
		t.Fatalf("提示应指向对话渠道设置: %s", be.UserMsg)
	}
}

// TestServiceCloneLongName 超长默认名截断到 64 字内且保留后缀。
func TestServiceCloneLongName(t *testing.T) {
	e := newTestEnv()
	long := strings.Repeat("名", 64)
	own := seedAgent(t, e, userA, long)

	dto, err := e.svc.Clone(context.Background(), userA, own.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆应成功: %v", err)
	}
	if got := len([]rune(dto.Name)); got > 64 {
		t.Fatalf("克隆名应不超过 64 字: %d", got)
	}
	if !strings.HasSuffix(dto.Name, cloneSuffix) {
		t.Fatalf("克隆名应保留后缀: %s", dto.Name)
	}
}

// TestServiceListCombinesBuiltinAndOwn 列表：内置在前、自建按创建倒序，total 是两者之和。
func TestServiceListCombinesBuiltinAndOwn(t *testing.T) {
	e := newTestEnv()
	seedAgent(t, e, userA, "我的1")
	seedAgent(t, e, userA, "我的2")
	seedAgent(t, e, userB, "别人的")

	// 第一页 10 条：8 个内置 + 2 个自建
	list, total, err := e.svc.List(context.Background(), userA, 1, 10)
	if err != nil {
		t.Fatalf("列表应成功: %v", err)
	}
	if total != int64(BuiltinCount())+2 {
		t.Fatalf("total 应是内置+自建之和: %d", total)
	}
	if len(list) != 10 {
		t.Fatalf("第一页应有 10 条: %d", len(list))
	}
	if !list[0].IsBuiltin || !list[7].IsBuiltin || list[8].IsBuiltin {
		t.Fatal("内置应排在前 8 个")
	}
	if list[8].Name != "我的2" || list[9].Name != "我的1" {
		t.Fatalf("自建应按创建倒序: %s, %s", list[8].Name, list[9].Name)
	}

	// 第二页只剩自建（此例已取完），不重复出现内置
	list2, total2, err := e.svc.List(context.Background(), userA, 2, 10)
	if err != nil {
		t.Fatalf("第二页应成功: %v", err)
	}
	if total2 != total || len(list2) != 0 {
		t.Fatalf("第二页应为空: %d %d", total2, len(list2))
	}

	// 别人的列表里看不到我的自建
	listB, totalB, _ := e.svc.List(context.Background(), userB, 1, 10)
	if totalB != int64(BuiltinCount())+1 {
		t.Fatalf("用户 B 的 total 应是内置+1: %d", totalB)
	}
	for _, a := range listB {
		if a.Name == "我的1" || a.Name == "我的2" {
			t.Fatal("别人不应看到我的自建智能体")
		}
	}
}

// TestServiceListBuiltinAndBrief 跨模块接口：ListBuiltin 与 Brief。
func TestServiceListBuiltinAndBrief(t *testing.T) {
	e := newTestEnv()
	builtins := e.svc.ListBuiltin()
	if len(builtins) != 8 {
		t.Fatalf("ListBuiltin 应返回 8 个: %d", len(builtins))
	}

	// 内置的 Brief
	brief, err := e.svc.Brief(context.Background(), BuiltinReaderID)
	if err != nil {
		t.Fatalf("内置 Brief 应成功: %v", err)
	}
	if brief.ID != BuiltinReaderID || brief.Name != "文档解读" || brief.AvatarFileID != nil {
		t.Fatalf("内置 Brief 不对: %+v", brief)
	}

	// 自建的 Brief（无用户参数也应能取到展示字段）
	own := seedAgent(t, e, userA, "摘要目标")
	brief, err = e.svc.Brief(context.Background(), own.ID)
	if err != nil {
		t.Fatalf("自建 Brief 应成功: %v", err)
	}
	if brief.Name != "摘要目标" {
		t.Fatalf("自建 Brief 名称不对: %+v", brief)
	}

	// 未知 → 404
	if _, err := e.svc.Brief(context.Background(), "01960000-0000-7000-8000-0000000000ff"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("未知 Brief 应 404: %v", err)
	}
}

// ---- 小工具 ----

func strPtr(s string) *string { return &s }

func mustFind(t *testing.T, st *fakeStore, name string) *Agent {
	t.Helper()
	for _, a := range st.items {
		if a.Name == name {
			cp := *a
			return &cp
		}
	}
	t.Fatalf("找不到名为 %s 的智能体", name)
	return nil
}

// TestMcpReferenceCountAndUnreferencePrefix MCP 服务器引用保护（假仓储口径）：
// 引用 mcp:<服务器ID>:<工具名> 按服务器 ID 前缀匹配——工具名随发现变化，
// 同一服务器换一批工具名后统计与级联取消都要仍然命中；只移除目标服务器的
// 引用，别的工具引用与别的服务器不能误伤。
func TestMcpReferenceCountAndUnreferencePrefix(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	serverID := "01960000-0000-7000-8000-00000000abcd"
	otherServer := "01960000-0000-7000-8000-00000000ffff"
	toolRef := "custom:01960000-0000-7000-8000-00000000c001"

	mk := func(userID, name string, tools []string) {
		a := &Agent{
			UserID:       userID,
			Name:         name,
			EnabledTools: tools,
		}
		if err := e.st.Create(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	mk(userA, "甲", []string{mcpRefPrefix + serverID + ":read_file", toolRef})
	mk(userA, "乙", []string{mcpRefPrefix + serverID + ":旧工具名", mcpRefPrefix + otherServer + ":read_file"})
	mk(userA, "丙", []string{toolRef})
	mk(userB, "丁", []string{mcpRefPrefix + serverID + ":read_file"})

	// 统计：userA 两个（工具名不同都要算），userB 一个
	if n, err := e.svc.CountMcpReferences(ctx, userA, serverID); err != nil || n != 2 {
		t.Fatalf("userA 应有 2 个引用者: %d %v", n, err)
	}
	if n, _ := e.svc.CountMcpReferences(ctx, userB, serverID); n != 1 {
		t.Fatalf("userB 应有 1 个引用者")
	}
	// 前缀不串服务器：otherServer 的统计独立
	if n, _ := e.svc.CountMcpReferences(ctx, userA, otherServer); n != 1 {
		t.Fatalf("另一台服务器的统计应独立")
	}

	// 级联取消：只移除目标服务器的前缀引用
	removed, err := e.svc.UnreferenceMcp(ctx, userA, serverID)
	if err != nil || removed != 2 {
		t.Fatalf("应移除 2 个智能体的引用: %d %v", removed, err)
	}
	a, _ := e.st.GetByID(ctx, userA, mustAgentID(e, userA, "甲"))
	if hasMcpRef(a.EnabledTools, mcpRefPrefix+serverID+":") {
		t.Fatalf("甲的引用应被移除: %v", a.EnabledTools)
	}
	if !containsString(a.EnabledTools, toolRef) {
		t.Fatal("自定义工具引用不能误伤")
	}
	b, _ := e.st.GetByID(ctx, userA, mustAgentID(e, userA, "乙"))
	if containsString(b.EnabledTools, mcpRefPrefix+serverID+":旧工具名") {
		t.Fatalf("乙的目标引用应被移除: %v", b.EnabledTools)
	}
	if !containsString(b.EnabledTools, mcpRefPrefix+otherServer+":read_file") {
		t.Fatal("其它服务器的引用不能误伤")
	}
	// userB 不受影响
	if n, _ := e.svc.CountMcpReferences(ctx, userB, serverID); n != 1 {
		t.Fatalf("userB 的引用应保留: %d", n)
	}
	// 再统计目标服务器为 0
	if n, _ := e.svc.CountMcpReferences(ctx, userA, serverID); n != 0 {
		t.Fatalf("移除后统计应为 0: %d", n)
	}
}

// mustAgentID 从假仓储里按用户与名称取智能体 ID（测试辅助）。
func mustAgentID(e *testEnv, userID, name string) string {
	for _, a := range e.st.items {
		if a.UserID == userID && a.Name == name {
			return a.ID
		}
	}
	return ""
}
