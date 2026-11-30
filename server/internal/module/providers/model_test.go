package providers

import (
	"testing"
)

// MaskKey：保留前 3 位和后 4 位；不足 10 位整体打码。
func TestMaskKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"sk-abcdefgh12345678", "sk-...5678"},
		{"0123456789", "012...6789"},
		{"short", "******"},
		{"123456789", "******"}, // 9 位不足 10
		{"", "******"},          // 空串同样打码
	}
	for _, c := range cases {
		if got := MaskKey(c.in); got != c.want {
			t.Errorf("MaskKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestValidateCapabilities(t *testing.T) {
	if err := validateCapabilities([]string{CapChat, CapEmbedding, CapRerank}); err != nil {
		t.Fatalf("合法能力不应报错: %v", err)
	}
	if err := validateCapabilities([]string{"chat", "chat"}); err == nil {
		t.Fatal("重复能力应报错")
	}
	if err := validateCapabilities([]string{"nope"}); err == nil {
		t.Fatal("未知能力应报错")
	}
	if err := validateCapabilities(nil); err == nil {
		t.Fatal("空能力应报错")
	}
}

func TestValidateModels(t *testing.T) {
	ok := []ModelDTO{{ModelID: "glm-5.4", DisplayName: "GLM", Capabilities: []string{CapChat}}}
	if err := validateModels(ok); err != nil {
		t.Fatalf("合法模型不应报错: %v", err)
	}
	if err := validateModels([]ModelDTO{{ModelID: "", DisplayName: "x", Capabilities: []string{CapChat}}}); err == nil {
		t.Fatal("空 model_id 应报错")
	}
	if err := validateModels([]ModelDTO{{ModelID: "m", DisplayName: "x", Capabilities: nil}}); err == nil {
		t.Fatal("模型能力为空应报错")
	}
	dup := []ModelDTO{
		{ModelID: "m", DisplayName: "a", Capabilities: []string{CapChat}},
		{ModelID: "m", DisplayName: "b", Capabilities: []string{CapChat}},
	}
	if err := validateModels(dup); err == nil {
		t.Fatal("重复模型 ID 应报错")
	}
	long := make([]byte, 129)
	for i := range long {
		long[i] = 'a'
	}
	if err := validateModels([]ModelDTO{{ModelID: string(long), DisplayName: "x", Capabilities: []string{CapChat}}}); err == nil {
		t.Fatal("超长 model_id 应报错")
	}
}

func TestValidateType(t *testing.T) {
	for _, typ := range []string{"openai_compatible", "anthropic", "gemini", "deepseek_tools"} {
		if err := validateType(typ); err != nil {
			t.Errorf("类型 %s 应合法: %v", typ, err)
		}
	}
	if err := validateType("made_up"); err == nil {
		t.Fatal("未知类型应报错")
	}
}

func TestToModelRecordsRoundTrip(t *testing.T) {
	dto := []ModelDTO{{ModelID: "m1", DisplayName: "模型一", Capabilities: []string{CapChat}}}
	recs := toModelRecords(dto)
	if len(recs) != 1 || recs[0].ID != "m1" || recs[0].Label != "模型一" || recs[0].Capabilities[0] != CapChat {
		t.Fatalf("记录转换不对: %+v", recs)
	}
	p := Provider{Models: recs, Capabilities: CapabilityList{CapChat}}
	back := toDTO(p)
	if back.Models[0].ModelID != "m1" || back.Models[0].DisplayName != "模型一" || back.Capabilities[0] != CapChat {
		t.Fatalf("DTO 转换不对: %+v", back)
	}
}
