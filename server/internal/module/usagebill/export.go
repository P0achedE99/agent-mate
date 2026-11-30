// export.go 是对账模块的数据导出与注销清理入口（数据自主权）。对账数据
// 按渠道定位：渠道 ID 清单经既有的 ProviderLister 窄接口取（不摸 providers
// 表），表的读写仍走 usagex.BillingStore。清理顺序在 registry 里保证：
// 本模块先于 providers 清理（渠道行还在，清单才取得全）。
package usagebill

import (
	"context"
	"errors"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// billingUserDataStore 是对账表的导出与清理数据访问（*Repo 实现，落到
// usagex.BillingStore）。
type billingUserDataStore interface {
	ExportBillingData(ctx context.Context, providerIDs []string) (any, error)
	PurgeBillingData(ctx context.Context, providerIDs []string) error
}

// providerIDsOf 取该用户的全部渠道 ID（翻页取全；清单来源是装配注入的
// ProviderLister——providers 模块的 service，未接线时返回明确错误）。
func (s *Service) providerIDsOf(ctx context.Context, userID string) ([]string, error) {
	if s.names == nil {
		return nil, errors.New("对账模块的渠道清单来源未接线（names 未注入）")
	}
	ids := make([]string, 0, 8)
	for page := 1; page <= maxNamePages; page++ {
		list, _, err := s.names.List(ctx, userID, page, namePageSize)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			ids = append(ids, p.ID)
		}
		if len(list) < namePageSize {
			break
		}
	}
	return ids, nil
}

// ExportUserData 导出该用户渠道的对账游标与账本记录。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(billingUserDataStore)
	if !ok {
		return nil, errors.New("对账模块的导出能力未接线（store 未实现 billingUserDataStore）")
	}
	ids, err := s.providerIDsOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	return uds.ExportBillingData(ctx, ids)
}

// PurgeUserData 注销清理：删除该用户渠道的对账游标与账本记录。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(billingUserDataStore)
	if !ok {
		return errors.New("对账模块的清理能力未接线（store 未实现 billingUserDataStore）")
	}
	ids, err := s.providerIDsOf(ctx, userID)
	if err != nil {
		return err
	}
	if err := uds.PurgeBillingData(ctx, ids); err != nil {
		return errs.ErrInternal.WithDetail("删除对账数据失败: " + err.Error())
	}
	return nil
}

// ExportBillingData / PurgeBillingData 由 *Repo 转发到 usagex.BillingStore。
func (r *Repo) ExportBillingData(ctx context.Context, providerIDs []string) (any, error) {
	return r.billing.ExportBillingData(ctx, providerIDs)
}

// PurgeBillingData 由 *Repo 转发。
func (r *Repo) PurgeBillingData(ctx context.Context, providerIDs []string) error {
	return r.billing.PurgeBillingData(ctx, providerIDs)
}

var _ billingUserDataStore = (*Repo)(nil)
