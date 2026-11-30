package knowledge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// ingest_redirect_test.go：直连抓取（httpGetCapped 回退路径）的重定向防护——
// 每个跳转目标都要过 netguard 校验（公网页面把 302 指向内网/环回/云元数据
// 时拦下），跳数超限按失败处理。

func redirectRequest(t *testing.T, rawURL string) (*http.Request, []*http.Request) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	first, err := url.Parse("https://public.example.test/start")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Request{URL: u}, []*http.Request{{URL: first}}
}

// TestRedirectTargetValidated 跳转目标逐个过出站校验：环回、内网、云元数据
// 目标一律拒绝且可识别为 ErrDenied；公网目标放行。
func TestRedirectTargetValidated(t *testing.T) {
	netguard.EnableForTests()
	defer netguard.DisableForTests()

	for _, target := range []string{
		"http://127.0.0.1:9100/minio/health/live",
		"http://10.0.0.5/internal",
		"http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		req, via := redirectRequest(t, target)
		err := followRedirectIfSafe(req, via)
		if err == nil {
			t.Fatalf("跳转目标 %s 应被拒绝", target)
		}
		if !errors.Is(err, netguard.ErrDenied) {
			t.Fatalf("拒绝错误应可识别为 ErrDenied（%s）: %v", target, err)
		}
	}

	req, via := redirectRequest(t, "http://203.0.113.10/ok") // 公网样式的字面量，无需解析
	if err := followRedirectIfSafe(req, via); err != nil {
		t.Fatalf("公网跳转目标应放行: %v", err)
	}
}

// TestRedirectHopsCapped 跳数上限：链式 302 超过 maxRedirectHops 跳后不再
// 跟随、按请求失败返回（重定向环不拖垮抓取）。经 outgoingClient 端到端，
// 同时证明 CheckRedirect 已挂到直连抓取客户端上。
func TestRedirectHopsCapped(t *testing.T) {
	netguard.DisableForTests()
	defer netguard.EnableForTests()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /hop/N → 302 /hop/N+1，没有终点
		if strings.HasPrefix(r.URL.Path, "/hop/") {
			http.Redirect(w, r, "/hop/x"+r.URL.Path[5:]+"y", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("final"))
	}))
	defer srv.Close()

	_, _, err := httpGetCapped(context.Background(), srv.URL+"/hop/1")
	if err == nil {
		t.Fatal("超跳数的重定向链应失败")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("重定向超过 %d 跳", maxRedirectHops)) {
		t.Fatalf("失败原因应指明重定向超跳数: %v", err)
	}
}
