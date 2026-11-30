package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// dialer_test.go：NewDialer/Transport 的回归钉——校验与建连共用一次解析
// （DNS 重绑定没有二次解析的窗口）、每个重绑定形态都被拒、Transport 不走
// 环境代理。解析与放行规则经 Dialer.hooks 注入，不真实联网。

// seqResolve 造一个「每次调用返回不同结果」的解析桩：模拟 DNS 在校验与
// 建连之间被重绑定（先公网后内网）。返回桩与调用计数。
func seqResolve(results [][]net.IP) (func(ctx context.Context, host string) ([]net.IP, error), *int) {
	calls := 0
	return func(_ context.Context, _ string) ([]net.IP, error) {
		n := calls
		calls++
		if n >= len(results) {
			n = len(results) - 1
		}
		return results[n], nil
	}, &calls
}

// TestDialerResolvesOnceAndDialsVerifiedIP 域名拨号只解析一次，建连直接拨
// 校验过的 IP：解析桩按调用次数先给公网、再给内网（模拟重绑定），若实现
// 存在「校验一次、建连再解析一次」的窗口，第二次解析结果（内网）会被采用。
func TestDialerResolvesOnceAndDialsVerifiedIP(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)

	public := net.ParseIP("203.0.113.10") // TEST-NET-3，公网样式
	private := net.ParseIP("10.99.9.9")   // 内网样式
	resolve, calls := seqResolve([][]net.IP{{public}, {private}})

	var dialed []string
	d := NewDialer(time.Second)
	d.hooks = DialHooks{
		Resolve: resolve,
		// 放行规则放宽到两个地址都过：这样「拨到哪个地址」完全由实现决定，
		// 老实现（二次解析）会拨到 private，新实现必须拨到 public
		AllowIP: func(net.IP) bool { return true },
		RawDial: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			// 公网样式地址不真正建连（不外打），只记录拨号目标
			return nil, errors.New("测试桩：不真正建连")
		},
	}
	_, _ = d.DialContext(context.Background(), "tcp", "rebind.example.test:443")
	if *calls != 1 {
		t.Fatalf("应只解析一次，实际解析 %d 次（重绑定窗口未闭合）", *calls)
	}
	if len(dialed) != 1 || dialed[0] != net.JoinHostPort(public.String(), "443") {
		t.Fatalf("应只拨校验过的公网 IP，实际拨号: %v", dialed)
	}
}

// TestDialerRebindToPrivateRejected 解析结果含内网地址时整体拒绝、不建连
// （覆盖「先公网后内网」的重绑定结果集）。
func TestDialerRebindToPrivateRejected(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)

	var dialed []string
	d := NewDialer(time.Second)
	d.hooks = DialHooks{
		Resolve: func(_ context.Context, _ string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("203.0.113.10"), net.ParseIP("127.0.0.1")}, nil
		},
		RawDial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			var nd net.Dialer
			return nd.DialContext(ctx, network, addr)
		},
	}
	_, err := d.DialContext(context.Background(), "tcp", "rebind.example.test:443")
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("解析结果含内网地址应拒绝: %v", err)
	}
	if len(dialed) != 0 {
		t.Fatalf("拒绝时不应建连: %v", dialed)
	}
}

// TestDialerViaHTTPClientRejectsLoopbackUpstream 端到端钉：受控拨号器挂上
// http.Transport 后，对环回地址的 HTTP 请求在拨号层被拒（错误可识别为
// ErrDenied），IPv6 环回同样拒绝。
func TestDialerViaHTTPClientRejectsLoopbackUpstream(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "should-not-be-reached")
	}))
	defer up.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Transport: &http.Transport{DialContext: NewDialer(time.Second).DialContext}}
	for _, host := range []string{"127.0.0.1", "[::1]"} {
		req, rerr := http.NewRequest(http.MethodGet, "http://"+host+":"+port+"/", nil)
		if rerr != nil {
			t.Fatal(rerr)
		}
		_, derr := client.Do(req)
		if derr == nil {
			t.Fatalf("对环回地址 %s 的请求应在拨号层被拒", host)
		}
		if !errors.Is(derr, ErrDenied) {
			t.Fatalf("拒绝错误应可识别为 ErrDenied（%s）: %v", host, derr)
		}
	}
}

// TestDialerHostnameDialTLSVerifiedAgainstOriginalHost 域名请求拨的是校验过的
// IP，且 TLS 按原主机名验证证书：自签证书只带 DNS SAN（safe.example.test，
// 不带 IP SAN），经环回 IP 建连时按原主机名校验应当通过——证明「换成 IP
// 建连」不破坏 http.Transport 的 TLS/SNI 语义。（此前用例名为 TLS 实为明文
// HTTP，TLS 语义只被 safeclient_test.go 覆盖；这里补上拨号器路径的真 TLS
// 端到端，名字与内容对齐。）
func TestDialerHostnameDialTLSVerifiedAgainstOriginalHost(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)

	certDER, priv, err := makeSelfSignedCert("safe.example.test")
	if err != nil {
		t.Fatal(err)
	}
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tls-ok")
	}))
	up.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{certDER}, PrivateKey: priv}}}
	up.StartTLS()
	defer up.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(up.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())

	d := NewDialer(time.Second)
	d.hooks = DialHooks{
		// 假上游是环回，放行规则放宽（生产默认 isPublicIP 会拒）
		Resolve: func(_ context.Context, _ string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		},
		AllowIP: func(net.IP) bool { return true },
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext:     d.DialContext,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	req, rerr := http.NewRequest(http.MethodGet, fmt.Sprintf("https://safe.example.test:%s/", port), nil)
	if rerr != nil {
		t.Fatal(rerr)
	}
	resp, derr := client.Do(req)
	if derr != nil {
		t.Fatalf("拨环回 IP、按原主机名验证书应成功: %v", derr)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "tls-ok" {
		t.Fatalf("请求应正常完成: %d %s", resp.StatusCode, body)
	}
}

// TestTransportIgnoresProxyEnvironment Transport 不使用环境代理：走代理时
// 拨号层看到的只是代理地址，逐 IP 校验会被整体绕过。
func TestTransportIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://unit-test-proxy.invalid:3128")
	t.Setenv("HTTPS_PROXY", "http://unit-test-proxy.invalid:3128")
	tr := Transport(5 * time.Second)
	if tr.Proxy != nil {
		t.Fatal("Transport 不应配置环境代理（经代理时校验看到的是代理地址而非目标）")
	}
	if tr.DialContext == nil {
		t.Fatal("Transport 应挂受控拨号器")
	}
}
