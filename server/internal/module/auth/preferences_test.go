package auth

import (
	"context"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// TestPreferencesProject 验证偏好投影：未设置返回默认 auto；存储里的
// 枚举外脏值按 auto 输出（响应恒满足契约枚举）；tone_custom 只投影
// 字符串值。
func TestPreferencesProject(t *testing.T) {
	if got := preferencesOf(nil); got.Tone != ToneAuto || got.ToneCustom != "" {
		t.Fatalf("无偏好时应投影为默认 auto/空串，got %+v", got)
	}
	got := preferencesOf(map[string]any{
		PrefKeyTone:       ToneGentle,
		PrefKeyToneCustom: "慢慢说",
	})
	if got.Tone != ToneGentle || got.ToneCustom != "慢慢说" {
		t.Fatalf("已设置的偏好应原样投影，got %+v", got)
	}
	dirty := preferencesOf(map[string]any{
		PrefKeyTone:       "angry",     // 枚举外脏值（不经本模块写入）
		PrefKeyToneCustom: float64(42), // 非字符串值忽略
	})
	if dirty.Tone != ToneAuto || dirty.ToneCustom != "" {
		t.Fatalf("脏值应按默认值输出，got %+v", dirty)
	}
}

// TestUpdatePreferencesValidateAndGet 验证 PUT 的校验与归一口径：
// 非法枚举 422、custom 空描述 422、超长 422、缺省 tone 按 auto、
// 非 custom 时描述归一空串、trim 生效；GET 走 preferences 列的窄查询读回
// 写入口径；不可见字符清洗（NUL / 零宽 → 422；bidi 覆盖符剔除）；
// 用户不存在 404。
func TestUpdatePreferencesValidateAndGet(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	u := seedUser(t, f, "prefs@example.com", "password-123", statusActive)
	ctx := context.Background()

	// 缺省 tone：按默认 auto 处理，描述归一空串
	got, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{ToneCustom: "  应被丢弃  "})
	if err != nil {
		t.Fatalf("缺省 tone 的更新应成功: %v", err)
	}
	if got.Tone != ToneAuto || got.ToneCustom != "" {
		t.Fatalf("缺省 tone 应为 auto 且描述归一空串，got %+v", got)
	}

	// 固定语气 + 描述：描述被归一为空串（不报错）
	got, err = s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneConcise, ToneCustom: "多余描述"})
	if err != nil {
		t.Fatalf("固定语气带描述的更新应成功: %v", err)
	}
	if got.Tone != ToneConcise || got.ToneCustom != "" {
		t.Fatalf("非 custom 的描述应归一为空串，got %+v", got)
	}

	// custom：去首尾空白后保存
	got, err = s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneCustom, ToneCustom: "  像老朋友一样说话  "})
	if err != nil {
		t.Fatalf("custom 更新应成功: %v", err)
	}
	if got.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("custom 描述应去首尾空白，got %q", got.ToneCustom)
	}

	// GET 读回写入口径（走 preferences 列的窄查询）
	read, err := s.GetPreferences(ctx, u.ID)
	if err != nil || read.Tone != ToneCustom || read.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("GET 应读回写入结果，got %+v err=%v", read, err)
	}

	// 不可见字符清洗：仅 NUL / 仅零宽字符清洗后为空 → 422（而不是原样
	// 落库后写失败变 500 或靠零宽字符骗过「非空」校验）
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneCustom, ToneCustom: "\u0000"}); err == nil {
		t.Fatal("custom 仅 NUL 的描述清洗后为空应被拒绝")
	}
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneCustom, ToneCustom: "\u200B\u200C"}); err == nil {
		t.Fatal("custom 仅零宽字符的描述清洗后为空应被拒绝")
	}
	// bidi 覆盖符与 BOM 剔除后正常保存
	got, err = s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneCustom, ToneCustom: "\u202A温\u202E柔\uFEFF"})
	if err != nil {
		t.Fatalf("含 bidi 覆盖符的合法描述应清洗后保存: %v", err)
	}
	if got.ToneCustom != "温柔" {
		t.Fatalf("bidi 覆盖符与 BOM 应被剔除，got %q", got.ToneCustom)
	}

	// 非法枚举（422/11100，说明指出字段）
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: "angry"}); err == nil {
		t.Fatal("非法 tone 应被拒绝")
	} else {
		assertCode(t, err, errValidation)
	}

	// custom 空描述（含纯空白）→ 422
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneCustom, ToneCustom: "   "}); err == nil {
		t.Fatal("custom 空描述应被拒绝")
	}

	// 超长（清洗去首尾空白后 101 字）→ 422
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneCustom, ToneCustom: strings.Repeat("语", 101)}); err == nil {
		t.Fatal("超长 tone_custom 应被拒绝")
	}

	// 用户不存在 → 404（不区分已注销与不存在），GET 同口径
	if _, err := s.UpdatePreferences(ctx, "01990000-0000-7000-8000-00000000ff01", PreferencesUpdate{}); err == nil {
		t.Fatal("用户不存在时应报错")
	} else {
		assertCode(t, err, errs.ErrNotFound)
	}
	if _, err := s.GetPreferences(ctx, "01990000-0000-7000-8000-00000000ff01"); err == nil {
		t.Fatal("用户不存在时 GET 应报错")
	} else {
		assertCode(t, err, errs.ErrNotFound)
	}
}

// TestUpdatePreferencesRateLimitOrdering 验证限流顺序：纯校验失败（422）
// 不占额度；通过校验的尝试占额度（用户不存在 / 写入失败也计入），成功后
// 回退名额。
func TestUpdatePreferencesRateLimitOrdering(t *testing.T) {
	f := newFakeRepo()
	lim := newFakeLimiter()
	s := newTestService(f, lim)
	u := seedUser(t, f, "prefs-rl@example.com", "password-123", statusActive)
	ctx := context.Background()
	bucket := preferencesBucket(u.ID)
	attempts := func() int { return lim.counts[bucket] }

	// 校验失败（非法枚举 / custom 空描述 / 超长）：不占额度
	for _, in := range []PreferencesUpdate{
		{Tone: "angry"},
		{Tone: ToneCustom, ToneCustom: "   "},
		{Tone: ToneCustom, ToneCustom: strings.Repeat("语", 101)},
	} {
		if _, err := s.UpdatePreferences(ctx, u.ID, in); err == nil {
			t.Fatalf("输入 %+v 应被拒绝", in)
		}
	}
	if n := attempts(); n != 0 {
		t.Fatalf("校验失败不应占限流额度，got %d 次", n)
	}

	// 用户不存在（通过校验）：计入额度且不回退
	ghost := "01990000-0000-7000-8000-00000000ff02"
	if _, err := s.UpdatePreferences(ctx, ghost, PreferencesUpdate{Tone: ToneWarm}); err == nil {
		t.Fatal("用户不存在时应报错")
	}
	if lim.counts[preferencesBucket(ghost)] != 1 {
		t.Fatalf("写入侧失败的尝试应计入额度，got %d", lim.counts[preferencesBucket(ghost)])
	}

	// 成功：占一次名额并在成功后归还（额度回到 0）
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneGentle}); err != nil {
		t.Fatalf("成功更新不应报错: %v", err)
	}
	if n := attempts(); n != 0 {
		t.Fatalf("成功后应回退名额，got %d", n)
	}
}

// TestPreferencesMergeKeepsUnknownKeys 验证存储侧合并语义：写偏好后，本
// 接口未定义的键原样保留、不被整列覆盖（fakeRepo 与 SQL 的 jsonb || 同语义）。
func TestPreferencesMergeKeepsUnknownKeys(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	u := seedUser(t, f, "prefs-merge@example.com", "password-123", statusActive)
	ctx := context.Background()

	// 模拟后续切片写入的未知键已存在（debug_mode 自本版本起是已定义键，
	// 不再充当未知键；它的语义单独在下一节断言）
	u.Preferences = map[string]any{"future_pref": "keep-me", PrefKeyTone: TonePlayful}

	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneGentle}); err != nil {
		t.Fatalf("更新偏好失败: %v", err)
	}
	if u.Preferences["future_pref"] != "keep-me" {
		t.Fatalf("未知键 future_pref 应原样保留，got %+v", u.Preferences)
	}
	if u.Preferences[PrefKeyTone] != ToneGentle {
		t.Fatalf("已定义键应被覆盖，got %+v", u.Preferences[PrefKeyTone])
	}

	// debug_mode 是已定义键：按请求体重写（缺省 false），显式 true 落库
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneGentle, DebugMode: true}); err != nil {
		t.Fatalf("更新 debug_mode 失败: %v", err)
	}
	if u.Preferences[PrefKeyDebugMode] != true {
		t.Fatalf("debug_mode=true 应落库，got %+v", u.Preferences[PrefKeyDebugMode])
	}
	if _, err := s.UpdatePreferences(ctx, u.ID, PreferencesUpdate{Tone: ToneGentle}); err != nil {
		t.Fatalf("更新偏好失败: %v", err)
	}
	if u.Preferences[PrefKeyDebugMode] != false {
		t.Fatalf("PUT 不带 debug_mode 应按 false 重写，got %+v", u.Preferences[PrefKeyDebugMode])
	}
}
