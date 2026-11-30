package tool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// maxBodyBytes 响应体读取上限（256 KiB）：试调只需要预览，不整量下载。
const maxBodyBytes = 256 << 10

// maxBodyPreviewLen 返回给前端的正文预览长度上限。
const maxBodyPreviewLen = 2000

// errTruncated 表示响应体读到上限被截断（不是错误：预览照常返回）。
var errTruncated = errors.New("响应体超过 256 KiB，已截断")

// errFixedDenied 是返回给用户的固定文案：不带内网类型等细节。
const errFixedDenied = "目标地址不允许访问：必须是公网的 http(s) 地址"

// Executor 是带 SSRF 防护的一次性 HTTP 工具执行器：试调接口与后续的对话
// 运行时共用。防护要点：
//   - 只允许 http/https；主机不得是云元数据主机名；
//   - 域名先解析，全部结果都过公网校验后才建连，且建连直接拨校验过的 IP
//     （没有 DNS 重绑定的 TOCTOU 窗口；Host 头与 TLS SNI 保持原主机名，
//     https 的证书校验由 http.Transport 按原主机名完成）；
//   - 不跟随重定向（3xx 原样作为结果返回）；
//   - 响应体最多读 256 KiB，超时按工具定义的 timeout_ms。
type Executor struct {
	logger zerolog.Logger

	// resolve 与 allowIP 供测试注入：httptest 的假上游是环回地址，真实
	// 校验必拒，测试用注入的解析器把公网样式的域名指过去、放宽公网判定，
	// 其余流程（解析→校验→拨校验过的 IP）原样走。生产构造两者为 nil。
	resolve func(ctx context.Context, host string) ([]net.IP, error)
	allowIP func(net.IP) bool

	// rawDial 供测试注入（默认 net.Dialer），把「校验过的 IP」真正拨出去。
	rawDial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewExecutor 构造执行器（生产用：真实解析与公网校验）。
func NewExecutor(logger zerolog.Logger) *Executor {
	return &Executor{logger: logger.With().Str("module", "tool").Logger()}
}

// allow 判定地址是否放行（测试可注入替换）。默认规则用 netguard 的导出
// 判定（此前本模块自带一份副本，两处同步是多余的漂移点）。
func (e *Executor) allow(ip net.IP) bool {
	if e.allowIP != nil {
		return e.allowIP(ip)
	}
	return netguard.IsPublicIP(ip)
}

// resolveHost 解析域名（测试可注入替换）。默认实现把 LookupIPAddr 的结果
// 摊平成纯 IP 列表。
func (e *Executor) resolveHost(ctx context.Context, host string) ([]net.IP, error) {
	if e.resolve != nil {
		return e.resolve(ctx, host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

// dialHost 建立原始 TCP 连接（测试可注入替换）。拨号链路本身（先解析、
// 校验全部 IP、拨校验过的地址）由 netguard.SafeDialContext 提供，本方法只
// 是注入点。
func (e *Executor) dialHost(ctx context.Context, network, addr string) (net.Conn, error) {
	if e.rawDial != nil {
		return e.rawDial(ctx, network, addr)
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(ctx, network, addr)
}

// dialHooks 把执行器的注入点交给 netguard 的拨号链路。
func (e *Executor) dialHooks() netguard.DialHooks {
	return netguard.DialHooks{Resolve: e.resolveHost, AllowIP: e.allow, RawDial: e.dialHost}
}

// Execute 渲染并执行一次工具调用。参数对不上声明返回业务错误（422）；
// 网络/上游层面的失败放进返回的 ToolTestResult（success=false 与中文
// error_message），不影响 HTTP 状态码。apiKey 可为空（未配密钥的工具）。
func (e *Executor) Execute(ctx context.Context, def *ToolDefinition, apiKey string, args map[string]any) (*ToolTestResult, error) {
	if def.TimeoutMS < 1000 || def.TimeoutMS > 30000 {
		return nil, errInvalidTool.WithUserMsg("timeout_ms 必须在 1000 到 30000 之间")
	}
	values, err := resolveArgs(def.Params, args)
	if err != nil {
		return nil, err
	}

	// URL：base + 渲染后的 path + 查询串
	fullURL, err := renderPath(def.BaseURL, def.Path, values)
	if err != nil {
		return nil, err
	}
	pairs, err := renderQueryPairs(def.Query, values)
	if err != nil {
		return nil, err
	}

	// 鉴权：bearer/header 加请求头，query 追加查询参数（密钥不入日志与错误）
	headers, err := renderHeaderPairs(def.Headers, values)
	if err != nil {
		return nil, err
	}
	switch def.Auth.Type {
	case AuthNone:
	case AuthBearer:
		headers = append(headers, [2]string{"Authorization", "Bearer " + apiKey})
	case AuthHeader:
		headers = append(headers, [2]string{def.Auth.HeaderName, apiKey})
	case AuthQuery:
		pairs = append(pairs, [2]string{def.Auth.QueryName, url.QueryEscape(apiKey)})
	default:
		return nil, errInvalidTool.WithUserMsg("auth.type 取值不合法")
	}

	// 请求体
	contentType, body, err := renderBody(def, values)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, def.Method, fullURL, bodyReader(body))
	if err != nil {
		// URL 不合法（如控制字符）只报通用文案，不回显完整地址
		return nil, errInvalidTool.WithUserMsg("工具的请求地址不合法")
	}
	if qs := buildQueryString(pairs); qs != "" {
		req.URL.RawQuery = qs
	}
	for _, h := range headers {
		req.Header.Set(h[0], h[1])
	}
	if contentType != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", contentType)
	}

	// 发送：安全客户端不跟随重定向（3xx 原样作为结果返回），超时按工具定义。
	// 客户端构造统一走 netguard（解析→逐 IP 校验→拨校验过的 IP）。
	client := netguard.NewSafeClient(time.Duration(def.TimeoutMS)*time.Millisecond, true, e.dialHooks())
	start := time.Now()
	resp, err := client.Do(req)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		// 取消（对话停止生成、试调请求断开）包装 context.Canceled 上抛：
		// 对话运行时据此把这次调用回填成「工具执行已取消」，而不是带「试调」
		// 字样的失败说明；试调路径的 handler 照常转错误响应
		if errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("试调已取消: %w", err)
		}
		return failureResult(ms, describeExecError(def, err)), nil
	}
	defer resp.Body.Close()
	return e.readResult(resp, ms, credentialSecrets(def, apiKey))
}

// credentialSecrets 收集本次调用的凭证值：原始密钥、带 Bearer scheme 的头值
// 与查询串转义形式。上游把请求头或 URL 回显进响应正文时，body_preview 里的
// 凭证要按这些值替换成打码（不得进入模型上下文与前端展示）。
func credentialSecrets(def *ToolDefinition, apiKey string) []string {
	if apiKey == "" {
		return nil
	}
	secrets := []string{apiKey, url.QueryEscape(apiKey)}
	if def.Auth.Type == AuthBearer {
		secrets = append(secrets, "Bearer "+apiKey)
	}
	return secrets
}

// maskSecrets 把文本里回显的凭证值替换成打码标记。
func maskSecrets(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "******")
		}
	}
	return s
}

// failureResult 组装一次失败调用的结果（无状态码）。
func failureResult(ms int64, msg string) *ToolTestResult {
	return &ToolTestResult{Success: false, DurationMS: ms, ErrorMessage: &msg}
}

// readResult 读取响应（最多 256 KiB）并组装试调结果。secrets 是本次调用的
// 凭证值：正文预览按值打码后再返回。
func (e *Executor) readResult(resp *http.Response, ms int64, secrets []string) (*ToolTestResult, error) {
	raw, readErr := readLimited(resp.Body, maxBodyBytes)
	status := resp.StatusCode
	// 截断不是失败：预览照常返回（只是内容不全）
	success := status < 400 && (readErr == nil || errors.Is(readErr, errTruncated))

	res := &ToolTestResult{
		Success:    success,
		StatusCode: &status,
		DurationMS: ms,
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		res.ContentType = &ct
	}

	// 重定向：按约定不跟随；Location 过防护后才能展示，且去掉查询串
	// （重定向地址常把凭证放在查询参数里）
	switch {
	case status >= 300 && status < 400:
		res.Success = false
		msg := "目标接口返回了重定向（" + strconv.Itoa(status) + "），已按约定不跟随"
		if loc := e.sanitizeLocation(resp.Request.URL, resp.Header.Get("Location")); loc != "" {
			msg += "，重定向目标：" + loc
		}
		res.ErrorMessage = &msg
	case status >= 400:
		msg := "目标接口返回 " + strconv.Itoa(status) + "，请检查工具的请求配置"
		res.ErrorMessage = &msg
	case errors.Is(readErr, errTruncated):
		// 截断不是失败：预览照常返回，结尾注明
		res.BodyPreview = maskSecrets(previewOf(raw), secrets) + "…（" + errTruncated.Error() + "）"
		return res, nil
	case readErr != nil:
		res.Success = false
		msg := "响应读取失败：" + readErr.Error()
		res.ErrorMessage = &msg
	}

	res.BodyPreview = maskSecrets(previewOf(raw), secrets)
	return res, nil
}

// sanitizeLocation 校验重定向目标：只有 http(s)、主机过公网校验（字面量 IP
// 直接判定，域名解析后全部地址判定，元数据主机名拦下）才返回展示用的净化
// 形式（scheme://host@path，去掉查询串与片段，重定向地址常把凭证放在查询
// 参数里）；任何一步不过关都返回空串（不展示 Location）。
func (e *Executor) sanitizeLocation(base *url.URL, location string) string {
	if location == "" {
		return ""
	}
	ref, err := url.Parse(location)
	if err != nil {
		return ""
	}
	target := base.ResolveReference(ref)
	if target.Scheme != "http" && target.Scheme != "https" {
		return ""
	}
	host := target.Hostname()
	if host == "" {
		return ""
	}
	if netguard.IsMetadataHost(host) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if ip := net.ParseIP(host); ip != nil {
		if !e.allow(ip) {
			return ""
		}
	} else {
		ips, rerr := e.resolveHost(ctx, host)
		if rerr != nil || len(ips) == 0 {
			return ""
		}
		for _, ip := range ips {
			if !e.allow(ip) {
				return ""
			}
		}
	}
	target.User = nil
	target.RawQuery = ""
	target.Fragment = ""
	return target.String()
}

// describeExecError 把传输层错误收敛成中文说明。绝不透传 err 原文：错误串里
// 会带完整 URL，auth.type=query 时查询串里有密钥；也不能出现请求头内容。
// 拨号链路的两个哨兵（显式拒绝与解析失败）都映射到同一个固定拒绝文案：
// 解析失败经安全客户端的拨号层已经收敛，这里不再区分（行为与哨兵拆分前一致）。
// 用户取消不在收敛范围：Execute 已把它包装 context.Canceled 上抛，到这里
// 的只剩拒绝、超时与其他传输失败。
func describeExecError(def *ToolDefinition, err error) string {
	if errors.Is(err, netguard.ErrDenied) || errors.Is(err, netguard.ErrResolve) {
		return errFixedDenied
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return timeoutMsg(def.TimeoutMS)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return timeoutMsg(def.TimeoutMS)
	}
	return "请求失败：无法连接目标服务，请检查地址与网络"
}

// timeoutMsg 组装超时说明（毫秒数由工具定义给出，不是敏感信息）。
func timeoutMsg(ms int) string {
	return "请求超时（超过 " + strconv.Itoa(ms) + " 毫秒）"
}

// bodyReader 把请求体字节转成 io.Reader（空体传 nil）。
func bodyReader(b []byte) io.Reader {
	if len(b) == 0 {
		return nil
	}
	return bytes.NewReader(b)
}

// readLimited 读取最多 limit 字节；达到上限返回 errTruncated（预览仍可展示）。
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 8192)
	for total := int64(0); total < limit; {
		n, err := r.Read(chunk)
		if n > 0 {
			take := int64(n)
			if total+take > limit {
				take = limit - total
			}
			buf = append(buf, chunk[:take]...)
			total += take
			if take < int64(n) {
				return buf, errTruncated
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return buf, err
		}
	}
	// 精确读满 limit：再读一次判断是否还有数据
	var probe [1]byte
	n, err := r.Read(probe[:])
	if n > 0 {
		return buf, errTruncated
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return buf, err
	}
	return buf, nil
}

// previewOf 把响应字节截成 ≤2000 字符的预览文本（按 UTF-8 字符边界截断）。
func previewOf(raw []byte) string {
	if len(raw) <= maxBodyPreviewLen {
		return string(raw)
	}
	cut := raw[:maxBodyPreviewLen]
	for len(cut) > 0 && !utf8.Valid(cut) {
		cut = cut[:len(cut)-1]
	}
	return string(cut)
}
