// cron.go：5 段标准 cron 表达式（分 时 日 月 周）的解析与下次运行时间计算。
// 只用标准库自己实现，不引入第三方 cron 依赖：本模块用到的语法子集很小，
// 引库换来的体积与维护成本不划算。时区固定 UTC+8（与记账模块的月份归属、
// 待办模块的时间展示同一口径），表达式里的「每天 9 点」就是北京时间 9 点。
package automation

import (
	"fmt"
	"time"
)

// cronTZ 是定时表达式的固定时区：UTC+8。用固定偏移而不是 Asia/Shanghai
// 加载时区：后者依赖系统 tzdata，容器里未必装了；且中国不实行夏令时，
// 固定偏移与语义等价。
var cronTZ = time.FixedZone("UTC+8", 8*60*60)

// cronHorizonYears 是「可预见的将来」的长度：从起点往后扫描这么多年仍没有
// 任何触发时间（如 2 月 30 日）的表达式，按参数不合法拒绝（422/13802），
// 避免存进一个永远不会跑、还占着调度扫描的 next_run_at。
const cronHorizonYears = 4

// CronSchedule 是解析后的 cron 表达式：每个字段是「允许值」的位集。
// domStar / dowStar 记录日与周字段是否写了 *：标准 cron 规定两个字段都被
// 限制时取并集（任一命中即触发），只有一个被限制时按被限制的那个。
type CronSchedule struct {
	minutes [60]bool
	hours   [24]bool
	doms    [32]bool // 下标 1..31
	months  [13]bool // 下标 1..12
	dows    [7]bool  // 下标 0..6，0 是周日（表达式里的 7 归一成 0）
	domStar bool
	dowStar bool
}

// NextRunAfter 计算 cron 表达式在 after 之后的下一次触发时间（严格晚于
// after，按分钟粒度对齐；表达式最短间隔即 1 分钟，5 段 cron 没有秒字段）。
// 返回值 ok 为 false 表示：表达式本身非法，或在可预见的将来
// （cronHorizonYears 年，UTC+8）内没有任何触发时间。
//
// 本函数是纯函数：不读库、不改状态。创建/修改自动化时用它算 next_run_at
// 落库；第二棒的 Worker 调度器每次触发后用它推进 next_run_at。
func NextRunAfter(expr string, after time.Time) (time.Time, bool) {
	s, err := ParseCron(expr)
	if err != nil {
		return time.Time{}, false
	}
	next := s.nextAfter(after)
	// 零值表示 4 年视野内没有触发时刻（如 2 月 30 日）：表达式合法但
	// 永远等不到，与解析失败一样按 false 处理
	return next, !next.IsZero()
}

// ParseCron 解析 5 段 cron 表达式。支持 *、*/n、a-b、单值 a、逗号列表 a,b,c
// 及其组合（如 a-b/n、a,b/c——步进作用于它前面的那段）；周字段 0-7，
// 0 与 7 都是周日；不支持月份与星期的英文缩写（JAN/MON）：本项目表达式
// 由客户端表单与后续的自然语言解析生成，统一产出数字形态。
func ParseCron(expr string) (*CronSchedule, error) {
	fields := splitFields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式必须是 5 段（分 时 日 月 周），实际 %d 段", len(fields))
	}
	s := &CronSchedule{}
	if err := parseField(fields[0], 0, 59, func(v int) { s.minutes[v] = true }); err != nil {
		return nil, fmt.Errorf("分钟字段不合法: %w", err)
	}
	if err := parseField(fields[1], 0, 23, func(v int) { s.hours[v] = true }); err != nil {
		return nil, fmt.Errorf("小时字段不合法: %w", err)
	}
	if err := parseField(fields[2], 1, 31, func(v int) { s.doms[v] = true }); err != nil {
		return nil, fmt.Errorf("日字段不合法: %w", err)
	}
	if err := parseField(fields[3], 1, 12, func(v int) { s.months[v] = true }); err != nil {
		return nil, fmt.Errorf("月字段不合法: %w", err)
	}
	// 周字段 0-7：7 与 0 都是周日，解析时把 7 归一成 0
	if err := parseField(fields[4], 0, 7, func(v int) { s.dows[v%7] = true }); err != nil {
		return nil, fmt.Errorf("周字段不合法: %w", err)
	}
	// 日/周的「未限制」标记按字面 * 判定（与 vixie cron 一致，*/n 算限制）：
	// 两个字段都被限制时任一命中即触发（如「13 号或周五」）
	s.domStar = fields[2] == "*"
	s.dowStar = fields[4] == "*"
	if isEmpty(s.minutes[:]) || isEmpty(s.hours[:]) || isEmpty(s.doms[1:]) || isEmpty(s.months[1:]) || isEmpty(s.dows[:]) {
		return nil, fmt.Errorf("cron 表达式没有任何可触发的时刻")
	}
	return s, nil
}

// nextAfter 从 after 起向后找下一个触发时刻（严格晚于 after）。按天跳跃：
// 先看当天是否命中（月 + 日/周规则），命中再在当天找最早命中的 时:分，
// 找不到或当天不命中就跳到下一天零点，最多扫 cronHorizonYears 年。
func (s *CronSchedule) nextAfter(after time.Time) time.Time {
	t := after.In(cronTZ)
	// 对齐到下一个整分钟：秒与纳秒不参与匹配（分钟粒度），「9:00:30 之后
	// 的下一次」是 9:01 而不是 9:00
	t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, cronTZ).Add(time.Minute)
	limit := t.AddDate(cronHorizonYears, 0, 0)
	for t.Before(limit) {
		if s.dayMatches(t) {
			for h := t.Hour(); h < 24; h++ {
				if !s.hours[h] {
					continue
				}
				m := 0
				if h == t.Hour() {
					m = t.Minute() // 同一小时从当前分钟起找
				}
				for ; m < 60; m++ {
					if s.minutes[m] {
						return time.Date(t.Year(), t.Month(), t.Day(), h, m, 0, 0, cronTZ)
					}
				}
			}
		}
		// 当天（剩余时间）没有可触发的时刻，跳到下一天零点
		t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, cronTZ).AddDate(0, 0, 1)
	}
	return time.Time{}
}

// dayMatches 判断某天是否命中：月字段必须命中；日与周按标准 cron 规则——
// 两个字段都写了具体值时任一命中即算（如「13 号又是周五」），只有一侧
// 被限制时按被限制的那侧（* 表示不限制）。
func (s *CronSchedule) dayMatches(t time.Time) bool {
	if !s.months[int(t.Month())] {
		return false
	}
	domOK := s.domStar || s.doms[t.Day()]
	dowOK := s.dowStar || s.dows[int(t.Weekday())] // time.Weekday 周日=0，与归一后的表达式一致
	if !s.domStar && !s.dowStar {
		return domOK || dowOK
	}
	return domOK && dowOK
}

// parseField 解析单个 cron 字段。min/max 是取值范围；set 是命中值接收器
// （周字段的 7→0 归一由接收器里的取模完成，解析层不做特殊分支）。
func parseField(field string, min, max int, set func(int)) error {
	for _, part := range splitBy(field, ',') {
		if part == "" {
			return fmt.Errorf("有空的列表项")
		}
		// 拆步进：a-b/n、*/n、a/n（单值带步进按常见 cron 实现展开成
		// a-最大值/n，如 15/5 → 15,20,…,55；不带 /n 的单值仍是单值）
		rangePart, step := part, 1
		hasStep := false
		if i := indexOfByte(part, '/'); i >= 0 {
			rangePart = part[:i]
			hasStep = true
			step = 0
			for _, c := range part[i+1:] {
				if c < '0' || c > '9' {
					return fmt.Errorf("步进 %q 不是正整数", part[i+1:])
				}
				step = step*10 + int(c-'0')
			}
			if step <= 0 {
				return fmt.Errorf("步进必须是正整数")
			}
		}
		lo, hi, ok := parseRange(rangePart, min, max)
		if !ok {
			return fmt.Errorf("%q 超出取值范围 [%d,%d] 或不是合法区间", rangePart, min, max)
		}
		if hasStep && rangePart != "*" && indexOfByte(rangePart, '-') < 0 {
			hi = max
		}
		for v := lo; v <= hi; v += step {
			set(v)
		}
	}
	return nil
}

// parseRange 解析「*」「a」「a-b」，返回闭区间 [lo,hi]。
func parseRange(part string, min, max int) (lo, hi int, ok bool) {
	if part == "*" {
		return min, max, true
	}
	dash := indexOfByte(part, '-')
	if dash < 0 {
		v, ok := parseUint(part)
		if !ok || v < min || v > max {
			return 0, 0, false
		}
		return v, v, true
	}
	lo, okLo := parseUint(part[:dash])
	hi, okHi := parseUint(part[dash+1:])
	if !okLo || !okHi || lo < min || hi > max || lo > hi {
		return 0, 0, false
	}
	return lo, hi, true
}

// parseUint 解析无符号整数（cron 字段值都是非负的）。
func parseUint(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	v := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	return v, true
}

// indexOfByte 找字节首次出现位置，没有返回 -1（strings.Index 的零分配替代）。
func indexOfByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// splitBy 按分隔符切分（字段内的逗号列表）。
func splitBy(s string, sep byte) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == sep {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// splitFields 按空白切出 5 个字段（连续空格/制表符视为一个分隔）。
func splitFields(expr string) []string {
	var out []string
	start := -1
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		if c == ' ' || c == '\t' {
			if start >= 0 {
				out = append(out, expr[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, expr[start:])
	}
	return out
}

// isEmpty 判断位集里是否一个允许值都没有（比如 dom 全是 31 以外的非法组合
// 不会走到这里，但 dom 只在 2 月 30/31 之类的组合要靠 nextAfter 的扫描兜底）。
func isEmpty(set []bool) bool {
	for _, v := range set {
		if v {
			return false
		}
	}
	return true
}
