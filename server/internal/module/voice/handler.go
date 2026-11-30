package voice

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/httpx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// pcmFormatTag 说明 PCM 输出的采样规格：24 kHz、16 位、单声道、小端
// （契约响应头 X-Audio-Format 的取值，见 api/fragments/voice.yaml）。
const pcmFormatTag = "pcm_s16le_24000_mono"

// transcriptionBodyLimit 识别上传的进程内请求体上限：音频本体 8 MiB 加
// multipart 字段与边界的编码余量（同 file 模块做法）。绕过 nginx 直打
// 后端时也有兜底，不让 multipart 解析无限吃内存。
const transcriptionBodyLimit int64 = (8 << 20) + (64 << 10)

// Handler 是语音模块的 HTTP 层：只做路由与协议转换，业务在 Service。
type Handler struct {
	svc      *Service
	verifier authmw.TokenVerifier
	log      zerolog.Logger
}

// NewHandler 构造处理器。verifier 由装配层注入（authmw.NewDBVerifier 或
// 测试假实现），保护本模块全部路由。
func NewHandler(svc *Service, verifier authmw.TokenVerifier, logger zerolog.Logger) *Handler {
	return &Handler{
		svc:      svc,
		verifier: verifier,
		log:      logger.With().Str("module", "voice").Logger(),
	}
}

// Mount 把路由挂到 /api/v1 组下，全部需要登录。
func (h *Handler) Mount(r *gin.RouterGroup) error {
	g := r.Group("", authmw.Require(h.verifier))
	g.POST("/voice/transcriptions", h.transcriptions)
	g.POST("/voice/speech", h.speech)
	g.GET("/voice/voices", h.voices)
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

// transcriptions 处理 POST /voice/transcriptions（multipart/form-data：
// 字段 file 必填、language 可选）。
func (h *Handler) transcriptions(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	// 全局 ReadTimeout（60s）从请求开始计到请求体读完：录音上传在慢速链路
	// 上传不完，直连或 chunked 上传又没有网关的整包缓冲兜底，这里把读截止
	// 单独放宽（与网关上传路由的 600s 同量级）；失败记日志不中断
	if err := httpx.ExtendReadDeadline(c.Writer, httpx.UploadReadWindow); err != nil {
		h.log.Warn().Err(err).Msg("放宽上传读截止失败，退回全局 ReadTimeout")
	}
	// 进程内请求体上限：超限后 multipart 解析以 *http.MaxBytesError 失败，
	// 这里翻译成音频超限的业务错误
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, transcriptionBodyLimit)
	fh, err := c.FormFile("file")
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			resp.AbortErr(c, errAudioTooLarge)
			return
		}
		resp.AbortErr(c, errInvalidAudio.
			WithUserMsg("请求缺少 file 字段，或报文不是合法的 multipart 表单").
			WithDetail("解析 multipart 失败: "+err.Error()))
		return
	}
	// multipart 的文件可能落请求级临时文件；读完立即删，杜绝堆积
	if c.Request.MultipartForm != nil {
		defer c.Request.MultipartForm.RemoveAll()
	}
	audio, err := readAudio(fh)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	result, err := h.svc.Transcribe(c.Request.Context(), userID, audio, c.PostForm("language"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// readAudio 把上传文件读进受控内存：声明大小先做快速拒绝，实际读取仍带
// 哨兵字节防 ContentLength 缺失时分块传输绕过大小限制。
func readAudio(fh *multipart.FileHeader) ([]byte, error) {
	if fh.Size > maxAudioBytes {
		return nil, errAudioTooLarge
	}
	f, err := fh.Open()
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("打开上传文件失败: " + err.Error())
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxAudioBytes+1))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("读取上传文件失败: " + err.Error())
	}
	if len(data) > maxAudioBytes {
		return nil, errAudioTooLarge
	}
	if len(data) == 0 {
		return nil, errInvalidAudio.WithUserMsg("音频文件 file 内容为空")
	}
	return data, nil
}

// speech 处理 POST /voice/speech：请求体是 JSON，响应体是持续写出的音频流。
func (h *Handler) speech(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req SpeechRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidRequest.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败: "+err.Error()))
		return
	}
	if err := validatex.Struct(req); err != nil {
		resp.AbortErr(c, errInvalidRequest.WithDetail(err.Error()))
		return
	}

	w := c.Writer
	// 流式响应头只在首帧到达时落：出错路径要在未写任何字节前返回统一错误包，
	// 提前设 Content-Type 会把错误响应污染成音频类型（gin 只在缺省时补类型）
	var contentType, audioFormatTag string
	if req.ResolvedFormat() == "pcm" {
		contentType = "audio/pcm"
		audioFormatTag = pcmFormatTag
	} else {
		contentType = "audio/ogg"
	}
	var (
		written  bool
		writeErr error
	)
	onFrame := func(data []byte) error {
		if writeErr != nil {
			return writeErr
		}
		if !written {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "no-store")
			// 禁止 nginx 对这条流做缓冲，否则音频被攒成一整块才下发
			w.Header().Set("X-Accel-Buffering", "no")
			if audioFormatTag != "" {
				w.Header().Set("X-Audio-Format", audioFormatTag)
			}
			written = true
		}
		if _, err := w.Write(data); err != nil {
			writeErr = err
			return err
		}
		w.Flush()
		return nil
	}

	// 请求上下文在客户端断开时被服务器取消，经 Service 传导为上游会话取消
	err := h.svc.Synthesize(c.Request.Context(), userID, req, onFrame)

	// 客户端已不在（写失败或请求已取消）时不再补写任何响应
	if writeErr != nil || c.Request.Context().Err() != nil {
		h.log.Info().Str("user_id", userID).Msg("客户端已断开，语音合成流中止")
		return
	}
	if err != nil {
		if !written {
			resp.AbortErr(c, err)
			return
		}
		// 已经写过音频帧：流中途失败只能断流，客户端按截断处理
		h.log.Warn().Str("user_id", userID).
			Str("detail", errs.From(err).Detail()).Msg("语音合成流中途失败")
	}
}

// voices 处理 GET /voice/voices：返回内置音色清单。
func (h *Handler) voices(c *gin.Context) {
	if _, ok := userIDOf(c); !ok {
		return
	}
	resp.OK(c, VoiceListData{Voices: voiceOptions})
}
