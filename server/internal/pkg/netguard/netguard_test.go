package netguard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestCheckRejectsNonPublicAddresses 出站校验拒绝内网、环回、链路本地、
// 云元数据与非 http(s) 协议；拒绝说明为固定中文且不泄露判断细节。
func TestCheckRejectsNonPublicAddresses(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)

	cases := []string{
		"http://127.0.0.1:8080",                               // 环回
		"http://localhost/v1",                                 // 环回主机名
		"http://[::1]/v1",                                     // IPv6 环回
		"http://10.1.2.3/v1",                                  // 内网
		"http://192.168.0.10/v1",                              // 内网
		"http://172.20.1.1/v1",                                // 内网
		"http://169.254.169.254/latest/meta-data/",            // 云元数据（链路本地）
		"http://metadata.google.internal/computeMetadata/v1/", // 云元数据主机名
		"http://100.100.100.200/latest/meta-data/",            // 阿里云元数据（CGNAT 段）
		"file:///etc/passwd",                                  // 非 http(s)
		"ftp://example.com/resource",                          // 非 http(s)
	}
	ctx := context.Background()
	for _, addr := range cases {
		err := Check(ctx, addr)
		if err == nil {
			t.Fatalf("地址 %s 应被拒绝", addr)
		}
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("拒绝错误应匹配 ErrDenied: %v", err)
		}
		if !strings.HasPrefix(err.Error(), "目标地址不允许访问") {
			t.Fatalf("拒绝说明应为固定中文，得到 %q", err.Error())
		}
	}
}

// TestCheckAllowsPublicAddresses 公网 https 地址放行（依赖 DNS 解析）。
func TestCheckAllowsPublicAddresses(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)
	if err := Check(context.Background(), "https://example.com/v1"); err != nil {
		t.Fatalf("公网地址应放行: %v", err)
	}
}

// TestDialerRejectsPrivateIP 拨号层拒绝直连内网地址（覆盖重定向到内网、
// DNS 重绑定到内网的场景）。
func TestDialerRejectsPrivateIP(t *testing.T) {
	old := bypass.Load()
	bypass.Store(false)
	defer bypass.Store(old)
	d := NewDialer(time.Second)
	if _, err := d.DialContext(context.Background(), "tcp", "10.0.0.1:80"); err == nil {
		t.Fatal("直连内网地址应被拒绝")
	} else if !errors.Is(err, ErrDenied) {
		t.Fatalf("拒绝错误应匹配 ErrDenied: %v", err)
	}
	if _, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:1"); err == nil {
		t.Fatal("直连环回地址应被拒绝")
	}
}

// TestBypassForTests 旁路开关：关闭后全部放行（网关包的 TestMain 用）。
func TestBypassForTests(t *testing.T) {
	bypass.Store(true)
	defer bypass.Store(false)
	if err := Check(context.Background(), "http://127.0.0.1:1"); err != nil {
		t.Fatalf("旁路开启时应放行: %v", err)
	}
}
