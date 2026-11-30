package usagebill

// 面向 HTTP 的两个只读操作：渠道对账状态与会话费用汇总。周期对账任务
// 在 reconcile.go。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ChannelSource 全部可对账渠道的来源（装配层注入 providers.Service 的
// 适配器）：按渠道 ID 列表返回启用中的 openai_compatible 渠道与解密后的
// 密钥（只解密有活动用量的渠道，缩小明文密钥暴露面）。
// Channel 自带值类型避免本模块 import providers（模块间只依赖接口）。
type ChannelSource interface {
	ListBillingChannels(ctx context.Context, providerIDs []string) ([]Channel, error)
}

// Channel 是对账需要的渠道最小集；APIKey 只在内存里传给 usagequery 客户端。
type Channel struct {
	ID      string
	BaseURL string
	APIKey  string
	Type    string
}

// ProviderLister 当前用户渠道清单的窄接口（状态接口补渠道名用）。
type ProviderLister interface {
	List(ctx context.Context, userID string, page, pageSize int) ([]ProviderRef, int64, error)
}

// ProviderRef 渠道 ID 与名称。
type ProviderRef struct {
	ID   string
	Name string
}

// ConversationGateway 会话归属校验的窄接口：会话存在且属于该用户才放行。
// 实现带对话模块自己的校验（404 按不存在处理），本模块不直接读会话表。
type ConversationGateway interface {
	Exists(ctx context.Context, userID, conversationID string) (bool, error)
}

// 拉渠道清单翻页参数：单页 100、最多 100 页（与统计模块同一防呆）。
const (
	namePageSize = 100
	maxNamePages = 100
)

// pendingWindow 是「未计价」统计回看的窗口：对账任务也按 24 小时找活动
// 渠道，这里保持同一口径。
const pendingWindow = 24 * time.Hour

// Service 对账模块的业务逻辑。
type Service struct {
	st     store
	chans  ChannelSource       // 可为 nil（部分单测不装配渠道来源）
	names  ProviderLister      // 可为 nil（单测），状态接口渠道名回退占位
	conv   ConversationGateway // 可为 nil（单测），摘要接口按会话不存在处理
	client usagequeryClient
	now    func() time.Time
	logger zerolog.Logger
}

// usagequeryClient 是基础设施客户端在服务层的最小接口（单测换假实现）。
type usagequeryClient interface {
	Status(ctx context.Context, baseURL string) (*usagequery.Status, error)
	LogsRange(ctx context.Context, baseURL, apiKey string, sinceSeconds, endSeconds int64) ([]usagequery.Log, error)
}

// NewService 构造服务。chans/names/conv 可为 nil（单测环境降级）。
func NewService(st store, chans ChannelSource, names ProviderLister, conv ConversationGateway, client usagequeryClient, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		chans:  chans,
		names:  names,
		conv:   conv,
		client: client,
		now:    time.Now,
		logger: logger.With().Str("module", "usagebill").Logger(),
	}
}

// BillingStatus 当前用户每个渠道一条对账状态。渠道清单经窄接口取当前
// 用户的（跨用户渠道与此无关），supported/currency/last_synced_at 为 nil
// 表示还没探测过。
func (s *Service) BillingStatus(ctx context.Context, userID string) (*BillingStatusDTO, error) {
	refs, err := s.providerRefs(ctx, userID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	states, err := s.st.BillingStates(ctx, ids)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询对账游标失败: " + err.Error())
	}
	byID := make(map[string]usagex.BillingProviderState, len(states))
	for _, st := range states {
		byID[st.ProviderID] = st
	}
	pending, err := s.st.PendingCounts(ctx, ids, s.now().Add(-pendingWindow))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("统计未计价调用失败: " + err.Error())
	}
	out := make([]ProviderBillingStatusDTO, 0, len(refs))
	for _, r := range refs {
		dto := ProviderBillingStatusDTO{
			ProviderID:   r.ID,
			ProviderName: r.Name,
			PendingCalls: pending[r.ID],
		}
		if st, ok := byID[r.ID]; ok {
			supported := st.Supported
			dto.Supported = &supported
			if st.Currency != "" {
				cur := st.Currency
				dto.Currency = &cur
			}
			dto.LastSyncedAt = st.LastSyncedAt
		}
		out = append(out, dto)
	}
	return &BillingStatusDTO{Providers: out}, nil
}

// ConversationSummary 一个会话的实时费用汇总。归属校验经对话模块的会话
// 网关；查询再按 user_id 过滤一道，双保险。
func (s *Service) ConversationSummary(ctx context.Context, userID, conversationID string) (*ConversationSummaryDTO, error) {
	if _, err := uuid.Parse(conversationID); err != nil {
		return nil, errConversationNotFound
	}
	if s.conv != nil {
		ok, err := s.conv.Exists(ctx, userID, conversationID)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("校验会话归属失败: " + err.Error())
		}
		if !ok {
			return nil, errConversationNotFound
		}
	}
	sum, err := s.st.SessionBilling(ctx, userID, conversationID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("汇总会话费用失败: " + err.Error())
	}
	dto := &ConversationSummaryDTO{
		InputTokens:   sum.InputTokens,
		OutputTokens:  sum.OutputTokens,
		BilledCalls:   sum.BilledCalls,
		UnbilledCalls: sum.UnbilledCalls,
	}
	// 一条都没对上实际金额时费用未知，对外 null（不要按 0 展示）
	if sum.BilledCalls > 0 {
		c := normalizeCost(sum.Cost)
		dto.Cost = &c
	}
	return dto, nil
}

// providerNames 当前用户的渠道 ID→名称映射（渠道是用户自配资源，量小）。
func (s *Service) providerRefs(ctx context.Context, userID string) ([]ProviderRef, error) {
	if s.names == nil {
		return nil, nil
	}
	var refs []ProviderRef
	for page := 1; page <= maxNamePages; page++ {
		rows, total, err := s.names.List(ctx, userID, page, namePageSize)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("查询渠道清单失败: " + err.Error())
		}
		refs = append(refs, rows...)
		if int64(page*namePageSize) >= total {
			break
		}
	}
	return refs, nil
}
