package agents

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// themeFileGateway 在 fakeFileGateway 之上补齐可选扩展 AvatarFileOps：
// 主色按 colors/colorErr 脚本返回，CopyAsAvatar 记录调用并落一个新头像文件。
type themeFileGateway struct {
	*fakeFileGateway
	colors   map[string]string
	colorErr map[string]error
	copies   []string // CopyAsAvatar 收到的源文件 ID
	copyErr  error
	domCalls int // DominantColor 调用次数（「没变不重算」断言用）
}

func (f *themeFileGateway) DominantColor(_ context.Context, _ string, fileID string) (string, error) {
	f.domCalls++
	if e, ok := f.colorErr[fileID]; ok {
		return "", e
	}
	if c, ok := f.colors[fileID]; ok {
		return c, nil
	}
	return "#12ab34", nil
}

func (f *themeFileGateway) CopyAsAvatar(_ context.Context, userID, srcFileID string) (string, error) {
	if f.copyErr != nil {
		return "", f.copyErr
	}
	if fi, ok := f.files[srcFileID]; !ok || fi.owner != userID {
		return "", errs.ErrNotFound.WithDetail("源文件不存在或不属于当前用户")
	}
	f.copies = append(f.copies, srcFileID)
	newID := "01970000-0000-7000-8000-00000000cc" + string(rune('0'+len(f.copies)/10)) + string(rune('0'+len(f.copies)%10))
	f.files[newID] = ownedFile{owner: userID, purpose: FilePurposeAvatar}
	return newID, nil
}

var _ AvatarFileOps = (*themeFileGateway)(nil)

// newThemeTestEnv 组装带主题色扩展的测试环境（文件网关实现了 AvatarFileOps）。
func newThemeTestEnv(files *themeFileGateway) *testEnv {
	st := newFakeStore()
	ch := &fakeChannels{}
	return &testEnv{
		st:       st,
		channels: ch,
		svc:      NewService(st, ch, files, zerolog.Nop()),
	}
}

// avatarFileA2 是 userA 的第二张头像文件（换头像用例用，避免借 userB 的
// 文件被归属校验拦下）。
const avatarFileA2 = "01970000-0000-7000-8000-00000000f004"

func newThemeFiles() *themeFileGateway {
	g := avatarFiles()
	g.files[avatarFileA2] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	return &themeFileGateway{
		fakeFileGateway: g,
		colors: map[string]string{
			avatarFileA:  "#aa1122",
			avatarFileA2: "#bb3344",
		},
		colorErr: map[string]error{},
	}
}

// TestBuiltinThemeColorsPresent 八个内置智能体都有固定主题色且形如 #rrggbb
// （迁移 000062 的 CHECK 口径），互不相同。
func TestBuiltinThemeColorsPresent(t *testing.T) {
	seen := map[string]string{}
	for _, p := range BuiltinList() {
		if p.ThemeColor == nil {
			t.Fatalf("内置智能体 %s 缺少主题色", p.Name)
		}
		c := *p.ThemeColor
		if len(c) != 7 || c[0] != '#' {
			t.Fatalf("内置智能体 %s 的主题色 %q 应形如 #rrggbb", p.Name, c)
		}
		if strings.ToLower(c) != c {
			t.Fatalf("内置智能体 %s 的主题色 %q 应为小写", p.Name, c)
		}
		if prev, dup := seen[c]; dup {
			t.Fatalf("内置智能体 %s 与 %s 的主题色 %s 重复", p.Name, prev, c)
		}
		seen[c] = p.Name
	}
}

// TestCreateAgentThemeColorFollowsAvatar 创建：带头像现算主色、不带头像
// theme_color 为 null、提取失败降级为 null 且不失败。
func TestCreateAgentThemeColorFollowsAvatar(t *testing.T) {
	files := newThemeFiles()
	env := newThemeTestEnv(files)
	ctx := context.Background()

	dto, err := env.svc.Create(ctx, userA, CreateRequest{Name: "带主色", AvatarFileID: strPtrOf(avatarFileA)})
	if err != nil {
		t.Fatalf("带头像创建失败: %v", err)
	}
	if dto.ThemeColor == nil || *dto.ThemeColor != "#aa1122" {
		t.Fatalf("带头像创建的 theme_color 应为 #aa1122，得到 %v", dto.ThemeColor)
	}
	if files.domCalls != 1 {
		t.Fatalf("创建时应提取一次主色，实际 %d 次", files.domCalls)
	}

	dto, err = env.svc.Create(ctx, userA, CreateRequest{Name: "无头像"})
	if err != nil {
		t.Fatalf("无头像创建失败: %v", err)
	}
	if dto.ThemeColor != nil {
		t.Fatalf("无头像创建的 theme_color 应为 null，得到 %v", *dto.ThemeColor)
	}

	files.colorErr[avatarFileA] = errors.New("图片解码失败（假实现）")
	dto2, err := env.svc.Create(ctx, userA, CreateRequest{Name: "坏图", AvatarFileID: strPtrOf(avatarFileA)})
	if err != nil {
		t.Fatalf("主色提取失败时创建不应失败: %v", err)
	}
	if dto2.ThemeColor != nil {
		t.Fatalf("主色提取失败时 theme_color 应为 null，得到 %v", *dto2.ThemeColor)
	}
}

// TestUpdateAgentThemeColorFollowsAvatar 修改：换头像重算、没换沿用、
// 清头像置空。
func TestUpdateAgentThemeColorFollowsAvatar(t *testing.T) {
	files := newThemeFiles()
	env := newThemeTestEnv(files)
	ctx := context.Background()

	dto, err := env.svc.Create(ctx, userA, CreateRequest{Name: "改头像", AvatarFileID: strPtrOf(avatarFileA)})
	if err != nil {
		t.Fatal(err)
	}
	id := dto.ID
	if files.domCalls != 1 {
		t.Fatalf("创建后应提取 1 次，实际 %d", files.domCalls)
	}

	// 换头像：重算
	dto, err = env.svc.Update(ctx, userA, id, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: avatarFileA2},
	})
	if err != nil {
		t.Fatalf("换头像失败: %v", err)
	}
	if dto.ThemeColor == nil || *dto.ThemeColor != "#bb3344" {
		t.Fatalf("换头像后 theme_color 应重算为 #bb3344，得到 %v", dto.ThemeColor)
	}
	if files.domCalls != 2 {
		t.Fatalf("换头像应再提取一次，实际累计 %d", files.domCalls)
	}

	// 没换（显式传同一个值）：沿用现值不重算
	dto, err = env.svc.Update(ctx, userA, id, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: avatarFileA2},
	})
	if err != nil {
		t.Fatalf("同头像更新失败: %v", err)
	}
	if dto.ThemeColor == nil || *dto.ThemeColor != "#bb3344" {
		t.Fatalf("同头像更新应沿用主题色，得到 %v", dto.ThemeColor)
	}
	if files.domCalls != 2 {
		t.Fatalf("同头像更新不应重算主色，实际累计 %d", files.domCalls)
	}

	// 清头像（显式 null）：主题色置空
	dto, err = env.svc.Update(ctx, userA, id, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Null: true},
	})
	if err != nil {
		t.Fatalf("清头像失败: %v", err)
	}
	if dto.ThemeColor != nil {
		t.Fatalf("清头像后 theme_color 应为 null，得到 %v", *dto.ThemeColor)
	}
	if dto.AvatarFileID != nil {
		t.Fatalf("清头像后 avatar_file_id 应为 null")
	}
}

// TestCloneAgentThemeColorFollowsAvatar 克隆：自己的智能体沿用来源主题色
// （同一张图不重算）；来源还没主题色时现算；克隆他人的智能体（头像文件
// 不属于克隆者）不带头像也不带主题色。
func TestCloneAgentThemeColorFollowsAvatar(t *testing.T) {
	files := newThemeFiles()
	env := newThemeTestEnv(files)
	ctx := context.Background()

	// 来源：userA 的智能体（带头像、已算主色）
	src, err := env.svc.Create(ctx, userA, CreateRequest{Name: "克隆源", AvatarFileID: strPtrOf(avatarFileA)})
	if err != nil {
		t.Fatal(err)
	}
	before := files.domCalls

	dto, err := env.svc.Clone(ctx, userA, src.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆失败: %v", err)
	}
	if dto.ThemeColor == nil || *dto.ThemeColor != "#aa1122" {
		t.Fatalf("克隆应沿用来源主题色 #aa1122，得到 %v", dto.ThemeColor)
	}
	if files.domCalls != before {
		t.Fatalf("克隆同一张头像不应重算主色，实际累计 %d", files.domCalls)
	}

	// 来源还没有主题色（000062 上线前的存量形状）：克隆时现算一次，别把
	// 空值传下去
	bare, err := env.svc.Create(ctx, userA, CreateRequest{Name: "裸源", AvatarFileID: strPtrOf(avatarFileA2)})
	if err != nil {
		t.Fatal(err)
	}
	// 直接抹掉主题色，模拟 000062 上线前「有头像、无主题色」的存量行
	legacy := *env.mustFind2(bare.ID)
	legacy.ThemeColor = nil
	env.st.items[bare.ID] = &legacy
	dto, err = env.svc.Clone(ctx, userA, bare.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆存量源失败: %v", err)
	}
	if dto.ThemeColor == nil || *dto.ThemeColor != "#bb3344" {
		t.Fatalf("克隆无主题色的存量源应现算主题色，得到 %v", dto.ThemeColor)
	}
	if files.domCalls != before+2 {
		t.Fatalf("存量源克隆应现算一次主色，实际累计 %d（期望 %d）", files.domCalls, before+2)
	}

	// 头像校验不过（文件在克隆前被删 / 归属变化）：头像带不过来时主题色
	// 也不带（Clone 里 validateAvatar 失败即丢弃头像）
	env.dropFile(avatarFileA2)
	dto, err = env.svc.Clone(ctx, userA, bare.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("头像失效时克隆失败: %v", err)
	}
	if dto.AvatarFileID != nil || dto.ThemeColor != nil {
		t.Fatalf("头像带不过来时主题色也不该带：avatar=%v theme=%v", dto.AvatarFileID, dto.ThemeColor)
	}
}

// TestBriefThemeColorFollowsAgent 摘要（Brief，会话列表等场景的 AgentBrief）
// 也带主题色：内置的取预设固定值，自建的取落库值；清头像置空后摘要里为
// null（键存在、值为 null，不是空串）。
func TestBriefThemeColorFollowsAgent(t *testing.T) {
	files := newThemeFiles()
	env := newThemeTestEnv(files)
	ctx := context.Background()

	// 内置：预设里的固定主题色原样带出
	brief, err := env.svc.Brief(ctx, BuiltinGeneralID)
	if err != nil {
		t.Fatalf("内置 Brief 失败: %v", err)
	}
	if brief.ThemeColor == nil || *brief.ThemeColor != "#3b82f6" {
		t.Fatalf("内置摘要的 theme_color 应为 #3b82f6，得到 %v", brief.ThemeColor)
	}

	// 自建：带头像创建（提取出 #aa1122），摘要带同一个值
	dto, err := env.svc.Create(ctx, userA, CreateRequest{Name: "摘要主色", AvatarFileID: strPtrOf(avatarFileA)})
	if err != nil {
		t.Fatal(err)
	}
	brief, err = env.svc.Brief(ctx, dto.ID)
	if err != nil {
		t.Fatalf("自建 Brief 失败: %v", err)
	}
	if brief.ThemeColor == nil || *brief.ThemeColor != "#aa1122" {
		t.Fatalf("自建摘要的 theme_color 应为 #aa1122，得到 %v", brief.ThemeColor)
	}
	raw, err := json.Marshal(brief)
	if err != nil {
		t.Fatalf("摘要序列化失败: %v", err)
	}
	if !strings.Contains(string(raw), `"theme_color":"#aa1122"`) {
		t.Fatalf("摘要 JSON 应带 theme_color 字符串值，得到 %s", raw)
	}

	// 清头像（显式 null）置空后，摘要里为 null
	if _, err := env.svc.Update(ctx, userA, dto.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Null: true},
	}); err != nil {
		t.Fatalf("清头像失败: %v", err)
	}
	brief, err = env.svc.Brief(ctx, dto.ID)
	if err != nil {
		t.Fatalf("清头像后的 Brief 失败: %v", err)
	}
	if brief.ThemeColor != nil {
		t.Fatalf("清头像后摘要的 theme_color 应为 null，得到 %v", *brief.ThemeColor)
	}
	raw, err = json.Marshal(brief)
	if err != nil {
		t.Fatalf("摘要序列化失败: %v", err)
	}
	if !strings.Contains(string(raw), `"theme_color":null`) {
		t.Fatalf("清头像后摘要 JSON 的 theme_color 应为 null，得到 %s", raw)
	}
}

// TestBackfillThemeColors 引导补算（真实两轮幂等）：第一轮一行成功一行
// 失败 → 只写成功行且整步返回错误（引导步骤保持未完成）；第二轮仍列出失败
// 行 → 不重写已成功的行、继续报错；失败源修复后第三轮全部成功 → 返回 nil。
func TestBackfillThemeColors(t *testing.T) {
	files := newThemeFiles()
	env := newThemeTestEnv(files)
	ctx := context.Background()

	a1, err := env.svc.Create(ctx, userA, CreateRequest{Name: "回填一"})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := env.svc.Create(ctx, userA, CreateRequest{Name: "回填二"})
	if err != nil {
		t.Fatal(err)
	}
	// 把两行都改成「有头像、无主题色」的存量形状
	cp1 := *env.mustFind2(a1.ID)
	cp1.AvatarFileID = strPtrOf(avatarFileA)
	cp1.ThemeColor = nil
	env.st.items[a1.ID] = &cp1
	cp2 := *env.mustFind2(a2.ID)
	cp2.AvatarFileID = strPtrOf(avatarFileA2)
	cp2.ThemeColor = nil
	env.st.items[a2.ID] = &cp2
	// a1 的图可提取，a2 的图解码失败
	files.colorErr[avatarFileA2] = errors.New("图片解码失败（假实现）")

	bs := &backfillStore{fakeStore: env.st}
	env.svc.st = bs

	// 第一轮：a1 写入 #aa1122，a2 失败 → 返回错误（下次启动重跑）
	if err := env.svc.BackfillThemeColors(ctx); err == nil {
		t.Fatal("有失败行时整步应返回错误，让引导步骤保持未完成")
	}
	if got := env.mustFind2(a1.ID); got.ThemeColor == nil || *got.ThemeColor != "#aa1122" {
		t.Fatalf("a1 的主色应补算成功，得到 %v", got.ThemeColor)
	}
	if got := env.mustFind2(a2.ID); got.ThemeColor != nil {
		t.Fatalf("a2 提取失败不应写库，得到 %v", *got.ThemeColor)
	}

	// 第二轮：真实谓词（假 store 同口径）仍会列出 a2；a1 已有主色不再列出，
	// 也不被重写
	bs.updates = nil
	if err := env.svc.BackfillThemeColors(ctx); err == nil {
		t.Fatal("第二轮仍有失败行应继续返回错误")
	}
	if len(bs.updates) != 0 {
		t.Fatalf("第二轮不应写任何行（a1 已补算、a2 仍失败），实际 %v", bs.updates)
	}

	// 第三轮：失败源修复 → 全部成功，返回 nil（幂等收敛）
	delete(files.colorErr, avatarFileA2)
	if err := env.svc.BackfillThemeColors(ctx); err != nil {
		t.Fatalf("失败源修复后补算应成功: %v", err)
	}
	if got := env.mustFind2(a2.ID); got.ThemeColor == nil {
		t.Fatal("第三轮 a2 的主色应补算成功")
	}
	if len(bs.updates) != 1 || bs.updates[0] != a2.ID {
		t.Fatalf("第三轮只应写 a2，实际 %v", bs.updates)
	}
	// 再跑一轮：清单为空，不再写任何行（幂等空跑）
	bs.updates = nil
	if err := env.svc.BackfillThemeColors(ctx); err != nil {
		t.Fatalf("幂等空跑不应失败: %v", err)
	}
	if len(bs.updates) != 0 {
		t.Fatalf("清单为空时不应写库，实际 %v", bs.updates)
	}
}

// backfillStore 在 fakeStore 之上只记录写库调用：List 用 fakeStore 的真实
// 谓词实现（与真 Repo 同口径），「第二轮仍有失败行」才是真实两轮幂等。
type backfillStore struct {
	*fakeStore
	updates []string
}

func (f *backfillStore) UpdateThemeColor(_ context.Context, agentID string, theme *string) (bool, error) {
	f.updates = append(f.updates, agentID)
	ok, err := f.fakeStore.UpdateThemeColor(context.Background(), agentID, theme)
	return ok && err == nil, err
}

// dropFile 从假文件网关里删掉一个文件（模拟克隆时头像文件已不可用）。
func (e *testEnv) dropFile(fileID string) {
	if fg, ok := e.svc.files.(*themeFileGateway); ok {
		delete(fg.files, fileID)
	}
}

// mustFind2 按 ID 取一行副本（service_test 的 mustFind 按名称找，这里按 ID）。
func (e *testEnv) mustFind2(id string) *Agent {
	a, ok := e.st.items[id]
	if !ok {
		panic("找不到智能体 " + id)
	}
	cp := *a
	return &cp
}
