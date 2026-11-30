package registry

import (
	"encoding/json"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/module/tool"
)

// 编译期断言之外再验证参数 schema 的换算形状：给模型看的定义要忠实于
// 工具模块校验过的结构化参数清单。
func TestParamsToSchema(t *testing.T) {
	schema := paramsToSchema([]tool.ToolParameter{
		{Name: "city", Type: tool.ParamString, Required: true, Description: "城市名"},
		{Name: "verbose", Type: tool.ParamBoolean},
	})
	var got struct {
		Type       string                    `json:"type"`
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(schema, &got); err != nil {
		t.Fatalf("schema 应为合法 JSON: %v", err)
	}
	if got.Type != "object" {
		t.Fatalf("顶层 type 应为 object: %s", schema)
	}
	city := got.Properties["city"]
	if city["type"] != "string" || city["description"] != "城市名" {
		t.Fatalf("city 属性不对: %v", city)
	}
	if verbose := got.Properties["verbose"]; verbose["type"] != "boolean" {
		t.Fatalf("verbose 属性不对: %v", verbose)
	}
	if len(got.Required) != 1 || got.Required[0] != "city" {
		t.Fatalf("required 应只含必填参数: %v", got.Required)
	}

	// 没有参数时输出空属性表
	if empty := string(paramsToSchema(nil)); !strings.Contains(empty, `"properties":{}`) {
		t.Fatalf("空参数清单应输出空属性表: %s", empty)
	}
}
