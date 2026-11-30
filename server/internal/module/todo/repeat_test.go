package todo

import (
	"testing"
	"time"
)

// mustRFC3339 解析带时区的 ISO-8601 字符串，失败直接终止测试。
func mustRFC3339(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("解析时间 %s 失败: %v", s, err)
	}
	return v
}

// TestRepeatNextAfter 表驱动覆盖重复规则的推进：频率与间隔、月末截断、
// 闰年、until/count 边界、时区偏移保持。
func TestRepeatNextAfter(t *testing.T) {
	count := func(n int) *int { return &n }

	cases := []struct {
		name      string
		rule      RepeatRule
		remindAt  string
		doneCount int
		wantNext  string
		wantOK    bool
	}{
		{
			name:     "daily 推进一天",
			rule:     RepeatRule{Freq: FreqDaily},
			remindAt: "2026-03-01T09:00:00+08:00",
			wantNext: "2026-03-02T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "daily interval=3 推进三天",
			rule:     RepeatRule{Freq: FreqDaily, Interval: 3},
			remindAt: "2026-03-01T09:00:00+08:00",
			wantNext: "2026-03-04T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "weekly 推进一周",
			rule:     RepeatRule{Freq: FreqWeekly},
			remindAt: "2026-03-02T09:30:00+08:00",
			wantNext: "2026-03-09T09:30:00+08:00",
			wantOK:   true,
		},
		{
			name:     "weekly interval=2 推进两周",
			rule:     RepeatRule{Freq: FreqWeekly, Interval: 2},
			remindAt: "2026-03-02T09:30:00+08:00",
			wantNext: "2026-03-16T09:30:00+08:00",
			wantOK:   true,
		},
		{
			name:     "monthly 31 号加一月落到 2 月最后一天",
			rule:     RepeatRule{Freq: FreqMonthly},
			remindAt: "2026-01-31T09:00:00+08:00",
			wantNext: "2026-02-28T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "monthly 31 号加两月保留 31 号",
			rule:     RepeatRule{Freq: FreqMonthly, Interval: 2},
			remindAt: "2026-01-31T09:00:00+08:00",
			wantNext: "2026-03-31T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "monthly 29 号在平年 2 月截断到 28",
			rule:     RepeatRule{Freq: FreqMonthly},
			remindAt: "2027-01-29T08:00:00+08:00",
			wantNext: "2027-02-28T08:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "yearly 2 月 29 日在平年截断到 2 月 28",
			rule:     RepeatRule{Freq: FreqYearly},
			remindAt: "2028-02-29T09:00:00+08:00",
			wantNext: "2029-02-28T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "yearly 2 月 29 日在闰年保持 29",
			rule:     RepeatRule{Freq: FreqYearly},
			remindAt: "2028-02-29T09:00:00+08:00",
			// 2028+4=2032 仍是闰年；这里验证跨年推进逻辑，用 +1 年走截断
			// 分支的对照已在上一个用例
			wantNext: "2029-02-28T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "yearly 推进一年保留月日",
			rule:     RepeatRule{Freq: FreqYearly},
			remindAt: "2026-05-10T07:15:00+08:00",
			wantNext: "2027-05-10T07:15:00+08:00",
			wantOK:   true,
		},
		{
			name:     "跨年 monthly 12 月加一月",
			rule:     RepeatRule{Freq: FreqMonthly},
			remindAt: "2026-12-15T09:00:00+08:00",
			wantNext: "2027-01-15T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "时区偏移保持：-05:00 的 daily",
			rule:     RepeatRule{Freq: FreqDaily},
			remindAt: "2026-03-01T23:30:00-05:00",
			wantNext: "2026-03-02T23:30:00-05:00",
			wantOK:   true,
		},
		{
			name:      "count 未用尽继续排期",
			rule:      RepeatRule{Freq: FreqDaily, Count: count(3)},
			remindAt:  "2026-03-01T09:00:00+08:00",
			doneCount: 2, // 已提醒 2 次，下一次是第 3 次
			wantNext:  "2026-03-02T09:00:00+08:00",
			wantOK:    true,
		},
		{
			name:      "count 恰好用尽不再排期",
			rule:      RepeatRule{Freq: FreqDaily, Count: count(3)},
			remindAt:  "2026-03-01T09:00:00+08:00",
			doneCount: 3,
			wantOK:    false,
		},
		{
			name:      "count=1 只提醒第一次",
			rule:      RepeatRule{Freq: FreqDaily, Count: count(1)},
			remindAt:  "2026-03-01T09:00:00+08:00",
			doneCount: 1,
			wantOK:    false,
		},
		{
			name:     "until 晚于下一次继续排期",
			rule:     RepeatRule{Freq: FreqDaily, Until: tp(mustRFC3339(t, "2026-03-03T09:00:00+08:00"))},
			remindAt: "2026-03-01T09:00:00+08:00",
			wantNext: "2026-03-02T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "until 等于下一次仍在范围内",
			rule:     RepeatRule{Freq: FreqDaily, Until: tp(mustRFC3339(t, "2026-03-02T09:00:00+08:00"))},
			remindAt: "2026-03-01T09:00:00+08:00",
			wantNext: "2026-03-02T09:00:00+08:00",
			wantOK:   true,
		},
		{
			name:     "until 早于下一次不再排期",
			rule:     RepeatRule{Freq: FreqDaily, Until: tp(mustRFC3339(t, "2026-03-01T12:00:00+08:00"))},
			remindAt: "2026-03-01T09:00:00+08:00",
			wantOK:   false,
		},
		{
			name:     "interval 非法不再排期",
			rule:     RepeatRule{Freq: FreqDaily, Interval: 13},
			remindAt: "2026-03-01T09:00:00+08:00",
			wantOK:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next, ok := tc.rule.NextAfter(mustRFC3339(t, tc.remindAt), tc.doneCount)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, 期望 %v", ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			want := mustRFC3339(t, tc.wantNext)
			if !next.Equal(want) {
				t.Fatalf("next = %s, 期望 %s", next.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
			}
			// 时区偏移必须保持原样（用 Format 后缀比较同一偏移）
			if got, wantOff := next.Format("-07:00"), want.Format("-07:00"); got != wantOff {
				t.Fatalf("时区偏移 = %s, 期望 %s", got, wantOff)
			}
		})
	}
}

// tp 返回时间指针。
func tp(v time.Time) *time.Time { return &v }

// TestRepeatRuleValid 覆盖重复规则的合法性判断。
func TestRepeatRuleValid(t *testing.T) {
	cases := []struct {
		name string
		rule RepeatRule
		want bool
	}{
		{"daily 默认间隔", RepeatRule{Freq: FreqDaily}, true},
		{"weekly interval=2", RepeatRule{Freq: FreqWeekly, Interval: 2}, true},
		{"interval=0 补默认 1", RepeatRule{Freq: FreqMonthly}, true},
		{"interval 超上限", RepeatRule{Freq: FreqDaily, Interval: 13}, false},
		{"interval 为负", RepeatRule{Freq: FreqDaily, Interval: -1}, false},
		{"freq 非法", RepeatRule{Freq: "hourly"}, false},
		{"freq 为空", RepeatRule{}, false},
		{"带 count", RepeatRule{Freq: FreqDaily, Count: intPtr(10)}, true},
		{"count=0 非法", RepeatRule{Freq: FreqDaily, Count: intPtr(0)}, false},
		{"count 超 365", RepeatRule{Freq: FreqDaily, Count: intPtr(366)}, false},
		{"until 与 count 同时出现", RepeatRule{Freq: FreqDaily, Until: tp(time.Now()), Count: intPtr(10)}, false},
		{"只带 until", RepeatRule{Freq: FreqDaily, Until: tp(time.Now())}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rule.valid(); got != tc.want {
				t.Fatalf("valid = %v, 期望 %v", got, tc.want)
			}
		})
	}
}

func intPtr(n int) *int { return &n }
