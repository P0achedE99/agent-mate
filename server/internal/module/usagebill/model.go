// Package usagebill 实际消耗对账模块：Worker 周期性从支持消耗日志接口的
// 渠道（new-api 一类中转站）拉取逐次扣费日志，与本地 usage_logs 逐条对上
// 后把真实金额回填进 cost；另提供渠道对账状态与会话费用汇总两个只读接口。
// usage_logs 的读写一律经 usagex 的窄方法，本模块不直接拼那张表的 SQL。
package usagebill

import (
	"net/http"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 11700-11799（本包独占）。
var (
	// errConversationNotFound 会话不存在、不属于当前用户或 ID 不合法一律
	// 404：不区分原因，避免拿 ID 探测他人会话的存在性。
	errConversationNotFound = errs.New(11700, http.StatusNotFound, "会话不存在")
)

// ProviderBillingStatusDTO 对应契约 UsageBillingProviderStatus：一个渠道的
// 对账状态。Supported/Currency/LastSyncedAt 为 nil 表示渠道还没探测过
// （最近没有用量，Worker 没有去打扰上游）。
type ProviderBillingStatusDTO struct {
	ProviderID   string     `json:"provider_id"`
	ProviderName string     `json:"provider_name"`
	Supported    *bool      `json:"supported"`
	Currency     *string    `json:"currency"`
	LastSyncedAt *time.Time `json:"last_synced_at"`
	PendingCalls int64      `json:"pending_calls"`
}

// BillingStatusDTO 对应契约 UsageBillingStatusData。
type BillingStatusDTO struct {
	Providers []ProviderBillingStatusDTO `json:"providers"`
}

// ConversationSummaryDTO 对应契约 ConversationUsageSummary：一个会话的
// 实时费用汇总。Cost 为 nil 表示会话里没有任何一条记录对上实际金额
// （费用未知，客户端不要按 0 展示）。
type ConversationSummaryDTO struct {
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	Cost          *string `json:"cost"`
	BilledCalls   int64   `json:"billed_calls"`
	UnbilledCalls int64   `json:"unbilled_calls"`
}

// timeLike 复用标准 time.Time 的 JSON 序列化（独立命名只为集中注释：
// time.Time 零值不会被序列化成 null，这里恒传指针）。
type timeLike = time.Time

// normalizeCost 与统计模块同一规则：数据库 SUM(NUMERIC) 恒定 6 位小数，
// 展示层去掉尾零（"3.500000" → "3.5"、"12"）；只动字符串表示，数值仍是
// 定点语义。
func normalizeCost(s string) string {
	if s == "" {
		return "0"
	}
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	s = strings.TrimSuffix(s, ".")
	if s == "" || s == "-" || s == "-0" {
		return "0"
	}
	return s
}
