package agents

import (
	"context"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// TestToneCRUDAndCloneExportImport 验证智能体回复语气的三态语义（跟随 /
// 枚举 / custom）、组合校验（custom 需要描述、超长拒绝、非 custom 归一空串、
// 不可见字符清洗）、内置固定值与克隆 / 导出 / 导入透传（旧文档缺省按
// 「跟随 / 空」导入）。
func TestToneCRUDAndCloneExportImport(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv()
	// 克隆内置智能体会把模型配置落到「默认对话渠道」，假渠道给一个具备
	// 对话能力的渠道（与 env.channels 的 resolveDefaultResult 对齐）
	env.channels.resolveDefaultResult = chatChannel("01970000-0000-7000-8000-00000000c001", "fake-model")
	svc := env.svc
	testUserA := idgen.NewID()

	// 1) 新建省略 tone：跟随用户偏好（落库 NULL、描述空串）
	follow, err := svc.Create(ctx, testUserA, CreateRequest{Name: "跟随"})
	if err != nil {
		t.Fatalf("新建跟随智能体失败: %v", err)
	}
	if follow.Tone != nil || follow.ToneCustom != "" {
		t.Fatalf("缺省 tone 应为跟随（null/空串），got %+v", follow)
	}

	// 2) 新建固定语气：tone 落枚举值，tone_custom 归一为空串（不报错）
	fixed, err := svc.Create(ctx, testUserA, CreateRequest{
		Name: "简洁", Tone: strPtr(ToneConcise), ToneCustom: "应被丢弃",
	})
	if err != nil {
		t.Fatalf("新建固定语气智能体失败: %v", err)
	}
	if fixed.Tone == nil || *fixed.Tone != ToneConcise || fixed.ToneCustom != "" {
		t.Fatalf("固定语气应落库为枚举值且描述归一空串，got %+v", fixed)
	}

	// 3) 非法枚举拒绝（422/11400）
	if _, err := svc.Create(ctx, testUserA, CreateRequest{Name: "非法", Tone: strPtr("angry")}); err == nil {
		t.Fatal("非法 tone 应被拒绝")
	} else if errs.From(err).Code != 11400 {
		t.Fatalf("错误码应为 11400，got %d", errs.From(err).Code)
	}

	// 4) custom 而描述为空（含纯空白）拒绝
	if _, err := svc.Create(ctx, testUserA, CreateRequest{Name: "custom", Tone: strPtr(ToneCustom)}); err == nil {
		t.Fatal("custom 空描述应被拒绝")
	}
	if _, err := svc.Create(ctx, testUserA, CreateRequest{Name: "custom", Tone: strPtr(ToneCustom), ToneCustom: "   "}); err == nil {
		t.Fatal("custom 纯空白描述应被拒绝")
	}

	// 5) 超长（清洗去首尾空白后 101 字）拒绝
	if _, err := svc.Create(ctx, testUserA, CreateRequest{
		Name: "超长", Tone: strPtr(ToneCustom), ToneCustom: strings.Repeat("语", 101),
	}); err == nil {
		t.Fatal("超长 tone_custom 应被拒绝")
	}

	// 6) 不可见字符清洗：仅 NUL / 仅零宽字符清洗后为空 → 422（而不是落库
	// 后写失败变 500 或靠零宽字符骗过「非空」校验）；含 bidi 覆盖符的描述
	// 被剔除后正常保存
	if _, err := svc.Create(ctx, testUserA, CreateRequest{
		Name: "NUL", Tone: strPtr(ToneCustom), ToneCustom: "\u0000",
	}); err == nil {
		t.Fatal("custom 仅 NUL 的描述清洗后为空应被拒绝")
	}
	if _, err := svc.Create(ctx, testUserA, CreateRequest{
		Name: "零宽", Tone: strPtr(ToneCustom), ToneCustom: "\u200B\u200C",
	}); err == nil {
		t.Fatal("custom 仅零宽字符的描述清洗后为空应被拒绝")
	}
	stripped, err := svc.Create(ctx, testUserA, CreateRequest{
		Name: "bidi", Tone: strPtr(ToneCustom), ToneCustom: "\u202A像老朋友\u202E一样说话\uFEFF",
	})
	if err != nil {
		t.Fatalf("含 bidi 覆盖符的合法描述应清洗后保存: %v", err)
	}
	if stripped.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("bidi 覆盖符与 BOM 应被剔除，got %q", stripped.ToneCustom)
	}

	// 7) custom + 合法描述：去首尾空白后保存
	customAgent, err := svc.Create(ctx, testUserA, CreateRequest{
		Name: "自定义", Tone: strPtr(ToneCustom), ToneCustom: "  像老朋友一样说话  ",
	})
	if err != nil {
		t.Fatalf("custom 创建失败: %v", err)
	}
	if customAgent.Tone == nil || *customAgent.Tone != ToneCustom || customAgent.ToneCustom != "像老朋友一样说话" {
		t.Fatalf("custom 应保留去空白后的描述，got %+v", customAgent)
	}

	// 8) 修改三态：null 改回「跟随」并把描述归一空串；再设 custom 换描述
	cleared, err := svc.Update(ctx, testUserA, customAgent.ID, UpdateRequest{Tone: PatchString{Set: true, Null: true}})
	if err != nil || cleared.Tone != nil || cleared.ToneCustom != "" {
		t.Fatalf("tone 传 null 应改回跟随并清空描述，got %+v err=%v", cleared, err)
	}
	desc := "简明扼要"
	withDesc, err := svc.Update(ctx, testUserA, customAgent.ID, UpdateRequest{
		Tone:       PatchString{Set: true, Value: ToneCustom},
		ToneCustom: &desc,
	})
	if err != nil || withDesc.Tone == nil || *withDesc.Tone != ToneCustom || withDesc.ToneCustom != desc {
		t.Fatalf("设置 custom + 描述失败，got %+v err=%v", withDesc, err)
	}
	// 只改描述（tone 未出现，保持 custom）
	desc2 := "直接给结论"
	onlyDesc, err := svc.Update(ctx, testUserA, customAgent.ID, UpdateRequest{ToneCustom: &desc2})
	if err != nil || onlyDesc.ToneCustom != desc2 {
		t.Fatalf("只改 tone_custom 应保留 custom 并更新文本，got %+v err=%v", onlyDesc, err)
	}
	// tone 改成固定语气：描述归一空串（拿「跟随」智能体试，不挪动上面
	// 带 custom 描述的智能体，导出导入还要用它）
	switchFixed, err := svc.Update(ctx, testUserA, follow.ID, UpdateRequest{
		Tone: PatchString{Set: true, Value: ToneWarm},
	})
	if err != nil || switchFixed.Tone == nil || *switchFixed.Tone != ToneWarm || switchFixed.ToneCustom != "" {
		t.Fatalf("改成固定语气后描述应归一空串，got %+v err=%v", switchFixed, err)
	}
	// 修改为非法枚举拒绝
	if _, err := svc.Update(ctx, testUserA, follow.ID, UpdateRequest{
		Tone: PatchString{Set: true, Value: "angry"},
	}); err == nil {
		t.Fatal("修改为非法 tone 应被拒绝")
	}

	// 9) 内置智能体恒为「跟随 + 空串」
	builtin, err := svc.GetDTO(ctx, testUserA, BuiltinGeneralID)
	if err != nil || builtin.Tone != nil || builtin.ToneCustom != "" {
		t.Fatalf("内置智能体语气应恒为跟随，got %+v err=%v", builtin, err)
	}

	// 10) 克隆：固定语气与 custom 描述透传，语气指针换新底层数组（克隆体
	// 与来源不共享）；克隆内置智能体得到「跟随 / 空」
	cloned, err := svc.Clone(ctx, testUserA, fixed.ID, CloneRequest{Name: "简洁副本"})
	if err != nil || cloned.Tone == nil || *cloned.Tone != ToneConcise {
		t.Fatalf("克隆应保留固定语气，got %+v err=%v", cloned, err)
	}
	clonedCustom, err := svc.Clone(ctx, testUserA, customAgent.ID, CloneRequest{Name: "自定义副本"})
	if err != nil || clonedCustom.Tone == nil || *clonedCustom.Tone != ToneCustom ||
		clonedCustom.ToneCustom != desc2 {
		t.Fatalf("克隆应透传 custom 与描述，got %+v err=%v", clonedCustom, err)
	}
	if clonedCustom.Tone == customAgent.Tone {
		t.Fatal("克隆体的语气指针不应与来源共享")
	}
	clonedBuiltin, err := svc.Clone(ctx, testUserA, BuiltinGeneralID, CloneRequest{Name: "内置副本"})
	if err != nil || clonedBuiltin.Tone != nil || clonedBuiltin.ToneCustom != "" {
		t.Fatalf("克隆内置应得到跟随/空串，got %+v err=%v", clonedBuiltin, err)
	}

	// 11) 导出、导入透传；旧文档缺省 tone 按「跟随 / 空」导入
	doc, err := svc.Export(ctx, testUserA, customAgent.ID)
	if err != nil || doc.Agent.Tone != ToneCustom || doc.Agent.ToneCustom != desc2 {
		t.Fatalf("导出应带语气设置，got %+v err=%v", doc.Agent, err)
	}
	imported, err := svc.Import(ctx, testUserA, doc)
	if err != nil || imported.Tone == nil || *imported.Tone != ToneCustom || imported.ToneCustom != desc2 {
		t.Fatalf("导入应保留语气设置，got %+v err=%v", imported, err)
	}
	doc.Agent.Tone = ""
	doc.Agent.ToneCustom = ""
	importedDefault, err := svc.Import(ctx, testUserA, doc)
	if err != nil || importedDefault.Tone != nil || importedDefault.ToneCustom != "" {
		t.Fatalf("旧文档缺省语气应导入为跟随，got %+v err=%v", importedDefault, err)
	}
}

// TestApplyToneInvariant 验证组合不变式纯函数的三条规则。
func TestApplyToneInvariant(t *testing.T) {
	// 跟随（空串）：落 NULL、描述清空
	p, c, err := applyToneInvariant("", "x")
	if err != nil || p != nil || c != "" {
		t.Fatalf("跟随应落 NULL 且描述清空，got %+v %q %v", p, c, err)
	}
	// 固定语气：落枚举值、描述清空
	p, c, err = applyToneInvariant(ToneWarm, "x")
	if err != nil || p == nil || *p != ToneWarm || c != "" {
		t.Fatalf("固定语气应落枚举值且描述清空，got %+v %q %v", p, c, err)
	}
	// custom 无描述：422
	if _, _, err := applyToneInvariant(ToneCustom, ""); err == nil {
		t.Fatal("custom 空描述应报错")
	}
}
