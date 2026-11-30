// 数据访问：conversation_shares 表的读写。GORM 直接映射，本模块专用。
package share

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// ErrShareMissing 是按 token 摘要或会话查不到有效行时的哨兵，service 层
// 据此区分「不存在」与其他数据库错误。
var ErrShareMissing = errors.New("分享不存在")

// Repo 是 conversation_shares 的数据访问层。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造数据访问层。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// CreateWithRevoke 在一个事务里把该会话已有的有效分享写上撤销时间并清空
// 快照（重新生成等于对旧行做了一次撤销：旧链接失效，固化的私有消息与
// 单会话撤销同口径不留库），再插入新分享。部分唯一索引
// （conversation_id WHERE revoked_at IS NULL）由先撤销后插入的顺序保证不被
// 触碰；并发创建同一会话时后提交者会撞唯一索引报错（按内部错误处理，
// 重试即可，正常交互不会并发到这个程度）。
func (r *Repo) CreateWithRevoke(ctx context.Context, share *Share) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Share{}).
			Where("conversation_id = ? AND revoked_at IS NULL", share.ConversationID).
			Updates(map[string]any{
				"revoked_at":  time.Now().UTC(),
				"snapshot":    nil,
				"snapshot_at": nil,
			}).Error; err != nil {
			return err
		}
		return tx.Create(share).Error
	})
}

// ActiveByConversation 取会话当前的有效分享：未撤销且未过期。
// 过期了的也算「没有」（返回 ErrShareMissing），与公开读取的失效口径一致。
// 只取元数据列，消息条数用 SQL 直读（jsonb_array_length）：状态接口只需要
// 条数，整份反序列化 JSONB 会把固化正文白白搬一遍内存。jsonb_typeof 先验
// 形状：手工改库把 snapshot 写成非数组（或 NULL）时不报 500，条数按 0 算。
func (r *Repo) ActiveByConversation(ctx context.Context, conversationID string) (*Share, error) {
	var row Share
	err := r.db.WithContext(ctx).
		Select(`id, conversation_id, user_id, token_hash, created_at, expires_at, revoked_at, snapshot_at, `+
			`CASE WHEN jsonb_typeof(snapshot -> 'messages') = 'array' THEN jsonb_array_length(snapshot -> 'messages') ELSE 0 END AS message_count`).
		Where("conversation_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", conversationID, time.Now().UTC()).
		Order("created_at DESC").
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrShareMissing
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// RevokeByConversation 撤销会话的有效分享（写 revoked_at），返回是否撤销了行。
// 没有有效分享时影响 0 行（幂等：撤销接口对「本来就没有」同样算成功）。
// 撤销即顺带把快照内容与固化时刻一并置空：链接已失效，固化的私有消息
// 不必留到清理期。
func (r *Repo) RevokeByConversation(ctx context.Context, conversationID string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Share{}).
		Where("conversation_id = ? AND revoked_at IS NULL", conversationID).
		Updates(map[string]any{"revoked_at": time.Now().UTC(), "snapshot": nil, "snapshot_at": nil})
	return res.RowsAffected > 0, res.Error
}

// FillSnapshot 给还没有快照的有效分享行补写内容快照（存量分享首次公开读取
// 时）。三重条件各司其职：snapshot IS NULL 保证并发首读只有一行写成功，
// 先到者定内容；revoked_at IS NULL 与未过期条件防止把快照补进已失效的行
// ——撤销恰好把 snapshot 置回 NULL，没有这道守卫，存量行首读与撤销并发时
// 会把私有内容写回已撤销的行。返回影响行数：0 行说明条件未命中（已失效
// 或被并发首读抢先补写），由调用方复核失效状态后决定响应。快照写失败
// 不影响本次读取（响应已用现场读到的内容组装）。
func (r *Repo) FillSnapshot(ctx context.Context, id string, content *SnapshotContent, at time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Share{}).
		Where("id = ? AND snapshot IS NULL AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", id, time.Now().UTC()).
		Updates(map[string]any{"snapshot": content, "snapshot_at": at})
	return res.RowsAffected, res.Error
}

// ByTokenHash 按 token 摘要取分享行（不管是否有效，失效判定在 service 层：
// 要区分 404 与 410，就不能在 SQL 里把失效行过滤掉）。
func (r *Repo) ByTokenHash(ctx context.Context, tokenHash string) (*Share, error) {
	var row Share
	err := r.db.WithContext(ctx).
		Where("token_hash = ?", tokenHash).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrShareMissing
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// CleanupCandidate 是清理任务的待删行。
type CleanupCandidate struct {
	ID             string     `gorm:"column:id"`
	ConversationID string     `gorm:"column:conversation_id"`
	UserID         string     `gorm:"column:user_id"`
	RevokedAt      *time.Time `gorm:"column:revoked_at"`
	ExpiresAt      *time.Time `gorm:"column:expires_at"`
}

// ClearExpiredSnapshots 把已到期分享行的快照清空（单批，limit 上限）：
// 链接过期后访客已按 410 拒绝，固化的私有消息不必陪行留满 30 天，到期即
// 清、行本体（元数据）仍按 30 天留存。条件只看到期不看撤销：撤销路径本来
// 就把 snapshot 置 NULL，snapshot IS NOT NULL 天然不含已撤销行。幂等：
// 已清空的行不再命中条件。返回本批影响行数。
func (r *Repo) ClearExpiredSnapshots(ctx context.Context, now time.Time, limit int) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE conversation_shares SET snapshot = NULL, snapshot_at = NULL
		WHERE id IN (
			SELECT id FROM conversation_shares
			WHERE snapshot IS NOT NULL AND expires_at IS NOT NULL AND expires_at < ?
			LIMIT ?
		)`, now, limit)
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}

// CleanupOldCandidates 取「已撤销超过 cutoff」「已过期超过 cutoff」的行
// （确定要删的）。cutoff 由调用方传「当前时间减 30 天」。单批有上限，
// 一次扫太多会拖长任务持锁时间。
//
// 留存口径：撤销与重新生成是即时清空（快照列当场置 NULL，固化内容不留库）；
// 过期未撤销的行对访客同样立即 410，快照在到期后下一轮清理（约 10 分钟内）
// 由 ClearExpiredSnapshots 清空，行本体（元数据）30 天后删除。会话先被
// 删掉的行走 CleanupPendingCheck 提前删（下一轮就删）。
func (r *Repo) CleanupOldCandidates(ctx context.Context, revokedBefore, expiredBefore time.Time, limit int) ([]CleanupCandidate, error) {
	var rows []CleanupCandidate
	err := r.db.WithContext(ctx).Model(&Share{}).
		Select("id, conversation_id, user_id, revoked_at, expires_at").
		Where("revoked_at < ? OR (expires_at IS NOT NULL AND expires_at < ?)", revokedBefore, expiredBefore).
		Order("created_at ASC").
		Limit(limit).
		Scan(&rows).Error
	return rows, err
}

// CleanupPendingCheck 取还不满足时间条件的行（撤销未满 30 天、未过期或
// 永久），供 service 逐行核对「会话是否已删除」——这类行只有会话没了才删，
// 否则永久有效的分享会无限滞留。按创建时间正序小步扫，最终覆盖全表。
// NULL 要显式判：`NOT (revoked_at < ?)` 遇 NULL 得 NULL，未撤销的行会被
// 三值逻辑悄悄漏掉（集成测试抓过）。
func (r *Repo) CleanupPendingCheck(ctx context.Context, cutoff time.Time, limit int) ([]CleanupCandidate, error) {
	var rows []CleanupCandidate
	err := r.db.WithContext(ctx).Model(&Share{}).
		Select("id, conversation_id, user_id, revoked_at, expires_at").
		Where("(revoked_at IS NULL OR revoked_at >= ?) AND (expires_at IS NULL OR expires_at >= ?)", cutoff, cutoff).
		Order("created_at ASC").
		Limit(limit).
		Scan(&rows).Error
	return rows, err
}

// DeleteByIDs 按 ID 批量删行。任务幂等的关键：行已被其他实例删掉时
// 影响行数减少但不报错，下一轮自然收敛到空集。
func (r *Repo) DeleteByIDs(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).
		Where("id IN ?", ids).
		Delete(&Share{}).Error
}
