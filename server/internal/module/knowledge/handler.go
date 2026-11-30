package knowledge

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// Handler 是知识库的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "knowledge").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	kb := g.Group("/knowledge-bases")
	kb.GET("", h.listKBs)
	kb.POST("", h.createKB)
	kb.GET("/:kbId", h.getKB)
	kb.PATCH("/:kbId", h.updateKB)
	kb.DELETE("/:kbId", h.deleteKB)
	kb.POST("/:kbId/reindex", h.reindexKB)
	kb.GET("/:kbId/documents", h.listDocs)
	kb.POST("/:kbId/documents", h.createDoc)
	kb.POST("/:kbId/documents/from-url", h.createDocFromURL)
	kb.GET("/:kbId/documents/:docId", h.getDoc)
	kb.PATCH("/:kbId/documents/:docId", h.updateDoc)
	kb.DELETE("/:kbId/documents/:docId", h.deleteDoc)
	kb.POST("/:kbId/documents/:docId/retry", h.retryDoc)
	kb.POST("/:kbId/documents/:docId/reindex", h.reindexDoc)
	kb.POST("/:kbId/documents/:docId/replace", h.replaceDoc)
	kb.GET("/:kbId/documents/:docId/chunks", h.listChunks)
	kb.GET("/:kbId/chunks/:chunkId", h.getChunk)
	kb.POST("/:kbId/chunks/preview", h.previewChunks)
	kb.POST("/:kbId/search", h.searchKB)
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

// kbIDOf 校验路径参数 kbId 的 UUID 形状；不合法直接 404（不打到数据库）。
func kbIDOf(c *gin.Context) (string, bool) {
	id := c.Param("kbId")
	if _, err := uuidParse(id); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return id, true
}

// bindJSON 绑定并校验请求体，失败统一 422（错误说明指明字段）。
func bindJSON(c *gin.Context, req any) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		resp.AbortErr(c, errInvalidKB.WithUserMsg(validatex.BindMessage(req, err)).WithDetail("请求体解析失败"))
		return false
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidKB.WithUserMsg(validatex.BindMessage(req, err)).WithDetail(err.Error()))
		return false
	}
	return true
}

// ---- 知识库 ----

// listKBs GET /knowledge-bases?scope=&q=&page=&page_size=
func (h *Handler) listKBs(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	scope := c.DefaultQuery("scope", ScopeAll)
	list, total, err := h.svc.ListKBs(c.Request.Context(), userID, scope, c.Query("q"), pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// createKB POST /knowledge-bases → 201
func (h *Handler) createKB(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req KnowledgeBaseCreateRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.CreateKB(c.Request.Context(), userID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// getKB GET /knowledge-bases/:kbId
func (h *Handler) getKB(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.GetKB(c.Request.Context(), userID, kbID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// updateKB PATCH /knowledge-bases/:kbId
func (h *Handler) updateKB(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	var req KnowledgeBaseUpdateRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.UpdateKB(c.Request.Context(), userID, kbID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// deleteKB DELETE /knowledge-bases/:kbId?cascade= → 204
func (h *Handler) deleteKB(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	cascade := c.Query("cascade") == "true"
	if err := h.svc.DeleteKB(c.Request.Context(), userID, kbID, cascade); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// reindexKB POST /knowledge-bases/:kbId/reindex → 202 {queued}
func (h *Handler) reindexKB(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	queued, err := h.svc.ReindexKB(c.Request.Context(), userID, kbID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	accepted(c, gin.H{"queued": queued})
}

// ---- 文档 ----

// createDoc POST /knowledge-bases/:kbId/documents → 202（pending 文档）
func (h *Handler) createDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	var req CreateDocumentRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.CreateDocumentFromFile(c.Request.Context(), userID, kbID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	accepted(c, dto)
}

// createDocFromURL POST /knowledge-bases/:kbId/documents/from-url → 202
func (h *Handler) createDocFromURL(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	var req CreateDocumentFromURLRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.CreateDocumentFromURL(c.Request.Context(), userID, kbID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	accepted(c, dto)
}

// listDocs GET /knowledge-bases/:kbId/documents?status=&q=&page=&page_size=
func (h *Handler) listDocs(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	list, total, err := h.svc.ListDocuments(c.Request.Context(), userID, kbID, c.Query("status"), c.Query("q"), pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// getDoc GET /knowledge-bases/:kbId/documents/:docId
func (h *Handler) getDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	dto, err := h.svc.GetDocument(c.Request.Context(), userID, kbID, docID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// updateDoc PATCH /knowledge-bases/:kbId/documents/:docId
func (h *Handler) updateDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	var req UpdateDocumentRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.UpdateDocument(c.Request.Context(), userID, kbID, docID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// deleteDoc DELETE /knowledge-bases/:kbId/documents/:docId → 204
func (h *Handler) deleteDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	if err := h.svc.DeleteDocument(c.Request.Context(), userID, kbID, docID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// retryDoc POST /knowledge-bases/:kbId/documents/:docId/retry → 202
func (h *Handler) retryDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	dto, err := h.svc.RetryDocument(c.Request.Context(), userID, kbID, docID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	accepted(c, dto)
}

// reindexDoc POST /knowledge-bases/:kbId/documents/:docId/reindex → 202
func (h *Handler) reindexDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	dto, err := h.svc.ReindexDocument(c.Request.Context(), userID, kbID, docID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	accepted(c, dto)
}

// replaceDoc POST /knowledge-bases/:kbId/documents/:docId/replace → 202
func (h *Handler) replaceDoc(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	var req ReplaceDocumentRequest
	if !bindJSON(c, &req) {
		return
	}
	dto, err := h.svc.ReplaceDocument(c.Request.Context(), userID, kbID, docID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	accepted(c, dto)
}

// ---- 分块与检索 ----

// listChunks GET /knowledge-bases/:kbId/documents/:docId/chunks?page=&page_size=
func (h *Handler) listChunks(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	docID, ok := pathID(c, "docId")
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	list, total, err := h.svc.ListChunks(c.Request.Context(), userID, kbID, docID, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// getChunk GET /knowledge-bases/:kbId/chunks/:chunkId
func (h *Handler) getChunk(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	chunkID, ok := pathID(c, "chunkId")
	if !ok {
		return
	}
	dto, err := h.svc.GetChunkDetail(c.Request.Context(), userID, kbID, chunkID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// previewChunks POST /knowledge-bases/:kbId/chunks/preview → 200 {chunks}
func (h *Handler) previewChunks(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	var req PreviewChunksRequest
	if !bindJSON(c, &req) {
		return
	}
	chunks, err := h.svc.PreviewChunks(c.Request.Context(), userID, kbID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, gin.H{"chunks": chunks})
}

// searchKB POST /knowledge-bases/:kbId/search → 200 {hits}
func (h *Handler) searchKB(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	kbID, ok := kbIDOf(c)
	if !ok {
		return
	}
	var req SearchRequest
	if !bindJSON(c, &req) {
		return
	}
	// 走检索测试专用入口：库不可访问按 404 返回、top_k 严格截回（契约口径），
	// 与对话侧「跳过不可访问的库、超量候选」的宽松语义不同
	hits, err := h.svc.SearchTest(c.Request.Context(), userID, kbID, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, gin.H{"hits": hits})
}

// ---- 小工具 ----

// pathID 校验路径参数的 UUID 形状；不合法直接 404。
func pathID(c *gin.Context, name string) (string, bool) {
	id := c.Param(name)
	if _, err := uuidParse(id); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return id, true
}

// accepted 统一的 202 受理响应。
func accepted(c *gin.Context, data any) {
	c.JSON(http.StatusAccepted, resp.EnvelopeOf(errs.CodeOK, "ok", data))
}
