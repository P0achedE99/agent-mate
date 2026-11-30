package accountdata

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是数据自主权的 HTTP 层：三个高危操作，全部需要登录且都要求
// 输入当前密码二次确认。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
}

// NewHandler 构造处理器。
func NewHandler(svc *Service, verifier authmw.TokenVerifier) *Handler {
	return &Handler{svc: svc, verifier: verifier}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/account/export", h.export)
	g.POST("/account/clear-conversations", h.clearConversations)
	g.POST("/account/delete", h.deleteAccount)
	g.GET("/account/storage", h.storage)
	g.POST("/account/storage/clear", h.clearStorage)
	return nil
}

// userIDOf 取登录身份的用户 ID；中间件保证存在，取不到按未登录处理。
func userIDOf(c *gin.Context) (string, bool) {
	idy, ok := authmw.IdentityOf(c)
	if !ok || idy.UserID == "" {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return "", false
	}
	return idy.UserID, true
}

// bindPassword 校验请求体。失败时已写响应。
func bindPassword(c *gin.Context, req *PasswordRequest) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		resp.AbortErr(c, errs.NewInvalidParams("请求体不合法：需要提供当前登录密码 password"))
		return false
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errs.NewInvalidParams("请求体不合法：需要提供当前登录密码 password"))
		return false
	}
	return true
}

// export POST /account/export：同步生成 JSON 文件下载。不经过统一响应壳
// ——响应体就是导出文档本身（Content-Disposition: attachment）。
func (h *Handler) export(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req PasswordRequest
	if !bindPassword(c, &req) {
		return
	}
	doc, err := h.svc.Export(c.Request.Context(), userID, req.Password)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	filename := ExportFileName(time.Now())
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	// 导出是敏感数据，任何中间层都不得缓存
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, doc)
}

// clearConversations POST /account/clear-conversations → 200，返回删除的
// 会话数。主对话下次进入会自动重建。
func (h *Handler) clearConversations(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req PasswordRequest
	if !bindPassword(c, &req) {
		return
	}
	deleted, err := h.svc.ClearConversations(c.Request.Context(), userID, req.Password)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, gin.H{"deleted_conversations": deleted})
}

// deleteAccount POST /account/delete → 200。账号立即不可再用；后台清理
// 异步进行（进度在 account_purges 表），不可恢复。
func (h *Handler) deleteAccount(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req PasswordRequest
	if !bindPassword(c, &req) {
		return
	}
	if err := h.svc.DeleteAccount(c.Request.Context(), userID, req.Password); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, gin.H{
		"deleted": true,
		"message": "账号已注销，登录态已全部吊销。数据将在后台安全清理，此操作不可恢复。",
	})
}

// storage GET /account/storage → 200，返回额度、已用与四类别小计（只读，
// 不需要密码）。
func (h *Handler) storage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	summary, err := h.svc.StorageOverview(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, summary)
}

// clearStorage POST /account/storage/clear → 200，返回释放量与剩余量。
// 破坏性操作：输入当前密码二次确认（与清空对话 / 注销同一口径）并限速；
// categories 缺省清「对话文件与语音」，传 knowledge_base / avatar 返回 422。
func (h *Handler) clearStorage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req StorageClearRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errs.NewInvalidParams(
			"请求体不合法：需要提供当前登录密码 password；categories 可选，只能包含 conversation 与 voice"))
		return
	}
	if err := validatex.Struct(&req); err != nil {
		resp.AbortErr(c, errs.NewInvalidParams(
			"请求体不合法：需要提供当前登录密码 password；categories 可选，只能包含 conversation 与 voice"))
		return
	}
	// 大库存的分批推进在 file 模块内有软预算，这里再兜一层请求时长上限
	ctx, cancel := context.WithTimeout(c.Request.Context(), storageClearTimeout)
	defer cancel()
	res, err := h.svc.ClearStorage(ctx, userID, req.Password, req.Categories)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, res)
}
