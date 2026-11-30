package chat

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/sse"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// syncPingInterval 是同步通道的心跳间隔（任务简报 H 节：每 25 秒一次）。
const syncPingInterval = 25 * time.Second

// Handler 是会话与消息的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层组装（registry 传
// authmw.NewDBVerifier(c.JWT, c.DB)）。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{svc: svc, verifier: verifier, log: logger.With().Str("module", "chat").Logger()}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/conversations", h.createConversation)
	g.GET("/conversations", h.listConversations)
	g.GET("/conversations/main", h.getMainConversation)
	g.POST("/conversations/batch-delete", h.batchDeleteConversations)
	g.GET("/conversations/:conversationId", h.getConversation)
	g.PATCH("/conversations/:conversationId", h.updateConversation)
	g.DELETE("/conversations/:conversationId", h.deleteConversation)
	g.GET("/conversations/:conversationId/messages", h.listMessages)
	g.GET("/conversations/:conversationId/export", h.exportConversation)
	g.POST("/conversations/:conversationId/messages", h.sendMessage)
	g.POST("/conversations/:conversationId/stop", h.stopGeneration)
	g.POST("/conversations/:conversationId/tool-calls/:callId/confirm", h.confirmToolCall)
	g.POST("/conversations/:conversationId/messages/:messageId/regenerate", h.regenerateMessage)
	g.GET("/conversations/:conversationId/messages/:messageId/stream", h.streamMessage)
	g.GET("/conversations/:conversationId/messages/:messageId/trace", h.messageTrace)
	g.DELETE("/messages/:messageId", h.deleteMessage)
	g.PUT("/messages/:messageId/feedback", h.rateMessage)
	g.GET("/folders", h.listFolders)
	g.POST("/folders", h.createFolder)
	g.PATCH("/folders/:folderId", h.updateFolder)
	g.DELETE("/folders/:folderId", h.deleteFolder)
	g.GET("/events", h.subscribeEvents)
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

// requireStreamAccept 校验流式接口的 Accept 头（契约：必须 text/event-stream，
// 否则 400）。
func requireStreamAccept(c *gin.Context) bool {
	accept := c.GetHeader("Accept")
	if !strings.Contains(accept, "text/event-stream") {
		resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("请求头 Accept 必须为 text/event-stream"))
		return false
	}
	return true
}

// sseSink 把 sse.Writer 适配成 service 层的 Sink。
type sseSink struct{ w *sse.Writer }

func (s sseSink) Event(id uint64, name string, data any) error {
	return s.w.EventWithID(id, name, data)
}

func (s sseSink) ClientGone() <-chan struct{} { return s.w.ClientGone() }

// openStream 设置 SSE 响应头并立即推出（gin 把头延迟到首帧才写，
// SSE 客户端需要先收到 200 与 Content-Type 才认为流已建立）。
func openStream(c *gin.Context) sseSink {
	w := sse.New(c)
	c.Writer.WriteHeaderNow()
	c.Writer.Flush()
	return sseSink{w: w}
}

// ---- 会话 ----

type conversationCreateIn struct {
	AgentID string `json:"agent_id" binding:"required,uuid"`
	Title   string `json:"title" binding:"omitempty,max=100"`
	// MemoryEnabled 原样保留：可选布尔，缺省为真
	MemoryEnabled *bool `json:"memory_enabled"`
	// Variables 原样保留请求体里的值：值类型不对（数组、嵌套对象等）时由
	// parseVariablesField 给出明确的 422 说明，而不是笼统的解析失败。
	Variables json.RawMessage `json:"variables"`
}

// createConversation POST /conversations → 201
func (h *Handler) createConversation(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req conversationCreateIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidConversation.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	variables, err := parseVariablesField(req.Variables)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), userID, CreateRequest{
		AgentID:       req.AgentID,
		Title:         req.Title,
		Variables:     variables,
		MemoryEnabled: req.MemoryEnabled,
	})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// listConversations GET /conversations
func (h *Handler) listConversations(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	q := ListQuery{Page: pp.Page, PageSize: pp.PageSize, Search: c.Query("search")}
	if raw := c.Query("pinned"); raw != "" {
		v, perr := strconv.ParseBool(raw)
		if perr != nil {
			resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("pinned 必须是布尔值"))
			return
		}
		q.Pinned = v
	}
	if raw := c.Query("archived"); raw != "" {
		v, perr := strconv.ParseBool(raw)
		if perr != nil {
			resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("archived 必须是布尔值"))
			return
		}
		q.Archived = v
	}
	if raw := c.Query("folder_id"); raw != "" {
		if !validUUID(raw) {
			resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("folder_id 必须是合法的文件夹 ID"))
			return
		}
		q.FolderID = raw
	}
	list, total, err := h.svc.List(c.Request.Context(), userID, q)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OKPage(c, resp.Page{List: list, Total: total, Page: pp.Page, PageSize: pp.PageSize})
}

// getMainConversation GET /conversations/main：取或建主对话，始终 200。
func (h *Handler) getMainConversation(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.MainConversation(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// getConversation GET /conversations/:conversationId
func (h *Handler) getConversation(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.Get(c.Request.Context(), userID, c.Param("conversationId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

type conversationUpdateIn struct {
	Title    *string `json:"title" binding:"omitempty,min=1,max=100"`
	Pinned   *bool   `json:"pinned"`
	Archived *bool   `json:"archived"`
	AgentID  *string `json:"agent_id" binding:"omitempty,uuid"`
	// FolderID 与 Variables 用 json.RawMessage 原样保留请求体里的值。标准库
	// json 对「字段缺失」与「值为 null」都会把指针置 nil，指针（含二重指针）
	// 区分不出来；RawMessage 能拿到字面量 "null" 与 "{}"，三态换算分别见
	// parseFolderIDField 与 parseVariablesPatch。
	FolderID      json.RawMessage `json:"folder_id"`
	Variables     json.RawMessage `json:"variables"`
	MemoryEnabled *bool           `json:"memory_enabled"`
}

// parseFolderIDField 把 folder_id 的原始 JSON 换算成 service 的三态入参：
// 字段缺失 → nil（不改）；显式 null → 指向 nil 的二重指针（移出文件夹）；
// 其余 → 指向值的二重指针（移入，uuid 与归属校验在 service 层，非法按 404）。
// 值不是字符串或 null 时按参数不合法处理。
func parseFolderIDField(raw json.RawMessage) (**string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if string(raw) == "null" {
		var p *string
		return &p, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, errInvalidConversation.WithDetail("folder_id 必须是文件夹 ID 字符串或 null")
	}
	ps := &s
	return &ps, nil
}

// parseVariablesPatch 把 variables 的原始 JSON 换算成 service 的三态入参：
// 字段缺失或显式 null → nil（不修改，保留原值）；对象（含空对象）→ 指向映射
// 的指针（整体替换）。值不是字符串或 null 时按参数不合法处理。
func parseVariablesPatch(raw json.RawMessage) (*map[string]string, error) {
	m, err := parseVariablesField(raw)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, nil
	}
	return &m, nil
}

// parseVariablesField 把请求体里的 variables 原始 JSON 换算成变量映射：
// 字段缺失或显式 null → nil, nil；对象 → 映射（可为空对象）；其他类型 → 422。
func parseVariablesField(raw json.RawMessage) (map[string]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errInvalidConversation.WithDetail(
			"variables 必须是「变量名到字符串值」的对象，值不超过 500 个字符")
	}
	if m == nil {
		m = map[string]string{}
	}
	return m, nil
}

// updateConversation PATCH /conversations/:conversationId
func (h *Handler) updateConversation(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req conversationUpdateIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidConversation.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, err)
		return
	}
	folderID, err := parseFolderIDField(req.FolderID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	variables, err := parseVariablesPatch(req.Variables)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), userID, c.Param("conversationId"), UpdateRequest{
		Title:         req.Title,
		Pinned:        req.Pinned,
		Archived:      req.Archived,
		AgentID:       req.AgentID,
		FolderID:      folderID,
		Variables:     variables,
		MemoryEnabled: req.MemoryEnabled,
	})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// deleteConversation DELETE /conversations/:conversationId
func (h *Handler) deleteConversation(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), userID, c.Param("conversationId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// ---- 消息 ----

// listMessages GET /conversations/:conversationId/messages（游标分页）
func (h *Handler) listMessages(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	limit := 20
	if raw := c.Query("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("limit 必须是 1 到 100 的整数"))
			return
		}
		limit = v
	}
	page, err := h.svc.ListMessages(c.Request.Context(), userID, c.Param("conversationId"), c.Query("before_id"), limit)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, page)
}

type sendMessageIn struct {
	Content         string   `json:"content" binding:"max=32000"`
	AttachmentIDs   []string `json:"attachment_ids" binding:"omitempty,max=9,dive,uuid"`
	ParentMessageID string   `json:"parent_message_id" binding:"omitempty,uuid"`
	EditOf          string   `json:"edit_of" binding:"omitempty,uuid"`
}

// sendMessage POST /conversations/:conversationId/messages（流式）
func (h *Handler) sendMessage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if !requireStreamAccept(c) {
		return
	}
	lastEventID := c.GetHeader("Last-Event-ID")
	var req sendMessageIn
	if err := c.ShouldBindJSON(&req); err != nil && !(errors.Is(err, io.EOF) && lastEventID != "") {
		// 续传时请求体可省略；首次发送必须带请求体
		resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	in := SendInput{
		Content:         req.Content,
		AttachmentIDs:   req.AttachmentIDs,
		ParentMessageID: req.ParentMessageID,
		EditOf:          req.EditOf,
	}
	start := func() (Sink, error) { return openStream(c), nil }
	if err := h.svc.SendMessage(c.Request.Context(), userID, c.Param("conversationId"), in, lastEventID, start); err != nil {
		// 开流前的校验错误按普通 JSON 错误返回
		resp.AbortErr(c, err)
		return
	}
}

// messageTrace GET /conversations/:conversationId/messages/:messageId/trace
// （调试模式）：读一条助手消息的运行轨迹。消息不存在/不属于本人、没有轨迹、
// 当前调试模式关闭三种情况同口径 404（区分逻辑在 service 层）。
func (h *Handler) messageTrace(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	dto, err := h.svc.GetMessageTrace(c.Request.Context(), userID,
		c.Param("conversationId"), c.Param("messageId"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// streamMessage GET /conversations/:conversationId/messages/:messageId/stream（E7）
// 接入一条助手消息的事件流：生成进行中从头补发并尾随到终止事件；
// 已结束且流过期时只发一个终止事件。只读，不占用生成锁。
func (h *Handler) streamMessage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if !requireStreamAccept(c) {
		return
	}
	lastEventID := c.GetHeader("Last-Event-ID")
	start := func() (Sink, error) { return openStream(c), nil }
	if err := h.svc.StreamMessage(c.Request.Context(), userID, c.Param("conversationId"), c.Param("messageId"), lastEventID, start); err != nil {
		resp.AbortErr(c, err)
		return
	}
}

// stopGeneration POST /conversations/:conversationId/stop
func (h *Handler) stopGeneration(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req struct {
		MessageID string `json:"message_id" binding:"omitempty,uuid"`
	}
	// 契约规定体可省略
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := h.svc.StopGeneration(c.Request.Context(), userID, c.Param("conversationId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// ---- 敏感操作确认（F8） ----

// toolCallConfirmIn 对应契约 ToolCallConfirmRequest：approve 是必填布尔。
// 用指针区分「缺失」与「false」。
type toolCallConfirmIn struct {
	Approve *bool `json:"approve"`
}

// confirmToolCall POST /conversations/:conversationId/tool-calls/:callId/confirm
// 回答 confirm.required 发出的敏感操作确认；成功 204，后续进展看事件流。
func (h *Handler) confirmToolCall(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req toolCallConfirmIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errConfirmBody.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if req.Approve == nil {
		resp.AbortErr(c, errConfirmBody)
		return
	}
	if err := h.svc.ConfirmToolCall(c.Request.Context(), userID,
		c.Param("conversationId"), c.Param("callId"), *req.Approve); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// regenerateMessage POST /conversations/:conversationId/messages/:messageId/regenerate（流式）
func (h *Handler) regenerateMessage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if !requireStreamAccept(c) {
		return
	}
	lastEventID := c.GetHeader("Last-Event-ID")
	start := func() (Sink, error) { return openStream(c), nil }
	if err := h.svc.Regenerate(c.Request.Context(), userID, c.Param("conversationId"), c.Param("messageId"), lastEventID, start); err != nil {
		resp.AbortErr(c, err)
		return
	}
}

type feedbackIn struct {
	Rating string `json:"rating" binding:"required"`
}

// rateMessage PUT /messages/:messageId/feedback
func (h *Handler) rateMessage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req feedbackIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidFeedback.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := h.svc.RateMessage(c.Request.Context(), userID, c.Param("messageId"), req.Rating); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// ---- E1：删除消息 ----

// deleteMessage DELETE /messages/:messageId：删除该消息及其全部后代与反馈。
func (h *Handler) deleteMessage(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.DeleteMessage(c.Request.Context(), userID, c.Param("messageId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// ---- E2：批量删除会话 ----

type batchDeleteIn struct {
	IDs []string `json:"ids" binding:"required,min=1,max=50,dive,uuid"`
}

// batchDeleteConversations POST /conversations/batch-delete
func (h *Handler) batchDeleteConversations(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req batchDeleteIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidConversation.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	out, err := h.svc.BatchDelete(c.Request.Context(), userID, BatchDeleteInput{IDs: req.IDs})
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, out)
}

// ---- E3：文件夹 ----

type folderSaveIn struct {
	Name string `json:"name" binding:"required,max=50"`
}

// listFolders GET /folders：全量列表（不分页）。
func (h *Handler) listFolders(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	list, err := h.svc.ListFolders(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, FolderListDTO{List: list})
}

// createFolder POST /folders → 201
func (h *Handler) createFolder(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req folderSaveIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidFolder.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	dto, err := h.svc.CreateFolder(c.Request.Context(), userID, req.Name)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", dto))
}

// updateFolder PATCH /folders/:folderId
func (h *Handler) updateFolder(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req folderSaveIn
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidFolder.WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	dto, err := h.svc.RenameFolder(c.Request.Context(), userID, c.Param("folderId"), req.Name)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, dto)
}

// deleteFolder DELETE /folders/:folderId
func (h *Handler) deleteFolder(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.DeleteFolder(c.Request.Context(), userID, c.Param("folderId")); err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, nil)
}

// ---- 同步通道 ----

// syncVerifyInterval 是同步通道重验登录态的间隔：设备被远程下线或访问
// 令牌过期后，长连接不能继续收该用户的新消息正文。
const syncVerifyInterval = time.Minute

// bearerToken 从请求头取出访问令牌原文（重验用）。
func bearerToken(c *gin.Context) string {
	auth := c.GetHeader("Authorization")
	return strings.TrimPrefix(auth, "Bearer ")
}

// subscribeEvents GET /events（流式）：按用户订阅，支持 Last-Event-ID 补发。
// 补发与实时可能重叠，按事件 ID 水位去重；连接存续期间周期性重新校验
// 令牌与设备，失效即关闭。
func (h *Handler) subscribeEvents(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if !requireStreamAccept(c) {
		return
	}
	token := bearerToken(c)
	var lastID uint64
	if raw := c.GetHeader("Last-Event-ID"); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			resp.AbortErr(c, errs.ErrInvalidParams.WithDetail("Last-Event-ID 必须是事件序号"))
			return
		}
		lastID = v
	}
	sub, err := h.svc.Events().Subscribe(c.Request.Context(), userID, c.GetHeader("Last-Event-ID"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	defer sub.Close()
	w := openStream(c)
	ping := time.NewTicker(syncPingInterval)
	defer ping.Stop()
	verify := time.NewTicker(syncVerifyInterval)
	defer verify.Stop()
	for {
		select {
		case f, ok := <-sub.C:
			if !ok {
				return
			}
			if f.ID <= lastID {
				continue // 补发与实时重叠：按水位去重
			}
			lastID = f.ID
			if err := w.Event(f.ID, f.Type, f.Data); err != nil {
				return // 客户端断开
			}
		case <-ping.C:
			// 同步通道的心跳按连接本地发（不占用户事件流的保留条数）
			if err := w.w.Event("ping", struct{}{}); err != nil {
				return
			}
		case <-verify.C:
			if _, err := h.verifier.VerifyAccess(c.Request.Context(), token); err != nil {
				return // 令牌过期或设备已被下线：关闭同步通道
			}
		case <-c.Request.Context().Done():
			return
		}
	}
}
