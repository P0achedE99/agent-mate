package agents

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
)

// TestBuiltinPresetsComplete 断言八个内置智能体齐备、ID 合法且互不相同、
// 提示词长度在要求范围内（200..500 字）且互不相同、工具都在已知清单里。
func TestBuiltinPresetsComplete(t *testing.T) {
	list := BuiltinList()
	if len(list) != 8 {
		t.Fatalf("内置智能体应有 8 个，实际 %d", len(list))
	}

	wantNames := map[string]bool{
		"通用助手": false, "写作助手": false, "翻译助手": false, "代码助手": false,
		"文档解读": false, "苏格拉底模式": false, "反方辩手": false, "代笔助手": false,
	}

	seenIDs := map[string]bool{}
	seenPrompts := map[string]bool{}
	knownTools := map[string]bool{}
	for _, k := range KnownTools {
		knownTools[k] = true
	}

	for _, p := range list {
		// 名称齐备
		if _, ok := wantNames[p.Name]; !ok {
			t.Fatalf("未知内置名称 %q", p.Name)
		}
		wantNames[p.Name] = true

		// ID 是合法 UUID 且互不相同，is_builtin 恒真、无归属用户
		if _, err := uuid.Parse(p.ID); err != nil {
			t.Fatalf("内置 ID %q 不是合法 UUID: %v", p.ID, err)
		}
		if seenIDs[p.ID] {
			t.Fatalf("内置 ID 重复: %s", p.ID)
		}
		seenIDs[p.ID] = true
		if !p.IsBuiltin || p.UserID != "" {
			t.Fatalf("内置智能体标记不对: %+v", p)
		}

		// 提示词：200..500 字、互不相同
		n := utf8.RuneCountInString(p.SystemPrompt)
		if n < 200 || n > 500 {
			t.Fatalf("%s 的提示词长度 %d 不在 200..500 范围内", p.Name, n)
		}
		if seenPrompts[p.SystemPrompt] {
			t.Fatalf("%s 的提示词与其他内置智能体重复", p.Name)
		}
		seenPrompts[p.SystemPrompt] = true

		// 描述不超契约上限
		if utf8.RuneCountInString(p.Description) > 200 {
			t.Fatalf("%s 的描述超过 200 字", p.Name)
		}

		// 推荐问题恰好三条且非空
		if len(p.SuggestedQuestions) != 3 {
			t.Fatalf("%s 的推荐问题应有 3 条，实际 %d", p.Name, len(p.SuggestedQuestions))
		}
		for _, q := range p.SuggestedQuestions {
			if strings.TrimSpace(q) == "" {
				t.Fatalf("%s 的推荐问题有空白项", p.Name)
			}
		}

		// 启用工具都在四个已知工具之内
		for _, tool := range p.EnabledTools {
			if !knownTools[tool] {
				t.Fatalf("%s 启用了未知工具 %q", p.Name, tool)
			}
		}

		// 模型参数在契约范围内；内置的 provider_id/model_id 为空串
		if p.ModelConfig.ProviderID != "" || p.ModelConfig.ModelID != "" {
			t.Fatalf("%s 的内置模型配置应为空渠道", p.Name)
		}
		if p.ModelConfig.Temperature < 0 || p.ModelConfig.Temperature > 2 {
			t.Fatalf("%s 温度超出范围: %v", p.Name, p.ModelConfig.Temperature)
		}
		if p.ModelConfig.TopP < 0 || p.ModelConfig.TopP > 1 {
			t.Fatalf("%s top_p 超出范围: %v", p.Name, p.ModelConfig.TopP)
		}
		if p.ModelConfig.MaxOutputTokens < 1 {
			t.Fatalf("%s 最大输出 token 数不合法: %d", p.Name, p.ModelConfig.MaxOutputTokens)
		}
	}

	for name, seen := range wantNames {
		if !seen {
			t.Fatalf("缺少内置智能体 %s", name)
		}
	}
}

// TestFindBuiltin 按固定 ID 能取到对应预设，未知 ID 取不到。
func TestFindBuiltin(t *testing.T) {
	p := findBuiltin(BuiltinSocraticID)
	if p == nil {
		t.Fatal("按固定 ID 应能取到苏格拉底模式")
	}
	if p.Name != "苏格拉底模式" {
		t.Fatalf("取到的名称不对: %s", p.Name)
	}
	// 返回的是副本，改副本不影响预设表
	p.Name = "改过"
	if findBuiltin(BuiltinSocraticID).Name == "改过" {
		t.Fatal("findBuiltin 应返回副本")
	}
	if findBuiltin("0197b7e0-0000-7000-8000-0000000000ff") != nil {
		t.Fatal("未知 ID 应取不到内置智能体")
	}
}
