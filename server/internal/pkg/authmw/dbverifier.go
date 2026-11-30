package authmw

import (
	"context"
	"net/http"

	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// ErrAccountDisabled 账号已被停用（403，业务码 11110）。定义在本包是因为
// 设备校验器要在受保护路由上直接返回它；认证模块的登录与续期复用同一值，
// 保证「登录 / 续期 / 受保护路由」三处对停用账号的口径一致。
var ErrAccountDisabled = errs.New(11110, http.StatusForbidden, "账号已被停用，请联系管理员")

// ErrAccountDeleted 账号已注销（403，业务码 15201）。与停用同一做法：设备
// 校验器在受保护路由上直接返回，登录与续期复用同一值，保证三处口径一致。
// 注销是用户自己的决定，提示只说事实并给出不可恢复的预期。
var ErrAccountDeleted = errs.New(15201, http.StatusForbidden, "账号已注销")

// ErrLastAdmin 最后一个启用中的管理员不能注销（422，业务码 15205）。定义
// 在本包便于注销标记的条件更新在并发竞态下直接返回它（两个管理员同时注销
// 时只有一方成功），认证模块与 accountdata 复用同一值。
var ErrLastAdmin = errs.New(15205, http.StatusUnprocessableEntity, "最后一个启用中的管理员不能注销账号，请先创建或启用其他管理员")

// deviceStateResult 是 singleflight 合并查询的返回载体。
// 字段导出：GORM 的 Scan 只能填导出字段（字段名按列名匹配）。
type deviceStateResult struct {
	Alive              bool   `gorm:"column:alive"`
	Disabled           bool   `gorm:"column:disabled"`
	Deleted            bool   `gorm:"column:deleted"`
	Role               string `gorm:"column:role"`
	MustChangePassword bool   `gorm:"column:must_change_password"`
	// DeviceUserID 是设备归属用户的 ID（uuid 列按文本带出），与令牌声明
	// 里的 uid 交叉核对用。
	DeviceUserID string `gorm:"column:device_user_id"`
}

// deviceChecker 抽象设备与账号状态查询，便于单测替换（不必连数据库）。
// 认证模块将来用自己的实现（带缓存等）整体替换 DBVerifier 时也不受本包约束。
type deviceChecker interface {
	// deviceState 返回设备是否可用（存在、未吊销、未过期）、账号是否被停用、
	// 角色与强制改密标记（一次查询顺带取出，驱动 Require/RequireAdmin）。
	deviceState(ctx context.Context, deviceID string) (deviceStateResult, error)
}

// gormDeviceChecker 直接查 devices 与 users 表。不定义 GORM 模型：表模型归
// 认证模块的 model.go 所有，本包只用一条只读 SQL，避免抢走模块的类型所有权。
type gormDeviceChecker struct{ db *gorm.DB }

// deviceState 实现 deviceChecker。一条 SQL 同时取设备可用性与账号状态：
// 账号被停用后，已登录设备的访问令牌在受保护路由上立即失效（403/11110），
// 与登录入口拒绝停用账号的口径一致。
func (g gormDeviceChecker) deviceState(ctx context.Context, deviceID string) (deviceStateResult, error) {
	var row deviceStateResult
	err := g.db.WithContext(ctx).Raw(
		`SELECT (d.revoked_at IS NULL AND d.expires_at > now()) AS alive,
		        COALESCE(u.status <> 'active', false) AS disabled,
		        COALESCE(u.deleted_at IS NOT NULL, false) AS deleted,
		        COALESCE(u.role, '') AS role,
		        COALESCE(u.must_change_password, false) AS must_change_password,
		        COALESCE(d.user_id::text, '') AS device_user_id
		 FROM devices d
		 LEFT JOIN users u ON u.id = d.user_id
		 WHERE d.id = ?`,
		deviceID,
	).Scan(&row).Error
	if err != nil {
		return deviceStateResult{}, err
	}
	// 没查到行（设备不存在）时 alive 为 false，按 401 处理
	return row, nil
}

// DBVerifier 是不依赖认证模块的现成 TokenVerifier：用 jwtx 校验访问令牌签名，
// 再查 devices 表确认设备未被吊销、刷新令牌未过期，并查 users 表确认账号
// 状态（停用账号的已登录设备在受保护路由上立即失效）。四个业务模块并行开工期间
// 都用它保护路由；认证模块切片落地后可换成自己的实现（如加缓存），接口不变。
type DBVerifier struct {
	mgr    *jwtx.Manager
	device deviceChecker
	// group 把同一设备的并发状态查询合并成一次，鉴权是热路径，
	// 同一设备的请求往往同时在飞，没必要都打到数据库。
	// 共享的是首个调用者的查询结果，其 ctx 取消会让同批等待者一并失败——
	// 对毫秒级的单条 EXISTS 查询可以接受。
	group singleflight.Group
}

// NewDBVerifier 构造基于 devices 表的校验器。
func NewDBVerifier(mgr *jwtx.Manager, db *gorm.DB) TokenVerifier {
	return &DBVerifier{mgr: mgr, device: gormDeviceChecker{db: db}}
}

// VerifyAccess 实现 TokenVerifier。令牌类型不符、签名无效、设备被吊销或
// 刷新令牌已过期都返回 401 业务错误；账号被停用返回 403/11110，由中间件
// 透传成对应的响应。
func (v *DBVerifier) VerifyAccess(ctx context.Context, token string) (Identity, error) {
	claims, err := v.mgr.ParseAccess(token)
	if err != nil {
		return Identity{}, err
	}
	res, err, _ := v.group.Do(claims.DeviceID, func() (any, error) {
		return v.device.deviceState(ctx, claims.DeviceID)
	})
	state, ok := res.(deviceStateResult)
	if !ok {
		state = deviceStateResult{}
	}
	if err != nil {
		// 设备状态查不出来时宁可拒绝：放行一个状态未知的设备风险更大。
		// 按 503/10007 透传（依赖暂不可用）而不是 401：401 会把客户端踢回登录页，
		// 但这里的问题出在服务端存储，客户端重新登录也解决不了；
		// 细节只进日志（WithDetail 不返回给用户）
		return Identity{}, errs.ErrServiceDirty.WithDetail("设备状态查询失败: " + err.Error())
	}
	// 已注销账号优先于停用与设备状态：注销会吊销全部登录态并标记用户行，
	// 清理完成前设备行还在，必须先按「账号已注销」拒绝（15201），不能让
	// 注销用户看到「已停用」或「登录已过期」这类与事实不符的提示。
	if state.Deleted {
		return Identity{}, ErrAccountDeleted
	}
	// 停用账号优先于设备状态判定：管理员停用会连带吊销全部设备，若先判
	// 设备吊销，「停用 + 设备已吊销」的组合会先命中 401「登录已过期」，
	// 用户看到的原因与真实原因（账号被停用，403/11110）不符。LEFT JOIN 下
	// 设备行存在且账号停用时 Disabled 恒为 true，先判它不会误伤不存在的设备
	//（设备不存在时整行查不到，Disabled 为 false，仍走 401）。
	if state.Disabled {
		return Identity{}, ErrAccountDisabled
	}
	if !state.Alive {
		return Identity{}, errs.ErrUnauthorized.WithDetail("设备已吊销或登录已过期")
	}
	// 令牌声明的 uid 必须与设备归属一致：令牌都由服务端签发，正常没有错配
	// 路径，这是纵深加固——万一出现「设备 + 别人的令牌」组合，身份必须取
	// 设备归属判定，不能照声明放行（按 401 处理，不区分具体原因）。
	if state.DeviceUserID == "" || state.DeviceUserID != claims.UserID {
		return Identity{}, errs.ErrUnauthorized.WithDetail("令牌主体与设备归属不一致")
	}
	return Identity{
		UserID:             claims.UserID,
		DeviceID:           claims.DeviceID,
		Role:               state.Role,
		MustChangePassword: state.MustChangePassword,
	}, nil
}
