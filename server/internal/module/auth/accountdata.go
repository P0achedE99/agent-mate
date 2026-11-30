// accountdata.go 是账号数据自主权相关的能力：供 accountdata 模块经窄接口
// 调用的密码校验、注销标记与硬删，以及本模块自己的数据导出 / 清理入口
// （ExportUserData / PurgeUserData，形状由 accountdata 声明的窄接口约定，
// 实现留在本模块、不跨模块摸别人的表）。
package auth

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ErrLastAdmin 转发自 authmw 的哨兵（最后一个启用中的管理员不能注销，
// 15205），registry 侧经窄接口透传给 accountdata。
var ErrLastAdmin = authmw.ErrLastAdmin

// errNotDeleted 是注销标记条件更新未命中的内部哨兵：目标不存在或已注销过。
var errNotDeleted = errors.New("注销标记未生效：用户不存在或已注销过")

// MarkDeletedAndRevoke 注销账号：一个事务里写 deleted_at 并吊销全部设备。
// 注销标记是**条件更新**：最后一个启用中的管理员（含自己）不允许注销——
// 「启用中的管理员多于一人」的条件与写入在同一条 UPDATE 里，两个管理员
// 并发注销时只有一个事务能命中，输家拿到 errLastAdmin（与前置友好检查
// 同一口径，堵住两次独立读的并发竞态）。返回被吊销设备的 ID 列表。
func (r *gormRepo) MarkDeletedAndRevoke(ctx context.Context, userID string, at time.Time) ([]string, error) {
	var revoked []string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 串行化闸：锁住全部启用中的管理员行（READ COMMITTED 下两个并发
		// 事务各自的行互不阻塞、子查询可能同时看到 count=2，先拿行锁把
		// 两条条件 UPDATE 串行化，输家看到的 count 已变成 1）。条件更新
		// 保留作第二道防线。
		if err := tx.Exec(`SELECT id FROM users
			WHERE role = 'admin' AND status = 'active' AND deleted_at IS NULL
			FOR UPDATE`).Error; err != nil {
			return err
		}
		res := tx.Model(&User{}).
			Where(`id = ? AND deleted_at IS NULL
				AND (role <> 'admin' OR status <> 'active'
					OR (SELECT count(*) FROM users
						WHERE role = 'admin' AND status = 'active' AND deleted_at IS NULL) > 1)`,
				userID).
			Update("deleted_at", at)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errNotDeleted
		}
		if err := tx.Model(&Device{}).
			Where("user_id = ? AND revoked_at IS NULL", userID).
			Pluck("id", &revoked).Error; err != nil {
			return err
		}
		if len(revoked) == 0 {
			return nil
		}
		return tx.Model(&Device{}).
			Where("id IN ?", revoked).
			Update("revoked_at", at).Error
	})
	if errors.Is(err, errNotDeleted) {
		// 未命中分两种：用户不存在 / 已注销过（幂等成功），与「最后一个
		// 管理员」——用前置查询区分，把最后管理员翻译成 15205
		u, qerr := r.FindUserByID(ctx, userID)
		if qerr == nil && u != nil && u.DeletedAt == nil && u.Role == roleAdmin && u.Status == statusActive {
			return nil, ErrLastAdmin
		}
		return nil, nil // 其余按幂等成功
	}
	return revoked, err
}

// HardDeleteUser 硬删用户行与设备行。先删设备再删用户（同一事务），
// 用户行的删除带 `deleted_at IS NOT NULL` 守卫：清理流程的每一步都必须
// 复核「确已注销」，未注销的账号绝不能因为一条残留消息被硬删。0 行受影响
// 返回错误（不得当作成功——那会把未注销账号静默放过去）。
func (r *gormRepo) HardDeleteUser(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 设备表没有 deleted_at 列：随用户行删除（守卫在下面的 users 条件上）
		if err := tx.Where("user_id = ?", userID).Delete(&Device{}).Error; err != nil {
			return err
		}
		res := tx.Where("id = ? AND deleted_at IS NOT NULL", userID).Delete(&User{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.New("硬删用户行未生效：账号不存在或未处于已注销状态")
		}
		return nil
	})
}

// VerifyPassword 校验当前登录密码（与登录同一套 Argon2 哈希校验、同一并发
// 限闸）。用户不存在或已注销统一返回 false——密码对错只在账号可用时才有
// 意义，且绝不把密码写进日志或错误信息。
func (s *service) VerifyPassword(ctx context.Context, userID, password string) (bool, error) {
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return false, err
	}
	if u == nil || u.DeletedAt != nil {
		return false, nil
	}
	return s.verifyPassword(ctx, password, u.PasswordHash)
}

// MarkDeleted 实现注销标记：吊销全部登录态并把账号标记为已注销。
// 幂等：重复注销返回 nil；最后一个管理员（并发竞态输家）返回 ErrLastAdmin。
func (s *service) MarkDeleted(ctx context.Context, userID string) error {
	revoked, err := s.repo.MarkDeletedAndRevoke(ctx, userID, s.now().UTC())
	if err != nil {
		if errors.Is(err, ErrLastAdmin) {
			return ErrLastAdmin
		}
		return errs.ErrInternal.WithDetail("注销标记写入失败: " + err.Error())
	}
	// 其余设备被下线：逐台尽力通知，客户端实时回到登录页（失败不影响注销）
	for _, id := range revoked {
		s.publishRevokedBestEffort(ctx, userID, id, RevokeReasonAccountDeleted)
	}
	return nil
}

// IsDeleted 查询账号是否已注销。查不到用户也按已注销处理：行没了说明
// 清理已完成，后续一切操作都该被拒。
func (s *service) IsDeleted(ctx context.Context, userID string) (bool, error) {
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return false, err
	}
	return u == nil || u.DeletedAt != nil, nil
}

// DeletionState 返回注销状态与用户行是否仍存在：行没了说明清理已完成
// （与「已标记注销」是两种状态，注销清理的消费者靠它区分重复投递与待清理）。
func (s *service) DeletionState(ctx context.Context, userID string) (deleted, exists bool, err error) {
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return false, false, err
	}
	if u == nil {
		return false, false, nil
	}
	return u.DeletedAt != nil, true, nil
}

// HardDeleteUser 终局硬删用户行与设备行（带 deleted_at 守卫，0 行报错）。
// 由 accountdata 的终局复查成功之后单独调用（经窄接口）。
func (s *service) HardDeleteUser(ctx context.Context, userID string) error {
	if err := s.repo.HardDeleteUser(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("硬删用户行失败: " + err.Error())
	}
	return nil
}

// IsLastActiveAdmin 判断该用户是否是最后一个启用中的管理员：用户必须是
// 启用中的管理员，且全库启用中的管理员只剩这一个。最后一个管理员不能
// 注销自己（与管理员停用保护的同一口径）。
func (s *service) IsLastActiveAdmin(ctx context.Context, userID string) (bool, error) {
	isAdmin, err := s.repo.IsAdmin(ctx, userID)
	if err != nil || !isAdmin {
		return false, err
	}
	n, err := s.repo.CountActiveAdmins(ctx)
	if err != nil {
		return false, err
	}
	return n <= 1, nil
}

// ExportUserData 导出账号资料（不含密码哈希与任何令牌）：资料本体与设备
// 会话清单。设备行里的 refresh_jti_hash 是刷新令牌派生物，同样不导出。
func (s *service) ExportUserData(ctx context.Context, userID string) (any, error) {
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, errs.ErrNotFound
	}
	// 设备清单上限放宽到 1000：导出是低频操作，一页拿全，避免分页循环
	devices, _, err := s.repo.ListDevicesByUser(ctx, userID, 0, 1000)
	if err != nil {
		return nil, err
	}
	deviceOut := make([]map[string]any, 0, len(devices))
	for _, d := range devices {
		// refresh_jti_hash（刷新令牌 jti 的哈希）是令牌派生物，绝不导出：
		// 这里只挑非敏感的会话元数据字段拼装
		item := map[string]any{
			"id":          d.ID,
			"device_name": d.DeviceName,
			"platform":    d.Platform,
			"expires_at":  rfc3339(d.ExpiresAt),
			"created_at":  rfc3339(d.CreatedAt),
			"last_active": nil,
			"revoked_at":  nil,
		}
		if d.LastActiveAt != nil {
			item["last_active"] = rfc3339(*d.LastActiveAt)
		}
		if d.RevokedAt != nil {
			item["revoked_at"] = rfc3339(*d.RevokedAt)
		}
		deviceOut = append(deviceOut, item)
	}
	profile := userDTOOf(u)
	return map[string]any{
		"profile": profile,
		"devices": deviceOut,
	}, nil
}

// PurgeUserData 第一遍清理：清空邀请码表里指向该用户的引用（used_by）并
// 吊销/删除设备行，**保留带 deleted_at 的用户行**——用户行的硬删属于
// accountdata 终局复查成功之后的单独一步（HardDeleteUser，经窄接口单独
// 调用）；期间登录、刷新与受保护接口仍被 15201 拦截。幂等。
func (s *service) PurgeUserData(ctx context.Context, userID string) error {
	if err := s.repo.NullifyInviteReferences(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("清空邀请码引用失败: " + err.Error())
	}
	if err := s.repo.PurgeDevices(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除设备行失败: " + err.Error())
	}
	return nil
}

// CountActiveAdmins 实现 repo：启用中的管理员数量（排除已注销）。
func (r *gormRepo) CountActiveAdmins(ctx context.Context) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&User{}).
		Where("role = ? AND status = ? AND deleted_at IS NULL", roleAdmin, statusActive).
		Count(&n).Error
	return n, err
}

// IsAdmin 实现 repo：该用户是否是启用中的管理员。
func (r *gormRepo) IsAdmin(ctx context.Context, userID string) (bool, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&User{}).
		Where("id = ? AND role = ? AND status = ?", userID, roleAdmin, statusActive).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// NullifyInviteReferences 实现 repo：邀请码的 used_by 指向该用户时清空
// （created_by 是历史署名，保留原文不影响任何行为）。
func (r *gormRepo) NullifyInviteReferences(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Model(&Invite{}).
		Where("used_by = ?", userID).Update("used_by", nil).Error
}

// PurgeDevices 实现 repo：删除该用户的全部设备行（幂等）。
func (r *gormRepo) PurgeDevices(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&Device{}).Error
}
