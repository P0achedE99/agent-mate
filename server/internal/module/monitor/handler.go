package monitor

import (
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// Handler 是运行监控的 HTTP 层：只做协议转换，采集与聚合在 Service。
// 一个接口：管理员读一次完整快照。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier // 管理员接口的登录校验器，装配层注入
}

// NewHandler 构造处理器。logger 参数保留以与其他模块的构造签名一致；
// 本 handler 没有请求级日志，模块标签打在 service 的日志器上（见 NewService）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	_ = logger
	return &Handler{svc: svc, verifier: verifier}
}

// Mount 挂载路由：运行监控是管理员接口，要求 admin 角色。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("/admin/monitor", authmw.RequireAdmin(h.verifier))
	g.GET("", h.snapshot)
	return nil
}

// snapshot GET /admin/monitor：一次返回五个分区的运行监控快照。分区级
// 失败体现在各自的 status 与 error 里，整体仍返回 200（契约）。
func (h *Handler) snapshot(c *gin.Context) {
	resp.OK(c, h.svc.Snapshot(c.Request.Context()))
}
