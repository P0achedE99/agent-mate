package httpx

import (
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// drain.go：早退响应前的请求体吸收。客户端按「写完请求头 → 再写请求体」
// 的时序发请求时，服务端在读到请求体之前就回错误（401/429/413 等）并
// 关闭连接，还在发送途中的请求体会把这次关闭变成 TCP RST，客户端因此
// 丢掉已经写出的响应（实测 Windows 上 10/10 复现；GET 与正常发完请求体
// 的客户端基本不受影响）。写早退响应之前把未读请求体先读掉即可避免；
// 字节数与读取截止双上限保证这不是无界缓冲，multipart 大上传不会被整读。

const (
	// MaxDrainBytes 吸收请求体的字节数上限。取 256 KiB：覆盖 API 场景里
	// 绝大多数 JSON 请求体（整体上限 1 MB），超过立即停止读取照常响应。
	MaxDrainBytes = 256 << 10
	// DrainWindow 吸收请求体的读取截止（从调用时刻起算）。客户端停在
	// 「已声明 Content-Length 但迟迟不发字节」时，最多等这么久。
	DrainWindow = 2 * time.Second
)

// DiscardRequestBody 在写早退响应之前读取并丢弃尚未被处理器消费的请求体：
// 至多 MaxDrainBytes、截止 DrainWindow，返回丢弃的字节数（测试与观测用）。
// 请求体已被处理器读完（正常绑定路径）时读取立即返回 EOF，无副作用。
// 截止设置不了（HTTP/2 等不支持按请求设读截止的场景）就整体不吸收、维持
// 既有行为：宁可少修，也不引入无界阻塞的读取。
//
// 截止设置后不清除：net/http 服务器在读取下一个请求前总会重设读截止
// （conn.readRequest 开头的 SetReadDeadline），残留值不会影响 keep-alive
// 的复用；反倒是清成零时间会顺带解除服务器对本请求后续读取（含处理器
// 返回后服务器自身的收尾吸收）的 ReadTimeout 约束。
func DiscardRequestBody(w http.ResponseWriter, r *http.Request) int64 {
	if r == nil || r.Body == nil {
		return 0
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return 0
	}
	if r.ContentLength == 0 {
		return 0 // 无请求体，无需吸收
	}
	// Expect: 100-continue 的请求不能吸收：expectContinueReader 在第一次
	// 读体时会先向连接写出「HTTP/1.1 100 Continue」，客户端本来在收到最终
	// 响应前不发请求体（curl 对大于 1 KiB 的体、.NET HttpClient 默认开启），
	// 被服务端主动要求上传后读到上限再关连接，客户端只会看到连接重置。
	// 不读即可：net/http 在写响应头时发现「要了 100 但从未读体」会置
	// closeAfterReply（server.go 的 writeHeader），最终响应完整送达、连接
	// 关闭，全程不出现 100。
	if strings.Contains(strings.ToLower(r.Header.Get("Expect")), "100-continue") {
		return 0
	}
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(DrainWindow)); err != nil {
		return 0
	}
	n, _ := io.CopyN(io.Discard, r.Body, MaxDrainBytes)
	return n
}

// ctxKeyDrainDone 是 gin.Context 里「本请求已吸收过请求体」的标记键。
const ctxKeyDrainDone = "httpx.body_drained"

// BodyDrained 查询本请求是否已做过请求体吸收。
func BodyDrained(c *gin.Context) bool {
	if c == nil {
		return false
	}
	done, _ := c.Get(ctxKeyDrainDone)
	v, _ := done.(bool)
	return v
}

// MarkBodyDrained 给本请求打「已吸收」标记。
func MarkBodyDrained(c *gin.Context) { c.Set(ctxKeyDrainDone, true) }

// DrainRequestBodyOnce 是按请求幂等的吸收入口：同一请求只吸收一次。生产
// 链路里 resp.Fail 与 DrainAfterResponse 会对同一请求各调用一次，每次吸收
// 都把读截止重设为 now+DrainWindow——不幂等时卡住的客户端要等两个窗口、
// 上限内的请求体被读两遍。先到的一方吸收并打标记，后到的一方见标记跳过。
func DrainRequestBodyOnce(c *gin.Context) int64 {
	if c == nil || BodyDrained(c) {
		return 0
	}
	n := DiscardRequestBody(c.Writer, c.Request)
	MarkBodyDrained(c)
	return n
}

// DrainAfterResponse 是装配层可选的兜底中间件：整个处理器链返回后吸收
// 残留的未读请求体。覆盖不经 resp 的早退路径（gin 默认的 404 / 405 文本
// 响应、CORS 中间件的 OPTIONS 204 等）；正常消费过请求体的路径读取立即
// EOF，无副作用。装配建议：engine.Use(httpx.DrainAfterResponse())，挂在
// 中间件链任意位置均可（它只在 c.Next 之后做事）。与 resp.Fail 吸收同一路径
// （DrainRequestBodyOnce），同一请求不会被吸收两次。
func DrainAfterResponse() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		DrainRequestBodyOnce(c)
	}
}
