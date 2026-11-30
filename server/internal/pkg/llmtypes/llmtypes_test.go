package llmtypes

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMessageTextContent(t *testing.T) {
	m := Message{Role: RoleUser, Content: "你好"}
	if m.TextContent() != "你好" {
		t.Fatal("纯文本消息取文本不对")
	}
	mm := Message{Role: RoleUser, Blocks: []ContentBlock{
		{Type: BlockTypeText, Text: "第一段"},
		{Type: BlockTypeImageURL, ImageURL: &ImageURL{URL: "https://example.com/a.png"}},
		{Type: BlockTypeText, Text: "第二段"},
	}}
	if got := mm.TextContent(); got != "第一段\n第二段" {
		t.Fatalf("多模态取文本得到 %q", got)
	}
}

func TestMessageJSONStable(t *testing.T) {
	m := Message{Role: RoleTool, ToolCallID: "call_1", Content: "结果"}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, key := range []string{`"role":"tool"`, `"tool_call_id":"call_1"`, `"content":"结果"`} {
		if !strings.Contains(s, key) {
			t.Fatalf("JSON 缺 %s: %s", key, s)
		}
	}
}

func TestStreamEventJSONStable(t *testing.T) {
	ev := ToolCallDelta(0, "call_1", "search", `{"qu`)
	b, _ := json.Marshal(ev)
	s := string(b)
	for _, key := range []string{`"type":"tool_call_delta"`, `"tool_index":0`, `"arguments":"{\"qu"`} {
		if !strings.Contains(s, key) {
			t.Fatalf("流式事件 JSON 缺 %s: %s", key, s)
		}
	}
}

func TestEventConstructors(t *testing.T) {
	events := []StreamEvent{
		MessageStart("glm-5"),
		ContentDelta("hi"),
		ReasoningDelta("思考"),
		ToolCallComplete(1, ToolCall{ID: "c", Name: "n", Arguments: "{}"}),
		UsageEvent(Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15, CachedTokens: 3, ReasoningTokens: 4}),
		FinishEvent(FinishToolCalls, nil),
		ErrorEvent("upstream_500", "上游出错"),
	}
	for _, ev := range events {
		if ev.Type == "" {
			t.Fatalf("事件缺 Type: %+v", ev)
		}
		if _, err := json.Marshal(ev); err != nil {
			t.Fatalf("序列化失败: %v", err)
		}
	}
}

func TestFinishReasons(t *testing.T) {
	want := map[FinishReason]bool{
		FinishStop: true, FinishToolCalls: true, FinishLength: true, FinishContentFilter: true,
	}
	if len(want) != 4 {
		t.Fatal("结束原因应完整")
	}
}

func TestToolChoiceAndRequestOptions(t *testing.T) {
	temp := 0.7
	opts := RequestOptions{
		Model:           "glm-5",
		Temperature:     &temp,
		MaxOutputTokens: 1024,
		Stop:            []string{"\n\n"},
		Stream:          true,
		Tools: []ToolDefinition{{
			Name:        "search",
			Description: "联网搜索",
			Parameters:  json.RawMessage(`{"type":"object"}`),
		}},
		ToolChoice: &ToolChoice{Mode: ToolChoiceAuto},
	}
	if opts.Tools[0].Name != "search" || opts.ToolChoice.Mode != ToolChoiceAuto {
		t.Fatalf("选项不对: %+v", opts)
	}
}
