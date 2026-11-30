// Package netguard 提供出站地址的统一校验，防 SSRF：已登录用户可配置
// 渠道地址，若不设防，可以把地址指向本机、内网或云元数据端点，让服务器
// 替他发请求、探测同机的其他服务。校验只允许 http/https，解析出全部 IP 后
// 拒绝环回、私有、链路本地、组播等非公网地址与云元数据主机名。
//
// 两种用法：创建/修改渠道时对地址做一次前置校验（Check）；网关客户端的
// Transport 换用 NewDialer 的拨号器，在真正建连那一刻解析一次、全部解析
// 结果过校验后只拨校验过的 IP——重定向与 DNS 重绑定都发生在拨号层，而
// 校验用的解析结果与建连目标是同一批，「校验后二次解析被重绑定」的窗口
// 从根上不存在（TLS 仍按原主机名做 SNI 与证书校验，请求语义不变）。
//
// 注意：服务端自己访问 MinIO 预签名地址（图片附件转 data URI）走的是
// 基础设施内网地址，属于可信流量，不要套用这里的校验。
package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// bypass 仅供各网关包的 TestMain 在测试进程里关闭校验：httptest 的假上游
// 地址就是环回地址，而真实部署里不存在合法的环回渠道。生产代码不得调用。
var bypass atomic.Bool

// DisableForTests 关闭出站校验（仅测试进程使用）。
func DisableForTests() { bypass.Store(true) }

// EnableForTests 在 TestMain 全局关闭后，单个用例需要真实校验时重新打开
// （仅测试进程使用；用完应再次 DisableForTests）。
func EnableForTests() { bypass.Store(false) }

// errDenied 是固定的中文说明：拒绝原因不区分环回/内网/元数据——
// 细只会帮攻击者画内网地图，对正常用户没有额外价值。
var errDenied = errors.New("目标地址不允许访问：渠道地址必须是公网的 http(s) 地址")

// metadataHosts 是云厂商元数据端点的主机名（IP 形态如 169.254.169.254
// 已被链路本地规则覆盖）。解析结果不可信时按主机名再拦一道。
var metadataHosts = map[string]struct{}{
	"metadata.google.internal": {},
	"metadata.goog":            {},
	"metadata.tencentyun.com":  {},
	"metadata.azure.com":       {},
	"100.100.100.200":          {}, // 阿里云元数据（非链路本地段，按主机名拦）
}

// Check 校验一个出站 URL：只允许 http/https，主机不能是云元数据主机名，
// 域名解析出的全部 IP 都必须是公网地址。成功返回 nil，失败返回固定中文
// 说明（内部细节经 Detail 只进日志）。
func Check(ctx context.Context, rawURL string) error {
	if bypass.Load() {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return wrap("地址解析失败", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return denied("渠道地址必须是 http(s) 地址")
	}
	host := u.Hostname()
	if host == "" {
		return denied("渠道地址缺少主机名")
	}
	if _, meta := metadataHosts[strings.ToLower(host)]; meta {
		return denied("渠道地址指向云元数据端点")
	}
	// 已是字面量 IP：直接判断网段；域名：解析出全部地址逐个判断
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return denied("渠道地址指向内网或保留地址")
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		// 解析失败（NXDOMAIN、临时故障）：创建/修改时放行，拨号层兜底
		return resolveFailed("渠道地址解析失败: " + err.Error())
	}
	if len(ips) == 0 {
		return resolveFailed("渠道地址解析不到任何地址")
	}
	for _, ia := range ips {
		if !isPublicIP(ia.IP) {
			return denied("渠道地址解析到内网或保留地址")
		}
	}
	return nil
}

// isPublicIP 判断是否公网单播地址：环回、私有、链路本地、组播、未指定、
// 运营商级 NAT（100.64/10，含部分云元数据）一律拒绝。
func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsLinkLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// 100.64.0.0/10 运营商级 NAT（RFC 6598），部分云用它放元数据服务
		return !(v4[0] == 100 && v4[1] >= 64 && v4[1] < 128)
	}
	return true
}

// denied 返回固定中文说明的错误，附内部细节（只进日志）。
func denied(detail string) error {
	return &guardError{msg: errDenied.Error(), detail: detail}
}

// wrap 包装底层错误为固定中文说明，细节只进日志。
func wrap(detail string, err error) error {
	return &guardError{msg: errDenied.Error(), detail: detail + ": " + err.Error()}
}

// resolveError 是「域名解析失败」错误：对外文案与拒绝一致（不帮攻击者
// 区分内网/不存在），但 Unwrap 到 ErrResolve，供创建渠道的调用方放行。
type resolveError struct{ detail string }

func (e *resolveError) Error() string { return errDenied.Error() }

// Unwrap 让 errors.Is(err, ErrResolve) 成立。
func (e *resolveError) Unwrap() error { return ErrResolve }

// resolveFailed 返回「解析失败」错误（创建时放行、拨号层兜底）。
func resolveFailed(detail string) error {
	return &resolveError{detail: detail}
}

// guardError 是校验失败的错误：Error() 只给固定中文说明，Detail() 供日志。
type guardError struct {
	msg    string
	detail string
}

func (e *guardError) Error() string { return e.msg }

// Detail 返回内部细节（只进日志）。
func (e *guardError) Detail() string { return e.detail }

// Unwrap 让 errors.Is(err, ErrDenied) 成立。
func (e *guardError) Unwrap() error { return ErrDenied }

// ErrDenied 是哨兵错误：调用方用 errors.Is 判断「被 netguard 拒绝」。
var ErrDenied = errors.New("目标地址不允许访问")

// ErrResolve 是哨兵错误：域名解析失败（NXDOMAIN、临时解析故障等）。
// 与显式拒绝区分开：公网域名的解析失败在创建/修改时放行——真实部署里
// 内网渠道用的是可解析的地址，解析不出来本就连不上，不构成 SSRF 向量；
// 真正建连那一刻拨号层的逐跳校验仍会拦住内网地址。
var ErrResolve = errors.New("域名解析失败")

// NewDialer 返回带出站校验的拨号器：在真正建连那一刻解析一次、全部解析
// 结果过公网校验后只拨校验过的 IP，渠道地址经重定向指向内网、或 DNS 重绑定
// 到内网时都会被拒绝。用它替换网关客户端 Transport 里的 DialContext 即可。
func NewDialer(timeout time.Duration) *Dialer {
	return &Dialer{inner: &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}}
}

// Dialer 包装标准拨号器，建连前校验目标地址。hooks 供包内测试注入解析、
// 放行与拨号记录（生产经 NewDialer 构造零值，全部用默认实现，实际建连走
// 受控的 inner）。
type Dialer struct {
	inner *net.Dialer
	hooks DialHooks
}

// DialContext 实现 net.Dialer 的同名语义。校验与建连委托 SafeDialContext：
// 先解析一次、全部解析结果逐个过公网判定，再只拨校验过的 IP（http.Transport
// 拨到 IP 后仍按原主机名做 TLS 的 SNI 与证书校验，请求语义不变）。校验用的
// 解析结果与建连目标是同一批，没有「校验一次、建连再解析一次」的重绑定窗口。
// 解析失败对外与拒绝同一文案（哨兵 ErrResolve，调用方按普通连接失败处理）。
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if bypass.Load() {
		return d.inner.DialContext(ctx, network, addr)
	}
	hooks := d.hooks
	if hooks.RawDial == nil {
		// 未注入（生产）：实际建连走受控的 inner 拨号器
		inner := d.inner
		hooks.RawDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return inner.DialContext(ctx, network, addr)
		}
	}
	return SafeDialContext(hooks)(ctx, network, addr)
}

// Transport 返回一个使用受控拨号器的 HTTP Transport（网关客户端共用参数）。
// Proxy 恒为 nil：走代理时拨号层看到的是代理地址而不是目标地址，逐 IP 校验
// 会被整体绕过（等于没有校验）；本包覆盖的是渠道/网关这类自配地址的出站，
// 这类流量不应当依赖环境代理。需要代理的场景属于基础设施可信流量，不经过
// 这里的 Transport。
func Transport(timeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           NewDialer(timeout).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ExpectContinueTimeout: time.Second,
	}
}
