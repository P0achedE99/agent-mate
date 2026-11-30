package notify

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// store 抽象数据访问，单元测试用假实现替换（不必连数据库）。
type store interface {
	// Create 写入一条通知（ID 由应用层生成）。
	Create(ctx context.Context, n *Notification) error
	// FindMergable 取合并目标：同用户、同类型、同 merge_key 下未读且未
	// 处理的通知（取最新一条）；没有返回 (nil, nil)。
	FindMergable(ctx context.Context, userID, typ, mergeKey string) (*Notification, error)
	// ApplyMerge 把合并内容写进已有通知（标题、正文、data、created_at）。
	ApplyMerge(ctx context.Context, id string, title, body string, data Payload, createdAt time.Time) error
	// GetByID 按用户与 ID 取一条通知；不存在返回 (nil, nil)。
	GetByID(ctx context.Context, userID, id string) (*Notification, error)
	// Count 该用户的通知总量（软上限判定用）。
	Count(ctx context.Context, userID string) (int64, error)
	// CountUnread 该用户的未读总数（列表接口的 unread_count，与筛选无关）。
	CountUnread(ctx context.Context, userID string) (int64, error)
	// List 分页取该用户的通知，按创建时间倒序；unreadOnly 为真时只取未读。
	// total 是当前筛选条件下的总数。
	List(ctx context.Context, userID string, unreadOnly bool, offset, limit int) ([]Notification, int64, error)
	// MarkRead 把一条通知置为已读；已读的行不再覆盖（幂等）。
	// 返回是否有行被更新——没有可能是「不存在」或「本来就已读」，由服务层区分。
	MarkRead(ctx context.Context, userID, id string, at time.Time) (bool, error)
	// MarkAllRead 把该用户全部未读置为已读，返回条数。
	MarkAllRead(ctx context.Context, userID string, at time.Time) (int64, error)
	// Delete 删除该用户的一条通知，返回是否存在过。
	Delete(ctx context.Context, userID, id string) (bool, error)
	// Clear 按条件清理该用户的通知：readOnly 只删已读；before 只删创建
	// 时间早于它的，nil 不限时间。返回删除条数。
	Clear(ctx context.Context, userID string, before *time.Time, readOnly bool) (int64, error)
	// TrimOldestRead 删最旧的已读通知，使该用户总量降到 keep 以内；
	// 已读行不足时删完为止，绝不碰未读。返回删除条数。
	TrimOldestRead(ctx context.Context, userID string, keep int) (int64, error)
	// Cleanup 删除已读早于 readBefore、创建早于 createdBefore、或归档早于
	// archivedBefore 的通知（每日清理，跨用户）。三个条件独立执行，返回
	// 合计删除条数。
	Cleanup(ctx context.Context, readBefore, createdBefore, archivedBefore time.Time) (int64, error)

	// ---- 收件箱（inbox.go 的业务用）----

	// ListInbox 按筛选分页取收件箱项。排序固定：未处理的待确认与提醒排在
	// 前面（组内按创建时间倒序），其余按创建时间倒序。total 是筛选下的总数。
	ListInbox(ctx context.Context, userID string, f InboxFilter, offset, limit int) ([]Notification, int64, error)
	// CountUnarchivedByType 未归档行按 type 分组计总数、未读数与未处理数
	//（summary 的原料，一次查询带回全部口径）。
	CountUnarchivedByType(ctx context.Context, userID string) ([]TypeCount, error)
	// MarkAllInboxRead 把收件箱内（未归档）的全部未读置为已读，返回条数。
	// 已归档的不动（read-all 只对在箱的生效）。
	MarkAllInboxRead(ctx context.Context, userID string, at time.Time) (int64, error)
	// Archive 归档一条（置 archived_at）；已归档的不再覆盖（幂等）。返回
	// 是否更新了行——没有可能是「不存在」或「本来已归档」，由服务层区分。
	Archive(ctx context.Context, userID, id string, at time.Time) (bool, error)
	// Restore 把一条移回收件箱（清 archived_at）；未归档的原样（幂等）。
	Restore(ctx context.Context, userID, id string) (bool, error)
	// Resolve 把一条收口（置 resolved_at 与 resolution）；已处理的不再覆盖
	//（幂等，首次写入的结论不因重复动作被改掉）。
	Resolve(ctx context.Context, userID, id string, at time.Time, resolution string) (bool, error)
	// ArchiveAll 按筛选批量归档未归档的通知，但绝不归档「未处理的待确认
	// 与提醒」——一键归档不得把该办的事藏起来。返回归档条数。
	ArchiveAll(ctx context.Context, userID string, f InboxFilter, at time.Time) (int64, error)
}

// InboxFilter 是收件箱列表与批量归档共用的筛选；零值 = 不限。
type InboxFilter struct {
	Kind  string // 分类（Kind() 的取值，翻译成 type 集合）
	State string // open / resolved / archived，空不限
	Type  string // 原始 type，空不限
}

// TypeCount 是未归档通知按 type 的一组计数（summary 的原料）。
type TypeCount struct {
	Type   string
	Total  int64
	Unread int64
	Open   int64
}

// Repo 是 notifications 表的数据访问层（GORM），仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造数据访问层。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 写入一条通知。
func (r *Repo) Create(ctx context.Context, n *Notification) error {
	return r.db.WithContext(ctx).Create(n).Error
}

// FindMergable 取合并目标：同用户、同类型、同 merge_key 下未读且未处理的
// 通知里取最新一条（并发下的重复合并由「最后写赢」兜底，语义仍是只留一条）。
func (r *Repo) FindMergable(ctx context.Context, userID, typ, mergeKey string) (*Notification, error) {
	var n Notification
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND type = ? AND merge_key = ? AND read_at IS NULL AND resolved_at IS NULL",
			userID, typ, mergeKey).
		Order("created_at DESC").
		First(&n).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &n, nil
}

// ApplyMerge 把合并内容写进已有通知（标题、正文、data、created_at）：
// 用户看到的是「同一条通知被刷新成最新结果」，未读数不因重复运行上涨。
func (r *Repo) ApplyMerge(ctx context.Context, id string, title, body string, data Payload, createdAt time.Time) error {
	return r.db.WithContext(ctx).Model(&Notification{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"title":      title,
			"body":       body,
			"data":       data,
			"created_at": createdAt,
		}).Error
}

// GetByID 按用户与 ID 取一条通知；不存在返回 (nil, nil)。用户维度放在
// WHERE 里：别人的通知从查询口径上就取不到（越权按 404 处理）。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Notification, error) {
	var n Notification
	err := r.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, id).First(&n).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &n, nil
}

// Count 该用户的通知总量。
func (r *Repo) Count(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Notification{}).Where("user_id = ?", userID).Count(&n).Error
	return n, err
}

// CountUnread 该用户的未读总数。
func (r *Repo) CountUnread(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND read_at IS NULL", userID).Count(&n).Error
	return n, err
}

// List 分页取该用户的通知，按创建时间倒序。
func (r *Repo) List(ctx context.Context, userID string, unreadOnly bool, offset, limit int) ([]Notification, int64, error) {
	q := r.db.WithContext(ctx).Model(&Notification{}).Where("user_id = ?", userID)
	if unreadOnly {
		q = q.Where("read_at IS NULL")
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []Notification
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

// MarkRead 把一条通知置为已读。WHERE 带 read_at IS NULL：并发标记时不
// 覆盖第一次写入的已读时间（幂等语义）。
func (r *Repo) MarkRead(ctx context.Context, userID, id string, at time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND id = ? AND read_at IS NULL", userID, id).
		Update("read_at", at)
	return res.RowsAffected > 0, res.Error
}

// MarkAllRead 把该用户全部未读置为已读。
func (r *Repo) MarkAllRead(ctx context.Context, userID string, at time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND read_at IS NULL", userID).
		Update("read_at", at)
	return res.RowsAffected, res.Error
}

// Delete 删除该用户的一条通知。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, id).Delete(&Notification{})
	return res.RowsAffected > 0, res.Error
}

// Clear 按条件清理该用户的通知。
func (r *Repo) Clear(ctx context.Context, userID string, before *time.Time, readOnly bool) (int64, error) {
	q := r.db.WithContext(ctx).Where("user_id = ?", userID)
	if readOnly {
		q = q.Where("read_at IS NOT NULL")
	}
	if before != nil {
		q = q.Where("created_at < ?", *before)
	}
	res := q.Delete(&Notification{})
	return res.RowsAffected, res.Error
}

// TrimOldestRead 删最旧的已读通知，使总量降到 keep 以内。删除条数按
// 「当前总量 - keep」算但不超过已读数：子查询按 (created_at, id) 升序取
// 超额部分的已读行。并发写入下删多删少都不影响正确性（软上限本就不严格）。
func (r *Repo) TrimOldestRead(ctx context.Context, userID string, keep int) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
DELETE FROM notifications
WHERE user_id = ? AND read_at IS NOT NULL
  AND id IN (
    SELECT id FROM notifications
    WHERE user_id = ? AND read_at IS NOT NULL
    ORDER BY created_at ASC, id ASC
    LIMIT GREATEST((SELECT count(*) FROM notifications WHERE user_id = ?) - ?, 0)
  )`, userID, userID, userID, keep)
	return res.RowsAffected, res.Error
}

// Cleanup 删除已读早于 readBefore、创建早于 createdBefore、或归档早于
// archivedBefore 的通知。三条独立执行：条件重叠时后一条自然删不到已删的
// 行；条数分别累加，中途失败时已删的部分不回滚（清理是尽力而为的周期
// 任务，下轮会重试）。
func (r *Repo) Cleanup(ctx context.Context, readBefore, createdBefore, archivedBefore time.Time) (int64, error) {
	var total int64
	res := r.db.WithContext(ctx).
		Where("read_at IS NOT NULL AND read_at < ?", readBefore).
		Delete(&Notification{})
	if res.Error != nil {
		return total, res.Error
	}
	total += res.RowsAffected
	res = r.db.WithContext(ctx).
		Where("created_at < ?", createdBefore).
		Delete(&Notification{})
	if res.Error != nil {
		return total, res.Error
	}
	total += res.RowsAffected
	res = r.db.WithContext(ctx).
		Where("archived_at IS NOT NULL AND archived_at < ?", archivedBefore).
		Delete(&Notification{})
	if res.Error != nil {
		return total, res.Error
	}
	total += res.RowsAffected
	return total, nil
}

// ---- 收件箱查询 ----

// applyInboxFilter 把收件箱筛选翻译成 WHERE 条件（列表与批量归档共用）。
func applyInboxFilter(q *gorm.DB, f InboxFilter) *gorm.DB {
	if f.Kind != "" {
		// notice 是兜底分类（不在映射表里）：语义是「除已登记类型外的全部」，
		// 用 NOT IN 表达；其余 kind 直接翻译成 type 集合
		if f.Kind == KindNotice {
			q = q.Where("type NOT IN ?", mappedTypes)
		} else {
			// kind 在入口层已校验过合法，映射表必然命中
			q = q.Where("type IN ?", kindTypes[f.Kind])
		}
	}
	if f.Type != "" {
		q = q.Where("type = ?", f.Type)
	}
	switch f.State {
	case InboxStateOpen:
		q = q.Where("archived_at IS NULL AND resolved_at IS NULL")
	case InboxStateResolved:
		q = q.Where("archived_at IS NULL AND resolved_at IS NOT NULL")
	case InboxStateArchived:
		q = q.Where("archived_at IS NOT NULL")
	}
	return q
}

// ListInbox 按筛选分页取收件箱项。排序用 CASE 表达式把「未处理的待确认与
// 提醒」排成第 0 组，其余第 1 组，组内按创建时间倒序——该办的事置顶。
func (r *Repo) ListInbox(ctx context.Context, userID string, f InboxFilter, offset, limit int) ([]Notification, int64, error) {
	q := applyInboxFilter(r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ?", userID), f)
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []Notification
	err := q.Order(`CASE WHEN archived_at IS NULL AND resolved_at IS NULL
			AND type IN ('confirm_required', 'reminder_due') THEN 0 ELSE 1 END ASC,
			created_at DESC`).
		Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

// CountUnarchivedByType 未归档行按 type 分组计总数、未读数与未处理数。
func (r *Repo) CountUnarchivedByType(ctx context.Context, userID string) ([]TypeCount, error) {
	var rows []TypeCount
	err := r.db.WithContext(ctx).Model(&Notification{}).
		Select(`type,
			count(*) AS total,
			count(*) FILTER (WHERE read_at IS NULL) AS unread,
			count(*) FILTER (WHERE resolved_at IS NULL) AS open`).
		Where("user_id = ? AND archived_at IS NULL", userID).
		Group("type").
		Scan(&rows).Error
	return rows, err
}

// MarkAllInboxRead 把收件箱内（未归档）的全部未读置为已读。
func (r *Repo) MarkAllInboxRead(ctx context.Context, userID string, at time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND archived_at IS NULL AND read_at IS NULL", userID).
		Update("read_at", at)
	return res.RowsAffected, res.Error
}

// Archive 归档一条。WHERE 带 archived_at IS NULL：重复归档不覆盖第一次的
// 时间（幂等语义，与 MarkRead 同款）。
func (r *Repo) Archive(ctx context.Context, userID, id string, at time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND id = ? AND archived_at IS NULL", userID, id).
		Update("archived_at", at)
	return res.RowsAffected > 0, res.Error
}

// Restore 把一条移回收件箱；未归档的原样（幂等）。
func (r *Repo) Restore(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND id = ? AND archived_at IS NOT NULL", userID, id).
		Update("archived_at", nil)
	return res.RowsAffected > 0, res.Error
}

// Resolve 把一条收口。WHERE 带 resolved_at IS NULL：已处理的结论不被重复
// 动作覆盖（幂等语义）。
func (r *Repo) Resolve(ctx context.Context, userID, id string, at time.Time, resolution string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND id = ? AND resolved_at IS NULL", userID, id).
		Updates(map[string]any{"resolved_at": at, "resolution": resolution})
	return res.RowsAffected > 0, res.Error
}

// ArchiveAll 按筛选批量归档未归档的通知。NOT 条件把「未处理的待确认与
// 提醒」挡在外面：一键归档只收没有后续动作或已收口的事。
func (r *Repo) ArchiveAll(ctx context.Context, userID string, f InboxFilter, at time.Time) (int64, error) {
	q := applyInboxFilter(r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND archived_at IS NULL", userID), f).
		Where("NOT (resolved_at IS NULL AND type IN ?)", urgentTypes)
	res := q.Update("archived_at", at)
	return res.RowsAffected, res.Error
}
