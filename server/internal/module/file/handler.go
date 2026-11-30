package file

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/httpx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// uploadBodyLimit 上传请求体的进程内上限：比各用途里最大的文档 50MB 略大
// （multipart 字段与边界开销），与 nginx `location = /api/v1/files` 的 64m
// 对齐。绕过 nginx 直打后端时也有兜底，不让 multipart 解析无限吃内存。
const uploadBodyLimit int64 = 64 << 20

// Handler 文件模块的 HTTP 层：只做协议转换，业务在 service。
type Handler struct {
	svc  Service
	auth gin.HandlerFunc
	// log 供内容流中断时记一条日志（排除客户端主动断开）。
	log zerolog.Logger
}

// NewHandler 构造处理器。verifier 是访问令牌校验器（装配时给
// authmw.NewDBVerifier 或认证模块的实现），保护本模块全部路由；
// log 是模块日志（装配层传入）。
func NewHandler(svc Service, verifier authmw.TokenVerifier, log zerolog.Logger) *Handler {
	return &Handler{svc: svc, auth: authmw.Require(verifier), log: log}
}

// Mount 把文件路由挂到 /api/v1 下（契约：/api/v1/files 四个操作）。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", h.auth)
	g.POST("/files", h.upload)
	g.POST("/files/:fileId/url", h.accessURL)
	g.GET("/files/:fileId/content", h.content)
	g.DELETE("/files/:fileId", h.remove)
	return nil
}

// upload 处理 POST /files（multipart/form-data，字段 file 与 purpose）。
// 成功按契约返回 201 与文件元数据。
func (h *Handler) upload(c *gin.Context) {
	idy, ok := authmw.IdentityOf(c)
	if !ok {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return
	}
	// 全局 ReadTimeout（60s）从请求开始计到请求体读完：64 MiB 上传在慢速
	// 链路上传不完，直连或 chunked 上传又没有网关的整包缓冲兜底，这里把
	// 读截止单独放宽（与网关上传路由的 600s 同量级）；失败记日志不中断
	if err := httpx.ExtendReadDeadline(c.Writer, httpx.UploadReadWindow); err != nil {
		h.log.Warn().Err(err).Msg("放宽上传读截止失败，退回全局 ReadTimeout")
	}
	// 进程内请求体上限（MaxBytesReader）：超限后 multipart 解析会以
	// *http.MaxBytesError 失败，这里翻译成大小超限的业务错误
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, uploadBodyLimit)
	fh, err := c.FormFile("file")
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			resp.AbortErr(c, ErrFileTooLarge.WithUserMsg(
				fmt.Sprintf("上传内容超过 %d MB 上限", uploadBodyLimit>>20)))
			return
		}
		resp.AbortErr(c, ErrInvalidRequest.
			WithUserMsg("请求缺少 file 字段，或报文不是合法的 multipart 表单").
			WithDetail("解析 multipart 失败: "+err.Error()))
		return
	}
	info, err := h.svc.Upload(c.Request.Context(), idy.UserID, c.PostForm("purpose"), fh.Filename, fh)
	if err != nil {
		resp.Fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp.EnvelopeOf(errs.CodeOK, "ok", info))
}

// accessURL 处理 POST /files/{fileId}/url。请求体可省略；
// expires_in 给出时必须落在契约范围 [60, 86400] 秒内。
func (h *Handler) accessURL(c *gin.Context) {
	idy, ok := authmw.IdentityOf(c)
	if !ok {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return
	}
	var req accessURLRequest
	// 契约允许不带请求体；分块传输时 ContentLength 是 -1，只能靠读到 EOF
	// 判空，EOF 按未提供处理
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			resp.AbortErr(c, ErrInvalidRequest.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体不是合法 JSON"))
			return
		}
	}
	if req.ExpiresIn != 0 && (req.ExpiresIn < 60 || req.ExpiresIn > 86400) {
		resp.AbortErr(c, ErrInvalidExpiresIn)
		return
	}
	fileID, ok := fileIDOf(c)
	if !ok {
		return
	}
	ttl := time.Duration(req.ExpiresIn) * time.Second
	info, err := h.svc.Presign(c.Request.Context(), idy.UserID, fileID, ttl)
	if err != nil {
		resp.Fail(c, err)
		return
	}
	resp.OK(c, info)
}

// fileIDOf 取路径参数并先验格式：不是合法 UUID 直接 404，不打到数据库。
func fileIDOf(c *gin.Context) (string, bool) {
	id := c.Param("fileId")
	if _, err := uuid.Parse(id); err != nil {
		resp.AbortErr(c, errs.ErrNotFound)
		return "", false
	}
	return id, true
}

// content 处理 GET /files/{fileId}/content（契约 getFileContent）：带鉴权
// 流式返回文件本体。查询参数 disposition（inline 缺省 | attachment）控制
// Content-Disposition；文档等非内联用途与预签名地址同口径，一律按
// attachment + octet-stream 下发（杜绝用户上传的 HTML 在站点同源内联执行）。
func (h *Handler) content(c *gin.Context) {
	idy, ok := authmw.IdentityOf(c)
	if !ok {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return
	}
	fileID, ok := fileIDOf(c)
	if !ok {
		return
	}
	disposition := c.Query("disposition")
	if disposition == "" {
		disposition = "inline"
	}
	if disposition != "inline" && disposition != "attachment" {
		resp.AbortErr(c, ErrInvalidRequest.WithUserMsg(
			"查询参数 disposition 取值不合法，应为 inline 或 attachment"))
		return
	}
	fc, err := h.svc.OpenContent(c.Request.Context(), idy.UserID, fileID)
	if err != nil {
		resp.Fail(c, err)
		return
	}
	defer fc.Body.Close()
	// 非内联用途（文档等）强制下载与 octet-stream（与 Presign 的响应头覆盖
	// 参数同一安全口径：用户上传的 HTML/SVG 不能在站点同源内联执行）；
	// 内联用途按文件的 MIME 与请求的处置方式输出。用途不认识时按强制下载
	// 兜底（与 Presign 的历史脏数据口径一致）
	rule, ok := purposeRuleFor(fc.Purpose)
	contentType := fc.MimeType
	kind := disposition
	if !ok || !rule.inline {
		contentType = octetStream
		kind = "attachment"
	}
	name := sanitizeFileName(fc.FileName)
	c.Header("Content-Type", contentType)
	c.Header("Content-Length", strconv.FormatInt(fc.SizeBytes, 10))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", contentDisposition(kind, name))
	c.Status(http.StatusOK)
	// 流式拷贝：客户端主动断开（取消 / 刷新页面）是正常态，不刷日志；
	// 其余中断（对象存储异常等）记一条警告，响应头已发出，无法再改写状态码
	if _, err := io.Copy(c.Writer, fc.Body); err != nil && c.Request.Context().Err() == nil {
		h.log.Warn().Err(err).Str("file_id", fileID).Msg("文件内容流中断")
	}
}

// contentDisposition 构造 Content-Disposition 头：filename 兜底名只保留
// 可打印 ASCII（引号与反斜杠换成下划线，保证引号内永远安全），filename*
// 按 RFC 5987 编码保留原名（中文等非 ASCII 也能在支持的客户端还原）。
func contentDisposition(kind, name string) string {
	var b strings.Builder
	ascii := strings.Map(func(r rune) rune {
		if r > 0x20 && r < 0x7f && r != '"' && r != '\\' {
			return r
		}
		if r == '"' || r == '\\' {
			return '_'
		}
		return -1
	}, name)
	if ascii == "" {
		ascii = "file"
	}
	b.WriteString(kind)
	b.WriteString(`; filename="`)
	b.WriteString(ascii)
	b.WriteString(`"; filename*=UTF-8''`)
	b.WriteString(filenameStarValue(name))
	return b.String()
}

// remove 处理 DELETE /files/{fileId}，成功返回契约 EmptyResponse。
// 文件被引用时 409 的 data（reasons）由统一错误包按 errs 携带的数据输出。
func (h *Handler) remove(c *gin.Context) {
	idy, ok := authmw.IdentityOf(c)
	if !ok {
		resp.AbortErr(c, errs.ErrUnauthorized)
		return
	}
	fileID, ok := fileIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), idy.UserID, fileID); err != nil {
		resp.Fail(c, err)
		return
	}
	resp.OK(c, nil)
}
