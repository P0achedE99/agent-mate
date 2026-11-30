// safeclient.go 提供「先解析 → 全部 IP 过公网校验 → 直接拨校验过的 IP」的
// 安全 HTTP 客户端构造。与 NewDialer/Transport 的按次校验不同：这里在建连
// 前主动解析域名并对全部解析结果逐个判定，然后只拨校验过的 IP——没有
// 「校验后二次解析被重绑定」的 TOCTOU 窗口，防护更强。
//
// 使用方：自定义工具执行器（tool.Executor）与 MCP 发现（mcp 模块）。
package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
)

// DialHooks 允许调用方注入拨号链路的三个环节（测试用）：httptest 的假上游
// 是环回地址，真实校验必拒；测试注入 AllowIP 放宽公网判定、Resolve 把公网
// 样式域名指到假上游，其余流程（解析→校验→拨校验过的 IP）原样走。生产
// 构造零值 hooks，三个环节全部用默认实现。
type DialHooks struct {
	// Resolve 解析域名；nil 时用 net.DefaultResolver。
	Resolve func(ctx context.Context, host string) ([]net.IP, error)
	// AllowIP 判定单个 IP 是否放行；nil 时用公网单播判定（isPublicIP）。
	AllowIP func(net.IP) bool
	// RawDial 建立 TCP 连接；nil 时用 10 秒超时的标准拨号器。
	RawDial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// dialDefaults 补全 hooks 里的空环节（生产默认实现）。
func (h DialHooks) dialDefaults() DialHooks {
	if h.Resolve == nil {
		h.Resolve = func(ctx context.Context, host string) ([]net.IP, error) {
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
	}
	if h.AllowIP == nil {
		h.AllowIP = isPublicIP
	}
	if h.RawDial == nil {
		h.RawDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 10 * time.Second}
			return d.DialContext(ctx, network, addr)
		}
	}
	return h
}

// IsMetadataHost 判断主机名是不是云厂商元数据端点（IP 形态如
// 169.254.169.254 已被链路本地规则覆盖，主机名在这里按清单拦）。
// 供使用方在展示层做地址净化时复用同一份清单。
func IsMetadataHost(host string) bool {
	_, ok := metadataHosts[strings.ToLower(host)]
	return ok
}

// errDialDenied 是拨号层的拒绝哨兵：目标不是公网地址。对外只给固定中文
// 说明，不回显是回环、内网还是元数据——细节只会帮攻击者画内网地图。
// Unwrap 到 ErrDenied，调用方用 errors.Is 判断。
func errDialDenied() error {
	return &guardError{msg: ErrDenied.Error(), detail: "拨号目标不是公网地址"}
}

// dialResolveError 是拨号层「域名解析失败」的错误：对外文案与拒绝一致
// （不帮调用方区分内网域名与不存在域名），但 Unwrap 到 ErrResolve——
// 解析失败不是 SSRF 拒绝（NXDOMAIN、过期域名、DNS 故障都不是攻击），上层
// 用 errors.Is(err, ErrResolve) 识别后按普通连接失败处理（记状态、可重试），
// 而不是当成参数层的 422。
type dialResolveError struct {
	detail string
}

func (e *dialResolveError) Error() string { return ErrDenied.Error() }

// Unwrap 让 errors.Is(err, ErrResolve) 成立。
func (e *dialResolveError) Unwrap() error { return ErrResolve }

// Detail 返回内部细节（只进日志）。
func (e *dialResolveError) Detail() string { return e.detail }

// IsPublicIP 是默认公网单播判定（isPublicIP）的导出形式：使用方在拨号
// 链路之外（如重定向目标的净化判定）需要同一份规则时复用，避免各模块
// 再抄一份实现导致规则漂移。
func IsPublicIP(ip net.IP) bool { return isPublicIP(ip) }

// SafeDialContext 返回带 SSRF 防护的拨号函数（挂到 http.Transport 的
// DialContext 上）：先解析、校验全部解析结果、再按校验过的 IP 建连。
// http.Transport 拨到 IP 后仍按原主机名做 TLS 校验并设置 Host 头，请求
// 语义不变。解析失败对外与拒绝同一文案（不帮调用方区分内网域名与不存在
// 域名），但哨兵独立（ErrResolve）：解析失败不是参数层的拒绝，调用方按
// 普通连接失败处理；细节经 Detail() 只进日志。
func SafeDialContext(hooks DialHooks) func(ctx context.Context, network, addr string) (net.Conn, error) {
	h := hooks.dialDefaults()
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, errors.New("不支持的网络类型 " + network)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, errors.New("拨号地址缺少端口")
		}
		if IsMetadataHost(host) {
			return nil, errDialDenied()
		}
		if ip := net.ParseIP(host); ip != nil {
			// 字面量 IP：直接判定，不解析
			if !h.AllowIP(ip) {
				return nil, errDialDenied()
			}
			return h.RawDial(ctx, network, addr)
		}
		ips, rerr := h.Resolve(ctx, host)
		if rerr != nil || len(ips) == 0 {
			// 解析失败对外与拒绝同文案，但哨兵独立（ErrResolve）：域名打错、
			// 过期或 DNS 故障不是 SSRF，上层按普通连接失败处理而不是 422
			detail := "域名解析不到任何地址"
			if rerr != nil {
				detail = "域名解析失败: " + rerr.Error()
			}
			return nil, &dialResolveError{detail: detail}
		}
		for _, ip := range ips {
			if !h.AllowIP(ip) {
				return nil, errDialDenied()
			}
		}
		// 全部地址校验通过后才建连：只拨校验过的 IP，重绑定改变不了目标
		return dialVerifiedIPs(ctx, network, port, ips, h.RawDial)
	}
}

// fallbackDelay 是并行回退延迟：先拨第一个地址，300ms 内没连上就并行拨下一个。
// 取值对齐标准库 net.Dialer.FallbackDelay 的默认 300ms（Happy Eyeballs）：
// 给 net.Dialer 设 FallbackDelay 拨「已校验过的 IP 列表」做不到（它只认
// 域名或单地址），所以这里自己实现小型并行回退。主机有 AAAA 记录但 IPv6
// 被黑洞时，建连不再先等满一个拨号超时才轮到 IPv4；拨号总超时仍受调用方
// deadline（Transport 的每请求 ctx）约束。
const fallbackDelay = 300 * time.Millisecond

// dialVerifiedIPs 带并行回退地拨已校验过的 IP 列表：第一个地址先拨，超过
// fallbackDelay 没有结果就并行拨下一个，已有地址失败也提前拨下一个；任一
// 成功即取消其余在途拨号并返回，全部失败返回最后一个错误。
func dialVerifiedIPs(ctx context.Context, network, port string, ips []net.IP, rawDial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	if len(ips) == 1 {
		return rawDial(ctx, network, net.JoinHostPort(ips[0].String(), port))
	}
	// 派生 ctx：赢家产生后取消其余在途拨号（原始 ctx 仍由调用方关闭语义兜底）
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type dialResult struct {
		conn net.Conn
		err  error
	}
	// 缓冲恰为地址数：每个在途拨号恰发一次结果，goroutine 不会阻塞泄漏
	results := make(chan dialResult, len(ips))
	launch := func(ip net.IP) {
		go func() {
			conn, err := rawDial(ctx, network, net.JoinHostPort(ip.String(), port))
			results <- dialResult{conn: conn, err: err}
		}()
	}

	launch(ips[0])
	inFlight, next := 1, 1
	var lastErr error
	timer := time.NewTimer(fallbackDelay)
	defer timer.Stop()
	for {
		select {
		case r := <-results:
			inFlight--
			if r.err == nil {
				// 赢家产生：先打断其余在途拨号，再收割已完成的结果——
				// 竞态里同样成功的连接要关掉，不留悬空连接
				cancel()
				// 待收数量先固定下来：循环变量与 inFlight 同时递减会只收走一半结果
				pending := inFlight
				for i := 0; i < pending; i++ {
					select {
					case l := <-results:
						inFlight--
						if l.conn != nil {
							_ = l.conn.Close()
						}
					default:
					}
				}
				return r.conn, nil
			}
			lastErr = r.err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// 失败提前回退：不等满 300ms 就拨下一个
			if next < len(ips) {
				launch(ips[next])
				next++
				inFlight++
				continue
			}
			if inFlight == 0 {
				if lastErr == nil {
					lastErr = errors.New("目标地址不可达")
				}
				return nil, lastErr
			}
		case <-timer.C:
			if next < len(ips) {
				launch(ips[next])
				next++
				inFlight++
				timer.Reset(fallbackDelay)
			}
			// 地址用尽时不再重置计时器：只等在途结果（timer 已触发，不会再来）
		}
	}
}

// NewSafeClient 构造安全 HTTP 客户端：Transport 走 SafeDialContext 的逐 IP
// 校验拨号、不使用环境代理（经代理时拨号层只能看到代理地址，无法对目标
// 逐 IP 校验）；每次调用独立建连不留复用连接；noRedirect 为 true 时不跟随
// 重定向（3xx 原样作为响应返回，调用方自行决定如何展示或拒绝）。
// timeout 覆盖从发请求到读完响应体的全过程（http.Client.Timeout 语义）。
func NewSafeClient(timeout time.Duration, noRedirect bool, hooks DialHooks) *http.Client {
	validated := SafeDialContext(hooks)
	c := &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				// 测试进程经 DisableForTests 关闭出站校验（httptest 的假上游
				// 就是环回地址，与各网关包 TestMain 的约定一致）；生产恒走校验
				if bypass.Load() {
					d := &net.Dialer{Timeout: 10 * time.Second}
					return d.DialContext(ctx, network, addr)
				}
				return validated(ctx, network, addr)
			},
			DisableKeepAlives:     true, // 一次性外呼，不留复用连接
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          1,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		},
		Timeout: timeout,
	}
	if noRedirect {
		// ErrUseLastResponse：把最后收到的 3xx 当正常响应返回而不是报错
		c.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return c
}
