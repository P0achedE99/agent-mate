package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Deps 是认证模块的外部依赖，由装配层（registry）经 app.Container 注入。
type Deps struct {
	Logger zerolog.Logger
	DB     *gorm.DB
	Redis  *redisx.Client // 可为 nil：不限流（仅测试环境）
	JWT    *jwtx.Manager
	// Cfg 是进程配置：刷新 Cookie 属性（Secure/Max-Age）与 Origin 白名单
	// 从既有配置节投影；为 nil 时按非生产默认值（仅测试装配）。
	Cfg *config.Config
	// Files 是头像文件的归属与用途校验（文件模块的窄接口适配）；
	// 为 nil 时 PATCH /users/me 跳过头像文件校验（部分测试环境）。
	Files AvatarFileChecker
	// AvatarExpiry 是被替换旧头像的保留期安排（文件模块的窄接口适配）；
	// 为 nil 时更换头像后旧头像不安排保留期（部分测试环境），由文件模块的
	// 孤儿头像清理任务兜底。
	AvatarExpiry AvatarExpiryScheduler
	// Events 是设备被下线同步事件的发布能力（会话模块事件中枢的窄接口
	// 适配）；为 nil 时不发布（部分测试环境）。
	Events DeviceEventPublisher
	// Grace 是刷新令牌宽限窗口的存取实现；为 nil 时按 Redis 构造
	//（Redis 也不可用时退化为严格重放检测，仅影响重试体验）。
	Grace GraceStore
}

// Module 是认证与账号模块，实现 module.Module。
type Module struct {
	svc     *service
	handler *handler
}

// New 装配模块：repo → service → handler，依赖显式传递，不用包级变量。
func New(d Deps) *Module {
	r := newRepo(d.DB)
	svc := NewService(r, newLimiter(d.Redis), NewJWTIssuer(d.JWT), d.Logger)
	svc.SetAvatarChecker(d.Files)
	svc.SetAvatarExpiryScheduler(d.AvatarExpiry)
	svc.SetDeviceEvents(d.Events)
	cookies := newCookieSettings(d.Cfg)
	svc.cookies = cookies
	// 宽限窗口存取：装配层没有显式给的时候按 Redis 构造（Redis 也不可用
	// 时为 nil，退化为严格重放检测）
	if d.Grace != nil {
		svc.SetGraceStore(d.Grace)
	} else {
		svc.SetGraceStore(newRedisGraceStore(d.Redis))
	}
	// 保护路由的鉴权器：jwtx 验签 + 查 devices 表判断吊销/过期 + 查 users
	// 表判断账号状态
	verifier := authmw.NewDBVerifier(d.JWT, d.DB)
	return &Module{svc: svc, handler: &handler{svc: svc, verify: verifier, cookies: cookies}}
}

// Service 暴露业务接口（本模块 handler 与集成测试用）。
func (m *Module) Service() Service { return m.svc }

// Provider 暴露给其他模块的只读查询接口（跨模块协作入口）。
func (m *Module) Provider() Provider { return m.svc }

// CreateAdminOnce 执行幂等的「创建管理员」引导动作，由 registry 包装成引导步骤。
func (m *Module) CreateAdminOnce(ctx context.Context, email, password string) error {
	return m.svc.CreateAdmin(ctx, email, password)
}

// RunDevicePrune 执行设备行清理任务，由 registry 包装成周期任务（Worker 进程）。
func (m *Module) RunDevicePrune(ctx context.Context) error {
	return m.svc.RunDevicePrune(ctx)
}

// Mount 挂载契约路由：登录/刷新公开；其余要求登录。
// 账号一律由管理员创建，注册接口已随邀请码体系一并移除。
func (m *Module) Mount(r *gin.RouterGroup) error {
	h := m.handler
	// 公开路由：尚未持有令牌
	pub := r.Group("/auth")
	pub.POST("/login", h.login)
	pub.POST("/token/refresh", h.refresh)

	// 保护路由：校验访问令牌，身份从 authmw 取
	g := r.Group("", authmw.Require(h.verify))
	g.POST("/auth/logout", h.logout)
	g.GET("/auth/devices", h.listDevices)
	g.DELETE("/auth/devices/:deviceId", h.revokeDevice)
	g.GET("/auth/preferences", h.getPreferences)
	g.PUT("/auth/preferences", h.updatePreferences)
	g.GET("/users/me", h.currentUser)
	g.PATCH("/users/me", h.updateCurrentUser)
	g.PUT("/users/me/password", h.changePassword)

	// 管理员路由：RequireAdmin 在登录校验之外要求 admin 角色
	//（强制改密白名单同样生效：管理员接口不在例外之列）
	a := r.Group("/admin", authmw.RequireAdmin(h.verify))
	a.GET("/users", h.adminListUsers)
	a.POST("/users", h.adminCreateUser)
	a.PATCH("/users/:userId", h.adminUpdateUser)
	a.POST("/users/:userId/password/reset", h.adminResetPassword)
	return nil
}

// handler 只做协议转换：绑定参数、调 service、把结果写成契约响应。
type handler struct {
	svc     Service
	verify  authmw.TokenVerifier
	cookies cookieSettings
}

// writeOK 统一成功响应（HTTP 200）。
func writeOK(c *gin.Context, data any) { resp.OK(c, data) }

// bindJSON 绑定请求体；空请求体按零值处理（登出的请求体可整体省略），
// 其余绑定失败按契约返回 422。
func bindJSON(c *gin.Context, dst any) bool {
	err := c.ShouldBindJSON(dst)
	if err == nil {
		return true
	}
	if errors.Is(err, io.EOF) {
		return true
	}
	// 对外说明指明字段（JSON 字段名），Gin 英文原文只进日志
	resp.AbortErr(c, errValidation.WithUserMsg(validatex.BindMessage(dst, err)).WithDetail(err.Error()))
	return false
}

// identity 取中间件注入的当前身份；取不到时已写 401，返回 false。
func identity(c *gin.Context) (authmw.Identity, bool) {
	idy, ok := authmw.IdentityOf(c)
	if !ok {
		resp.AbortErr(c, errs.ErrUnauthorized)
	}
	return idy, ok
}

// login POST /auth/login。成功返回令牌对与用户信息。platform=web 的登录
// 先做 Origin 校验（web 端刷新令牌走 Cookie，必须收紧跨站来源），再创建
// 会话：被拒的 403 不产生设备行。web 成功后刷新令牌经 HttpOnly Cookie
// 下发，响应体里为 null；安卓等其它平台无 Set-Cookie，响应与契约逐字节一致。
func (h *handler) login(c *gin.Context) {
	var req struct {
		Email      string `json:"email"       binding:"required,email"`
		Password   string `json:"password"    binding:"required,max=64"`
		DeviceName string `json:"device_name" binding:"required,max=64"`
		Platform   string `json:"platform"    binding:"required,oneof=web android"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if req.Platform == platformWeb && !originAllowed(h.cookies, c) {
		resp.AbortErr(c, errOriginNotAllowed)
		return
	}
	session, err := h.svc.Login(c.Request.Context(), LoginInput{
		Email:      req.Email,
		Password:   req.Password,
		DeviceName: req.DeviceName,
		Platform:   req.Platform,
		IP:         c.ClientIP(),
	})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	if req.Platform == platformWeb {
		setRefreshCookie(c, *session.Token.RefreshToken, h.cookies)
		session.Token.RefreshToken = nil
	}
	writeOK(c, session)
}

// refresh POST /auth/token/refresh。用刷新令牌换取新令牌对。令牌来源按
// 「有没有带刷新 Cookie」决定：带 Cookie 的请求（web 设备）先做 Origin
// 校验；请求体令牌只有非 web 设备能用，来源与设备平台不符由 service 按
// 401 拒绝且不动任何状态。
func (h *handler) refresh(c *gin.Context) {
	src := RefreshFromBody
	token := ""
	if hasRefreshCookie(c) {
		if !originAllowed(h.cookies, c) {
			// 403 时不设置也不清除 Cookie：保持浏览器现状待人工排查
			resp.AbortErr(c, errOriginNotAllowed)
			return
		}
		token, _ = c.Cookie(refreshCookieName)
		src = RefreshFromCookie
	}
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if token == "" {
		token = req.RefreshToken
	}
	if token == "" {
		resp.AbortErr(c, errSessionInvalid)
		return
	}
	pair, err := h.svc.Refresh(c.Request.Context(), c.ClientIP(), c.Request.UserAgent(), token, src)
	if err != nil {
		// 确定性失败（401 无效/过期/吊销/重放、403 停用/注销）时清掉
		// Cookie，让浏览器会话状态与用户可感知的失败一致；429/5xx 是
		// 暂时性失败，绝不清——清了反而把可重试的会话弄丢
		if st := errs.HTTPStatus(err); src == RefreshFromCookie && (st == http.StatusUnauthorized || st == http.StatusForbidden) {
			clearRefreshCookie(c, h.cookies)
		}
		resp.AbortErr(c, err)
		return
	}
	if src == RefreshFromCookie {
		// 来源校验已保证此时设备是 web：轮换出的新令牌重新进 Cookie，
		// 响应体不再出现
		setRefreshCookie(c, *pair.RefreshToken, h.cookies)
		pair.RefreshToken = nil
	}
	writeOK(c, pair)
}

// logout POST /auth/logout。请求体可省略，缺省只撤销当前设备。
// 携带刷新 Cookie 的请求（web 设备）先做 Origin 校验；登出成功或确定性
// 失败（400/401/403/404/422）都清 Cookie，429/5xx 绝不清（暂时性失败，
// 清了会把可重试的会话弄丢）。
func (h *handler) logout(c *gin.Context) {
	withCookie := hasRefreshCookie(c)
	if withCookie && !originAllowed(h.cookies, c) {
		resp.AbortErr(c, errOriginNotAllowed)
		return
	}
	idy, ok := identity(c)
	if !ok {
		return
	}
	var req struct {
		AllDevices bool `json:"all_devices"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if err := h.svc.Logout(c.Request.Context(), idy.UserID, idy.DeviceID, req.AllDevices); err != nil {
		st := errs.HTTPStatus(err)
		if withCookie && st != http.StatusTooManyRequests && st < http.StatusInternalServerError {
			clearRefreshCookie(c, h.cookies)
		}
		resp.AbortErr(c, err)
		return
	}
	if withCookie {
		clearRefreshCookie(c, h.cookies)
	}
	writeOK(c, nil)
}

// listDevices GET /auth/devices。设备分页列表。
func (h *handler) listDevices(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	p, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	list, total, err := h.svc.ListDevices(c.Request.Context(), idy.UserID, idy.DeviceID, p.Page, p.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: p.Page, PageSize: p.PageSize})
}

// revokeDevice DELETE /auth/devices/:deviceId。把某台设备下线。
func (h *handler) revokeDevice(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	deviceID := c.Param("deviceId")
	if _, err := uuid.Parse(deviceID); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	if err := h.svc.RevokeDevice(c.Request.Context(), idy.UserID, idy.DeviceID, deviceID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, nil)
}

// currentUser GET /users/me。
func (h *handler) currentUser(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	u, err := h.svc.CurrentUser(c.Request.Context(), idy.UserID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, u)
}

// getPreferences GET /auth/preferences：读当前用户的个人偏好。
func (h *handler) getPreferences(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	p, err := h.svc.GetPreferences(c.Request.Context(), idy.UserID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, p)
}

// updatePreferences PUT /auth/preferences：整体设置当前用户的偏好键值
// （校验与归一在服务层；未知键由存储侧 jsonb 合并语义原样保留）。
func (h *handler) updatePreferences(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	var req UserPreferences
	if !bindJSON(c, &req) {
		return
	}
	p, err := h.svc.UpdatePreferences(c.Request.Context(), idy.UserID,
		PreferencesUpdate{Tone: req.Tone, ToneCustom: req.ToneCustom, DebugMode: req.DebugMode})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, p)
}

// updateUserRequest 修改资料请求。契约要求可传 null 清除头像，指针无法区分
// 「未提供」与「显式 null」，所以自定义反序列化记录字段是否出现。
type updateUserRequest struct {
	Nickname     *string
	AvatarFileID *string
	nicknameSet  bool
	avatarSet    bool
}

// UnmarshalJSON 记录 nickname / avatar_file_id 两个键是否出现在请求体里。
func (r *updateUserRequest) UnmarshalJSON(data []byte) error {
	var raws map[string]json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return err
	}
	if v, ok := raws["nickname"]; ok {
		r.nicknameSet = true
		if err := json.Unmarshal(v, &r.Nickname); err != nil {
			return err
		}
	}
	if v, ok := raws["avatar_file_id"]; ok {
		r.avatarSet = true
		if string(v) != "null" {
			if err := json.Unmarshal(v, &r.AvatarFileID); err != nil {
				return err
			}
		}
	}
	return nil
}

// updateCurrentUser PATCH /users/me。修改昵称与头像。
func (h *handler) updateCurrentUser(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	var req updateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errValidation.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail(err.Error()))
		return
	}
	// 头像传值时必须是合法 UUID（契约 format: uuid）
	if req.avatarSet && req.AvatarFileID != nil {
		if _, err := uuid.Parse(*req.AvatarFileID); err != nil {
			resp.AbortErr(c, errValidation.WithUserMsg("avatar_file_id 不是合法的文件 ID").WithDetail("avatar_file_id 不是合法的文件 ID"))
			return
		}
	}
	up := ProfileUpdate{Nickname: req.Nickname, Avatar: req.AvatarFileID, AvatarSet: req.avatarSet}
	u, err := h.svc.UpdateProfile(c.Request.Context(), idy.UserID, up)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, u)
}

// adminListUsers GET /admin/users：分页用户列表（搜索/过滤/排序在服务层）。
func (h *handler) adminListUsers(c *gin.Context) {
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	list, total, err := h.svc.AdminListUsers(c.Request.Context(), AdminUserQuery{
		Page:     pp.Page,
		PageSize: pp.PageSize,
		Search:   c.Query("search"),
		Role:     c.Query("role"),
		Status:   c.Query("status"),
	})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// adminCreateUser POST /admin/users → 201。初始密码只出现在本次响应。
func (h *handler) adminCreateUser(c *gin.Context) {
	var req AdminCreateRequest
	if !bindJSON(c, &req) {
		return
	}
	res, err := h.svc.AdminCreateUser(c.Request.Context(), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", res))
}

// adminUpdateUser PATCH /admin/users/:userId。
func (h *handler) adminUpdateUser(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	// 路径参数必须是 UUID：不合法直接 404，不打到数据库
	if _, err := uuid.Parse(c.Param("userId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	var req AdminUpdateRequest
	if !bindJSON(c, &req) {
		return
	}
	u, err := h.svc.AdminUpdateUser(c.Request.Context(), idy.UserID, c.Param("userId"), req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, u)
}

// adminResetPassword POST /admin/users/:userId/password/reset → 200。
func (h *handler) adminResetPassword(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	// 路径参数必须是 UUID：不合法直接 404，不打到数据库
	if _, err := uuid.Parse(c.Param("userId")); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return
	}
	res, err := h.svc.AdminResetPassword(c.Request.Context(), idy.UserID, c.Param("userId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, res)
}

// changePassword PUT /users/me/password。修改密码后吊销其他设备。
func (h *handler) changePassword(c *gin.Context) {
	idy, ok := identity(c)
	if !ok {
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password" binding:"required"`
		NewPassword     string `json:"new_password" binding:"required,min=8,max=64"`
	}
	if !bindJSON(c, &req) {
		return
	}
	if err := h.svc.ChangePassword(c.Request.Context(), idy.UserID, idy.DeviceID, req.CurrentPassword, req.NewPassword); err != nil {
		resp.AbortErr(c, err)
		return
	}
	writeOK(c, nil)
}

// 编译期保证 Module 满足统一挂载接口。
var _ module.Module = (*Module)(nil)
