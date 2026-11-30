// export.go 是分享模块的数据导出与注销清理入口（数据自主权）。
// 令牌只存哈希、无法还原链接，导出只给状态记录（不含令牌明文）。
package share

import (
	"context"
	"errors"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]Share, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
	// RevokeAllForUser 吊销该用户全部生效中的分享链接（清空对话时调用：
	// 链接指向的会话已不存在，主动吊销避免死链接仍可解析）。
	RevokeAllForUser(ctx context.Context, userID string, now time.Time) (int64, error)
}

// exportedShare 是导出文档里的一条分享记录：不含令牌哈希（token_hash 是
// 令牌的哈希，同样不给——导出里不应出现任何令牌派生物）。
type exportedShare struct {
	ID             string     `json:"id"`
	ConversationID string     `json:"conversation_id"`
	CreatedAt      time.Time  `json:"created_at"`
	ExpiresAt      *time.Time `json:"expires_at"`
	RevokedAt      *time.Time `json:"revoked_at"`
}

// ExportUserData 导出分享链接的状态记录（不含令牌明文与哈希）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.repo).(userDataStore)
	if !ok {
		return nil, errors.New("分享模块的导出能力未接线（repo 未实现 userDataStore）")
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedShare, 0, len(rows))
	for _, sh := range rows {
		out = append(out, exportedShare{
			ID: sh.ID, ConversationID: sh.ConversationID,
			CreatedAt: sh.CreatedAt, ExpiresAt: sh.ExpiresAt, RevokedAt: sh.RevokedAt,
		})
	}
	return out, nil
}

// RevokeAllForUser 吊销该用户全部生效中的分享链接（数据自主权：清空对话
// 前由 accountdata 调用）。幂等。返回吊销的链接数。
func (s *Service) RevokeAllForUser(ctx context.Context, userID string) error {
	uds, ok := any(s.repo).(userDataStore)
	if !ok {
		return errors.New("分享模块的吊销能力未接线（repo 未实现 userDataStore）")
	}
	if _, err := uds.RevokeAllForUser(ctx, userID, s.now()); err != nil {
		return errs.ErrInternal.WithDetail("吊销分享链接失败: " + err.Error())
	}
	return nil
}

// PurgeUserData 注销清理：删除该用户的全部分享记录。幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.repo).(userDataStore)
	if !ok {
		return errors.New("分享模块的清理能力未接线（repo 未实现 userDataStore）")
	}
	if _, err := uds.DeleteAllByUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除分享记录失败: " + err.Error())
	}
	return nil
}

// ListForExport 实现 userDataStore。显式只取状态元数据：快照列是固化后的
// 消息正文，体量大且导出文档不需要它（导出的是链接状态，不是再次打包内容）。
func (r *Repo) ListForExport(ctx context.Context, userID string) ([]Share, error) {
	var out []Share
	err := r.db.WithContext(ctx).Model(&Share{}).
		Select("id, conversation_id, user_id, created_at, expires_at, revoked_at").
		Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// DeleteAllByUser 实现 userDataStore。
func (r *Repo) DeleteAllByUser(ctx context.Context, userID string) (int64, error) {
	res := r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Share{})
	return res.RowsAffected, res.Error
}

// RevokeAllForUser 实现 userDataStore。与单会话撤销同口径：吊销即清空快照
// 内容与固化时刻，固化的私有消息不随失效行滞留。
func (r *Repo) RevokeAllForUser(ctx context.Context, userID string, now time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Share{}).
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Updates(map[string]any{"revoked_at": now, "snapshot": nil, "snapshot_at": nil})
	return res.RowsAffected, res.Error
}

var _ userDataStore = (*Repo)(nil)
