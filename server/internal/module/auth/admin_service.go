package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 管理员账号管理：创建账号（随机初始密码、强制首次改密）、重置密码、
// 修改资料/角色/状态、用户列表。只有 admin 角色可达（authmw.RequireAdmin）。

// 业务错误码：11112 新密码与当前相同（422）；11113 不能修改自己的角色或
// 状态（422）；11114 不能重置自己的密码（422）。均落在本模块号段
// 11100-11199 内。
var (
	errPasswordUnchanged = errs.New(11112, http.StatusUnprocessableEntity, "新密码不能与当前密码相同")
	errSelfAdminChange   = errs.New(11113, http.StatusUnprocessableEntity, "不能修改自己的角色或状态")
	errSelfPasswordReset = errs.New(11114, http.StatusUnprocessableEntity, "不能重置自己的密码，请使用修改密码功能")
)

// 初始密码：16 位，字符集去掉易混淆字符（0、O、1、l、I），至少含一个
// 字母与一个数字，crypto/rand 生成。
const (
	initialPasswordLen     = 16
	initialPasswordLetters = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ" // 无 l、I、O
	initialPasswordDigits  = "23456789"                                         // 无 0、1
)

// emailPattern 是服务层的邮箱格式兜底校验（HTTP 层 binding 已有 email 规则，
// 这里让单测与未来调用方不经过 HTTP 也拿到同样的拒绝）。
var emailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// randInt 用 crypto/rand 取 [0, n) 的随机数。
func randInt(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, err
	}
	return int(v.Int64()), nil
}

// randomInitialPassword 生成随机初始密码：先保证一位字母与一位数字，
// 其余从全集随机，再用 Fisher-Yates（crypto/rand）洗牌，避免「前两位
// 固定为字母+数字」的可预测模式。
func randomInitialPassword() (string, error) {
	letters := []rune(initialPasswordLetters)
	digits := []rune(initialPasswordDigits)
	all := append(append([]rune{}, letters...), digits...)
	out := make([]rune, initialPasswordLen)

	i, err := randInt(len(letters))
	if err != nil {
		return "", err
	}
	out[0] = letters[i]
	j, err := randInt(len(digits))
	if err != nil {
		return "", err
	}
	out[1] = digits[j]
	for k := 2; k < initialPasswordLen; k++ {
		m, err := randInt(len(all))
		if err != nil {
			return "", err
		}
		out[k] = all[m]
	}
	for k := len(out) - 1; k > 0; k-- {
		m, err := randInt(k + 1)
		if err != nil {
			return "", err
		}
		out[k], out[m] = out[m], out[k]
	}
	return string(out), nil
}

// AdminListUsers 管理员用户列表：分页 + 搜索（邮箱/昵称模糊）+ 角色/状态
// 过滤，创建时间倒序。role/status 取值不合法返回 422。
func (s *service) AdminListUsers(ctx context.Context, q AdminUserQuery) ([]UserDTO, int64, error) {
	if q.Role != "" && q.Role != roleUser && q.Role != roleAdmin {
		return nil, 0, errValidation.WithUserMsg("role 只能是 user 或 admin").WithDetail("role 只能是 user 或 admin")
	}
	if q.Status != "" && q.Status != statusActive && q.Status != statusDisabled {
		return nil, 0, errValidation.WithUserMsg("status 只能是 active 或 disabled").WithDetail("status 只能是 active 或 disabled")
	}
	rows, total, err := s.repo.ListUsersForAdmin(ctx, q, (q.Page-1)*q.PageSize, q.PageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询用户列表失败: " + err.Error())
	}
	out := make([]UserDTO, 0, len(rows))
	for _, u := range rows {
		out = append(out, userDTOOf(u))
	}
	return out, total, nil
}

// AdminCreateUser 管理员创建账号：随机初始密码、must_change_password 置真。
// 初始密码只随本次响应返回一次，服务端只存哈希，绝不写日志。
func (s *service) AdminCreateUser(ctx context.Context, req AdminCreateRequest) (AdminCreateResult, error) {
	email := normalizeEmail(req.Email)
	if !emailPattern.MatchString(email) {
		return AdminCreateResult{}, errValidation.WithUserMsg("email 格式不正确").WithDetail("email 格式不正确")
	}
	role := req.Role
	if role == "" {
		role = roleUser // 契约：缺省 user
	}
	if role != roleUser && role != roleAdmin {
		return AdminCreateResult{}, errValidation.WithUserMsg("role 只能是 user 或 admin").WithDetail("role 只能是 user 或 admin")
	}
	nickname := strings.TrimSpace(req.Nickname)
	if utf8.RuneCountInString(nickname) > nicknameMaxLen {
		return AdminCreateResult{}, errValidation.WithUserMsg("nickname 长度须为 1-32 个字符").WithDetail("nickname 长度须为 1-32 个字符")
	}
	if nickname == "" {
		nickname = truncateRunes(emailPrefix(email), nicknameMaxLen)
	}
	if existing, err := s.repo.FindUserByEmail(ctx, email); err != nil {
		return AdminCreateResult{}, err
	} else if existing != nil {
		return AdminCreateResult{}, errEmailTaken
	}

	initial, err := randomInitialPassword()
	if err != nil {
		return AdminCreateResult{}, errs.ErrInternal.WithDetail("初始密码生成失败: " + err.Error())
	}
	hash, err := s.hashPassword(ctx, initial)
	if err != nil {
		return AdminCreateResult{}, errs.ErrInternal.WithDetail("密码哈希失败: " + err.Error())
	}
	u := &User{
		ID:                 idgen.NewID(),
		Email:              email,
		PasswordHash:       hash,
		Nickname:           nickname,
		Role:               role,
		Status:             statusActive,
		MustChangePassword: true, // 管理员创建的账号首次登录必须改密
	}
	if err := s.repo.CreateUser(ctx, u); err != nil {
		if errors.Is(err, errDuplicateEmail) {
			return AdminCreateResult{}, errEmailTaken
		}
		return AdminCreateResult{}, errs.ErrInternal.WithDetail("创建用户失败: " + err.Error())
	}
	// 初始密码只随响应外发一次；日志里绝不出现
	return AdminCreateResult{User: userDTOOf(u), InitialPassword: initial}, nil
}

// AdminResetPassword 管理员重置密码：生成新的随机初始密码，标记置真，
// 下线该用户的所有设备并逐台通知（原因 admin_reset）。旧密码立即失效。
// 不能对自己重置（422/11114）：重置会下线全部设备并把账号置为强制改密，
// 误操作会把自己锁在系统外，管理员改自己的密码走自助改密接口。
func (s *service) AdminResetPassword(ctx context.Context, operatorID, userID string) (AdminResetPasswordResult, error) {
	if sameUUID(userID, operatorID) {
		return AdminResetPasswordResult{}, errSelfPasswordReset
	}
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return AdminResetPasswordResult{}, err
	}
	if u == nil {
		return AdminResetPasswordResult{}, errs.ErrNotFound
	}
	initial, err := randomInitialPassword()
	if err != nil {
		return AdminResetPasswordResult{}, errs.ErrInternal.WithDetail("初始密码生成失败: " + err.Error())
	}
	hash, err := s.hashPassword(ctx, initial)
	if err != nil {
		return AdminResetPasswordResult{}, errs.ErrInternal.WithDetail("密码哈希失败: " + err.Error())
	}
	// 重置密码必须重新走首次改密流程：新哈希 + 标记置真，与吊销全部设备
	// 同事务——不会出现「密码已重置、旧会话还能用」的窗口
	revoked, err := s.repo.ResetPasswordAndRevokeDevices(ctx, userID, hash)
	if err != nil {
		return AdminResetPasswordResult{}, err
	}
	for _, id := range revoked {
		s.publishRevokedBestEffort(ctx, userID, id, RevokeReasonAdminReset)
	}
	return AdminResetPasswordResult{InitialPassword: initial}, nil
}

// AdminUpdateUser 管理员修改用户的昵称/角色/状态（至少一项）。
// 不能修改自己的角色或状态（避免把自己锁在系统外）；停用会下线该用户
// 的所有设备并逐台通知（原因 admin_disabled），启用后即可重新登录。
func (s *service) AdminUpdateUser(ctx context.Context, operatorID, userID string, req AdminUpdateRequest) (UserDTO, error) {
	if !req.hasAnyField() {
		return UserDTO{}, errValidation.WithDetail("至少提供 nickname、role 或 status 一项")
	}
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return UserDTO{}, err
	}
	if u == nil {
		return UserDTO{}, errs.ErrNotFound
	}
	if sameUUID(userID, operatorID) && (req.Role != nil || req.Status != nil) {
		return UserDTO{}, errSelfAdminChange
	}

	fields := map[string]any{}
	if req.Nickname != nil {
		n := strings.TrimSpace(*req.Nickname)
		if n == "" || utf8.RuneCountInString(n) > nicknameMaxLen {
			return UserDTO{}, errValidation.WithUserMsg("nickname 长度须为 1-32 个字符").WithDetail("nickname 长度须为 1-32 个字符")
		}
		fields["nickname"] = n
	}
	if req.Role != nil {
		if *req.Role != roleUser && *req.Role != roleAdmin {
			return UserDTO{}, errValidation.WithUserMsg("role 只能是 user 或 admin").WithDetail("role 只能是 user 或 admin")
		}
		fields["role"] = *req.Role
	}
	if req.Status != nil {
		if *req.Status != statusActive && *req.Status != statusDisabled {
			return UserDTO{}, errValidation.WithUserMsg("status 只能是 active 或 disabled").WithDetail("status 只能是 active 或 disabled")
		}
		fields["status"] = *req.Status
	}
	// 停用：字段更新与下线全部设备放同一事务，不会出现「账号已停用、设备
	// 还在线」的窗口；其他字段修改不下线设备
	if st, ok := fields["status"]; ok && st == statusDisabled {
		revoked, err := s.repo.UpdateAdminFieldsAndRevokeDevices(ctx, userID, fields)
		if err != nil {
			return UserDTO{}, err
		}
		// 通知（admin_reset 语义不符，专用 admin_disabled）
		for _, id := range revoked {
			s.publishRevokedBestEffort(ctx, userID, id, RevokeReasonAdminDisabled)
		}
	} else if err := s.repo.UpdateAdminFields(ctx, userID, fields); err != nil {
		return UserDTO{}, err
	}
	updated, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return UserDTO{}, err
	}
	return userDTOOf(updated), nil
}
