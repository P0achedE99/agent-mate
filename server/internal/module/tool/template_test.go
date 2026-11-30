package tool

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// validDef 是模板/校验测试共用的合法定义基底。
func validDef() ToolDefinition {
	return ToolDefinition{
		BaseURL:   "https://api.example.com/v1",
		Method:    MethodGet,
		Path:      "",
		Body:      BodySpec{Type: BodyTypeNone},
		Auth:      AuthSpec{Type: AuthNone},
		Params:    nil,
		TimeoutMS: 10000,
	}
}

// TestResolveArgTypes 各类型的参数校验：类型不符指出参数名，缺失必填 422。
func TestResolveArgTypes(t *testing.T) {
	params := []ToolParameter{
		{Name: "city", Type: ParamString, Required: true, In: InQuery},
		{Name: "count", Type: ParamInteger, In: InQuery},
		{Name: "ratio", Type: ParamNumber, In: InQuery},
		{Name: "verbose", Type: ParamBoolean, In: InQuery},
		{Name: "opt", Type: ParamString, In: InQuery, Default: "dft"},
	}
	argsOf := func(m map[string]any) map[string]any { return m }

	// 正常路径
	v, err := resolveArgs(params, argsOf(map[string]any{
		"city": "北京", "count": float64(5), "ratio": 1.5, "verbose": true,
	}))
	if err != nil {
		t.Fatalf("合法参数不应报错: %v", err)
	}
	if v["city"].text != "北京" || v["count"].text != "5" || v["ratio"].text != "1.5" || v["verbose"].text != "true" {
		t.Fatalf("文本表示不对: %+v", v)
	}
	if _, ok := (v["count"].json).(int64); !ok {
		t.Fatalf("integer 的 JSON 表示应是 int64: %T", v["count"].json)
	}
	// 缺省的可选参数取了默认值
	if v["opt"].text != "dft" {
		t.Fatalf("默认值应生效: %+v", v["opt"])
	}

	// 类型不符 → 422 且指出参数名
	if _, err := resolveArgs(params, map[string]any{"city": "x", "count": "5"}); err == nil ||
		!strings.Contains(errsMsg(err), "count") {
		t.Fatalf("整数传字符串应报错并指出参数名: %v", err)
	}
	if _, err := resolveArgs(params, map[string]any{"city": "x", "verbose": 1.0}); err == nil {
		t.Fatal("布尔传数字应报错")
	}
	if _, err := resolveArgs(params, map[string]any{"city": "x", "ratio": true}); err == nil {
		t.Fatal("数字传布尔应报错")
	}

	// 缺失必填 → 422
	if _, err := resolveArgs(params, map[string]any{}); err == nil ||
		!strings.Contains(errsMsg(err), "city") {
		t.Fatalf("缺必填应报错并指出参数名: %v", err)
	}

	// 未知参数 → 422
	if _, err := resolveArgs(params, map[string]any{"city": "x", "nope": "y"}); err == nil {
		t.Fatal("未知参数应报错")
	}

	// 整数传浮点 → 422
	if _, err := resolveArgs(params, map[string]any{"city": "x", "count": 5.5}); err == nil {
		t.Fatal("整数传 5.5 应报错")
	}
}

// errsMsg 取业务错误的对外说明。
func errsMsg(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestRenderPathLikeGo path 占位符做百分号编码，防参数值破坏路径结构。
func TestRenderPathLikeGo(t *testing.T) {
	args := map[string]argValue{
		"city": {text: "北 京/evil", json: "北 京/evil"},
		"id":   {text: "a?b=c", json: "a?b=c"},
	}
	got, err := renderPath("https://api.example.com/v1", "/w/{city}/x/{id}", args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "https://api.example.com/v1/w/") {
		t.Fatalf("URL 前缀不对: %s", got)
	}
	// 参数值里的 / ? = 必须被编码，不能出现在路径里原样
	if strings.Contains(got, "北 京/evil") || strings.Contains(got, "a?b=c") {
		t.Fatalf("参数值未被编码: %s", got)
	}
	if !strings.Contains(got, "%2F") {
		t.Fatalf("斜杠应被编码: %s", got)
	}
}

// TestRenderQueryPairs 查询参数：独占占位符缺省时整个条目省略；
// 替换值做百分号编码，模板字面量保持原样。
func TestRenderQueryPairs(t *testing.T) {
	args := map[string]argValue{
		"city": {text: "北&京", json: "北&京"},
		"n":    {text: "5", json: int64(5)},
	}
	entries := []KVPair{
		{Name: "q", Value: "{{city}}"},
		{Name: "size", Value: "{{n}}"},
		{Name: "opt", Value: "{{missing}}"}, // 缺省 → 条目省略
		{Name: "mix", Value: "a_{{n}}_b"},   // 部分替换
	}
	got, err := renderQueryPairs(entries, args)
	if err != nil {
		t.Fatal(err)
	}
	gotMap := map[string]string{}
	for _, p := range got {
		gotMap[p[0]] = p[1]
	}
	if gotMap["q"] == "" || strings.Contains(gotMap["q"], "&") {
		t.Fatalf("值应被编码: %q", gotMap["q"])
	}
	if gotMap["size"] != "5" {
		t.Fatalf("数字替换不对: %q", gotMap["size"])
	}
	if _, ok := gotMap["opt"]; ok {
		t.Fatal("缺省可选参数的条目应省略")
	}
	if gotMap["mix"] != "a_5_b" {
		t.Fatalf("部分替换不对: %q", gotMap["mix"])
	}
}

// TestRenderHeaderPairsInject 请求头值出现换行必须被拒绝（CRLF 注入防护）。
func TestRenderHeaderPairsInject(t *testing.T) {
	args := map[string]argValue{
		"evil": {text: "x\r\nSet-Cookie: pwned=1", json: "x"},
	}
	entries := []KVPair{{Name: "X-Trace", Value: "{{evil}}"}}
	if _, err := renderHeaderPairs(entries, args); err == nil {
		t.Fatal("参数值带换行应拒绝")
	}
	// 正常值
	okArgs := map[string]argValue{"trace": {text: "abc-123", json: "abc-123"}}
	got, err := renderHeaderPairs([]KVPair{{Name: "X-Trace", Value: "{{trace}}"}}, okArgs)
	if err != nil || got[0][1] != "abc-123" {
		t.Fatalf("正常替换应通过: %v %v", got, err)
	}
}

// TestRenderBodyJSONTypes JSON 体：独占占位符按类型做 JSON 编码；部分占位符
// 文本替换；缺省可选 → null；参数值不可能破坏 JSON 结构。
func TestRenderBodyJSONTypes(t *testing.T) {
	tpl := `{"city": "{{city}}", "count": "{{count}}", "flag": "{{flag}}", "msg": "您好 {{city}}，欢迎", "opt": "{{missing}}", "nested": {"v": "{{count}}"}}`
	def := &ToolDefinition{Body: BodySpec{Type: BodyTypeJSON, Template: tpl}}
	args := map[string]argValue{
		"city":  {text: `他说:"hi"\`, json: `他说:"hi"\`},
		"count": {text: "5", json: int64(5)},
		"flag":  {text: "true", json: true},
	}
	ct, body, err := renderBody(def, args)
	if err != nil {
		t.Fatal(err)
	}
	if ct != "application/json" {
		t.Fatalf("Content-Type 不对: %s", ct)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("渲染结果不是合法 JSON: %v\n%s", err, body)
	}
	if out["count"] != float64(5) {
		t.Fatalf("独占占位符的数字应是 JSON 数字: %v (%T)", out["count"], out["count"])
	}
	if out["flag"] != true {
		t.Fatalf("独占占位符的布尔应是 JSON 布尔: %v", out["flag"])
	}
	if out["opt"] != nil {
		t.Fatalf("缺省可选应是 null: %v", out["opt"])
	}
	msg, _ := out["msg"].(string)
	if !strings.Contains(msg, `您好 他说:"hi"\，欢迎`) {
		t.Fatalf("部分替换应对文本原样: %q", msg)
	}
	nested, _ := out["nested"].(map[string]any)
	if nested["v"] != float64(5) {
		t.Fatalf("嵌套独占替换不对: %v", nested["v"])
	}
}

// TestRenderBodyForm 表单体：替换值做百分号编码。
func TestRenderBodyForm(t *testing.T) {
	def := &ToolDefinition{Body: BodySpec{Type: BodyTypeForm, Template: "city={{city}}&size={{n}}"}}
	args := map[string]argValue{
		"city": {text: "北 京", json: "北 京"},
		"n":    {text: "5", json: int64(5)},
	}
	ct, body, err := renderBody(def, args)
	if err != nil {
		t.Fatal(err)
	}
	if ct != "application/x-www-form-urlencoded" {
		t.Fatalf("Content-Type 不对: %s", ct)
	}
	if string(body) != "city="+urlEsc("北 京")+"&size=5" {
		t.Fatalf("表单渲染不对: %s", body)
	}
}

// urlEsc 与 template.go 里的编码一致（QueryEscape）。
func urlEsc(s string) string {
	return url.QueryEscape(s)
}

// TestRefsIn 引用提取去重保序。
func TestRefsIn(t *testing.T) {
	refs := refsIn("{{a}}-{{b}}-{{ a }}-{{a}}")
	if len(refs) != 2 || refs[0] != "a" || refs[1] != "b" {
		t.Fatalf("引用提取不对: %v", refs)
	}
	if len(refsIn("no placeholder")) != 0 {
		t.Fatal("无占位符应为空")
	}
}
