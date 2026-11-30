// Package auth 实现认证与账号模块：登录、令牌刷新与设备管理、
// 当前用户资料与改密。账号一律由管理员创建（注册接口已移除）。
// 契约见 api/openapi.yaml 的 /api/v1/auth/* 与 /api/v1/users/me*。
package auth

import (
	"time"
)

// User 是 users 表的行模型（迁移 000003_auth；两列由 000012_admin_users 增补）。
type User struct {
	ID           string  `gorm:"column:id;type:uuid;primaryKey"`
	Email        string  `gorm:"column:email"` // 统一小写存储，入库前规范化
	PasswordHash string  `gorm:"column:password_hash"`
	Nickname     string  `gorm:"column:nickname"`
	AvatarFileID *string `gorm:"column:avatar_file_id"` // 未设置时为 NULL
	Role         string  `gorm:"column:role"`           // user / admin
	Status       string  `gorm:"column:status"`         // active / disabled
	// MustChangePassword 为真时登录后必须先改密码（管理员创建账号或重置
	// 密码后置真，改密成功置假）；LastLoginAt 是最近成功登录时间，可空。
	MustChangePassword bool       `gorm:"column:must_change_password"`
	LastLoginAt        *time.Time `gorm:"column:last_login_at"`
	// Preferences 是 JSONB 列。pgx 对 map 类型会绕过自定义 Valuer 直接编码，
	// 所以用 GORM 内置 JSON 序列化器，写入前由 GORM 显式转成 JSON 文本。
	Preferences map[string]any `gorm:"column:preferences;serializer:json"`
	CreatedAt   time.Time      `gorm:"column:created_at"`
	UpdatedAt   time.Time      `gorm:"column:updated_at"`
	// DeletedAt 是注销时刻（迁移 000058）：非空即账号已注销，登录 / 刷新 /
	// 受保护接口一律拒绝；用户行等后台清理跑完才硬删，期间靠它挡住一切请求。
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

// TableName 指定表名。
func (User) TableName() string { return "users" }

// Invite 是 invites 表的行模型。邀请码体系已随注册接口移除（不再生成与核销），
// 表按产品决定保留（历史数据不删），账号注销的引用清理仍需要这个模型。
type Invite struct {
	ID        string     `gorm:"column:id;type:uuid;primaryKey"`
	CodeHash  string     `gorm:"column:code_hash"`
	CreatedBy string     `gorm:"column:created_by"`
	UsedBy    *string    `gorm:"column:used_by"` // 未使用时为 NULL
	ExpiresAt time.Time  `gorm:"column:expires_at"`
	UsedAt    *time.Time `gorm:"column:used_at"` // 未使用时为 NULL
	CreatedAt time.Time  `gorm:"column:created_at"`
	Note      *string    `gorm:"column:note"` // 备注可空
}

// TableName 指定表名。
func (Invite) TableName() string { return "invites" }

// Device 是 devices 表的行模型（迁移 000002_contracts）。
// 一个设备对应一个刷新令牌（一次登录会话）。
type Device struct {
	ID             string     `gorm:"column:id;type:uuid;primaryKey"`
	UserID         string     `gorm:"column:user_id"`
	DeviceName     string     `gorm:"column:device_name"`
	Platform       string     `gorm:"column:platform"` // web / android
	RefreshJTIHash string     `gorm:"column:refresh_jti_hash"`
	ExpiresAt      time.Time  `gorm:"column:expires_at"`
	CreatedAt      time.Time  `gorm:"column:created_at"`
	LastActiveAt   *time.Time `gorm:"column:last_active_at"`
	RevokedAt      *time.Time `gorm:"column:revoked_at"` // NULL 表示未吊销
}

// TableName 指定表名。
func (Device) TableName() string { return "devices" }

// UserDTO 是契约 User schema 的响应体。管理员列表与 /users/me 共用：
// must_change_password 恒输出；last_login_at 尚未登录过为 null。
type UserDTO struct {
	ID                 string  `json:"id"`
	Email              string  `json:"email"`
	Nickname           string  `json:"nickname"`
	AvatarFileID       *string `json:"avatar_file_id"` // 未设置时序列化为 null
	Role               string  `json:"role"`
	Status             string  `json:"status"`
	MustChangePassword bool    `json:"must_change_password"`
	LastLoginAt        *string `json:"last_login_at"` // 尚未登录时为 null
	CreatedAt          string  `json:"created_at"`    // RFC 3339 UTC
}

// AdminCreateRequest 是管理员创建账号的请求体（契约 AdminUserCreateRequest）。
// role 缺省为 user，只允许 user / admin。
type AdminCreateRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Nickname string `json:"nickname" binding:"omitempty,max=32"`
	Role     string `json:"role" binding:"omitempty,oneof=user admin"`
}

// AdminCreateResult 是创建账号的响应：初始密码只在这一个响应里出现一次，
// 服务端只存哈希，绝不落日志。
type AdminCreateResult struct {
	User            UserDTO `json:"user"`
	InitialPassword string  `json:"initial_password"`
}

// AdminResetPasswordResult 是重置密码的响应（契约 AdminPasswordResetResult）。
type AdminResetPasswordResult struct {
	InitialPassword string `json:"initial_password"`
}

// AdminUpdateRequest 是管理员修改用户信息的请求体（契约 AdminUserUpdateRequest），
// 至少提供一项；role / status 的取值校验在服务层做（单测不经过 binding）。
type AdminUpdateRequest struct {
	Nickname *string `json:"nickname"`
	Role     *string `json:"role"`
	Status   *string `json:"status"`
}

// hasAnyField 判断修改请求是否至少出现一项。
func (r AdminUpdateRequest) hasAnyField() bool {
	return r.Nickname != nil || r.Role != nil || r.Status != nil
}

// AdminUserQuery 是管理员用户列表的查询参数。
type AdminUserQuery struct {
	Page     int
	PageSize int
	Search   string // 按邮箱与昵称模糊匹配（LIKE 已转义）
	Role     string // user / admin，空串不过滤
	Status   string // active / disabled，空串不过滤
}

// DeviceDTO 是契约 Device schema 的响应体。
type DeviceDTO struct {
	ID           string  `json:"id"`
	DeviceName   string  `json:"device_name"`
	Platform     string  `json:"platform"`
	IsCurrent    bool    `json:"is_current"`
	LastActiveAt *string `json:"last_active_at"` // 未知时为 null
	ExpiresAt    string  `json:"expires_at"`
	CreatedAt    string  `json:"created_at"`
}

// TokenPairDTO 是契约 TokenPair schema 的响应体。RefreshToken 用指针表达
// 可空：web 设备经 HttpOnly Cookie 下发刷新令牌，响应体为 null；安卓等
// 非 web 设备保持原样（非空指针序列化与原来的 string 逐字节一致）。
type TokenPairDTO struct {
	AccessToken           string  `json:"access_token"`
	RefreshToken          *string `json:"refresh_token"`
	TokenType             string  `json:"token_type"` // 恒为 Bearer
	AccessTokenExpiresIn  int64   `json:"access_token_expires_in"`
	RefreshTokenExpiresIn int64   `json:"refresh_token_expires_in"`
}

// AuthSessionDTO 是契约 AuthSession schema：登录成功的令牌对与用户信息。
type AuthSessionDTO struct {
	Token TokenPairDTO `json:"token"`
	User  UserDTO      `json:"user"`
}

// UserProfile 是暴露给其他模块的用户摘要（跨模块只走 service 接口）。
type UserProfile struct {
	ID           string
	Email        string
	Nickname     string
	AvatarFileID *string
	Role         string
	Status       string
}

// LoginInput 是登录的业务入参。
type LoginInput struct {
	Email      string
	Password   string
	DeviceName string
	Platform   string
	IP         string
}

// ProfileUpdate 是修改资料的业务入参，字段用「是否提供」三态表达：
// nickname 为 nil 表示不改；avatar 为 nil 且 avatarSet 为 false 表示不改，
// avatarSet 为 true 时按 avatar 写入（avatar 为 nil 表示清除头像）。
type ProfileUpdate struct {
	Nickname  *string
	Avatar    *string
	AvatarSet bool
}

// rfc3339 把时间统一成 UTC 的 RFC 3339 字符串，满足契约对时间格式的要求。
func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// userDTOOf 由行模型构造响应体。
func userDTOOf(u *User) UserDTO {
	dto := UserDTO{
		ID:                 u.ID,
		Email:              u.Email,
		Nickname:           u.Nickname,
		AvatarFileID:       u.AvatarFileID,
		Role:               u.Role,
		Status:             u.Status,
		MustChangePassword: u.MustChangePassword,
		CreatedAt:          rfc3339(u.CreatedAt),
	}
	if u.LastLoginAt != nil {
		s := rfc3339(*u.LastLoginAt)
		dto.LastLoginAt = &s
	}
	return dto
}

// deviceDTOOf 由行模型构造响应体；currentDeviceID 用于判定 is_current。
func deviceDTOOf(d *Device, currentDeviceID string) DeviceDTO {
	dto := DeviceDTO{
		ID:         d.ID,
		DeviceName: d.DeviceName,
		Platform:   d.Platform,
		IsCurrent:  d.ID == currentDeviceID,
		ExpiresAt:  rfc3339(d.ExpiresAt),
		CreatedAt:  rfc3339(d.CreatedAt),
	}
	if d.LastActiveAt != nil {
		s := rfc3339(*d.LastActiveAt)
		dto.LastActiveAt = &s
	}
	return dto
}
