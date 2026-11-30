// 记账工具（P5）在对话运行时的装配与执行：enabled_tools 里的 expense_manage
// 经 FinanceGateway 代用户记账（add）、查询流水（list）、看月度统计（stats）。
// 金额口径：工具入参用元（模型与用户习惯），网关内换算成整数分——换算在
// 这里按十进制文本完成，不经浮点（0.1 类小数经 float64 会引入误差）。
// 不走敏感操作确认：只写用户自己的本地账本、可随时在记账页改删；结果文本
// 写清「做了什么、怎么撤销」。网关未接线时工具不装配。工具是无共享状态的
// 纯调用（运行器并发执行同轮的多个工具时各自经网关访问当前用户的数据），
// 无需加锁。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
)

// agentToolExpenseManage 是记账工具的模型侧名称（三份内置工具清单之一）。
const agentToolExpenseManage = "expense_manage"

// 记账工具的参数口径：列表条数默认与上限（同待办工具）；备注上限与记账
// 模块的落库校验一致（契约 500 字）。
const (
	expenseToolDefaultLimit = 20
	expenseToolMaxLimit     = 50
	expenseNoteMaxRunes     = 500
	// expenseNoteShowRunes 是结果文本里备注的截断上限：备注可到 500 字，
	// 列表里原样带出会把结果撑爆。
	expenseNoteShowRunes = 50
	// expenseMinorPerYuan 与 expenseMaxMinor 是金额换算的口径：整数分、
	// 单笔上限 100 亿分（即 1 亿元），与记账模块的上限一致。
	expenseMinorPerYuan = 100
	expenseMaxMinor     = 10_000_000_000
)

// expenseToolDescription 是工具给模型看的说明：写清三个动作、金额按元、
// 只影响用户自己的账本。
const expenseToolDescription = "帮用户记账与查账。当用户想记一笔收支（「记一笔午饭 35 元」）、" +
	"查询流水（「上个月吃饭花了多少」）、看月度统计与预算（「这个月花了多少」「预算还剩多少」）时使用。" +
	"action=add 记一笔（amount 必填，按元计）；action=list 查询流水（可按月份 YYYY-MM 与分类过滤）；" +
	"action=stats 看月度统计（总收支、各分类合计与预算，month 省略为当月）。" +
	"只操作用户自己的账本；记账后请告知用户可在记账页面修改或删除。"

// expenseToolParams 是工具参数 schema：action 必填，其余字段按动作选用。
// amount 声明为 number，模型也可能给字符串，执行体两种都接受。
const expenseToolParams = `{"type":"object","properties":{` +
	`"action":{"type":"string","enum":["add","list","stats"],"description":"add 记账、list 查流水、stats 月度统计"},` +
	`"amount":{"type":"number","exclusiveMinimum":0,"description":"金额（元，add 必填）：正数，最多两位小数"},` +
	`"direction":{"type":"string","enum":["expense","income"],"description":"收支方向（add 可选）：expense 支出（默认）、income 收入"},` +
	`"category":{"type":"string","description":"分类键（add/list 可选，省略按 other）：支出 food/transport/shopping/housing/entertainment/medical/education/social/other，收入 salary/bonus/investment/other；记收入必须显式传 direction=income，否则按支出校验分类（共有分类 other 不给方向会按支出入账）"},` +
	`"occurred_at":{"type":"string","description":"发生时间（add 可选，默认现在），带时区的 ISO-8601"},` +
	`"note":{"type":"string","maxLength":500,"description":"备注（add 可选，最长 500 字）"},` +
	`"month":{"type":"string","description":"月份（list/stats 可选，YYYY-MM，如 2026-11；stats 省略为当月）"},` +
	`"limit":{"type":"integer","minimum":1,"maximum":50,"description":"list 返回条数上限，默认 20，最大 50"}` +
	`},"required":["action"]}`

// FinanceAddInput 是记账的归一入参：AmountMinor 是整数分（工具已把元换算
// 好）；Direction/Category 省略由记账模块落默认值（expense / other）。
type FinanceAddInput struct {
	AmountMinor int64
	Direction   string
	Category    string
	OccurredAt  *time.Time
	Note        string
}

// FinanceExpenseView 是对话模块视角下的一条流水。
type FinanceExpenseView struct {
	ID            string
	AmountMinor   int64
	Direction     string
	Category      string
	CategoryLabel string // 分类中文名（适配器取自记账模块，避免对话侧抄分类表）
	OccurredAt    time.Time
	Note          string
}

// FinanceListFilter 是查流水的筛选条件：From/To 按 UTC+8 自然月换算好后
// 传入（与统计的月份归属同一口径；To 是闭区间上界，见 monthRangeUTC8），
// Category 为空表示不筛。
type FinanceListFilter struct {
	From     *time.Time
	To       *time.Time
	Category string
	Limit    int
}

// FinancePageView 是流水分页的归一结果：Sum 是筛选范围内不分页的合计。
type FinancePageView struct {
	List            []FinanceExpenseView
	Total           int64
	SumExpenseMinor int64
	SumIncomeMinor  int64
}

// FinanceCategoryStat 是月度统计里按分类的小计。
type FinanceCategoryStat struct {
	Category      string
	CategoryLabel string
	Direction     string
	TotalMinor    int64
	Count         int64
}

// FinanceBudgetView 是月度统计里的一条生效预算（Spent/Usage 是当前周期
// 实时值；Category 为 nil 表示总预算）。CategoryLabel 是分类中文名，由
// 适配器取自记账模块，结果文本与分类合计行同一口径（Category 为 nil 或
// 适配器未填时回退分类键）。
type FinanceBudgetView struct {
	Category      *string
	CategoryLabel string
	LimitMinor    int64
	SpentMinor    int64
	Usage         float64
}

// FinanceStatsView 是月度统计的归一结果（按天的明细不进对话：模型要的是
// 总量与分类构成，逐日数据只会把结果撑爆）。
type FinanceStatsView struct {
	Month             string
	ExpenseTotalMinor int64
	IncomeTotalMinor  int64
	ByCategory        []FinanceCategoryStat
	Budgets           []FinanceBudgetView
}

// FinanceGateway 是本模块向记账模块声明的窄接口（P5）：记账、查流水、
// 月度统计。实现由注册文件适配；为 nil 时（未接线）expense_manage 工具不
// 装配。全部方法都按 userID 隔离。
type FinanceGateway interface {
	// Add 记一笔流水（来源记为 agent），返回落库后的视图。
	Add(ctx context.Context, userID string, in FinanceAddInput) (FinanceExpenseView, error)
	// List 按筛选条件返回分页流水与筛选合计（按发生时间倒序）。
	List(ctx context.Context, userID string, f FinanceListFilter) (FinancePageView, error)
	// Stats 返回月度统计（month 为空表示当月，按 UTC+8 归属）。
	Stats(ctx context.Context, userID, month string) (FinanceStatsView, error)
}

// expenseManageTool 装配记账工具（非敏感）。调用方已保证网关接线。
func (s *Service) expenseManageTool(p *genParams) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolExpenseManage, expenseToolDescription,
		json.RawMessage(expenseToolParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execExpenseManage(ctx, p, args)
		})
}

// expenseToolArgs 是工具参数的解析形状（schema 之外的键忽略）。Amount 用
// RawMessage 原样保存：数字按十进制文本换算，字符串剥引号后同样处理，
// 两种形态都不经浮点。
type expenseToolArgs struct {
	Action     string          `json:"action"`
	Amount     json.RawMessage `json:"amount"`
	Direction  string          `json:"direction"`
	Category   string          `json:"category"`
	OccurredAt *time.Time      `json:"occurred_at"`
	Note       string          `json:"note"`
	Month      string          `json:"month"`
	Limit      *int            `json:"limit"`
}

// execExpenseManage 是记账工具的执行体：按 action 分发。参数不合法返回
// 中文说明让模型自行纠正；业务错误只取记账模块的中文说明，不透传内部细节。
func (s *Service) execExpenseManage(ctx context.Context, p *genParams, args json.RawMessage) (agentkit.ToolResult, error) {
	var a expenseToolArgs
	if err := json.Unmarshal(args, &a); err != nil {
		msg := "参数不合法："
		if f := toolJSONField(err); f != "" {
			msg += f + " 字段的 JSON 类型不对，请按参数说明传值；"
		}
		msg += "action 必填（add、list、stats 之一）；" +
			"occurred_at 需为带时区的 ISO-8601，如 2026-11-28T12:00:00+08:00"
		return agentkit.ToolResult{}, errors.New(msg)
	}
	switch a.Action {
	case "add":
		return s.expenseAdd(ctx, p, &a)
	case "list":
		return s.expenseList(ctx, p, &a)
	case "stats":
		return s.expenseStats(ctx, p, &a)
	default:
		return agentkit.ToolResult{}, errors.New("action 只支持 add、list、stats")
	}
}

// expenseAdd 记一笔：金额换算成整数分；方向与分类不合法时由记账模块按
// 现有规则给出中文说明（如「category 字段与 direction 不匹配」）。
func (s *Service) expenseAdd(ctx context.Context, p *genParams, a *expenseToolArgs) (agentkit.ToolResult, error) {
	minor, err := yuanToMinor(a.Amount)
	if err != nil {
		return agentkit.ToolResult{}, err
	}
	if err := validExpenseNote(a.Note); err != nil {
		return agentkit.ToolResult{}, err
	}
	direction := a.Direction
	if direction == "" {
		direction = "expense"
	}
	if direction != "expense" && direction != "income" {
		return agentkit.ToolResult{}, errors.New("direction 只支持 expense（支出）或 income（收入）")
	}
	view, err := s.financeOps.Add(ctx, p.userID, FinanceAddInput{
		AmountMinor: minor,
		Direction:   direction,
		Category:    strings.TrimSpace(a.Category),
		OccurredAt:  a.OccurredAt,
		Note:        strings.TrimSpace(a.Note),
	})
	if err != nil {
		return agentkit.ToolResult{}, s.expenseToolErrText(p, "add", err)
	}
	var b strings.Builder
	b.WriteString("已记一笔" + expenseDirectionLabel(view.Direction) + " " + minorToYuanText(view.AmountMinor) +
		"（" + strconv.FormatInt(view.AmountMinor, 10) + " 分）。")
	b.WriteString("\n分类：" + view.CategoryLabel + "；发生时间：" + toolTimeText(&view.OccurredAt) + "。")
	if n := strings.TrimSpace(view.Note); n != "" {
		b.WriteString("\n备注：" + truncateRunesN(n, expenseNoteShowRunes))
	}
	b.WriteString("\n流水 ID：" + view.ID)
	b.WriteString("\n可以在记账页面修改或删除这笔流水。")
	return agentkit.ToolResult{
		Content: b.String(),
		// minorToYuanText 的返回值自带「元」，不要再拼一个
		Summary: "已记一笔" + expenseDirectionLabel(view.Direction) + " " + minorToYuanText(view.AmountMinor),
	}, nil
}

// expenseList 查流水：月份按 UTC+8 自然月过滤（与统计口径一致），条数
// 默认 20 上限 50，超长说明总数。
func (s *Service) expenseList(ctx context.Context, p *genParams, a *expenseToolArgs) (agentkit.ToolResult, error) {
	if a.Month != "" && !validMonthKey(a.Month) {
		return agentkit.ToolResult{}, errors.New("month 需为 YYYY-MM 格式的真实月份（如 2026-11）")
	}
	limit := expenseToolDefaultLimit
	if a.Limit != nil {
		if *a.Limit < 1 || *a.Limit > expenseToolMaxLimit {
			return agentkit.ToolResult{}, errors.New("limit 需在 1 到 50 之间")
		}
		limit = *a.Limit
	}
	var from, to *time.Time
	if a.Month != "" {
		f, t, err := monthRangeUTC8(a.Month)
		if err != nil {
			return agentkit.ToolResult{}, err
		}
		from, to = &f, &t
	}
	page, err := s.financeOps.List(ctx, p.userID, FinanceListFilter{
		From:     from,
		To:       to,
		Category: strings.TrimSpace(a.Category),
		Limit:    limit,
	})
	if err != nil {
		return agentkit.ToolResult{}, s.expenseToolErrText(p, "list", err)
	}
	if len(page.List) == 0 {
		return agentkit.ToolResult{
			Content: "没有符合条件的流水。",
			Summary: "查询流水：没有符合条件的流水",
		}, nil
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("查到 %d 笔流水（范围内合计：支出 %s、收入 %s），显示前 %d 笔：",
		page.Total, minorToYuanText(page.SumExpenseMinor), minorToYuanText(page.SumIncomeMinor), len(page.List)))
	for i, e := range page.List {
		b.WriteString(fmt.Sprintf("\n%d. %s %s·%s %s（%d 分）",
			i+1, e.OccurredAt.In(toolTZCN).Format("2006-01-02 15:04"),
			expenseDirectionLabel(e.Direction), e.CategoryLabel, minorToYuanText(e.AmountMinor), e.AmountMinor))
		if n := strings.TrimSpace(e.Note); n != "" {
			b.WriteString(" 备注：" + truncateRunesN(n, expenseNoteShowRunes))
		}
		b.WriteString("（流水 ID：" + e.ID + "）")
	}
	if page.Total > int64(len(page.List)) {
		b.WriteString(fmt.Sprintf("\n（共 %d 笔，仅显示前 %d 笔，可用 month 或 category 让用户缩小查询）",
			page.Total, len(page.List)))
	}
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("查询流水返回 %d 笔（共 %d 笔）", len(page.List), page.Total),
	}, nil
}

// expenseStats 月度统计：month 省略为当月（记账模块按 UTC+8 归属）。
func (s *Service) expenseStats(ctx context.Context, p *genParams, a *expenseToolArgs) (agentkit.ToolResult, error) {
	if a.Month != "" && !validMonthKey(a.Month) {
		return agentkit.ToolResult{}, errors.New("month 需为 YYYY-MM 格式的真实月份（如 2026-11）")
	}
	st, err := s.financeOps.Stats(ctx, p.userID, a.Month)
	if err != nil {
		return agentkit.ToolResult{}, s.expenseToolErrText(p, "stats", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s 月度统计（按 UTC+8 归属）：总支出 %s（%d 分），总收入 %s（%d 分）。",
		st.Month, minorToYuanText(st.ExpenseTotalMinor), st.ExpenseTotalMinor,
		minorToYuanText(st.IncomeTotalMinor), st.IncomeTotalMinor)
	if len(st.ByCategory) == 0 {
		b.WriteString("\n当月还没有记账。")
	} else {
		b.WriteString("\n分类合计：")
		for _, c := range st.ByCategory {
			fmt.Fprintf(&b, "\n- %s·%s %s（%d 分，%d 笔）",
				expenseDirectionLabel(c.Direction), c.CategoryLabel,
				minorToYuanText(c.TotalMinor), c.TotalMinor, c.Count)
		}
	}
	if len(st.Budgets) == 0 {
		b.WriteString("\n当月没有生效中的预算。")
	} else {
		b.WriteString("\n预算：")
		for _, bd := range st.Budgets {
			scope := "总预算"
			if bd.Category != nil {
				label := bd.CategoryLabel
				if label == "" {
					label = *bd.Category
				}
				scope = "「" + label + "」分类预算"
			}
			fmt.Fprintf(&b, "\n- %s %s：已用 %s（%.1f%%）",
				scope, minorToYuanText(bd.LimitMinor), minorToYuanText(bd.SpentMinor), bd.Usage*100)
			if remain := bd.LimitMinor - bd.SpentMinor; remain >= 0 {
				b.WriteString("，剩余 " + minorToYuanText(remain))
			} else {
				b.WriteString("，已超出 " + minorToYuanText(-remain))
			}
		}
	}
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("%s 月度统计：支出 %s", st.Month, minorToYuanText(st.ExpenseTotalMinor)),
	}, nil
}

// yuanToMinor 把工具入参的「元」金额换算成整数分：按十进制文本直接换算，
// 不经浮点。amount 可以是 JSON 数字或字符串；要求正数、最多两位小数。
func yuanToMinor(raw json.RawMessage) (int64, error) {
	invalid := errors.New("amount 需为正数、最多两位小数的金额（元），如 35 或 35.50")
	negative := errors.New("amount 不能是负数：需要正数、最多两位小数的金额（元）")
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, errors.New("记账需要 amount：金额（元），正数，最多两位小数")
	}
	if strings.HasPrefix(s, "\"") {
		// 字符串形式：剥掉引号后按同样的十进制规则解析
		if len(s) < 2 || !strings.HasSuffix(s, "\"") {
			return 0, invalid
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	// 带符号的金额一律先拒：ParseInt 会吃掉「-」让 -0 变 0、小数部分又按
	// 正数相加（-0.5 会算成 50 分记成正数支出），不能把符号留给 ParseInt
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, negative
	}
	intPart, fracPart := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, fracPart = s[:i], s[i+1:]
	}
	if intPart == "" || len(intPart) > 11 {
		return 0, invalid
	}
	yuan, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, invalid
	}
	switch {
	case len(fracPart) == 0:
		fracPart = "00"
	case len(fracPart) == 1:
		fracPart += "0"
	case len(fracPart) == 2:
	default:
		return 0, errors.New("amount 最多两位小数（如 35.50）")
	}
	frac, err := strconv.ParseInt(fracPart, 10, 64)
	if err != nil {
		return 0, invalid
	}
	minor := yuan*expenseMinorPerYuan + frac
	if minor <= 0 || minor > expenseMaxMinor {
		return 0, errors.New("amount 超出范围：需要是正数且单笔不超过 100000000 元")
	}
	return minor, nil
}

// minorToYuanText 把整数分渲染成「x.xx 元」的元金额文本（两位小数）。
func minorToYuanText(minor int64) string {
	return strconv.FormatInt(minor/expenseMinorPerYuan, 10) + "." +
		fmt.Sprintf("%02d", minor%expenseMinorPerYuan) + " 元"
}

// validMonthKey 校验月份键的格式（YYYY-MM 真实月份），与记账模块的口径
// 一致；月份两位逐位校验，拒绝「2026-1」这类缺前导零的写法。
func validMonthKey(s string) bool {
	if len(s) != 7 || s[4] != '-' {
		return false
	}
	for i := 0; i < 4; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	switch s[5] {
	case '0':
		return s[6] >= '1' && s[6] <= '9'
	case '1':
		return s[6] >= '0' && s[6] <= '2'
	default:
		return false
	}
}

// monthRangeUTC8 把 YYYY-MM 换算成 UTC+8 自然月的查询区间：From 是当月 1 日
// 0 点，To 是下月 1 日减 1 微秒（两者都是闭区间端点）。上界不直接用下月 1 日：
// 记账模块的列表过滤上界是闭区间（occurred_at <= to），统计才是左闭右开，
// 把下月 1 日 0 点原样传给列表会把次月零点的流水也捞进来（次月 1 日那条在
// 相邻两个月的列表里双算，月末 23:59:59.999999 的统计归属也被列表口径带偏）；
// 时间列精度是微秒，减 1 微秒即当月最后一个时刻，列表与统计口径就此对齐。
// 调用方已做格式校验，这里兜底解析错误。
func monthRangeUTC8(key string) (time.Time, time.Time, error) {
	start, err := time.ParseInLocation("2006-01", key, toolTZCN)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("month 需为 YYYY-MM 格式的真实月份（如 2026-11）")
	}
	return start, start.AddDate(0, 1, 0).Add(-time.Microsecond), nil
}

// validExpenseNote 校验备注长度（契约 500 字；记账模块的该字段校验在
// HTTP 绑定层，service 直调不会执行，工具路径在这里补上）。
func validExpenseNote(note string) error {
	if utf8.RuneCountInString(note) > expenseNoteMaxRunes {
		return errors.New("note 不能超过 500 字")
	}
	return nil
}

// expenseDirectionLabel 返回方向的中文展示。
func expenseDirectionLabel(direction string) string {
	if direction == "income" {
		return "收入"
	}
	return "支出"
}

// expenseToolErrText 把记账模块的错误收敛成给模型的中文说明：业务校验类
// 错误只取中文说明（模型据此纠正参数）；内部错误在服务端留痕后按通用文案
// 回复（见 toolGatewayErrText）。
func (s *Service) expenseToolErrText(p *genParams, action string, err error) error {
	return s.toolGatewayErrText(p, action, "记账操作失败，请稍后重试", err)
}
