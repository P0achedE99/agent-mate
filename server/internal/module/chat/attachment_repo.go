package chat

import (
	"context"
	"time"

	"github.com/lib/pq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// attachment_texts 表（迁移 000031）的数据访问。缓存行按 file_id 全库唯一，
// 同一文件只提取一次；读取侧只取元数据列（命中判断与快照回填只需要计数，
// 8 MB 级的 content 列不该在每次生成时白拉一遍——正文由下一棒的注入路径
// 按需再取）。

// upsertAttachmentTextCols 是冲突时整体覆盖的列：不含 summary 与
// summary_status——那是下一棒摘要流程的字段，重新提取不该清掉已有的摘要。
var upsertAttachmentTextCols = []string{"kind", "page_count", "char_count", "content", "page_offsets", "updated_at"}

// GetAttachmentText 按 file_id 取缓存行（带归属过滤）；只取元数据列，
// Content 不装填。不存在返回 (nil, nil)。
func (r *Repo) GetAttachmentText(ctx context.Context, userID, fileID string) (*AttachmentText, error) {
	var row AttachmentText
	err := r.db.WithContext(ctx).
		Select("file_id", "user_id", "kind", "page_count", "char_count").
		Where("file_id = ? AND user_id = ?", fileID, userID).
		First(&row).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// GetAttachmentTextContent 按 file_id 取缓存行的全部列（含 8 MB 级的
// content）：提示词注入、read_attachment 读取与摘要消费者都需要正文，
// 只在真正要用到正文的路径上调用，命中判断仍走只取元数据列的
// GetAttachmentText。不存在返回 (nil, nil)。
func (r *Repo) GetAttachmentTextContent(ctx context.Context, userID, fileID string) (*AttachmentText, error) {
	var row AttachmentText
	err := r.db.WithContext(ctx).
		Where("file_id = ? AND user_id = ?", fileID, userID).
		First(&row).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// UpdateAttachmentSummaryStatus 摘要状态的条件流转：仅当当前状态等于 from
// 时写成 to（to 为 ready 时同时写入摘要正文）。领取（none→pending）、收尾
// （pending→ready / pending→failed）与发布失败回退（pending→none）共用它，
// 条件更新保证同一文件的并发投递与消费只有一个生效。返回是否生效。
func (r *Repo) UpdateAttachmentSummaryStatus(ctx context.Context, userID, fileID, from, to string, summary *string) (bool, error) {
	cols := map[string]any{"summary_status": to, "updated_at": time.Now().UTC()}
	if summary != nil {
		cols["summary"] = *summary
	}
	res := r.db.WithContext(ctx).Model(&AttachmentText{}).
		Where("file_id = ? AND user_id = ? AND summary_status = ?", fileID, userID, from).
		Updates(cols)
	return res.RowsAffected > 0, res.Error
}

// UpsertAttachmentText 写入缓存行，file_id 冲突时整体覆盖提取结果
// （summary / summary_status 保留原值，见 upsertAttachmentTextCols）。
func (r *Repo) UpsertAttachmentText(ctx context.Context, row *AttachmentText) error {
	now := time.Now().UTC()
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	row.UpdatedAt = now
	// 列上的 CHECK 只认 none/pending/ready/failed，而 PostgreSQL 对 INSERT
	// 的新行做约束检查在 ON CONFLICT 冲突判定之前——调用方留空（Go 零值）
	// 时即使走覆盖更新路径也会先撞约束，这里归一成 none，不让仓储依赖
	// 调用方记得填默认值。
	if row.SummaryStatus == "" {
		row.SummaryStatus = AttachmentSummaryNone
	}
	return r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "file_id"}},
			DoUpdates: clause.AssignmentColumns(upsertAttachmentTextCols),
		}).
		Create(row).Error
}

// DeleteAttachmentText 删除某个文件的缓存行（提取时发现文件已删除的兜底
// 清理），返回是否删除了行。
func (r *Repo) DeleteAttachmentText(ctx context.Context, userID, fileID string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("file_id = ? AND user_id = ?", fileID, userID).
		Delete(&AttachmentText{})
	return res.RowsAffected > 0, res.Error
}

// DeleteUnreferencedAttachmentTexts 删除该用户名下「已无任何消息附件引用」
// 的提取记录（会话/消息删除后的低成本清理）。引用判定与文件删除保护
// （FileAttached）同一口径：messages.attachments 的 jsonb 数组包含（@>），
// 写法也统一成 jsonb_build_array + jsonb_build_object 的数组形式，先按
// user_id 收窄再走 GIN 索引（迁移 000010）。fileIDs 是被删消息附件里
// 出现过的文件集合，空集直接返回。返回删除的行数。
func (r *Repo) DeleteUnreferencedAttachmentTexts(ctx context.Context, userID string, fileIDs []string) (int64, error) {
	if len(fileIDs) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).Exec(
		`DELETE FROM attachment_texts t
		 WHERE t.user_id = ? AND t.file_id = ANY(?::uuid[])
		   AND NOT EXISTS (
		     SELECT 1 FROM messages m
		     WHERE m.user_id = ? AND m.attachments @> jsonb_build_array(jsonb_build_object('file_id', t.file_id))
		   )`,
		userID, pq.Array(fileIDs), userID)
	return res.RowsAffected, res.Error
}

// attachmentFileIDsSelect 是收集查询的公共部分：从消息的附件快照里取文件
// ID（去重，恒按 user_id 收窄）。attachments 恒为 JSON 数组（写入侧保证），
// jsonb_typeof 判断只为防御历史脏数据——jsonb_array_elements 遇到非数组
// 会直接报错。
const attachmentFileIDsSelect = `
	SELECT DISTINCT a->>'file_id' AS file_id
	FROM messages m,
	     jsonb_array_elements(
	         CASE WHEN jsonb_typeof(m.attachments) = 'array'
	             THEN m.attachments ELSE '[]'::jsonb END
	     ) AS a
	WHERE m.user_id = ? AND a->>'file_id' <> ''`

// AttachmentFileIDsOfConversation 收集会话全部消息附件里出现过的文件 ID
// （删除会话前收集；删除后的清理只动「已无任何消息引用」的记录）。
func (r *Repo) AttachmentFileIDsOfConversation(ctx context.Context, userID, conversationID string) ([]string, error) {
	if !validUUID(conversationID) {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).Raw(
		attachmentFileIDsSelect+" AND m.conversation_id = ?", userID, conversationID,
	).Scan(&ids).Error
	return ids, err
}

// AttachmentFileIDsOfMessages 收集一组消息附件里出现过的文件 ID
// （级联删除消息前的收集）。这批消息删掉后不再被任何消息引用的文件，
// 其提取记录随后清理。
func (r *Repo) AttachmentFileIDsOfMessages(ctx context.Context, userID string, messageIDs []string) ([]string, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).Raw(
		attachmentFileIDsSelect+" AND m.id = ANY(?)", userID, pq.Array(messageIDs),
	).Scan(&ids).Error
	return ids, err
}
