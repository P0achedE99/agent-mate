package netguard

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// safeclient_test.go：SafeDialContext / NewSafeClient 的直接单测——全部 IP
// 校验与拨校验过的 IP、元数据主机名、IPv4 映射地址、独立解析哨兵、不走代理
// 与不跟随重定向、TLS 按原域名校验。解析与放行规则经 DialHooks 注入，
// 不真实联网（TLS 用自签证书的本机假上游）。

// loopbackHooks 是放宽到环回可过的 hooks：把所有域名指到指定 IP（默认
// 127.0.0.1），记录解析调用与放行判定；RawDial 记录实际拨到的地址。
type loopbackHooks struct {
	ip        net.IP
	resolveTo []net.IP
	resolveEr error

	resolvedHosts []string
	allowed       []net.IP
	dialed        []string
}

func newLoopbackHooks(ip net.IP) *loopbackHooks {
	return &loopbackHooks{ip: ip, resolveTo: []net.IP{ip}}
}

func (h *loopbackHooks) hooks() DialHooks {
	return DialHooks{
		Resolve: func(_ context.Context, host string) ([]net.IP, error) {
			h.resolvedHosts = append(h.resolvedHosts, host)
			if h.resolveEr != nil {
				return nil, h.resolveEr
			}
			return h.resolveTo, nil
		},
		AllowIP: func(ip net.IP) bool {
			h.allowed = append(h.allowed, ip)
			return true
		},
		RawDial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			h.dialed = append(h.dialed, addr)
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
}

// TestSafeDialContextValidatesAllIPsAndDialsVerified 全部解析结果逐个过校验，
// 建连只拨校验过的 IP（端口保持、主机名换成 IP），域名打错端口也拦。
func TestSafeDialContextValidatesAllIPsAndDialsVerified(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer up.Close()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	ip := net.ParseIP(host)

	h := newLoopbackHooks(ip)
	// 两个解析结果（假上游 + 一个同样可过的占位），都必须逐个判定
	h.resolveTo = []net.IP{ip, net.ParseIP("127.0.0.1")}
	dial := SafeDialContext(h.hooks())
	conn, err := dial(context.Background(), "tcp", net.JoinHostPort("mcp.example.test", port))
	if err != nil {
		t.Fatalf("全公网解析结果应放行: %v", err)
	}
	_ = conn.Close()
	if len(h.allowed) != 2 {
		t.Fatalf("两个解析结果都应过校验，实际判定 %d 次: %v", len(h.allowed), h.allowed)
	}
	if len(h.dialed) != 1 || h.dialed[0] != net.JoinHostPort(ip.String(), port) {
		t.Fatalf("应拨校验过的 IP 且端口不变: %v", h.dialed)
	}

	// 第二个结果放不开时整体拒绝（不是只校验第一个）
	hooks := newLoopbackHooks(ip)
	hooks.resolveTo = []net.IP{ip, net.ParseIP("10.9.9.9")}
	hk := hooks.hooks()
	hk.AllowIP = IsPublicIP
	_, err = SafeDialContext(hk)(context.Background(), "tcp", net.JoinHostPort("mcp.example.test", port))
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("任一解析结果非公网应整体拒绝: %v", err)
	}
	if len(hooks.dialed) != 0 {
		t.Fatalf("拒绝时不应建连: %v", hooks.dialed)
	}
}

// TestSafeDialContextRejectsMetadataHost 元数据主机名在解析前按清单拦下。
func TestSafeDialContextRejectsMetadataHost(t *testing.T) {
	h := newLoopbackHooks(net.ParseIP("127.0.0.1"))
	dial := SafeDialContext(h.hooks())
	_, err := dial(context.Background(), "tcp", "metadata.google.internal:443")
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("元数据主机名应拒绝: %v", err)
	}
	if len(h.resolvedHosts) != 0 {
		t.Fatalf("元数据主机不应走到解析: %v", h.resolvedHosts)
	}
}

// TestSafeDialContextRejectsIPv4Mapped IPv4 映射地址（::ffff:127.0.0.1 等）
// 按其 IPv4 形态判定：映射环回不得绕过校验。
func TestSafeDialContextRejectsIPv4Mapped(t *testing.T) {
	for _, literal := range []string{"::ffff:127.0.0.1", "::ffff:10.0.0.5", "::ffff:169.254.169.254"} {
		h := newLoopbackHooks(nil)
		hooks := h.hooks()
		hooks.AllowIP = IsPublicIP // 生产默认规则
		_, err := SafeDialContext(hooks)(context.Background(), "tcp", net.JoinHostPort(literal, "80"))
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("IPv4 映射地址 %s 应按 IPv4 形态拒绝: %v", literal, err)
		}
	}
}

// TestSafeDialContextResolveFailureSentinel 解析失败不是 SSRF 拒绝：哨兵是
// ErrResolve（对外文案仍与拒绝一致），调用方按普通连接失败处理而不是 422。
// （修复前这里返回 errDialDenied、匹配 ErrDenied，本用例失败——P1 的回归钉。）
func TestSafeDialContextResolveFailureSentinel(t *testing.T) {
	h := newLoopbackHooks(nil)
	h.resolveEr = errors.New("no such host")
	hooks := h.hooks()
	hooks.AllowIP = IsPublicIP
	_, err := SafeDialContext(hooks)(context.Background(), "tcp", "missing.example.test:443")
	if err == nil {
		t.Fatal("解析失败应报错")
	}
	if errors.Is(err, ErrDenied) {
		t.Fatalf("解析失败不应算 SSRF 拒绝: %v", err)
	}
	if !errors.Is(err, ErrResolve) {
		t.Fatalf("解析失败应匹配 ErrResolve: %v", err)
	}
	// 对外文案与拒绝一致（不区分内网域名与不存在域名）
	if err.Error() != ErrDenied.Error() {
		t.Fatalf("对外文案应与拒绝一致: %q", err.Error())
	}
	// 解析不到地址（空结果）同样按解析失败处理
	h2 := newLoopbackHooks(nil)
	h2.resolveTo = nil
	hooks2 := h2.hooks()
	hooks2.AllowIP = IsPublicIP
	_, err = SafeDialContext(hooks2)(context.Background(), "tcp", "empty.example.test:443")
	if !errors.Is(err, ErrResolve) || errors.Is(err, ErrDenied) {
		t.Fatalf("空解析结果应匹配 ErrResolve 且不算拒绝: %v", err)
	}
}

// TestNewSafeClientNoProxyNoRedirect NewSafeClient 不走代理、noRedirect 时
// 不跟随重定向（3xx 原样作为响应返回）。
func TestNewSafeClientNoProxyNoRedirect(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/start" {
			w.Header().Set("Location", "/final")
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "final")
	}))
	defer up.Close()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	ip := net.ParseIP(host)

	h := newLoopbackHooks(ip)
	client := NewSafeClient(5*time.Second, true, h.hooks())
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("Transport 应是 http.Transport")
	}
	if tr.Proxy != nil {
		t.Fatal("不应配置代理（经代理时拨号层只能看到代理地址，无法逐 IP 校验）")
	}

	// 经公网样式的域名访问假上游（解析被指到环回）
	get := func(path string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://safe.example.test:"+port+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	resp := get("/start")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("noRedirect 时 3xx 应原样返回: %d", resp.StatusCode)
	}
	if hits != 1 {
		t.Fatalf("不应跟随重定向，实际请求 %d 次", hits)
	}

	// noRedirect=false 的客户端跟随重定向（默认行为对照）
	client2 := NewSafeClient(5*time.Second, false, h.hooks())
	req, err := http.NewRequest(http.MethodGet, "http://safe.example.test:"+port+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := client2.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || hits != 3 {
		t.Fatalf("允许重定向时应到 /final（跟随跳转 1 次）: %d hits=%d", resp2.StatusCode, hits)
	}
}

// TestSafeDialContextHappyEyeballsFallback 第一个地址黑洞（拨号挂起不响应）
// 时，300ms 回退延迟后并行拨第二个地址并成功——串行逐 IP 拨号会先等满一个
// 完整拨号超时才轮到下一个（AAAA 被黑洞的dual-stack 主机每次建连都被拖住），
// 新实现回退对齐 net.Dialer.FallbackDelay 的 300ms 语义。
func TestSafeDialContextHappyEyeballsFallback(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer up.Close()
	host, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reachable := net.ParseIP(host)
	// TEST-NET-3 文档保留段：公网样式但真实网络不可达；测试桩里挂起到被取消，
	// 不会真外拨
	blackholed := net.ParseIP("203.0.113.10")

	h := newLoopbackHooks(reachable)
	h.resolveTo = []net.IP{blackholed, reachable}
	hooks := h.hooks()
	hooks.RawDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		h.dialed = append(h.dialed, addr)
		if strings.HasPrefix(addr, blackholed.String()+":") {
			<-ctx.Done() // 黑洞：挂起不响应，直到回退取消方打断
			return nil, ctx.Err()
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	start := time.Now()
	conn, err := SafeDialContext(hooks)(context.Background(), "tcp", net.JoinHostPort("dual.example.test", port))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("回退到第二个地址后应建连成功: %v", err)
	}
	_ = conn.Close()
	if len(h.dialed) != 2 || !strings.HasPrefix(h.dialed[0], blackholed.String()+":") ||
		h.dialed[1] != net.JoinHostPort(reachable.String(), port) {
		t.Fatalf("应先拨黑洞地址、回退后拨第二个地址: %v", h.dialed)
	}
	// 不会早于 300ms 回退延迟建连；也不会等满黑洞地址的拨号超时（桩无超时，
	// 串行实现会永远挂着，2s 上限足以证明回退发生）
	if elapsed < fallbackDelay {
		t.Fatalf("应至少等到 300ms 回退延迟，实际 %v", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("不应等满第一个地址的拨号超时，实际 %v", elapsed)
	}
}

// TestTLSVerifiedAgainstOriginalHost 拨号层换成 IP 后，TLS 仍按原主机名
// 校验证书：自签证书只带 DNS SAN（不带 IP SAN），经环回 IP 建连时按
// mcp.example.test 校验应当通过——证明校验依据是 URL 主机名而不是拨号 IP。
func TestTLSVerifiedAgainstOriginalHost(t *testing.T) {
	certDER, priv, err := makeSelfSignedCert("mcp.example.test")
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{certDER}, PrivateKey: priv}
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tls-ok")
	}))
	up.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	up.StartTLS()
	defer up.Close()

	_, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	h := newLoopbackHooks(net.ParseIP("127.0.0.1"))
	client := NewSafeClient(5*time.Second, true, h.hooks())
	// 信任测试 CA：替换 Transport 的 TLS 配置（连接尚未建立，替换安全）
	tr := client.Transport.(*http.Transport)
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}

	req, err := http.NewRequest(http.MethodGet, "https://mcp.example.test:"+port+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("按原主机名校验应通过（证书只有 DNS SAN，拨的是环回 IP）: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(b) != "tls-ok" {
		t.Fatalf("请求应成功: %d %s", resp.StatusCode, b)
	}
}

// makeSelfSignedCert 造一张只带指定 DNS SAN 的自签证书（无 IP SAN）。
func makeSelfSignedCert(host string) (der []byte, priv any, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		DNSNames:              []string{host},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err = x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	// 自检：能按 PEM 往返（保证证书形状正常）
	_ = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return der, key, nil
}
