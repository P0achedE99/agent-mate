package automation

import (
	"testing"
	"time"
)

// cron_test.go：表达式解析与 NextRunAfter 的语义。基准时刻固定为
// 2026-11-27（周五）10:15:30 UTC+8，期望值都是手算的（全部换算成 UTC+8
// 比较；NextRunAfter 返回值的 Location 是 cronTZ）。
var cronBase = time.Date(2026, 11, 27, 10, 15, 30, 0, cronTZ)

// mustNext 断言 expr 在 base 之后存在下一次触发时间并返回它。
func mustNext(t *testing.T, expr string, base time.Time) time.Time {
	t.Helper()
	got, ok := NextRunAfter(expr, base)
	if !ok {
		t.Fatalf("%q 应有下一次触发时间", expr)
	}
	if got.Location() != cronTZ {
		t.Fatalf("返回值应带 UTC+8 时区: %v", got.Location())
	}
	return got
}

// wantCN 构造 UTC+8 的期望时刻。
func wantCN(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, cronTZ)
}

func TestNextRunAfterBasics(t *testing.T) {
	cases := []struct {
		name string
		expr string
		want time.Time
	}{
		// 基准是 10:15:30，严格晚于它并对齐分钟 → 10:16
		{"每分钟", "* * * * *", wantCN(2026, 11, 27, 10, 16)},
		{"具体时刻同日未来", "16 10 * * *", wantCN(2026, 11, 27, 10, 16)},
		{"跳过已过时刻", "15 10 * * *", wantCN(2026, 11, 28, 10, 15)},
		{"步进分钟对齐", "*/5 * * * *", wantCN(2026, 11, 27, 10, 20)},
		{"工作日九点", "0 9 * * 1-5", wantCN(2026, 11, 30, 9, 0)}, // 周五 10 点后 → 下周一
		{"区间步进小时", "0 9-18/3 * * *", wantCN(2026, 11, 27, 12, 0)},
		{"逗号列表日", "30 8 1,15 * *", wantCN(2026, 12, 1, 8, 30)},
		{"列表加步进", "5 0 1,15/5 * *", wantCN(2026, 11, 30, 0, 5)}, // 15..59 步进 5 → 15 是下一个命中的日
		{"周七是周日", "0 12 * * 7", wantCN(2026, 11, 29, 12, 0)},
		{"周零也是周日", "0 12 * * 0", wantCN(2026, 11, 29, 12, 0)},
		{"月末跳跃", "0 0 1 * *", wantCN(2026, 12, 1, 0, 0)},
		{"二月二十九闰年", "0 0 29 2 *", wantCN(2028, 2, 29, 0, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustNext(t, tc.expr, cronBase); !got.Equal(tc.want) {
				t.Fatalf("%q → %v，期望 %v（UTC+8）", tc.expr, got, tc.want)
			}
		})
	}
}

// 日与周都被限制时任一命中即触发（标准 cron 的并集规则）：「13 号或周五」，
// 周五 2026-12-04 早于 13 号（2026-12-13，周日）。
func TestNextRunAfterDomDowUnion(t *testing.T) {
	got := mustNext(t, "0 0 13 * 5", cronBase)
	if !got.Equal(wantCN(2026, 12, 4, 0, 0)) {
		t.Fatalf("并集规则应命中下一个周五: %v", got)
	}
	// 若下一个 13 号更早，应命中 13 号
	s, err := ParseCron("0 0 13 * 5")
	if err != nil {
		t.Fatal(err)
	}
	got2 := s.nextAfter(wantCN(2026, 12, 12, 0, 0)) // 12-12（周六）之后：13 号（周日）早于下一个周五 12-18
	if !got2.Equal(wantCN(2026, 12, 13, 0, 0)) {
		t.Fatalf("并集规则应命中 13 号: %v", got2)
	}
}

// 语义细节：严格晚于 after（含秒对齐）、返回值年月日时分全部吻合、
// 时区恒定 UTC+8。
func TestNextRunAfterStrictlyAfter(t *testing.T) {
	// after 正好在一个触发时刻上（10:15 整）→ 下一分钟而不是它本身
	base := time.Date(2026, 11, 27, 10, 15, 0, 0, cronTZ)
	if got := mustNext(t, "*/5 * * * *", base); !got.Equal(wantCN(2026, 11, 27, 10, 20)) {
		t.Fatalf("10:15 整之后下一个 */5 应是 10:20: %v", got)
	}
	// after 秒数大：10:14:59 → 下一个 */5 是 10:15
	base2 := time.Date(2026, 11, 27, 10, 14, 59, 0, cronTZ)
	if got := mustNext(t, "*/5 * * * *", base2); !got.Equal(wantCN(2026, 11, 27, 10, 15)) {
		t.Fatalf("10:14:59 之后下一个 */5 应是 10:15: %v", got)
	}
	// 非 UTC+8 输入按同一时刻计算：08:15:30Z 就是北京时间 16:15:30
	base3 := time.Date(2026, 11, 27, 8, 15, 30, 0, time.UTC)
	if got := mustNext(t, "*/5 * * * *", base3); !got.Equal(wantCN(2026, 11, 27, 16, 20)) {
		t.Fatalf("UTC 输入应换算到 UTC+8 语义: %v", got)
	}
}

// 非法表达式：ParseCron 拒绝；NextRunAfter 返回 false。
func TestParseCronInvalid(t *testing.T) {
	bad := []string{
		"",                // 空
		"* * * *",         // 4 段
		"* * * * * *",     // 6 段（不支持秒）
		"60 * * * *",      // 分钟越界
		"* 24 * * *",      // 小时越界
		"* * 0 * *",       // 日从 1 起
		"* * 32 * *",      // 日越界
		"* * * 0 *",       // 月从 1 起
		"* * * 13 *",      // 月越界
		"* * * * 8",       // 周 0-7
		"5-1 * * * *",     // 区间倒序
		"1-70 * * * *",    // 区间端点越界
		"a * * * *",       // 非数字
		"*/0 * * * *",     // 步进为 0
		"*/-5 * * * *",    // 步进为负
		"1,,2 * * * *",    // 空列表项
		"JAN * * * *",     // 不支持英文缩写
		"1-5/2/3 * * * *", // 双步进
	}
	for _, expr := range bad {
		if _, err := ParseCron(expr); err == nil {
			t.Errorf("%q 应解析失败", expr)
		}
		if _, ok := NextRunAfter(expr, cronBase); ok {
			t.Errorf("%q 的 NextRunAfter 应返回 false", expr)
		}
	}
}

// 合法但可预见的将来（4 年）没有任何触发时刻的表达式：解析通过、
// NextRunAfter 返回 false（service 层按 13802 拒绝）。
func TestNextRunAfterNeverTriggers(t *testing.T) {
	for _, expr := range []string{"0 0 30 2 *", "0 0 31 4 *", "0 0 31 2 *"} { // 2 月 30/31、4 月 31 永不存在
		s, err := ParseCron(expr)
		if err != nil {
			t.Fatalf("%q 应解析通过: %v", expr, err)
		}
		if !s.nextAfter(cronBase).IsZero() {
			t.Fatalf("%q 在 4 年内不应有触发时刻", expr)
		}
		if _, ok := NextRunAfter(expr, cronBase); ok {
			t.Fatalf("%q 的 NextRunAfter 应返回 false", expr)
		}
	}
}

// 步进区间与列表组合展开正确（直接检查解析出的位集）。
func TestParseCronFieldExpansion(t *testing.T) {
	s, err := ParseCron("1,15/5 0 1-7/2 * 1-7/2")
	if err != nil {
		t.Fatal(err)
	}
	// 分钟：1 加上 15..59 步进 5
	wantMin := map[int]bool{1: true, 15: true, 20: true, 25: true, 30: true, 35: true, 40: true, 45: true, 50: true, 55: true}
	for m := 0; m < 60; m++ {
		if s.minutes[m] != wantMin[m] {
			t.Fatalf("分钟 %d 展开不对: got %v want %v", m, s.minutes[m], wantMin[m])
		}
	}
	// 日：1..7 步进 2 → 1,3,5,7
	for d := 1; d <= 31; d++ {
		want := d == 1 || d == 3 || d == 5 || d == 7
		if s.doms[d] != want {
			t.Fatalf("日 %d 展开不对", d)
		}
	}
	// 周：1..7 步进 2 → 1,3,5,7（7 归一成 0）
	for w := 0; w < 7; w++ {
		want := w == 0 || w == 1 || w == 3 || w == 5
		if s.dows[w] != want {
			t.Fatalf("周 %d 展开不对", w)
		}
	}
	// 日与周都是限制态（非字面 *）
	if s.domStar || s.dowStar {
		t.Fatal("限制字段不应带星标")
	}
	s2, err := ParseCron("* * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if !s2.domStar || !s2.dowStar {
		t.Fatal("字面 * 应带星标")
	}
}

// 跨年与时区交界：12 月 31 日 23:59 之后下一次「每分钟」是次年 1 月 1 日
// 00:00（UTC+8）；表达式按 UTC+8 语义，UTC 时间的 12-31 16:00 即北京时间
// 1-1 00:00。
func TestNextRunAfterYearBoundary(t *testing.T) {
	base := time.Date(2026, 12, 31, 23, 59, 30, 0, cronTZ)
	if got := mustNext(t, "* * * * *", base); !got.Equal(wantCN(2027, 1, 1, 0, 0)) {
		t.Fatalf("跨年应是 2027-01-01 00:00 UTC+8: %v", got)
	}
	// 每年最后一秒的表达式：12-31 23:59 一年一次
	base2 := time.Date(2026, 5, 1, 0, 0, 0, 0, cronTZ)
	if got := mustNext(t, "59 23 31 12 *", base2); !got.Equal(wantCN(2026, 12, 31, 23, 59)) {
		t.Fatalf("年末应是 2026-12-31 23:59 UTC+8: %v", got)
	}
}
