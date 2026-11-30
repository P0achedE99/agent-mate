package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// ---- 计算器 ----

func TestCalculatorEval(t *testing.T) {
	okCases := []struct {
		in   string
		want float64
	}{
		{"1+2", 3},
		{"2+3*4", 14},
		{"(2+3)*4", 20},
		{"10/4", 2.5},
		{"10%3", 1},
		{"2^10", 1024},
		{"2^3^2", 512}, // 乘方右结合
		{"-3^2", -9},   // 一元负号优先级低于乘方
		{"2*-3", -6},
		{"2^-2", 0.25},
		{"7 - 3 + 2", 6},
		{"100-10-5", 85},
		{"abs(-5)", 5},
		{"sqrt(9)", 3},
		{"ln(e)", 1},
		{"log(100)", 2},
		{"exp(0)", 1},
		{"round(3.5)", 4},
		{"round(-2.5)", -3},
		{"floor(2.7)", 2},
		{"ceil(2.1)", 3},
		{"sin(pi/2)", 1},
		{"cos(0)", 1},
		{"tan(0)", 0},
		{"pi*2", 2 * math.Pi},
		{"e", math.E},
		{"(1+2)*(3+4)", 21},
		{" 1 + 2 ", 3}, // 允许空格
		{"2e3", 2000},  // 科学计数法
	}
	for _, tc := range okCases {
		got, err := EvalExpression(tc.in)
		if err != nil {
			t.Fatalf("%q 求值出错：%v", tc.in, err)
		}
		if math.Abs(got-tc.want) > 1e-9 {
			t.Fatalf("%q = %v，期望 %v", tc.in, got, tc.want)
		}
	}
	errCases := []string{
		"",         // 空
		"   ",      // 只有空格
		"1+",       // 不完整
		"+1",       // 不支持前导正号之外的一元加开头？容忍显式正号，见下
		"abc",      // 无法识别的名称
		"1 @ 2",    // 非法字符
		"1//2",     // 语法错误
		"1/(2-2)",  // 除零
		"5%0",      // 取余除零
		"sqrt(-1)", // 开方负数
		"ln(0)",    // 对数非正数
		"log(0)",   // 对数非正数
		"foo(1)",   // 未知函数
		"pi(1)",    // 常量不能当函数
		"(1+2",     // 括号不匹配
		"1+2)",     // 多余的右括号
		"1.2.3",    // 数字格式错
		"2e",       // 指数不完整
		"1 2",      // 缺运算符
		"sin",      // 函数缺括号
		"1e2e3",    // 数字格式错
		"中文",       // 非法字符
	}
	for _, in := range errCases {
		if in == "+1" {
			if v, err := EvalExpression(in); err != nil || v != 1 {
				t.Fatalf("显式正号应被容忍：%v %v", v, err)
			}
			continue
		}
		if _, err := EvalExpression(in); err == nil {
			t.Fatalf("%q 应当报错", in)
		}
	}
}

func TestCalculatorNumberFormat(t *testing.T) {
	// 浮点噪声应被掩掉
	v, err := EvalExpression("0.1+0.2")
	if err != nil {
		t.Fatalf("求值出错：%v", err)
	}
	if s := formatCalcNumber(v); s != "0.3" {
		t.Fatalf("0.1+0.2 格式化 = %s，期望 0.3", s)
	}
	if s := formatCalcNumber(1e13); s != "10000000000000" {
		t.Fatalf("大整数格式化 = %s", s)
	}
	if s := formatCalcNumber(-0.0); s != "0" {
		t.Fatalf("负零格式化 = %s", s)
	}
}

func TestCalculatorToolExecute(t *testing.T) {
	tl := NewCalculatorTool()
	if tl.Name() != "calculator" || tl.Sensitive() {
		t.Fatalf("元信息不对：%s %v", tl.Name(), tl.Sensitive())
	}
	res, err := tl.Execute(context.Background(), json.RawMessage(`{"expression":"1+2"}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	if res.Content != "1+2 = 3" {
		t.Fatalf("Content = %q", res.Content)
	}
	if res.Summary != "计算结果 3" {
		t.Fatalf("Summary = %q", res.Summary)
	}
	// 非法输入给出中文错误
	for _, args := range []string{`{}`, `{"expression":""}`, `{"expression":"1/0"}`, `not json`, `null`} {
		_, err := tl.Execute(context.Background(), json.RawMessage(args))
		if err == nil {
			t.Fatalf("参数 %q 应当报错", args)
		}
	}
}

// ---- 时间 ----

func TestTimeToolDefaultTimezone(t *testing.T) {
	tl := NewTimeTool()
	res, err := tl.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	if !strings.Contains(res.Content, "当前时间：") || !strings.Contains(res.Content, "星期") {
		t.Fatalf("Content = %q", res.Content)
	}
	if !strings.Contains(res.Content, "上午") && !strings.Contains(res.Content, "下午") {
		t.Fatalf("Content 缺少时段：%q", res.Content)
	}
	// 默认时区 Asia/Shanghai，RFC 3339 带东八区偏移
	lines := strings.Split(res.Content, "\n")
	stamp := strings.TrimPrefix(lines[0], "当前时间：")
	if !strings.Contains(stamp, "+08:00") {
		t.Fatalf("默认时区偏移不对：%q", stamp)
	}
	if _, err := time.Parse(time.RFC3339, stamp); err != nil {
		t.Fatalf("时间不是合法的 RFC 3339：%q（%v）", stamp, err)
	}
	// 空参数也走默认时区
	res2, err := tl.Execute(context.Background(), nil)
	if err != nil || !strings.Contains(res2.Content, "+08:00") {
		t.Fatalf("空参数应使用默认时区：%+v %v", res2, err)
	}
}

func TestTimeToolExplicitTimezone(t *testing.T) {
	tl := NewTimeTool()
	res, err := tl.Execute(context.Background(), json.RawMessage(`{"timezone":"America/New_York"}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	// 纽约偏移随夏令时在 -05:00 与 -04:00 之间
	if !strings.Contains(res.Content, "-05:00") && !strings.Contains(res.Content, "-04:00") {
		t.Fatalf("指定时区偏移不对：%q", res.Content)
	}
	// 同一时刻不同时区的小时应不同（上海与纽约差 12~13 小时）
	sh, err := tl.Execute(context.Background(), json.RawMessage(`{"timezone":"Asia/Shanghai"}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	nyHour := extractHour(t, res.Content)
	shHour := extractHour(t, sh.Content)
	// 上海比纽约快 12（夏令时）到 13（冬令时）小时，换算到 0..23 后是差 11 到 12
	diff := (nyHour - shHour + 24) % 24
	if diff != 11 && diff != 12 {
		t.Fatalf("时差 = %d 小时，期望 11 或 12", diff)
	}
}

func extractHour(t *testing.T, content string) int {
	t.Helper()
	line := strings.SplitN(content, "\n", 2)[0]
	stamp := strings.TrimPrefix(line, "当前时间：")
	tm, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatalf("时间解析失败：%q（%v）", stamp, err)
	}
	return tm.Hour()
}

func TestTimeToolInvalidTimezone(t *testing.T) {
	tl := NewTimeTool()
	_, err := tl.Execute(context.Background(), json.RawMessage(`{"timezone":"Mars/Phobos"}`))
	if err == nil || !strings.Contains(err.Error(), "时区") {
		t.Fatalf("非法时区应报中文错误：%v", err)
	}
	_, err = tl.Execute(context.Background(), json.RawMessage(`[1,2]`))
	if err == nil || !strings.Contains(err.Error(), "参数") {
		t.Fatalf("非对象参数应报中文错误：%v", err)
	}
}

// ---- 联网搜索 ----

func TestWebSearchTool(t *testing.T) {
	var (
		gotQuery  string
		gotCount  int
		callCount int
	)
	fn := func(_ context.Context, query string, count int) ([]WebSearchItem, error) {
		gotQuery, gotCount = query, count
		callCount++
		return []WebSearchItem{
			{Title: "标题一", URL: "https://a.example/1", Snippet: "摘要一", SiteName: "站点A"},
			{Title: "标题二", URL: "https://b.example/2", Summary: "概要二"},
		}, nil
	}
	tl := NewWebSearchTool(fn)
	res, err := tl.Execute(context.Background(), json.RawMessage(`{"query":"golang","count":2}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	if gotQuery != "golang" || gotCount != 2 {
		t.Fatalf("传给搜索函数的参数 = %q, %d", gotQuery, gotCount)
	}
	if !strings.Contains(res.Content, "1. 标题一") || !strings.Contains(res.Content, "链接：https://a.example/1") || !strings.Contains(res.Content, "摘要：摘要一") {
		t.Fatalf("Content = %q", res.Content)
	}
	if res.Summary != "搜索「golang」返回 2 条结果" {
		t.Fatalf("Summary = %q", res.Summary)
	}
	if len(res.Citations) != 2 {
		t.Fatalf("引用数 = %d", len(res.Citations))
	}
	if res.Citations[0].URL == nil || *res.Citations[0].URL != "https://a.example/1" || *res.Citations[0].Snippet != "摘要一" {
		t.Fatalf("引用 0 = %+v", res.Citations[0])
	}
	if res.Citations[1].Snippet == nil || *res.Citations[1].Snippet != "概要二" {
		t.Fatalf("引用 1 应回退到 Summary：%+v", res.Citations[1])
	}

	// count 缺省时取 5
	if _, err := tl.Execute(context.Background(), json.RawMessage(`{"query":"x"}`)); err != nil || gotCount != 5 {
		t.Fatalf("缺省 count 应为 5：%d %v", gotCount, err)
	}

	// 空结果
	fn2 := func(_ context.Context, _ string, _ int) ([]WebSearchItem, error) { return nil, nil }
	tl2 := NewWebSearchTool(fn2)
	res2, err := tl2.Execute(context.Background(), json.RawMessage(`{"query":"x"}`))
	if err != nil || !strings.Contains(res2.Content, "没有找到") {
		t.Fatalf("空结果应友好说明：%+v %v", res2, err)
	}

	// 搜索函数的错误原样返回
	fnErr := func(_ context.Context, _ string, _ int) ([]WebSearchItem, error) {
		return nil, errors.New("服务不可用")
	}
	tl3 := NewWebSearchTool(fnErr)
	if _, err := tl3.Execute(context.Background(), json.RawMessage(`{"query":"x"}`)); err == nil {
		t.Fatal("搜索失败应返回错误")
	}
}

func TestWebSearchToolValidation(t *testing.T) {
	fn := func(_ context.Context, _ string, _ int) ([]WebSearchItem, error) { return nil, nil }
	tl := NewWebSearchTool(fn)
	if tl.Name() != "web_search" || tl.Sensitive() {
		t.Fatalf("元信息不对：%s %v", tl.Name(), tl.Sensitive())
	}
	bad := []string{
		`{}`,                       // 缺 query
		`{"query":""}`,             // 空 query
		`{"query":"x","count":0}`,  // 越界
		`{"query":"x","count":11}`, // 越界
		`not json`,                 // 非法 JSON
	}
	for _, args := range bad {
		if _, err := tl.Execute(context.Background(), json.RawMessage(args)); err == nil {
			t.Fatalf("参数 %q 应当报错", args)
		}
	}
	// count 边界值合法
	for _, c := range []int{1, 10} {
		args, _ := json.Marshal(map[string]any{"query": "x", "count": c})
		if _, err := tl.Execute(context.Background(), args); err != nil {
			t.Fatalf("count=%d 应合法：%v", c, err)
		}
	}
}

// ---- 网页抓取 ----

func TestFetchTool(t *testing.T) {
	fn := func(_ context.Context, url string) (string, string, error) {
		if url != "https://example.com/a" {
			return "", "", errors.New("地址不对")
		}
		return "示例标题", "这是正文内容。", nil
	}
	tl := NewFetchTool(fn)
	res, err := tl.Execute(context.Background(), json.RawMessage(`{"url":"https://example.com/a"}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	if !strings.Contains(res.Content, "标题：示例标题") || !strings.Contains(res.Content, "这是正文内容。") {
		t.Fatalf("Content = %q", res.Content)
	}
	if res.Summary != "已抓取网页「示例标题」" {
		t.Fatalf("Summary = %q", res.Summary)
	}
	if len(res.Citations) != 1 || res.Citations[0].URL == nil || *res.Citations[0].URL != "https://example.com/a" {
		t.Fatalf("引用 = %+v", res.Citations)
	}

	// 无标题时摘要回退到字符数
	fnNoTitle := func(_ context.Context, _ string) (string, string, error) { return "", "内容", nil }
	tl2 := NewFetchTool(fnNoTitle)
	res2, err := tl2.Execute(context.Background(), json.RawMessage(`{"url":"https://example.com"}`))
	if err != nil || !strings.Contains(res2.Summary, "字符") {
		t.Fatalf("无标题摘要 = %q %v", res2.Summary, err)
	}

	// 抓取函数的错误原样返回
	fnErr := func(_ context.Context, _ string) (string, string, error) { return "", "", errors.New("连接失败") }
	tl3 := NewFetchTool(fnErr)
	if _, err := tl3.Execute(context.Background(), json.RawMessage(`{"url":"https://example.com"}`)); err == nil {
		t.Fatal("抓取失败应返回错误")
	}
}

func TestFetchToolTruncatesLongContent(t *testing.T) {
	long := strings.Repeat("字", 25000)
	fn := func(_ context.Context, _ string) (string, string, error) { return "长文", long, nil }
	tl := NewFetchTool(fn)
	res, err := tl.Execute(context.Background(), json.RawMessage(`{"url":"https://example.com"}`))
	if err != nil {
		t.Fatalf("执行出错：%v", err)
	}
	if !strings.Contains(res.Content, "已截断") || !strings.Contains(res.Content, "25000") {
		t.Fatalf("应注明截断：%q", res.Content[len(res.Content)-200:])
	}
	// 回填正文 = 标题行 + 20000 字符 + 截断说明，不超过 20000 字符太多
	if got := utf8.RuneCountInString(res.Content); got > maxFetchRunes+200 {
		t.Fatalf("截断后长度 = %d", got)
	}
}

func TestFetchToolValidation(t *testing.T) {
	tl := NewFetchTool(func(_ context.Context, _ string) (string, string, error) { return "", "", nil })
	if tl.Name() != "fetch_url" || tl.Sensitive() {
		t.Fatalf("元信息不对：%s %v", tl.Name(), tl.Sensitive())
	}
	bad := []string{
		`{}`,                          // 缺 url
		`{"url":""}`,                  // 空 url
		`{"url":"ftp://example.com"}`, // 非 http(s)
		`not json`,
	}
	for _, args := range bad {
		if _, err := tl.Execute(context.Background(), json.RawMessage(args)); err == nil {
			t.Fatalf("参数 %q 应当报错", args)
		}
	}
}

// ---- FuncTool 与 ToolDefinitions ----

func TestFuncTool(t *testing.T) {
	ft := NewFuncTool("my_tool", "我的工具", json.RawMessage(`{"type":"object"}`), true,
		func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
			return ToolResult{Content: "函数结果"}, nil
		})
	var tl Tool = ft
	if tl.Name() != "my_tool" || tl.Description() != "我的工具" || !tl.Sensitive() {
		t.Fatalf("FuncTool 元信息不对：%+v", tl)
	}
	res, err := tl.Execute(context.Background(), nil)
	if err != nil || res.Content != "函数结果" {
		t.Fatalf("FuncTool 执行 = %+v %v", res, err)
	}
}

func TestToolDefinitions(t *testing.T) {
	tools := []Tool{NewTimeTool(), NewCalculatorTool()}
	defs := ToolDefinitions(tools)
	if len(defs) != 2 {
		t.Fatalf("定义数 = %d", len(defs))
	}
	if defs[0].Name != "get_current_time" || defs[1].Name != "calculator" {
		t.Fatalf("定义名 = %s, %s", defs[0].Name, defs[1].Name)
	}
	if defs[1].Description == "" || len(defs[1].Parameters) == 0 {
		t.Fatal("定义应带描述与参数 schema")
	}
	if ToolDefinitions(nil) == nil || len(ToolDefinitions(nil)) != 0 {
		t.Fatal("空工具列表应返回空切片")
	}
}
