package file

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// errFileNotFound 查询无结果（或不属于该用户）的哨兵错误，
// 在 service 层统一映射为 404。
var errFileNotFound = errors.New("file not found")

// repo 文件元数据的数据访问。仅本模块可用，跨模块只经 service 接口。
type repo struct {
	db *gorm.DB
}

// newRepo 构造数据访问。
func newRepo(db *gorm.DB) *repo { return &repo{db: db} }

// insert 写入文件元数据记录。ID 由这里生成，保证应用层生成 ID 的规范统一收口。
func (r *repo) insert(ctx context.Context, f *File) error {
	if f.ID == "" {
		f.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(f).Error
}

// getByID 按 ID 取文件记录。user_id 是强制条件：任何查询都必须带所有权过滤。
// 查不到（或不是本人的）返回 errFileNotFound。
func (r *repo) getByID(ctx context.Context, id, userID string) (*File, error) {
	var f File
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errFileNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// listExpiredMedia 取「已到期但未标记清理」的文件（清理任务扫描）：受保留期
// 约束的口径以落库列为准——expires_at 非空且已过时刻，行即到期；知识库文档
// 与头像（expires_at 为 NULL）天然不在其中。expires_at 过滤与迁移 000069 的
// 部分索引 idx_files_expire_scan (expires_at) 对齐，排序键 created_at 不在索引
// 里但待清理集始终是小子集，内存排序可忽略；按 (created_at, id) 键集分页——
// 游标之后继续取，删除失败被跳过的行不会挡住后面的文件；首批游标传零值即可
// 扫全量。
func (r *repo) listExpiredMedia(ctx context.Context, limit int, afterCreated time.Time, afterID string, now time.Time) ([]File, error) {
	var out []File
	q := r.db.WithContext(ctx).
		Where("expired_at IS NULL AND expires_at IS NOT NULL AND expires_at < ?", now).
		Order("created_at ASC, id ASC").
		Limit(limit)
	if !afterCreated.IsZero() {
		q = q.Where("(created_at > ? OR (created_at = ? AND id > ?))", afterCreated, afterCreated, afterID)
	}
	err := q.Find(&out).Error
	return out, err
}

// expiryOf 按 ID 清单取本人文件（消息列表补齐旧附件的保留期信息用）。
// 不受过期闸拦截：已过期的文件同样返回——补齐的就是它们的过期时刻。
func (r *repo) expiryOf(ctx context.Context, userID string, ids []string) ([]File, error) {
	var out []File
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND id IN ?", userID, ids).
		Find(&out).Error
	return out, err
}

// listAvatarFiles 分批取「avatar 用途且未清理」的文件行（孤儿头像清理扫描，
// 见 avatar_expiry.go）。已清理的行（expired_at 非空）不再进入扫描——清理任务
// 处理完就出集合；按 (created_at, id) 键集分页，本轮写过的行不改排序键，
// 游标稳定；首批游标传零值即可扫全量。
func (r *repo) listAvatarFiles(ctx context.Context, limit int, afterCreated time.Time, afterID string) ([]File, error) {
	var out []File
	q := r.db.WithContext(ctx).
		Where("purpose = ? AND expired_at IS NULL", "avatar").
		Order("created_at ASC, id ASC").
		Limit(limit)
	if !afterCreated.IsZero() {
		q = q.Where("(created_at > ? OR (created_at = ? AND id > ?))", afterCreated, afterCreated, afterID)
	}
	err := q.Find(&out).Error
	return out, err
}

// markExpired 写入实际清理时刻。带 expired_at IS NULL 条件：并发或重试场景
// 下不覆盖已写入的标记（首次写入的时刻才是真实清理时刻）。
func (r *repo) markExpired(ctx context.Context, id string, now time.Time) error {
	return r.db.WithContext(ctx).
		Model(&File{}).
		Where("id = ? AND expired_at IS NULL", id).
		Update("expired_at", now).Error
}

// clearableCond 存储类别 → 可清除行的 SQL 条件（与 storage.go 的 categoryOf
// 同一归类口径）。knowledge_base 与 avatar 不可清除：不在这里给条件，未知
// 类别返回 ok=false 让上层按 422 拒绝。
func clearableCond(category string) (string, bool) {
	switch category {
	case StorageCategoryConversation:
		// 对话里的图片 / 视频与仍在保留期内的文档附件；知识库引用的文档
		//（expires_at IS NULL）不在其中
		return "(purpose IN ('image', 'video') OR (purpose = 'document' AND expires_at IS NOT NULL))", true
	case StorageCategoryVoice:
		return "purpose = 'audio'", true
	default:
		return "", false
	}
}

// listClearable 取一批可清除的行（一键清除）：逐类别 OR 起来，只取未清理
// （expired_at IS NULL）的行；已清除的行天然不再命中，保证重复调用幂等。
func (r *repo) listClearable(ctx context.Context, userID string, categories []string, limit int) ([]File, error) {
	cond, err := clearableCondOf(categories)
	if err != nil {
		return nil, err
	}
	var out []File
	err = r.db.WithContext(ctx).
		Where(cond).
		Where("user_id = ? AND expired_at IS NULL", userID).
		Order("created_at ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// countClearable 统计剩余可清除的行数（一键清除的 remaining）。
func (r *repo) countClearable(ctx context.Context, userID string, categories []string) (int64, error) {
	cond, err := clearableCondOf(categories)
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.db.WithContext(ctx).Model(&File{}).
		Where(cond).
		Where("user_id = ? AND expired_at IS NULL", userID).
		Count(&n).Error
	return n, err
}

// clearableCondOf 把类别清单 OR 成一个条件。空清单按全部可清除类别处理
// （调用方已给默认值，这里防御）；不可清除的类别在这里按 422 拒绝。
func clearableCondOf(categories []string) (string, error) {
	if len(categories) == 0 {
		categories = ClearableCategories
	}
	conds := make([]string, 0, len(categories))
	for _, c := range categories {
		cond, ok := clearableCond(c)
		if !ok {
			return "", errs.New(11311, http.StatusUnprocessableEntity,
				"该存储类别不允许清除，只能清除对话文件与语音")
		}
		conds = append(conds, cond)
	}
	if len(conds) == 1 {
		return conds[0], nil
	}
	return "(" + strings.Join(conds, " OR ") + ")", nil
}

// clearOneTx 一键清除的单行事务：FOR UPDATE 锁住该用户的这一行并复核可清除
// 条件（类别口径 + expires_at 非空 + expired_at 为空），通过后由调用方删
// 对象，成功即在锁下写清理标记并提交。返回 false 表示行不满足条件——批次
// 查出与删除之间被并发建档（MarkPersistent 把 expires_at 置 NULL）或已清理，
// 跳过不删。删对象失败回滚整行：行回到可清除集合，下一轮幂等重试。
// 锁横跨对象删除：MarkPersistent 的条件更新会在这把锁上排队，清除提交后
// 它影响 0 行，由调用方按 410 拒绝——知识库建档拿不到已被清除的文件。
func (r *repo) clearOneTx(ctx context.Context, userID, fileID string, categories []string, now time.Time,
	remove func(ctx context.Context, key string) error) (bool, error) {
	cleared := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cleared = false
		var f File
		cond, cerr := clearableCondOf(categories)
		if cerr != nil {
			return cerr
		}
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ? AND expired_at IS NULL AND expires_at IS NOT NULL AND ("+cond+")",
				fileID, userID).
			First(&f).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil // 不满足条件：跳过（不算错误）
		}
		if err != nil {
			return err
		}
		// 先删后标（硬约束，与清理任务一致）：标记不可逆，删除可重试
		if err := remove(ctx, f.ObjectKey); err != nil {
			return err
		}
		if err := tx.Model(&File{}).
			Where("id = ? AND expired_at IS NULL", f.ID).
			Update("expired_at", now).Error; err != nil {
			return err
		}
		cleared = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return cleared, nil
}
