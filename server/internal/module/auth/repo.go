package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// errDuplicateEmail 是 users.email 唯一索引冲突的哨兵错误，
// repo 把数据库错误翻译成它，service 再转成 409 业务错误。
var errDuplicateEmail = errors.New("邮箱已存在")

// repo 是本模块的数据访问接口，只被 service 依赖；接口化便于单测替换。
// 查不到目标时统一返回 (nil, nil)，由 service 决定映射成什么业务错误。
type repo interface {
	// 用户
	FindUserByEmail(ctx context.Context, email string) (*User, error)
	FindUserByID(ctx context.Context, id string) (*User, error)
	// FindEmailsByIDs 按主键批量查邮箱（监控模块给失败记录补邮箱标签用）。
	FindEmailsByIDs(ctx context.Context, ids []string) (map[string]string, error)
	// CreateUser 创建用户（引导建管理员、管理员开户等场景）；
	// 邮箱冲突返回 errDuplicateEmail。
	CreateUser(ctx context.Context, u *User) error
	UpdateProfile(ctx context.Context, userID string, up ProfileUpdate) error
	UpdatePasswordHash(ctx context.Context, userID, hash string) error
	// SetPasswordAndRevokeDevices 在一个事务里写新密码哈希并清除强制改密
	// 标记、吊销该用户除 exceptID 外的全部未吊销设备（改密成功即下线其他
	// 设备）。写密码与下线设备必须同成功同失败，避免「密码已改、其他设备
	// 还能拿旧凭据刷新」的半截状态。返回被吊销设备 ID 列表（通知事件用）。
	SetPasswordAndRevokeDevices(ctx context.Context, userID, hash, exceptID string) ([]string, error)
	// ResetPasswordAndRevokeDevices 在一个事务里写入重置后的密码哈希、强制
	// 改密标记置真，并吊销该用户全部未吊销设备（管理员重置密码）。
	// 返回被吊销设备 ID 列表。
	ResetPasswordAndRevokeDevices(ctx context.Context, userID, hash string) ([]string, error)
	// TouchLastLogin 刷新最近登录时间（登录成功的尽力更新，失败不影响登录）。
	TouchLastLogin(ctx context.Context, userID string, at time.Time) error
	// UpdateAdminFields 按给定字段更新用户（管理员修改；字段由服务层校验）。
	UpdateAdminFields(ctx context.Context, userID string, fields map[string]any) error
	// UpdateAdminFieldsAndRevokeDevices 在一个事务里按给定字段更新用户并
	// 吊销其全部未吊销设备（管理员停用账号场景）。返回被吊销设备 ID 列表。
	UpdateAdminFieldsAndRevokeDevices(ctx context.Context, userID string, fields map[string]any) ([]string, error)
	// ListUsersForAdmin 管理员用户列表：搜索按邮箱与昵称模糊匹配（已转义），
	// role/status 精确过滤，创建时间倒序分页，附总数。
	ListUsersForAdmin(ctx context.Context, q AdminUserQuery, offset, limit int) ([]*User, int64, error)
	// AvatarFileInUse 判断文件是否正被该用户用作头像（users.avatar_file_id）。
	AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error)
	// ReferencedAvatarFileIDs 返回当前仍被用作头像的文件 ID 全集（users.
	// avatar_file_id 非空的未注销用户）。文件模块在「安排头像过期」与孤儿
	// 头像清理前核对共用引用用：同一张头像可能同时被智能体使用，只有全集
	// 才能判断「还有没有人用」。
	ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error)
	// MergePreferences 以 jsonb 合并语义写入偏好键：只写给定的键，列里的
	// 其他键原样保留（单条 UPDATE 原子完成「读合并写」，不留并发丢键的
	// 窗口）。偏好键集合由服务层校验，这里不做内容校验。
	MergePreferences(ctx context.Context, userID string, patch map[string]any) error
	// FindPreferences 只读 preferences 列（窄查询：不带口令哈希等其余列）。
	// 行不存在或已注销返回 found=false，由服务层映射成 404。
	FindPreferences(ctx context.Context, userID string) (map[string]any, bool, error)

	// 设备
	CreateDevice(ctx context.Context, d *Device) error
	FindDevice(ctx context.Context, id string) (*Device, error)
	ListDevicesByUser(ctx context.Context, userID string, offset, limit int) ([]*Device, int64, error)
	// RotateDeviceSession 原子轮换设备的刷新令牌哈希：仅当表里的当前哈希
	// 仍等于 expectHash 时更新（并发双重提交只有一方成功，另一方按重放
	// 处理），并同步刷新过期时间与最近活跃时间。返回是否轮换成功。
	RotateDeviceSession(ctx context.Context, deviceID, expectHash, newHash string, expiresAt, lastActive time.Time) (bool, error)
	// RevokeDevice 写 revoked_at 吊销单台设备，它的访问令牌随即失效。
	// UPDATE 带归属条件（id + user_id）：影响行数为 0 表示设备不存在或不
	// 属于该用户，由调用方决定映射成什么业务错误。
	RevokeDevice(ctx context.Context, userID, deviceID string) (bool, error)
	// RevokeUserDevices 吊销用户名下除 exceptID 外的全部未吊销设备；
	// exceptID 为空表示全部吊销。返回被吊销设备的 ID 列表（通知事件用）。
	RevokeUserDevices(ctx context.Context, userID, exceptID string) ([]string, error)
	// MarkDeletedAndRevoke 在一个事务里写注销时刻并吊销该用户全部未吊销
	// 设备（账号注销）。返回被吊销设备的 ID 列表（通知事件用）。
	MarkDeletedAndRevoke(ctx context.Context, userID string, at time.Time) ([]string, error)
	// HardDeleteUser 硬删用户行与其全部设备行（后台清理的最后一步）。
	// 行不存在时是空操作（幂等）。
	HardDeleteUser(ctx context.Context, userID string) error
	// PurgeDevices 删除该用户的全部设备行（第一遍清理用，保留用户行）。
	PurgeDevices(ctx context.Context, userID string) error
	// PruneStaleDevices 分批删除已失效超过保留期的设备行（已登出或已过期，
	// 见 service 层的保留期常量），返回删除总行数。条件只看行自身的时间
	// 字段，与注销用户的数据清理路径（PurgeUserData）互不相干。
	PruneStaleDevices(ctx context.Context, before time.Time, limit int) (int64, error)
	// CountActiveAdmins 统计启用中的管理员数量（排除已注销）。
	// 最后一个管理员不能注销自己的保护用。
	CountActiveAdmins(ctx context.Context) (int64, error)
	// IsAdmin 查询该用户是否是启用中的管理员。
	IsAdmin(ctx context.Context, userID string) (bool, error)
	// NullifyInviteReferences 把邀请码里指向该用户的引用清空（used_by），
	// 避免硬删用户行后邀请码表留下指向不存在用户的引用。
	NullifyInviteReferences(ctx context.Context, userID string) error
}

// gormRepo 是 repo 的 GORM 实现。
type gormRepo struct {
	db *gorm.DB
}

// newRepo 构造数据访问层。
func newRepo(db *gorm.DB) repo { return &gormRepo{db: db} }

// FindUserByEmail 按邮箱查用户（邮箱入库前已统一小写）。
func (r *gormRepo) FindUserByEmail(ctx context.Context, email string) (*User, error) {
	var u User
	err := r.db.WithContext(ctx).Where("email = ?", email).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// FindUserByID 按主键查用户。
func (r *gormRepo) FindUserByID(ctx context.Context, id string) (*User, error) {
	var u User
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// FindEmailsByIDs 按主键批量查邮箱（不存在 / 已注销的 ID 不出现在结果里）。
// 监控模块给失败记录补管理员易读的邮箱标签用；一条 IN 查询，不给监控页
// 逐行打点查。
func (r *gormRepo) FindEmailsByIDs(ctx context.Context, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	type row struct {
		ID    string `gorm:"column:id"`
		Email string `gorm:"column:email"`
	}
	var rs []row
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id IN ?", ids).
		Select("id, email").
		Scan(&rs).Error; err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rs))
	for _, u := range rs {
		out[u.ID] = u.Email
	}
	return out, nil
}

// CreateUser 创建用户。唯一索引冲突翻译成哨兵错误供 service 转 409。
func (r *gormRepo) CreateUser(ctx context.Context, u *User) error {
	normalizePreferences(u)
	err := r.db.WithContext(ctx).Create(u).Error
	return translateDuplicate(err)
}

// UpdateProfile 按三态更新昵称与头像。updated_at 由 GORM 自动维护。
func (r *gormRepo) UpdateProfile(ctx context.Context, userID string, up ProfileUpdate) error {
	updates := map[string]any{}
	if up.Nickname != nil {
		updates["nickname"] = *up.Nickname
	}
	if up.AvatarSet {
		updates["avatar_file_id"] = up.Avatar // nil 时写 NULL，即清除头像
	}
	if len(updates) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&User{}).
		Where("id = ?", userID).Updates(updates).Error
}

// UpdatePasswordHash 写入新密码哈希。
func (r *gormRepo) UpdatePasswordHash(ctx context.Context, userID, hash string) error {
	return r.db.WithContext(ctx).Model(&User{}).
		Where("id = ?", userID).Update("password_hash", hash).Error
}

// MergePreferences 实现 repo：把补丁键合并进 preferences 列（jsonb ||），
// 只覆盖给定键，其余键原样保留；用户行不存在时 0 行受影响（调用方已在
// 写入前做过存在性校验，这里不再区分）。列有 NOT NULL 约束，COALESCE 只
// 是防御。
func (r *gormRepo) MergePreferences(ctx context.Context, userID string, patch map[string]any) error {
	raw, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Exec(`UPDATE users SET
		preferences = COALESCE(preferences, '{}'::jsonb) || ?::jsonb,
		updated_at = now()
		WHERE id = ?`, string(raw), userID).Error
}

// FindPreferences 实现 repo：只取 preferences 列的窄查询（其他模块读偏好
// 与 GET 接口共用，不把口令哈希等列带出存储）。行不存在或已注销返回
// found=false。
func (r *gormRepo) FindPreferences(ctx context.Context, userID string) (map[string]any, bool, error) {
	// jsonb 以文本形式取出，用 NullString 承接（GORM 的 Scan 不把 *[]byte
	// 当字节串目的地）；无行时 Valid=false
	var raw sql.NullString
	if err := r.db.WithContext(ctx).Raw(
		`SELECT preferences FROM users WHERE id = ? AND deleted_at IS NULL`, userID).
		Scan(&raw).Error; err != nil {
		return nil, false, err
	}
	if !raw.Valid || raw.String == "" {
		return nil, false, nil
	}
	var prefs map[string]any
	if raw.String != "null" {
		if err := json.Unmarshal([]byte(raw.String), &prefs); err != nil {
			return nil, false, err
		}
	}
	if prefs == nil {
		prefs = map[string]any{}
	}
	return prefs, true, nil
}

// SetPasswordAndRevokeDevices 实现 repo：一个事务里写新哈希、清强制改密
// 标记并吊销除 exceptID 外的全部未吊销设备，任何一步失败全部回滚，
// 不会出现「密码改了、其他设备还在线」的中间态。
func (r *gormRepo) SetPasswordAndRevokeDevices(ctx context.Context, userID, hash, exceptID string) ([]string, error) {
	return revokeInTx(r.db.WithContext(ctx), userID, exceptID, func(tx *gorm.DB) error {
		return tx.Model(&User{}).
			Where("id = ?", userID).
			Updates(map[string]any{
				"password_hash":        hash,
				"must_change_password": false,
			}).Error
	})
}

// ResetPasswordAndRevokeDevices 实现 repo：一个事务里写重置哈希、强制改密
// 标记置真并吊销全部设备（管理员重置密码）。
func (r *gormRepo) ResetPasswordAndRevokeDevices(ctx context.Context, userID, hash string) ([]string, error) {
	return revokeInTx(r.db.WithContext(ctx), userID, "", func(tx *gorm.DB) error {
		return tx.Model(&User{}).
			Where("id = ?", userID).
			Updates(map[string]any{
				"password_hash":        hash,
				"must_change_password": true,
			}).Error
	})
}

// UpdateAdminFieldsAndRevokeDevices 实现 repo：一个事务里按给定字段更新
// 用户并吊销其全部设备（管理员停用账号场景）。
func (r *gormRepo) UpdateAdminFieldsAndRevokeDevices(ctx context.Context, userID string, fields map[string]any) ([]string, error) {
	return revokeInTx(r.db.WithContext(ctx), userID, "", func(tx *gorm.DB) error {
		return tx.Model(&User{}).
			Where("id = ?", userID).Updates(fields).Error
	})
}

// revokeInTx 是三个「写用户 + 吊销设备」事务方法的公共骨架：先在事务里
// 执行用户行更新，再在同一个事务里吊销设备（先取 ID 列表再写 revoked_at，
// 与 RevokeUserDevices 同语义），任一步失败整体回滚。
func revokeInTx(db *gorm.DB, userID, exceptID string, update func(tx *gorm.DB) error) ([]string, error) {
	var revoked []string
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := update(tx); err != nil {
			return err
		}
		q := tx.Model(&Device{}).
			Where("user_id = ? AND revoked_at IS NULL", userID)
		if exceptID != "" {
			q = q.Where("id <> ?", exceptID)
		}
		if err := q.Pluck("id", &revoked).Error; err != nil {
			return err
		}
		if len(revoked) == 0 {
			return nil
		}
		return tx.Model(&Device{}).
			Where("id IN ?", revoked).
			Update("revoked_at", time.Now()).Error
	})
	if err != nil {
		return nil, err
	}
	return revoked, nil
}

// TouchLastLogin 实现 repo：只刷最近登录时间一行。
func (r *gormRepo) TouchLastLogin(ctx context.Context, userID string, at time.Time) error {
	return r.db.WithContext(ctx).Model(&User{}).
		Where("id = ?", userID).
		Update("last_login_at", at).Error
}

// UpdateAdminFields 实现 repo：字段白名单由服务层保证，这里按给定列更新。
func (r *gormRepo) UpdateAdminFields(ctx context.Context, userID string, fields map[string]any) error {
	return r.db.WithContext(ctx).Model(&User{}).
		Where("id = ?", userID).Updates(fields).Error
}

// escapeLike 转义 LIKE 模式里的通配符与转义符（搜索串来自外部输入）。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	return strings.ReplaceAll(s, "_", `\_`)
}

// ListUsersForAdmin 实现 repo。搜索按邮箱与昵称模糊匹配，role/status 精确
// 过滤，创建时间倒序（同级按 id 稳定次序），分页带总数。
func (r *gormRepo) ListUsersForAdmin(ctx context.Context, q AdminUserQuery, offset, limit int) ([]*User, int64, error) {
	query := r.db.WithContext(ctx).Model(&User{})
	if s := strings.TrimSpace(q.Search); s != "" {
		esc := escapeLike(s)
		pattern := "%" + esc + "%"
		query = query.Where("email LIKE ? ESCAPE '\\' OR nickname LIKE ? ESCAPE '\\'", pattern, pattern)
	}
	if q.Role != "" {
		query = query.Where("role = ?", q.Role)
	}
	if q.Status != "" {
		query = query.Where("status = ?", q.Status)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []*User
	err := query.
		Order("created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// AvatarFileInUse 判断文件是否正被该用户用作头像（文件模块删除前的引用
// 检查用）。条件按主键收窄，单行查询。
func (r *gormRepo) AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&User{}).
		Where("id = ? AND avatar_file_id = ?", userID, fileID).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// ReferencedAvatarFileIDs 实现 repo：头像引用全集（单列普路查询，已注销用户
// 的引用随注销清理置空，不在结果里）。
func (r *gormRepo) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&User{}).
		Where("avatar_file_id IS NOT NULL AND deleted_at IS NULL").
		Pluck("avatar_file_id", &ids).Error
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, err
}

// FindInviteByHash 已随注册移除：邀请码体系不再有生成与核销路径，
// invites 表保留（历史数据），仅账号注销时经 NullifyInviteReferences 清引用。

// CreateDevice 落一条设备记录（一次登录会话）。
func (r *gormRepo) CreateDevice(ctx context.Context, d *Device) error {
	return r.db.WithContext(ctx).Create(d).Error
}

// FindDevice 按主键查设备。
func (r *gormRepo) FindDevice(ctx context.Context, id string) (*Device, error) {
	var d Device
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// ListDevicesByUser 分页返回用户仍有效的登录会话（未吊销且未过期）：
// 已登出、被远程下线或自然过期的设备不再出现在「登录设备」列表里，
// total 与列表同口径。按最近活跃时间倒序（契约要求），活跃时间缺失的
// 排在后面，再按登录时间倒序稳定次序。过期判定用数据库时钟，与查询在
// 同一条语句里，不受应用侧时钟偏移影响。
func (r *gormRepo) ListDevicesByUser(ctx context.Context, userID string, offset, limit int) ([]*Device, int64, error) {
	valid := "user_id = ? AND revoked_at IS NULL AND expires_at > now()"
	var total int64
	if err := r.db.WithContext(ctx).Model(&Device{}).
		Where(valid, userID).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []*Device
	err := r.db.WithContext(ctx).
		Where(valid, userID).
		Order("last_active_at DESC NULLS LAST, created_at DESC").
		Offset(offset).Limit(limit).Find(&list).Error
	if err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

// RotateDeviceSession 原子轮换设备会话：仅当表里的当前哈希仍等于 expectHash
// 时更新（刷新令牌并发双重提交时只有一个赢家，输家拿到 0 行按重放处理），
// 并同步刷新过期时间与最近活跃时间。过期时间必须跟着新刷新令牌走，
// 否则轮换后设备会被 dbverifier 提前判死。
func (r *gormRepo) RotateDeviceSession(ctx context.Context, deviceID, expectHash, newHash string, expiresAt, lastActive time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Device{}).
		Where("id = ? AND refresh_jti_hash = ?", deviceID, expectHash).
		Updates(map[string]any{
			"refresh_jti_hash": newHash,
			"expires_at":       expiresAt,
			"last_active_at":   lastActive,
		})
	return res.RowsAffected > 0, res.Error
}

// RevokeDevice 吊销单台设备。UPDATE 的 WHERE 同时带 id 与 user_id：归属
// 判断下沉到行级，不再只依赖服务层「先查后改」的读窗口（TOCTOU 兜底）。
func (r *gormRepo) RevokeDevice(ctx context.Context, userID, deviceID string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Device{}).
		Where("id = ? AND user_id = ?", deviceID, userID).
		Update("revoked_at", time.Now())
	return res.RowsAffected > 0, res.Error
}

// RevokeUserDevices 批量吊销用户设备，exceptID 为当前设备时跳过（改密场景
// 保留当前登录）。先取出待吊销的 ID 再吊销，ID 列表供下线通知事件使用。
func (r *gormRepo) RevokeUserDevices(ctx context.Context, userID, exceptID string) ([]string, error) {
	q := r.db.WithContext(ctx).Model(&Device{}).
		Where("user_id = ? AND revoked_at IS NULL", userID)
	if exceptID != "" {
		q = q.Where("id <> ?", exceptID)
	}
	var ids []string
	if err := q.Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if err := r.db.WithContext(ctx).Model(&Device{}).
		Where("id IN ?", ids).Update("revoked_at", time.Now()).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// PruneStaleDevices 实现 repo：删掉「已吊销超过 before」「已过期超过 before」
// 的设备行。设备行只增不减会把表无限拖大，而这两类行早已不能续期、访问
// 令牌也早已失效，只是按保留期留作追溯。
// 删除按 LIMIT 分批循环（子查询先取一批主键再按主键删）：一次删太多会长时间
// 持锁、复制与备份窗口都会被拖长；每批影响行数小于上限即说明已扫完，
// 累计总数返回。行不满足条件时删 0 行，天然幂等。
func (r *gormRepo) PruneStaleDevices(ctx context.Context, before time.Time, limit int) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res := r.db.WithContext(ctx).Exec(`
			DELETE FROM devices WHERE id IN (
				SELECT id FROM devices
				WHERE (revoked_at IS NOT NULL AND revoked_at < ?)
				   OR (expires_at IS NOT NULL AND expires_at < ?)
				LIMIT ?
			)`, before, before, limit)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < int64(limit) {
			return total, nil
		}
	}
}

// normalizePreferences 保证 preferences 落库为 '{}' 而不是 NULL（列有 NOT NULL
// 约束；nil 的 map 经序列化路径会被写成 NULL）。
func normalizePreferences(u *User) {
	if u.Preferences == nil {
		u.Preferences = map[string]any{}
	}
}

// translateDuplicate 把邮箱唯一索引冲突翻译成哨兵错误，其余原样返回。
func translateDuplicate(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return errDuplicateEmail
	}
	return err
}
