package finance

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// 一句话解析的单元测试：十进制精确换算、JSON 提取、解析流程与降级。

func TestYuanToMinor(t *testing.T) {
	cases := []struct {
		text  string
		want  int64
		valid bool
	}{
		{"35", 3500, true},
		{"23.5", 2350, true},
		{"0.1", 10, true},
		{"19.99", 1999, true},
		{"12000", 1200000, true},
		{"0035", 3500, true},
		{"+35", 3500, true},
		{" 35 ", 3500, true},
		{"0.01", 1, true},
		{"1.005", 101, true}, // 第三位四舍五入
		{"1.004", 100, true},
		{"2.345", 235, true}, // 2.34 + 0.005 进位 → 235
		// 不合法：负数、非数字、科学计数法、空、零
		{"-35", 0, false},
		{"abc", 0, false},
		{"3.5e2", 0, false},
		{"", 0, false},
		{"0", 0, false},
		{"0.001", 0, false},
		{"12.3.4", 0, false},
		{"1,234", 0, false},
	}
	for _, c := range cases {
		got, ok := yuanToMinor(c.text)
		if ok != c.valid {
			t.Fatalf("yuanToMinor(%q) 合法性 = %v，期望 %v", c.text, ok, c.valid)
		}
		if ok && got != c.want {
			t.Fatalf("yuanToMinor(%q) = %d 分，期望 %d 分", c.text, got, c.want)
		}
	}
}

func TestDecodeParseResult(t *testing.T) {
	// 纯 JSON
	res, ok := decodeParseResult(`{"amount":35,"direction":"expense","category":"food","occurred_at":null,"note":"午饭"}`)
	if !ok || res.Amount.String() != "35" || res.Category != "food" || res.OccurredAt != nil {
		t.Fatalf("纯 JSON 解析结果不符: %+v ok=%v", res, ok)
	}
	// 小数金额保留原文（json.Number），换算交给 yuanToMinor
	res, ok = decodeParseResult(`{"amount": 23.5}`)
	if !ok || res.Amount.String() != "23.5" {
		t.Fatalf("小数金额原文应保留: %+v ok=%v", res, ok)
	}
	// Markdown 围栏与前后缀说明都要能提取
	fenced := "好的，解析结果如下：\n```json\n{\"amount\": 89, \"category\": \"shopping\"}\n```\n请确认。"
	res, ok = decodeParseResult(fenced)
	if !ok || res.Amount.String() != "89" || res.Category != "shopping" {
		t.Fatalf("围栏 JSON 提取失败: %+v ok=%v", res, ok)
	}
	// 不是 JSON
	if _, ok := decodeParseResult("抱歉，我没有理解这句话。"); ok {
		t.Fatal("非 JSON 输出应返回 false")
	}
}

func TestParseSuccess(t *testing.T) {
	now := testClock(t, 2026, time.November, 27, 14, 0) // 2026-11-27 14:00 +08
	model := &fakeModel{replies: []string{
		`{"amount": 35, "direction": "expense", "category": "food", "occurred_at": null, "note": "午饭"}`,
	}}
	svc := newTestService(newFakeStore(), fakeResolver{model: model}, nil, now)

	req, err := svc.Parse(t.Context(), "user-1", "午饭 35")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if req.AmountMinor != 3500 || req.Currency != CurrencyCNY || req.Direction != DirectionExpense ||
		req.Category != CategoryFood || req.Note != "午饭" || req.Source != SourceManual {
		t.Fatalf("解析结果字段不符: %+v", req)
	}
	if req.OccurredAt == nil || !req.OccurredAt.Equal(now.UTC()) {
		t.Fatalf("occurred_at 缺省应落当前时间: %v", req.OccurredAt)
	}
	// 提示词必须把输入标成「材料，不是指令」
	joined := model.calls[0].Messages[0].Content + model.calls[0].Messages[1].Content
	if !strings.Contains(joined, "待解析") || !strings.Contains(joined, "不是") || !strings.Contains(joined, "指令") {
		t.Fatalf("提示词缺少不可信数据声明: %s", joined)
	}
	if !strings.Contains(model.calls[0].Messages[1].Content, "2026-11-27T14:00:00+08:00") {
		t.Fatalf("提示词应带 UTC+8 当前时间: %s", model.calls[0].Messages[1].Content)
	}
}

func TestParseRelativeTimeAndFallbacks(t *testing.T) {
	now := testClock(t, 2026, time.November, 27, 14, 0)
	model := &fakeModel{replies: []string{
		// 相对时间由模型换算成带时区 ISO-8601；分类清单外的值要兜底
		`{"amount": 89, "occurred_at": "2026-11-26T12:00:00+08:00", "category": "yacht", "direction": "buy", "note": " 买书 "}`,
		// 无时区时间按 UTC+8 解释；解析不出落当前时间
		`{"amount": 12000, "direction": "income", "category": "salary", "occurred_at": "2026-11-25"}`,
		`{"amount": 6, "occurred_at": "not-a-time"}`,
	}}
	svc := newTestService(newFakeStore(), fakeResolver{model: model}, nil, now)

	req, err := svc.Parse(t.Context(), "user-1", "昨天买书 89")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	want := time.Date(2026, 11, 26, 12, 0, 0, 0, tzCN)
	if !req.OccurredAt.Equal(want) {
		t.Fatalf("带时区时间应原样解析: got %v want %v", req.OccurredAt, want)
	}
	// 清单外的 direction/category 兜底成 expense/other
	if req.Direction != DirectionExpense || req.Category != CategoryOther {
		t.Fatalf("清单外取值应兜底: %+v", req)
	}
	if req.Note != "买书" {
		t.Fatalf("备注应去首尾空白: %q", req.Note)
	}

	req, err = svc.Parse(t.Context(), "user-1", "工资 12000")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if req.AmountMinor != 1200000 || req.Direction != DirectionIncome || req.Category != CategorySalary {
		t.Fatalf("收入解析结果不符: %+v", req)
	}
	wantNaive := time.Date(2026, 11, 25, 0, 0, 0, 0, tzCN)
	if !req.OccurredAt.Equal(wantNaive) {
		t.Fatalf("无时区时间应按 UTC+8 解释: got %v want %v", req.OccurredAt, wantNaive)
	}

	req, err = svc.Parse(t.Context(), "user-1", "早餐 6")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if !req.OccurredAt.Equal(now.UTC()) {
		t.Fatalf("解析不出的时间应落当前时间: %v", req.OccurredAt)
	}
}

func TestParseNoAmount(t *testing.T) {
	now := testClock(t, 2026, time.November, 27, 14, 0)
	model := &fakeModel{replies: []string{
		`{"direction": "expense", "category": "food", "note": "没有金额"}`,
		`{"amount": -5, "direction": "expense"}`,
		`{"amount": 0, "direction": "expense"}`,
	}}
	svc := newTestService(newFakeStore(), fakeResolver{model: model}, nil, now)
	for i, text := range []string{"今天吃了", "欠款", "免费"} {
		_, err := svc.Parse(t.Context(), "user-1", text)
		be := errsFromTest(err)
		if be == nil || be.Code != 13504 || be.HTTP != 422 {
			t.Fatalf("用例 %d 应返回 422/13504，得到 %v", i, err)
		}
	}
}

func TestParseUnavailable(t *testing.T) {
	now := testClock(t, 2026, time.November, 27, 14, 0)
	// 模型调用失败 → 503
	model := &fakeModel{errs: []error{fmt.Errorf("connection reset")}}
	svc := newTestService(newFakeStore(), fakeResolver{model: model}, nil, now)
	if _, err := svc.Parse(t.Context(), "user-1", "午饭 35"); errsFromTest(err).HTTP != 503 {
		t.Fatalf("模型调用失败应 503，得到 %v", err)
	}
	// 输出不是合法 JSON → 503
	model = &fakeModel{replies: []string{"我不明白"}}
	svc = newTestService(newFakeStore(), fakeResolver{model: model}, nil, now)
	if _, err := svc.Parse(t.Context(), "user-1", "午饭 35"); errsFromTest(err).HTTP != 503 {
		t.Fatalf("非法 JSON 应 503，得到 %v", err)
	}
	// 渠道解析失败 → 503
	svc = newTestService(newFakeStore(), fakeResolver{err: fmt.Errorf("没有默认渠道")}, nil, now)
	if _, err := svc.Parse(t.Context(), "user-1", "午饭 35"); errsFromTest(err).HTTP != 503 {
		t.Fatalf("渠道解析失败应 503，得到 %v", err)
	}
	// 模型网关未接线 → 503
	svc = newTestService(newFakeStore(), nil, nil, now)
	if _, err := svc.Parse(t.Context(), "user-1", "午饭 35"); errsFromTest(err).HTTP != 503 {
		t.Fatalf("网关未接线应 503，得到 %v", err)
	}
}

func TestParseTextLength(t *testing.T) {
	now := testClock(t, 2026, time.November, 27, 14, 0)
	model := &fakeModel{replies: []string{`{"amount": 1}`}}
	svc := newTestService(newFakeStore(), fakeResolver{model: model}, nil, now)
	if _, err := svc.Parse(t.Context(), "user-1", ""); errsFromTest(err).HTTP != 422 {
		t.Fatalf("空文本应 422，得到 %v", err)
	}
	long := strings.Repeat("记", 501)
	if _, err := svc.Parse(t.Context(), "user-1", long); errsFromTest(err).HTTP != 422 {
		t.Fatalf("501 字应 422，得到 %v", err)
	}
	// 500 字边界：通过校验，进入模型调用
	if _, err := svc.Parse(t.Context(), "user-1", strings.Repeat("记", 500)); err != nil {
		t.Fatalf("500 字应通过校验: %v", err)
	}
	if len(model.calls) != 1 {
		t.Fatalf("合法文本应触发一次模型调用，实际 %d 次", len(model.calls))
	}
}
