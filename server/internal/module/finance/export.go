// export.go 是记账模块的数据导出与注销清理入口（数据自主权）。
package finance

import (
	"context"
	"errors"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gorm.io/gorm"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListExpensesForExport(ctx context.Context, userID string) ([]Expense, error)
	ListBudgetsForExport(ctx context.Context, userID string) ([]Budget, error)
	PurgeUserData(ctx context.Context, userID string) error
}

// ExportUserData 导出全部收支记录与预算（行模型无敏感字段，结构化输出）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("记账模块的导出能力未接线（store 未实现 userDataStore）")
	}
	expenses, err := uds.ListExpensesForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	budgets, err := uds.ListBudgetsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"expenses": expenses, "budgets": budgets}, nil
}

// PurgeUserData 注销清理：收支与预算按 user_id 全删。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("记账模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if err := uds.PurgeUserData(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除记账数据失败: " + err.Error())
	}
	return nil
}

// ListExpensesForExport 实现 userDataStore。
func (r *Repo) ListExpensesForExport(ctx context.Context, userID string) ([]Expense, error) {
	var out []Expense
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("occurred_at ASC").Find(&out).Error
	return out, err
}

// ListBudgetsForExport 实现 userDataStore。
func (r *Repo) ListBudgetsForExport(ctx context.Context, userID string) ([]Budget, error) {
	var out []Budget
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// PurgeUserData 实现 userDataStore。
func (r *Repo) PurgeUserData(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, model := range []any{&Expense{}, &Budget{}} {
			if err := tx.Where("user_id = ?", userID).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

var _ userDataStore = (*Repo)(nil)
