package todo

import "time"

// 重复规则的推进口径（任务简报「到期投递」第 7 点）：
//   - daily/weekly 按 interval 天数/周数推进；
//   - monthly 按月推进，目标月没有对应日（31 号）时取该月最后一天；
//   - yearly 按年推进，2 月 29 日在平年取 2 月 28 日；
//   - 计算以 remind_at 所带时区为准，结果保留原来的时区偏移。
// 推进结果受 until（下一次提醒时间不超过它）与 count（总共提醒次数，
// 含第一次）约束，超出范围时不再排期。

// NextAfter 计算下一次的提醒时间。doneCount 是含本次在内的已提醒次数
// （投递成功后才调用，即 delivered_count 递增后的值）。返回 next=false
// 表示规则已到尽头（超过 until 或次数用尽），不再排期。
func (r RepeatRule) NextAfter(remindAt time.Time, doneCount int) (time.Time, bool) {
	interval, ok := r.normalizedInterval()
	if !ok {
		return time.Time{}, false
	}
	next := advance(remindAt, r.Freq, interval)
	// until 按「下一次提醒时间」判断：等于 until 仍算范围内
	if r.Until != nil && next.After(*r.Until) {
		return time.Time{}, false
	}
	// count 是含第一次的总次数：已提醒 doneCount 次，下一次是第
	// doneCount+1 次，超过总数就不再排期
	if r.Count != nil && doneCount+1 > *r.Count {
		return time.Time{}, false
	}
	return next, true
}

// advance 把当前提醒时间按频率与间隔推进一次，保留原时区偏移与时分秒。
func advance(t time.Time, freq string, interval int) time.Time {
	switch freq {
	case FreqDaily:
		return t.AddDate(0, 0, interval)
	case FreqWeekly:
		return t.AddDate(0, 0, 7*interval)
	case FreqMonthly:
		return addMonthsClamped(t, interval)
	case FreqYearly:
		return addMonthsClamped(t, 12*interval)
	default:
		// 校验阶段已拒绝非法频率，这里防御性返回原值
		return t
	}
}

// addMonthsClamped 加 n 个月并保持「月内第几天」：目标月没有对应日
// （1 月 31 日加一个月）时取目标月最后一天。用 time.Date 在原时区上
// 重新拼装，而不是让 time.Time 的溢出规范化把 1 月 31 日滚成 3 月 2 日。
func addMonthsClamped(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	total := int(m) - 1 + n
	ny, nm := y+total/12, time.Month(total%12+1)
	if last := lastDayOf(ny, nm, t.Location()); d > last {
		d = last
	}
	h, min, sec := t.Clock()
	return time.Date(ny, nm, d, h, min, sec, t.Nanosecond(), t.Location())
}

// lastDayOf 取某年某月的最后一天（time.Date 的第 0 天规范化到上月末）。
func lastDayOf(y int, m time.Month, loc *time.Location) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, loc).Day()
}
