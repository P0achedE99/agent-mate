// Handler 是系统设置的 HTTP 层：只做路由与协议转换，业务在 Service。
// 三个接口：登录页公告（公开）、管理员读/写全部已知设置项。
package syssettings

import (
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// Handler 是系统设置的处理器。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 管理员接口的登录校验器，装配层注入
	log      zerolog.Logger
}

// NewHandler 构造处理器。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "syssettings").Logger()}
}

// Mount 挂载路由：公告接口不需要登录（登录页在登录前就要渲染公告），
// 管理员接口要求 admin 角色。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	r.GET("/system/notice", h.notice)
	g := r.Group("/admin/settings", authmw.RequireAdmin(h.verifier))
	g.GET("", h.get)
	g.PUT("", h.put)
	return nil
}

// notice GET /system/notice：登录页公告，公开只读；空字符串也返回，
// 前端自行决定不显示。
func (h *Handler) notice(c *gin.Context) {
	resp.OK(c, SystemNotice{LoginNotice: h.svc.LoginNotice(c.Request.Context())})
}

// get GET /admin/settings：全部已知设置项的当前值（缺省即默认）。
func (h *Handler) get(c *gin.Context) {
	values, err := h.svc.GetAll(c.Request.Context())
	if err != nil {
		resp.AbortErr(c, errs.From(err))
		return
	}
	resp.OK(c, values)
}

// put PUT /admin/settings：整体提交已知键（类型/限长校验，422 指出字段）；
// 未知键忽略且存储原样保留。返回更新后的全量值。
func (h *Handler) put(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.AbortErr(c, errInvalidSetting.WithUserMsg("请求体必须是设置键值对象").WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	values, err := h.svc.Put(c.Request.Context(), body)
	if err != nil {
		resp.AbortErr(c, errs.From(err))
		return
	}
	resp.OK(c, values)
}
