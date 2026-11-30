// export.go 是自动化模块的数据导出与注销清理入口（数据自主权）。
// 导出剔除入站触发令牌哈希（webhook_token_hash）与出站密钥密文
// （actions 里的 secret_encrypted——出站鉴权头的加密形态），只保留掩码；
// 运行记录里没有凭据，原样导出。
package automation

import (
	"context"
	"errors"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gorm.io/gorm"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListAutomationsForExport(ctx context.Context, userID string) ([]Automation, error)
	ListRunsForExport(ctx context.Context, userID string) ([]AutomationRun, error)
	PurgeUserData(ctx context.Context, userID string) error
}

// exportedAutomation 是导出文档里的一条自动化：显式 snake_case 结构，
// 入站触发令牌哈希（webhook_token_hash）与出站密钥密文（actions 里的
// secret_encrypted）从形状上就不存在，不可能漏进导出。
type exportedAutomation struct {
	ID                    string        `json:"id"`
	Name                  string        `json:"name"`
	Description           string        `json:"description"`
	Enabled               bool          `json:"enabled"`
	AgentID               string        `json:"agent_id"`
	Prompt                string        `json:"prompt"`
	Trigger               TriggerColumn `json:"trigger"`
	Actions               ActionList    `json:"actions"`
	RunAt                 *time.Time    `json:"run_at"`
	ConversationID        *string       `json:"conversation_id"`
	DeliverToConversation bool          `json:"deliver_to_conversation"`
	NextRunAt             *time.Time    `json:"next_run_at"`
	LastRunAt             *time.Time    `json:"last_run_at"`
	CreatedAt             time.Time     `json:"created_at"`
	UpdatedAt             time.Time     `json:"updated_at"`
}

// ExportUserData 导出自动化配置（剔除令牌与密钥密文）与运行记录。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("自动化模块的导出能力未接线（store 未实现 userDataStore）")
	}
	rows, err := uds.ListAutomationsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedAutomation, 0, len(rows))
	for _, a := range rows {
		// actions 里的 secret_encrypted 是出站鉴权头的密文（可解密），
		// 必须剔除；保留 secret_masked 供用户核对配置的是哪把密钥
		actions := make(ActionList, 0, len(a.Actions))
		for _, act := range a.Actions {
			act.SecretEncrypted = nil
			actions = append(actions, act)
		}
		out = append(out, exportedAutomation{
			ID: a.ID, Name: a.Name, Description: a.Description, Enabled: a.Enabled,
			AgentID: a.AgentID, Prompt: a.Prompt, Trigger: a.Trigger, Actions: actions,
			RunAt: a.RunAt, ConversationID: a.ConversationID,
			DeliverToConversation: a.DeliverToConversation, NextRunAt: a.NextRunAt,
			LastRunAt: a.LastRunAt, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
		})
	}
	runs, err := uds.ListRunsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"automations": out, "runs": runs}, nil
}

// PurgeUserData 注销清理：运行记录与自动化按 user_id 全删。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("自动化模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if err := uds.PurgeUserData(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除自动化失败: " + err.Error())
	}
	return nil
}

// ListAutomationsForExport 实现 userDataStore。
func (r *Repo) ListAutomationsForExport(ctx context.Context, userID string) ([]Automation, error) {
	var out []Automation
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// ListRunsForExport 实现 userDataStore。运行记录（output / action_results）
// 已核对不含凭据：webhook 动作的密钥只存在于 automations.actions 的密文
// 列（上面已剔除），运行结果只带响应摘要与动作成败。

func (r *Repo) ListRunsForExport(ctx context.Context, userID string) ([]AutomationRun, error) {
	var out []AutomationRun
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// PurgeUserData 实现 userDataStore。
func (r *Repo) PurgeUserData(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, model := range []any{&AutomationRun{}, &Automation{}} {
			if err := tx.Where("user_id = ?", userID).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

var _ userDataStore = (*Repo)(nil)
