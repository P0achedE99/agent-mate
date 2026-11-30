package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/passwordx"
)

// 本模块业务错误码，号段 11100-11199（编排者分配）。提示语与契约示例一致，
// 不泄露内部细节；内部细节经 WithDetail 只进日志。
var (
	errValidation = errs.New(11100, http.StatusUnprocessableEntity, "参数校验失败")
	// 11101 曾是邀请码无效的业务码，注册与邀请码体系移除后空缺，不复用。
	errEmailTaken     = errs.New(11102, http.StatusConflict, "该邮箱已注册")
	errBadCredentials = errs.New(11103, http.StatusUnauthorized, "邮箱或密码错误")
	errSessionInvalid = errs.New(11105, http.StatusUnauthorized, "登录已过期，请重新登录")
	errRevokeCurrent  = errs.New(11106, http.StatusBadRequest, "不能将当前设备下线，请使用退出登录")
	// 11107 文案与契约一致：「当前密码不正确」（改密接口校验的是当前密码）
	errCurrentPasswordWrong = errs.New(11107, http.StatusBadRequest, "当前密码不正确")
	// errAvatarInvalid 头像文件无效：不存在、不属于当前用户或不是以头像用途
	// 上传的文件（契约 422）。三种情况统一口径，避免拿文件 ID 探测他人文件。
	errAvatarInvalid = errs.New(11108, http.StatusUnprocessableEntity,
		"头像文件不存在、不属于当前用户或不是以头像用途上传的文件")

	// errAccountDisabled 账号被停用（403/11110）。定义在 authmw 包（设备校验器
	// 要在受保护路由上直接返回它），登录与续期复用同一值，保证三处口径一致。
	// 11104 曾是停用账号的业务码，已被 11110 取代，契约按 11110 口径更新。
	errAccountDisabled = authmw.ErrAccountDisabled
	// errAccountDeleted 账号已注销（403/15201）。与停用同一做法：定义在
	// authmw 包（设备校验器直接返回），登录与续期复用同一值。
	errAccountDeleted = authmw.ErrAccountDeleted
)

// 刷新令牌的来源（与设备平台绑定校验：web 设备只认 Cookie，非 web 只认请求体）。
type RefreshSource string

const (
	// RefreshFromCookie 令牌取自 am_refresh Cookie（web 设备）。
	RefreshFromCookie RefreshSource = "cookie"
	// RefreshFromBody 令牌取自请求体（安卓等非 web 设备）。
	RefreshFromBody RefreshSource = "body"
)

// platformWeb 是网页端设备在 devices.platform 的取值。
const platformWeb = "web"

// 设备被下线的原因（device.revoked 事件的 reason 取值；管理员重置密码为
// 预留枚举，本次没有触发路径）。
const (
	RevokeReasonDeviceManagement = "device_management" // 用户在另一台设备上下线
	RevokeReasonTokenReplay      = "token_replay"      // 刷新令牌重放检测命中
	RevokeReasonPasswordChange   = "password_change"   // 修改密码后下线其他设备
	RevokeReasonAdminReset       = "admin_reset"       // 管理员重置密码
	RevokeReasonAdminDisabled    = "admin_disabled"    // 管理员停用账号
	RevokeReasonAccountDeleted   = "account_deleted"   // 账号注销，全部设备下线
)

// DeviceEventPublisher 是「设备被下线」同步事件的发布能力（窄接口），
// 由装配层把会话模块的事件中枢适配注入。发布失败只记日志，不影响主流程。
type DeviceEventPublisher interface {
	// PublishDeviceRevoked 向被下线设备所属用户发布 device.revoked 事件。
	PublishDeviceRevoked(ctx context.Context, userID, deviceID, reason string) error
}

// 角色与状态的固定取值，与迁移里的检查约束一致。
const (
	roleAdmin       = "admin"
	roleUser        = "user"
	statusActive    = "active"
	statusDisabled  = "disabled"
	tokenTypeBearer = "Bearer"
	nicknameMaxLen  = 32
)

// JWTIssuer 抽象令牌的签发与刷新令牌解析，生产实现包装 jwtx.Manager，
// 单测可替换。签名细节不进入业务层。
type JWTIssuer interface {
	// IssueAccess 签发访问令牌，返回令牌与过期时间。
	IssueAccess(userID, deviceID string) (token string, expiresAt time.Time, err error)
	// IssueRefresh 签发刷新令牌，返回令牌、jti 与过期时间。
	IssueRefresh(userID, deviceID string) (token, jti string, expiresAt time.Time, err error)
	// ParseRefresh 解析刷新令牌，返回主体、设备与 jti；失败返回 401 业务错误。
	ParseRefresh(tokenStr string) (userID, deviceID, jti string, err error)
}

// Service 是认证模块的业务接口，供本模块 handler 使用。
type Service interface {
	Login(ctx context.Context, in LoginInput) (AuthSessionDTO, error)
	Refresh(ctx context.Context, ip, userAgent, refreshToken string, src RefreshSource) (TokenPairDTO, error)
	Logout(ctx context.Context, userID, deviceID string, allDevices bool) error
	ListDevices(ctx context.Context, userID, currentDeviceID string, page, pageSize int) ([]DeviceDTO, int64, error)
	RevokeDevice(ctx context.Context, userID, currentDeviceID, deviceID string) error
	CurrentUser(ctx context.Context, userID string) (UserDTO, error)
	UpdateProfile(ctx context.Context, userID string, up ProfileUpdate) (UserDTO, error)
	ChangePassword(ctx context.Context, userID, deviceID, currentPassword, newPassword string) error

	// 个人偏好（users.preferences JSONB 键值；GET/PUT /auth/preferences）
	GetPreferences(ctx context.Context, userID string) (UserPreferences, error)
	UpdatePreferences(ctx context.Context, userID string, in PreferencesUpdate) (UserPreferences, error)

	// 管理员账号管理（RequireAdmin 之后的路由调用）
	AdminListUsers(ctx context.Context, q AdminUserQuery) ([]UserDTO, int64, error)
	AdminCreateUser(ctx context.Context, req AdminCreateRequest) (AdminCreateResult, error)
	AdminUpdateUser(ctx context.Context, operatorID, userID string, req AdminUpdateRequest) (UserDTO, error)
	// AdminResetPassword 带 operatorID：禁止管理员对自己重置密码（422/11114）
	AdminResetPassword(ctx context.Context, operatorID, userID string) (AdminResetPasswordResult, error)
}

// Provider 是 auth 暴露给其他模块的只读查询接口（跨模块只走 service 接口）。
type Provider interface {
	// LookupByEmail 按邮箱查用户摘要，不存在返回 nil。
	LookupByEmail(ctx context.Context, email string) (*UserProfile, error)
	// LookupByID 按 ID 查用户摘要，不存在返回 nil。
	LookupByID(ctx context.Context, userID string) (*UserProfile, error)
	// LookupEmailsByIDs 按 ID 批量查邮箱（不存在的 ID 不出现在结果里），
	// 监控模块给失败记录补管理员易读的邮箱标签用；一条 IN 查询。
	LookupEmailsByIDs(ctx context.Context, userIDs []string) (map[string]string, error)
	// AvatarFileInUse 判断文件是否正被该用户用作头像（users.avatar_file_id），
	// 文件模块删除前的引用检查用。
	AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error)
	// ReferencedAvatarFileIDs 返回当前仍被用作头像的文件 ID 全集（跨用户），
	// 文件模块的「安排头像过期」共用核对与孤儿头像清理用。
	ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error)
	// GetPreferences 读当前用户的偏好键值投影（tone 未设置时为 auto），
	// 对话模块解析生效语气用；users 表只有本模块能读，其他模块一律经这里。
	GetPreferences(ctx context.Context, userID string) (UserPreferences, error)
}

// AvatarFileChecker 是头像文件的归属与用途校验能力（窄接口），实现由装配层
// 把文件模块的 service 适配注入。文件是否有效由文件模块判定，本模块只把
// 「无效」翻译成 422 业务错误。
type AvatarFileChecker interface {
	// CheckAvatarFile 返回文件是否是当前用户自己的、用途为 avatar 的文件。
	// err 非 nil 表示基础设施故障（按内部错误处理），文件无效只返回 ok=false。
	CheckAvatarFile(ctx context.Context, userID, fileID string) (bool, error)
}

// AvatarExpiryScheduler 是「把被替换的旧头像安排进保留期」的能力（窄接口，
// 可选依赖），实现由装配层把文件模块的 service 适配注入：更换头像写入生效后
// 对旧头像调用，共用与否由文件模块经头像引用全集核对（用户头像与智能体头像
// 共用同一文件时不安排）。未注入时跳过——旧头像继续保留，由文件模块的孤儿
// 头像清理任务兜底。
type AvatarExpiryScheduler interface {
	// ScheduleAvatarExpiry 把本人一个 avatar 用途的文件安排进保留期
	//（expires_at 写回 created_at + 7 天）；行不存在、非本人或仍被引用时是
	// 幂等空操作。err 非 nil 表示装配缺陷或基础设施故障，调用方只记日志。
	ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error
}

// service 实现 Service 与 Provider。
type service struct {
	repo        repo
	limiter     AttemptLimiter // 可为 nil：不限流（仅测试用）
	fallback    *memoryLimiter // 限流器故障时的进程内降级限流
	jwt         JWTIssuer
	avatar      AvatarFileChecker     // 可为 nil：未装配时跳过头像文件校验（仅测试用）
	avatarSched AvatarExpiryScheduler // 可为 nil：未装配时旧头像不安排保留期（孤儿清理兜底）
	events      DeviceEventPublisher  // 可为 nil：不发布设备下线事件（部分测试环境）
	grace       GraceStore            // 可为 nil：无宽限窗口，按严格重放检测
	cookies     cookieSettings        // 刷新 Cookie 属性与 Origin 白名单（New 时从配置投影）
	now         func() time.Time      // 可注入时钟（宽限窗口与过期判定用）
	logger      zerolog.Logger

	// argonSem 限制并发 Argon2 密码运算数（容量=运行核数）：单次校验吃
	// 64 MiB 内存且满核运算，不限并发时登录/注册能被当成资源耗尽入口
	argonSem chan struct{}

	// 降级告警限频：限流器持续故障时每个请求都告警会把日志打爆
	fallbackWarnMu   sync.Mutex
	lastFallbackWarn time.Time
}

// NewService 构造业务层。limiter 传 nil 表示不限流（仅测试）。
func NewService(r repo, limiter AttemptLimiter, jwt JWTIssuer, logger zerolog.Logger) *service {
	sem := runtime.NumCPU()
	if sem < 1 {
		sem = 1
	}
	return &service{
		repo:     r,
		limiter:  limiter,
		fallback: newMemoryLimiter(),
		jwt:      jwt,
		now:      time.Now,
		logger:   logger,
		argonSem: make(chan struct{}, sem),
	}
}

// withArgon 在 Argon2 并发信号量保护下执行昂贵的密码运算。容量取运行核数：
// 单实例内 Argon2 的并行收益到核数为止，超出的排队等信号量（尊重 ctx 取消），
// 防止并发登录把进程内存与 CPU 打满。
func (s *service) withArgon(ctx context.Context, fn func() error) error {
	select {
	case s.argonSem <- struct{}{}:
		defer func() { <-s.argonSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	return fn()
}

// verifyPassword 校验密码（Argon2 并发限闸内）。
func (s *service) verifyPassword(ctx context.Context, password, hash string) (bool, error) {
	var ok bool
	err := s.withArgon(ctx, func() error {
		var e error
		ok, e = passwordx.Verify(password, hash)
		return e
	})
	return ok, err
}

// hashPassword 计算密码哈希（Argon2 并发限闸内）。
func (s *service) hashPassword(ctx context.Context, password string) (string, error) {
	var hash string
	err := s.withArgon(ctx, func() error {
		var e error
		hash, e = passwordx.Hash(password)
		return e
	})
	return hash, err
}

// dummyPassword 是哑哈希的输入明文：固定占位串，不含任何真实凭据。
const dummyPassword = "timing-equalizer-not-a-real-password"

// dummyHash 是与真实哈希同参数的 Argon2id 哈希串，全进程共享。
// 用互斥锁 + 双检而不是 sync.Once：首算被中断（信号量满载时请求被取消等）
// 不留下「已执行过」的标记，下一次登录会重算，时序对齐不会永久失效。
var (
	dummyHashMu sync.Mutex
	dummyHash   string
)

// ensureDummyHash 惰性准备哑哈希。计算用 context.Background()：等 Argon2
// 信号量期间不跟随单个请求取消，否则「满载 + 请求取消」的组合会让哈希永远
// 算不出来（这正是 sync.Once 版本被废弃的原因——取消一次就永久跳过）。
func (s *service) ensureDummyHash() {
	dummyHashMu.Lock()
	defer dummyHashMu.Unlock()
	if dummyHash != "" {
		return
	}
	_ = s.withArgon(context.Background(), func() error {
		h, err := passwordx.Hash(dummyPassword)
		if err == nil {
			dummyHash = h
		}
		return err
	})
}

// dummyArgon 在「用户不存在」的登录路径上跑一次与真实校验等价开销的
// Argon2 运算（结果弃用）：两种失败的响应耗时对齐，堵住按响应时间枚举
// 注册邮箱的侧信道。哈希串只存在于进程内存，不含任何真实凭据。
func (s *service) dummyArgon(ctx context.Context, password string) {
	s.ensureDummyHash()
	if dummyHash == "" {
		return
	}
	_ = s.withArgon(ctx, func() error {
		_, _ = passwordx.Verify(password, dummyHash)
		return nil
	})
}

// warnLimiterFallback 记「限流器故障，降级进程内限流」的告警，每分钟最多
// 一条：故障持续期间每个请求都会触发，不限频会把日志打爆。
func (s *service) warnLimiterFallback(err error) {
	s.fallbackWarnMu.Lock()
	defer s.fallbackWarnMu.Unlock()
	if time.Since(s.lastFallbackWarn) < time.Minute {
		return
	}
	s.lastFallbackWarn = time.Now()
	s.logger.Warn().Err(err).Msg("限流器故障，本次降级为进程内限流")
}

// sameUUID 判断两个 ID 是否同一个 UUID：按解析后的值比较而不是字符串原文，
// 大小写或非规范写法不再误判「不是自己」。任一解析失败时退回原串比较
// （不合法的 ID 反正在库里查不到行，不会产生错误放行）。
func sameUUID(a, b string) bool {
	ua, ea := uuid.Parse(a)
	ub, eb := uuid.Parse(b)
	if ea != nil || eb != nil {
		return a == b
	}
	return ua == ub
}

// SetAvatarChecker 注入头像文件校验实现（装配层调用）。
func (s *service) SetAvatarChecker(c AvatarFileChecker) { s.avatar = c }

// SetAvatarExpiryScheduler 注入旧头像保留期安排实现（装配层调用）。
func (s *service) SetAvatarExpiryScheduler(a AvatarExpiryScheduler) { s.avatarSched = a }

// SetDeviceEvents 注入设备下线事件的发布实现（装配层调用）。
func (s *service) SetDeviceEvents(p DeviceEventPublisher) { s.events = p }

// SetGraceStore 注入刷新令牌宽限窗口的存取实现（装配层调用）。
func (s *service) SetGraceStore(g GraceStore) { s.grace = g }

// LookupByEmail 实现 Provider：按邮箱查用户摘要。
func (s *service) LookupByEmail(ctx context.Context, email string) (*UserProfile, error) {
	u, err := s.repo.FindUserByEmail(ctx, normalizeEmail(email))
	if err != nil || u == nil {
		return nil, err
	}
	return profileOf(u), nil
}

// LookupByID 实现 Provider：按 ID 查用户摘要。
func (s *service) LookupByID(ctx context.Context, userID string) (*UserProfile, error) {
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil || u == nil {
		return nil, err
	}
	return profileOf(u), nil
}

// LookupEmailsByIDs 实现 Provider：按 ID 批量查邮箱。
func (s *service) LookupEmailsByIDs(ctx context.Context, userIDs []string) (map[string]string, error) {
	return s.repo.FindEmailsByIDs(ctx, userIDs)
}

// AvatarFileInUse 实现 Provider：判断文件是否正被该用户用作头像。
func (s *service) AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error) {
	return s.repo.AvatarFileInUse(ctx, userID, fileID)
}

// ReferencedAvatarFileIDs 实现 Provider：头像引用全集（文件模块安排过期与
// 孤儿清理的共用核对用）。
func (s *service) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	return s.repo.ReferencedAvatarFileIDs(ctx)
}

func profileOf(u *User) *UserProfile {
	return &UserProfile{
		ID:           u.ID,
		Email:        u.Email,
		Nickname:     u.Nickname,
		AvatarFileID: u.AvatarFileID,
		Role:         u.Role,
		Status:       u.Status,
	}
}

// sha256Hex 统一的哈希口径：刷新令牌 jti 只存这个哈希。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// normalizeEmail 邮箱统一小写并去首尾空白，登录与唯一索引都依赖这个口径。
func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// emailPrefix 取邮箱 @ 前的部分作为缺省昵称。
func emailPrefix(email string) string {
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return email
}

// truncateRunes 按字符数截取字符串前缀（缺省昵称的超长截断用）。
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// Login 登录：原子占尝试名额 → 校验密码（Argon2 并发限闸）→ 创建设备会话
// → 签发令牌对。限流按尝试次数原子计数（attempt）：先前的两段式（只查不计
// 的预检 + 失败后再计数）在并发提交下有竞态——N 个并发请求都能通过预检、
// 再各自失败计数，同一窗口的实际失败次数能超过阈值。名额在登录真正签发
// 令牌后回退（releaseAttempt），失败与被拦的留在桶里，限流口径仍等价于
// 契约承诺的「按失败次数计」。
func (s *service) Login(ctx context.Context, in LoginInput) (AuthSessionDTO, error) {
	email := normalizeEmail(in.Email)
	bucket := limiterBucket(kindLogin, in.IP, email)
	if err := s.attempt(ctx, bucket, limiterMaxAttempts); err != nil {
		return AuthSessionDTO{}, err
	}

	u, err := s.repo.FindUserByEmail(ctx, email)
	if err != nil {
		return AuthSessionDTO{}, err
	}
	if u == nil {
		// 用户不存在也跑一次真实开销的 Argon2：与「密码错误」耗时对齐，
		// 堵时序枚举；本次尝试留在桶里（等价于旧的失败计数）
		s.dummyArgon(ctx, in.Password)
		return AuthSessionDTO{}, errBadCredentials
	}
	// 先校验密码再区分账号状态：直接在密码校验前返回 15201 会变成
	// 「凭邮箱即可探测某邮箱注册过且已注销」，响应耗时也更短。与停用
	// 账号同一口径：凭据正确才给出状态类错误，错误凭据统一按凭据错误回。
	ok, err := s.verifyPassword(ctx, in.Password, u.PasswordHash)
	if err != nil {
		return AuthSessionDTO{}, errs.ErrInternal.WithDetail("密码校验失败: " + err.Error())
	}
	if !ok {
		return AuthSessionDTO{}, errBadCredentials
	}
	if u.DeletedAt != nil {
		return AuthSessionDTO{}, errAccountDeleted
	}
	if u.Status == statusDisabled {
		return AuthSessionDTO{}, errAccountDisabled
	}

	// 尽力刷新最近登录时间（管理员列表展示用）：失败不影响登录。
	// 凭据正确即算登录成功，强制改密未完成的用户同样要记——待改密的拦截
	// 发生在受保护路由的鉴权中间件（403/11109），不在登录路径上
	if err := s.repo.TouchLastLogin(ctx, u.ID, s.now()); err != nil {
		s.logger.Warn().Err(err).Str("user_id", u.ID).Msg("最近登录时间更新失败")
	}

	pair, err := s.startSession(ctx, u.ID, in.DeviceName, in.Platform)
	if err != nil {
		return AuthSessionDTO{}, err
	}
	// 成功登录不消耗尝试额度：回退本次预占（尽力而为，失败只记日志）
	s.releaseAttempt(ctx, bucket)
	return AuthSessionDTO{Token: pair, User: userDTOOf(u)}, nil
}

// startSession 创建设备并签发令牌对，登录的唯一入口。
// 设备 ID 先行生成，两类令牌都绑定它。
func (s *service) startSession(ctx context.Context, userID, deviceName, platform string) (TokenPairDTO, error) {
	deviceID := idgen.NewID()
	refresh, jti, exp, err := s.jwt.IssueRefresh(userID, deviceID)
	if err != nil {
		return TokenPairDTO{}, errs.ErrInternal.WithDetail("签发刷新令牌失败: " + err.Error())
	}
	now := time.Now()
	d := &Device{
		ID:             deviceID,
		UserID:         userID,
		DeviceName:     deviceName,
		Platform:       platform,
		RefreshJTIHash: sha256Hex(jti),
		ExpiresAt:      exp,
		CreatedAt:      now,
		LastActiveAt:   &now,
	}
	if err := s.repo.CreateDevice(ctx, d); err != nil {
		return TokenPairDTO{}, err
	}
	return s.newTokenPair(userID, deviceID, refresh, exp)
}

// newTokenPair 组装响应侧的令牌对，补签访问令牌并换算有效期秒数。
func (s *service) newTokenPair(userID, deviceID, refreshToken string, refreshExp time.Time) (TokenPairDTO, error) {
	access, accessExp, err := s.jwt.IssueAccess(userID, deviceID)
	if err != nil {
		return TokenPairDTO{}, errs.ErrInternal.WithDetail("签发访问令牌失败: " + err.Error())
	}
	rt := refreshToken
	return TokenPairDTO{
		AccessToken:           access,
		RefreshToken:          &rt,
		TokenType:             tokenTypeBearer,
		AccessTokenExpiresIn:  int64(time.Until(accessExp).Seconds()),
		RefreshTokenExpiresIn: int64(time.Until(refreshExp).Seconds()),
	}, nil
}

// Refresh 刷新令牌：解析 → 选限流桶 → 查设备与用户状态 → 校验令牌来源
// 与设备平台一致 → 校验 jti → 条件更新轮换。轮换是原子操作（条件更新
// WHERE 当前哈希）：同一令牌被并发双重提交时只有一个赢家，输家按重放处理。
// 哈希不一致分两种：宽限窗口内的上一枚令牌（视为同一次续期的重试，正常
// 放行）与窗口外的重放（吊销设备）。src 声明令牌取自 Cookie 还是请求体：
// web 设备只认 Cookie、非 web 设备只认请求体，来源不符按「刷新令牌无效」
// 回 401，不轮换、不写任何状态、也不吊销设备。
func (s *service) Refresh(ctx context.Context, ip, userAgent, refreshToken string, src RefreshSource) (TokenPairDTO, error) {
	// 先解析令牌再选限流桶：续期是正常高频操作（页面每次打开都要续期），
	// 解析成功的按设备计，同一出口 IP 下的多台设备互不影响；解析失败的
	// （无效/过期/类型不符）按 IP 另设宽额度，防暴力撞令牌且不与正常设备共桶
	_, deviceID, jti, parseErr := s.jwt.ParseRefresh(refreshToken)
	if parseErr != nil {
		if err := s.attempt(ctx, refreshIPBucket(ip), limiterRefreshIPMax); err != nil {
			return TokenPairDTO{}, err
		}
		return TokenPairDTO{}, errSessionInvalid
	}
	if err := s.attempt(ctx, refreshDeviceBucket(deviceID), limiterRefreshDeviceMax); err != nil {
		return TokenPairDTO{}, err
	}
	d, err := s.repo.FindDevice(ctx, deviceID)
	if err != nil {
		return TokenPairDTO{}, err
	}
	now := s.now()
	if d == nil {
		return TokenPairDTO{}, errSessionInvalid
	}
	// 停用账号优先于设备状态：管理员停用会连带吊销全部设备，若先判设备
	// 吊销，用户看到的是 401「登录已过期」而非契约承诺的 403/11110
	u, err := s.repo.FindUserByID(ctx, d.UserID)
	if err != nil {
		return TokenPairDTO{}, err
	}
	if u == nil {
		return TokenPairDTO{}, errAccountDisabled
	}
	// 已注销账号优先于停用判定：注销行在后台清理完成前还在，续期必须按
	// 15201 拒绝（与登录、受保护路由同一口径），旧刷新令牌不能再换新
	if u.DeletedAt != nil {
		return TokenPairDTO{}, errAccountDeleted
	}
	if u.Status != statusActive {
		return TokenPairDTO{}, errAccountDisabled
	}
	if d.RevokedAt != nil || !d.ExpiresAt.After(now) {
		return TokenPairDTO{}, errSessionInvalid
	}
	// 令牌来源必须与设备平台一致：web 设备只认 HttpOnly Cookie，非 web
	// 设备只认请求体。多数不符只是新旧客户端并存或探测，按「刷新令牌无效」
	// 回 401 即可——放在一切变更之前，保证设备状态原样不动
	if (src == RefreshFromCookie) != (d.Platform == platformWeb) {
		return TokenPairDTO{}, errSessionInvalid
	}

	presented := sha256Hex(jti)
	clientFP := sha256Hex(fmt.Sprintf("%s|%s", ip, userAgent))
	expected := presented
	graceRetry := false
	if presented != d.RefreshJTIHash {
		// 表里存的是最新一次轮换的 jti；不一致说明这枚令牌已被轮换掉。
		// 只有落在宽限窗口内（轮换后 graceMinAge 到 graceWindow 之间）的
		// 上一枚令牌按「同一次续期的重试」放行，其余按重放吊销设备。
		// graceMinAge 把并发双重提交（赢家的轮换刚发生，间隔小于最小年龄）
		// 与丢失响应后的顺序重试区分开。
		prevHash, rotatedAt, ok := s.loadGrace(ctx, deviceID, clientFP)
		age := now.Sub(rotatedAt)
		if !ok || prevHash != presented || age < graceMinAge || age > graceWindow {
			s.logger.Warn().Str("device_id", deviceID).
				Msg("刷新令牌重放检测命中，已吊销该设备会话")
			if _, err := s.repo.RevokeDevice(ctx, d.UserID, deviceID); err != nil {
				return TokenPairDTO{}, err
			}
			s.publishRevokedBestEffort(ctx, d.UserID, deviceID, RevokeReasonTokenReplay)
			return TokenPairDTO{}, errSessionInvalid
		}
		expected = d.RefreshJTIHash // 条件更新以表里的当前哈希为基准
		graceRetry = true           // 宽限重试：下面的 Save 必须跳过，否则轮换时间被顺延
	}

	refresh, jtiNew, exp, err := s.jwt.IssueRefresh(d.UserID, d.ID)
	if err != nil {
		return TokenPairDTO{}, errs.ErrInternal.WithDetail("签发刷新令牌失败: " + err.Error())
	}
	rotated, err := s.repo.RotateDeviceSession(ctx, d.ID, expected, sha256Hex(jtiNew), exp, now)
	if err != nil {
		return TokenPairDTO{}, err
	}
	if !rotated {
		// 条件更新没命中：同一令牌的并发副本已经先完成轮换，按重放处理
		s.logger.Warn().Str("device_id", deviceID).
			Msg("刷新令牌并发双重提交命中，后到方按重放吊销该设备会话")
		if _, err := s.repo.RevokeDevice(ctx, d.UserID, deviceID); err != nil {
			return TokenPairDTO{}, err
		}
		s.publishRevokedBestEffort(ctx, d.UserID, deviceID, RevokeReasonTokenReplay)
		return TokenPairDTO{}, errSessionInvalid
	}
	// 宽限窗口记录只在正常轮换路径写入：被替换的令牌在窗口内可同指纹重试；
	// 宽限重试不改写轮换时间——上一枚令牌在首次轮换的窗口结束后永久失效，
	// 防止持有上一枚令牌的一方以 30 秒一次的频率无限续命。
	// 宽限路径替换掉的（本轮已作废的）令牌就此失效，不进入宽限。
	if graceRetry {
		return s.newTokenPair(d.UserID, d.ID, refresh, exp)
	}
	if s.grace != nil {
		if err := s.grace.Save(ctx, deviceID, presented, now, clientFP); err != nil {
			s.logger.Warn().Err(err).Str("device_id", deviceID).
				Msg("宽限窗口记录写入失败，本次轮换的上一枚令牌不再享受重试")
		}
	}
	return s.newTokenPair(d.UserID, d.ID, refresh, exp)
}

// loadGrace 读取宽限窗口记录；存取失败时按「没有记录」处理（退化为严格
// 重放检测），只影响重试体验，不产生安全缺口。
func (s *service) loadGrace(ctx context.Context, deviceID, clientFP string) (string, time.Time, bool) {
	if s.grace == nil {
		return "", time.Time{}, false
	}
	hash, at, ok := s.grace.Load(ctx, deviceID, clientFP)
	if !ok {
		return "", time.Time{}, false
	}
	return hash, at, true
}

// publishRevokedBestEffort 发布 device.revoked 事件，失败只记日志
// （推送是通知语义，客户端下次刷新仍会收到 401/403）。
func (s *service) publishRevokedBestEffort(ctx context.Context, userID, deviceID, reason string) {
	if s.events == nil {
		return
	}
	if err := s.events.PublishDeviceRevoked(ctx, userID, deviceID, reason); err != nil {
		s.logger.Warn().Err(err).Str("device_id", deviceID).
			Str("reason", reason).Msg("device.revoked 事件发布失败")
	}
}

// Logout 登出：只吊销当前设备，或吊销该用户全部设备（远程全下线）。
// 写 revoked_at 后，被吊销设备的访问令牌在鉴权中间件处立即失效。
// 归属先判：设备不存在或不属于当前用户（冒用他人设备 ID）按 404，不给
// 「任意设备 ID 登出都 200」的探测面。对自己的设备登出幂等：重复登出、
// 响应丢失后的重试、UPDATE 因并发吊销 0 行，都按成功返回——已吊销设备的
// 请求本会先被鉴权层 401，这条路径几乎不可达，但「结束一个已结束的会话」
// 不是错误；远程下线另一台设备的 RevokeDevice 才按「不存在或不属于自己」
// 返回 404。
func (s *service) Logout(ctx context.Context, userID, deviceID string, allDevices bool) error {
	if !allDevices {
		d, err := s.repo.FindDevice(ctx, deviceID)
		if err != nil {
			return err
		}
		if d == nil || d.UserID != userID {
			return errs.ErrNotFound
		}
		_, err = s.repo.RevokeDevice(ctx, userID, deviceID)
		return err
	}
	_, err := s.repo.RevokeUserDevices(ctx, userID, "")
	return err
}

// ListDevices 设备分页列表，is_current 按发起请求的设备判定。
func (s *service) ListDevices(ctx context.Context, userID, currentDeviceID string, page, pageSize int) ([]DeviceDTO, int64, error) {
	list, total, err := s.repo.ListDevicesByUser(ctx, userID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, err
	}
	out := make([]DeviceDTO, 0, len(list))
	for _, d := range list {
		out = append(out, deviceDTOOf(d, currentDeviceID))
	}
	return out, total, nil
}

// RevokeDevice 远程下线一台设备。不能对当前设备调用（契约 400）；
// 目标不存在或不属于当前用户一律 404，不区分两种情况。
// 下线成功后向该用户发布 device.revoked（原因：在另一台设备上下线）。
func (s *service) RevokeDevice(ctx context.Context, userID, currentDeviceID, deviceID string) error {
	if sameUUID(deviceID, currentDeviceID) {
		return errRevokeCurrent
	}
	d, err := s.repo.FindDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	if d == nil || d.UserID != userID {
		return errs.ErrNotFound
	}
	if d.RevokedAt != nil {
		return nil // 幂等：重复下线已下线的设备仍返回成功
	}
	revoked, err := s.repo.RevokeDevice(ctx, userID, deviceID)
	if err != nil {
		return err
	}
	if !revoked {
		// 先查后改之间设备归属发生了变化（并发注销清理等）：UPDATE 的归属
		// 条件没命中，按「不存在或无权」处理
		return errs.ErrNotFound
	}
	s.publishRevokedBestEffort(ctx, userID, deviceID, RevokeReasonDeviceManagement)
	return nil
}

// ---- 设备行清理 ----

// deviceRetention 是已失效设备行的保留期：期内仍可追溯（排查登录、下线与
// 令牌重放等安全事件要能对上行），过了保留期由后台任务删除。
const deviceRetention = 30 * 24 * time.Hour

// pruneDevicesBatchSize 是清理任务单批删除的行数上限：小步多轮，避免一次
// 删太多行长时间持锁。
const pruneDevicesBatchSize = 1000

// RunDevicePrune 是每天一次的设备行清理任务：删除「已吊销超过保留期」或
// 「已过期超过保留期」的登录设备行（两类行都已无法续期，保留只为追溯）。
// 未失效的行不碰；注销用户的数据清理仍走 accountdata 的 PurgeUserData，
// 本任务不参与。幂等；多实例互斥由 app.Job 的 Redis 锁保证。
func (s *service) RunDevicePrune(ctx context.Context) error {
	n, err := s.repo.PruneStaleDevices(ctx, s.now().Add(-deviceRetention), pruneDevicesBatchSize)
	if err != nil {
		return errs.ErrInternal.WithDetail("清理失效设备行失败: " + err.Error())
	}
	if n > 0 {
		s.logger.Info().Int64("count", n).Msg("清理失效的登录设备行")
	}
	return nil
}

// CurrentUser 当前登录用户。
func (s *service) CurrentUser(ctx context.Context, userID string) (UserDTO, error) {
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return UserDTO{}, err
	}
	if u == nil {
		return UserDTO{}, errs.ErrNotFound
	}
	return userDTOOf(u), nil
}

// UpdateProfile 修改昵称与头像，三态语义见 ProfileUpdate。
// 头像传值时必须是当前用户自己的、用途为 avatar 的文件，否则 422；
// 传 null 清除头像，不传不修改。
func (s *service) UpdateProfile(ctx context.Context, userID string, up ProfileUpdate) (UserDTO, error) {
	if up.Nickname == nil && !up.AvatarSet {
		return UserDTO{}, errValidation.WithDetail("至少提供 nickname 或 avatar_file_id 一项")
	}
	if up.Nickname != nil {
		n := strings.TrimSpace(*up.Nickname)
		// 接口层与报错文案都按字符计，这里必须一致（中文昵称按字节算会
		// 把超过十个字的正常昵称误拒）
		if n == "" || utf8.RuneCountInString(n) > nicknameMaxLen {
			return UserDTO{}, errValidation.WithUserMsg("nickname 长度须为 1-32 个字符").WithDetail("nickname 长度须为 1-32 个字符")
		}
		up.Nickname = &n
	}
	// 被换下的旧头像要在写入前读出（写后就查不到「换下来的那个」了）；
	// 用户行不存在时与原路径同口径返回 404
	var oldAvatar *string
	if up.AvatarSet {
		prev, err := s.repo.FindUserByID(ctx, userID)
		if err != nil {
			return UserDTO{}, err
		}
		if prev == nil {
			return UserDTO{}, errs.ErrNotFound
		}
		oldAvatar = prev.AvatarFileID
	}
	if up.AvatarSet && up.Avatar != nil {
		// 校验器缺失必须报内部错误而不是跳过：跳过等于放行「把任意文件 ID
		// 写进头像」的归属校验绕过（生产装配恒注入，缺失只可能是装配缺陷）
		if s.avatar == nil {
			return UserDTO{}, errs.ErrInternal.WithDetail("头像文件校验器未装配")
		}
		ok, err := s.avatar.CheckAvatarFile(ctx, userID, *up.Avatar)
		if err != nil {
			return UserDTO{}, err // 基础设施故障原样透传（按内部错误处理）
		}
		if !ok {
			return UserDTO{}, errAvatarInvalid
		}
	}
	if err := s.repo.UpdateProfile(ctx, userID, up); err != nil {
		return UserDTO{}, err
	}
	s.retireReplacedAvatar(ctx, userID, oldAvatar, up.Avatar)
	return s.CurrentUser(ctx, userID)
}

// retireReplacedAvatar 头像写入生效后，把被换下的旧头像交给文件模块安排进
// 保留期（尽力而为）：旧头像从这一刻起不再被 users.avatar_file_id 引用，
// 若也没有任何智能体引用它，保留期（上传 + 7 天）一到就由既有清理任务删除
// 对象、释放额度。安排失败只记日志不回滚——头像已换成功，回收由文件模块的
// 孤儿清理任务兜底（每轮都会把无引用的头像安排过期）。旧头像为空（原来没有）
// 或新旧相同（重复设置同一文件）时不安排。
func (s *service) retireReplacedAvatar(ctx context.Context, userID string, old, new *string) {
	if old == nil || *old == "" {
		return
	}
	if new != nil && *new == *old {
		return
	}
	if s.avatarSched == nil {
		return // 未接线（部分测试环境）：等孤儿清理任务兜底
	}
	if err := s.avatarSched.ScheduleAvatarExpiry(ctx, userID, *old); err != nil {
		s.logger.Warn().Err(err).Str("user_id", userID).
			Msg("旧头像安排保留期失败，等孤儿清理任务兜底")
	}
}

// ChangePassword 修改密码：按尝试限流 → 校验当前密码 → 新密码不得与当前
// 相同 → 同事务写新哈希（清强制改密标记）并吊销其他设备（逐台通知），
// 当前设备保持登录。对所有用户生效，不只针对强制改密流程。
func (s *service) ChangePassword(ctx context.Context, userID, deviceID, currentPassword, newPassword string) error {
	// 改密按尝试次数限流（桶按用户 ID，接口要求已登录）：防拿已登录会话
	// 暴力猜当前密码；成功后回退名额，正常用户不受影响
	bucket := passwordChangeBucket(userID)
	if err := s.attempt(ctx, bucket, limiterMaxAttempts); err != nil {
		return err
	}
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if u == nil {
		return errs.ErrNotFound
	}
	ok, err := s.verifyPassword(ctx, currentPassword, u.PasswordHash)
	if err != nil {
		return errs.ErrInternal.WithDetail("密码校验失败: " + err.Error())
	}
	if !ok {
		return errCurrentPasswordWrong
	}
	if newPassword == currentPassword {
		return errPasswordUnchanged
	}
	hash, err := s.hashPassword(ctx, newPassword)
	if err != nil {
		return errs.ErrInternal.WithDetail("密码哈希失败: " + err.Error())
	}
	// 写密码（同语句清强制改密标记）与吊销其他设备放同一事务：不会出现
	// 「密码已改、其他设备还能拿旧凭据刷新」的半截状态
	revoked, err := s.repo.SetPasswordAndRevokeDevices(ctx, userID, hash, deviceID)
	if err != nil {
		return err
	}
	// 修改密码后其余设备被下线：逐台通知，客户端实时回到登录页
	for _, id := range revoked {
		s.publishRevokedBestEffort(ctx, userID, id, RevokeReasonPasswordChange)
	}
	s.releaseAttempt(ctx, bucket)
	return nil
}

// CreateAdmin 引导步骤「创建管理员」：用户不存在则创建（角色 admin），已存在则跳过。
// 由 registry 包装成引导步骤；幂等性由这里的查在先保证。密码是模板占位值时
// 引导失败并指明字段，不回显配置值。
func (s *service) CreateAdmin(ctx context.Context, email, password string) error {
	if strings.HasPrefix(password, "CHANGE_ME") {
		return errors.New("bootstrap.admin_password 是模板占位值，请在 config/config.yaml 或对应环境变量（AGENTMATE_BOOTSTRAP_ADMIN_PASSWORD）设置真实管理员密码")
	}
	email = normalizeEmail(email)
	existing, err := s.repo.FindUserByEmail(ctx, email)
	if err != nil {
		return err
	}
	if existing != nil {
		return nil // 已初始化过，幂等跳过
	}
	hash, err := s.hashPassword(ctx, password)
	if err != nil {
		return err
	}
	u := &User{
		ID:           idgen.NewID(),
		Email:        email,
		PasswordHash: hash,
		Nickname:     "管理员",
		Role:         roleAdmin,
		Status:       statusActive,
	}
	return s.repo.CreateUser(ctx, u)
}

// attempt 通用尝试型限流：原子「计数并判定」，超限返回 429。
// 限流器（Redis）故障时降级为进程内的保守限流，保住暴力破解防护，
// 恢复后自动切回；降级器也失败才放行，不因限流器拖垮主流程。
func (s *service) attempt(ctx context.Context, bucket string, limit int) error {
	if s.limiter == nil {
		return nil
	}
	allowed, err := s.limiter.Attempt(ctx, bucket, limit)
	if err != nil {
		s.warnLimiterFallback(err)
		if allowed, err = s.fallback.Attempt(ctx, bucket, limit); err != nil {
			return nil
		}
	}
	if !allowed {
		return errs.ErrRateLimited
	}
	return nil
}

// releaseAttempt 登录/改密成功后回退预占的尝试名额（尽力而为）：限流器
// 故障时同步回退进程内降级桶，两边都不让成功操作白白消耗额度；回退失败
// 只记日志（代价只是额度提前耗尽，无安全缺口）。
func (s *service) releaseAttempt(ctx context.Context, bucket string) {
	if s.limiter == nil {
		return
	}
	if err := s.limiter.Release(ctx, bucket); err != nil {
		_ = s.fallback.Release(ctx, bucket)
	}
}
