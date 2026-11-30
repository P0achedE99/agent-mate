// Package stats 用量统计模块：只读聚合 usage_logs，实现契约的
// GET /api/v1/usage/summary——按业务类型与服务渠道汇总当前用户的
// token 数、调用次数与费用。数据访问经 usagex 的只读 Reader，
// 渠道名称经注册文件注入的 providers 服务适配器补齐，本模块不写任何表。
package stats

import (
	"net/http"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 11900-11999（本包独占；11100-11800 段已被
// auth/file/providers/agents/chat/memory 与 infra 的 deepseek、media 占用）。
// 日期参数错误按契约返回 422。
var (
	errInvalidDate   = errs.New(11900, http.StatusUnprocessableEntity, "日期格式不正确，应为 YYYY-MM-DD")
	errRangeReversed = errs.New(11901, http.StatusUnprocessableEntity, "start_date 不能晚于 end_date")
	errRangeTooLong  = errs.New(11902, http.StatusUnprocessableEntity, "统计区间不能超过 366 天（start_date 到 end_date）")
)

// maxRangeDays 单次统计的最大天数（含两端）。限制是防御性的：
// 区间越长单次聚合扫描的行越多，无界区间会被当成免费的计算资源用。
const maxRangeDays = 366

// UsageSummaryData 对应契约 UsageSummary：当前用户的用量汇总。
// 费用是十进制字符串（元），直接来自数据库 NUMERIC 求和，不走 float64。
// BilledCalls/UnbilledCalls 按费用来源拆分调用次数：渠道不支持对账时
// UnbilledCalls 不会减少，客户端可据此提示「部分费用待对账」。
type UsageSummaryData struct {
	StartDate         string                `json:"start_date"`
	EndDate           string                `json:"end_date"`
	TotalInputTokens  int64                 `json:"total_input_tokens"`
	TotalOutputTokens int64                 `json:"total_output_tokens"`
	TotalCost         string                `json:"total_cost"`
	BilledCalls       int64                 `json:"billed_calls"`
	UnbilledCalls     int64                 `json:"unbilled_calls"`
	ByBusinessType    []UsageByBusinessType `json:"by_business_type"`
	ByProvider        []UsageByProvider     `json:"by_provider"`
	ByDay             []UsageByDay          `json:"by_day"`
	ByModel           []UsageByModel        `json:"by_model"`
}

// UsageByBusinessType 对应契约 UsageByBusinessType。Tokens 为 nil 序列化成
// null：该业务类型不按 token 计量（语音、搜索、生图等）。
type UsageByBusinessType struct {
	BusinessType string `json:"business_type"`
	Calls        int64  `json:"calls"`
	Tokens       *int64 `json:"tokens"`
	Cost         string `json:"cost"`
}

// UsageByProvider 对应契约 UsageByProvider。渠道已删除或历史记录无渠道时
// 名称回退为占位文案，保证字段始终是字符串。
type UsageByProvider struct {
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Calls        int64  `json:"calls"`
	Tokens       *int64 `json:"tokens"`
	Cost         string `json:"cost"`
}

// UsageByDay 对应契约 UsageByDay。区间内没有用量的日子照样返回一条并补零
// （calls=0、tokens=null、cost="0"），前端画曲线不用自己找空洞。
type UsageByDay struct {
	Date   string `json:"date"`
	Calls  int64  `json:"calls"`
	Tokens *int64 `json:"tokens"`
	Cost   string `json:"cost"`
}

// UsageByModel 对应契约 UsageByModel。Model 为空串表示该组没有模型
// （语音识别、搜索这类调用）；顺序由读查询定（费用降序、调用次数降序）。
type UsageByModel struct {
	Model        string `json:"model"`
	BusinessType string `json:"business_type"`
	Calls        int64  `json:"calls"`
	Tokens       *int64 `json:"tokens"`
	Cost         string `json:"cost"`
}
