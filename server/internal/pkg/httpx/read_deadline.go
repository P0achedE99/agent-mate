// Package httpx 收录 HTTP 层与具体业务模块无关的小工具。
package httpx

import (
	"net/http"
	"time"
)

// UploadReadWindow 是上传路由单独放宽的读截止窗口（从调用时刻起算）。
// 取 10 分钟：与两套部署的网关对上传路由的 proxy_read_timeout 600s 同量级，
// 64 MiB 的合法最大上传在 1 Mbit/s 的慢上行链路上约需 9 分钟也能传完。
const UploadReadWindow = 10 * time.Minute

// ExtendReadDeadline 把当前请求的读截止时间放宽到从现在起的 window 内，
// 供大请求体（multipart 上传）的 handler 在入口调用。
//
// 为什么需要：全局 http.Server.ReadTimeout 从请求开始读到请求体读完为止，
// 上传请求体大、直连或分块上传时没有网关缓冲兜底（nginx
// proxy_request_buffering 默认开，整包收完才转交后端；直连 18090 或
// chunked 上传会被掐断），慢速链路下 60 秒放不下 64 MiB。其余接口的请求
// 体上限 1 MB，60 秒绰绰有余，全局值不动，只在两条上传路由放宽。
//
// HTTP/2 等不支持按请求设读截止的协议会返回不支持错误：调用方记日志即可，
// 不中断请求——放宽失败时行为退回到全局 ReadTimeout，与未做本优化一致。
func ExtendReadDeadline(w http.ResponseWriter, window time.Duration) error {
	return http.NewResponseController(w).SetReadDeadline(time.Now().Add(window))
}
