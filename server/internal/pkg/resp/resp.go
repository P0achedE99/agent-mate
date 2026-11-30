// Package resp 定义统一响应结构 {code, message, data}，code 为 0 表示成功。
package resp

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/httpx"
)

// 全局默认 logger，由 app 装配时注入；未注入前不输出。
var log = zerolog.Nop()

// SetLogger 由装配层注入默认 logger，用于记录归一为内部错误的原始细节。
func SetLogger(l zerolog.Logger) { log = l }

// Envelope 统一响应壳。data 恒输出：契约规定成功响应必有 data 字段，
// 无数据时为 null，所以不加 omitempty（错误响应同理）。
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

// Page 统一分页结构。
type Page struct {
	List     any   `json:"list"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// OK 成功响应。data 为 nil 时序列化为 "data": null，字段恒存在。
func OK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, Envelope{Code: errs.CodeOK, Message: "ok", Data: data})
}

// OKPage 成功响应 + 分页数据。
func OKPage(c *gin.Context, page Page) {
	OK(c, page)
}

// Fail 把任意 error 转成统一错误响应。业务错误透传码与用户信息；
// 错误携带的附加数据（如 409 的引用计数，经 errs.NewConflict / WithData
// 附上）放进 data，无数据时 data 为 null。
// 未知错误按内部错误处理，细节只进日志（Err 与 detail：用户看到的只有
// 中文说明，根因——如底层 SQL 错误——经 Detail() 留在服务端日志里）。
func Fail(c *gin.Context, err error) {
	be := errs.From(err)
	if be.Code == errs.CodeInternal {
		entry := log.Error().Err(err).Str("request_id", c.GetString("request_id")).
			Str("path", c.Request.URL.Path)
		if d := be.Detail(); d != "" {
			entry = entry.Str("detail", d)
		}
		entry.Msg("请求处理失败")
	}
	// 早退写响应之前先吸收客户端仍在发送、尚未被读取的请求体（有界 +
	// 短截止，见 httpx.DiscardRequestBody）：不读就关闭连接，晚到的请求体
	// 会把这次关闭变成 RST，客户端会丢掉已写出的 401/429/413 响应。
	// 处理器已消费过请求体时这里立即 EOF，无副作用。幂等入口（见
	// DrainRequestBodyOnce）：装配层还挂了 DrainAfterResponse 兜底中间件，
	// 这里吸收过后打上标记，中间件不再重复吸收（每次吸收都会把读截止重设
	// 成新的窗口，重复吸收让卡住的客户端多等一个窗口）。
	httpx.DrainRequestBodyOnce(c)
	c.AbortWithStatusJSON(be.HTTP, Envelope{Code: be.Code, Message: be.UserMsg, Data: be.Payload()})
}

// AbortErr 写错误响应并中止后续 handler。
func AbortErr(c *gin.Context, err error) {
	Fail(c, err)
}

// EnvelopeOf 便于测试与调用方复用的构造函数。
func EnvelopeOf(code int, message string, data any) Envelope {
	return Envelope{Code: code, Message: message, Data: data}
}

// ErrNotEnvelope 供测试断言用。
var ErrNotEnvelope = errors.New("响应不是 Envelope 结构")
