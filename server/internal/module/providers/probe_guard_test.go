package providers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// probe_guard_test.go：连通性探测的 SSRF 回归钉——探测客户端不跟随重定向
// （302 到内网按「模型服务返回错误」处理而不是成功）、拨号目标落在内网/
// 环回/链路本地/云元数据时被拒。本包 TestMain 已关 netguard 全局校验，
// 需要真实校验的用例用 EnableForTests 临时打开。

func newProbeService(t *testing.T) *Service {
	t.Helper()
	return NewService(newFakeStore(), mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.Nop())
}

// TestProbeModelsDoesNotFollowRedirects 探测上游对 /models 回 302 指向
// 云元数据样式的内网地址：不跟随、不判成功。若跟随，目标是 200，探测会被
// 判成功——那正是盲 SSRF（内网探测预言机）的成因。
func TestProbeModelsDoesNotFollowRedirects(t *testing.T) {
	var targetHits int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&targetHits, 1)
		// 模拟云元数据端点的成功响应：若被跟随，探测会按 200 判成功
		_, _ = io.WriteString(w, "instance-id-secret-data")
	}))
	defer target.Close()

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			http.Redirect(w, r, target.URL+"/latest/meta-data/", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer up.Close()

	svc := newProbeService(t)
	ep := llm.Endpoint{Type: llm.TypeOpenAICompatible, BaseURL: up.URL, APIKey: "unit-test-secret"}
	err := svc.probeModelsEndpoint(context.Background(), ep)
	if err == nil {
		t.Fatal("302 响应不应判为探测成功")
	}
	be := errs.From(err)
	if be == nil || !strings.Contains(be.UserMsg, "模型服务返回 302") {
		t.Fatalf("302 应按「模型服务返回错误」分类且带状态码，得到 %v", err)
	}
	if atomic.LoadInt32(&targetHits) != 0 {
		t.Fatalf("不得跟随重定向到目标地址，实际请求 %d 次", targetHits)
	}
}

// TestProbeModelsRejectsInternalDialTargets 打开真实校验后，探测的拨号目标
// 落在内网/环回/链路本地/云元数据时一律被拒——覆盖创建渠道时解析失败被
// 放行、之后地址解析到内网的场景（拨号那一刻一定校验）。拒绝必须可识别为
// ErrDenied：只断言 err != nil 时端口未监听的连接拒绝也能蒙混过关。探测的
// 业务错误会把底层错误压成文案（哨兵不再可查），所以在传输层客户端上逐个
// 目标核对哨兵。
func TestProbeModelsRejectsInternalDialTargets(t *testing.T) {
	netguard.EnableForTests()
	defer netguard.DisableForTests()

	svc := newProbeService(t)
	ctx := context.Background()
	for _, addr := range []string{
		"http://127.0.0.1:9100",
		"http://localhost:8000",
		"http://[::1]:8000",
		"http://10.0.0.5/v1",
		"http://192.168.1.10/v1",
		"http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		ep := llm.Endpoint{Type: llm.TypeOpenAICompatible, BaseURL: addr, APIKey: "unit-test-secret"}
		if err := svc.probeModelsEndpoint(ctx, ep); err == nil {
			t.Fatalf("内网目标 %s 的探测应被拒绝", addr)
		}
		req, rerr := http.NewRequest(http.MethodGet, addr, nil)
		if rerr != nil {
			t.Fatal(rerr)
		}
		_, derr := svc.httpCli.Do(req)
		if derr == nil || !errors.Is(derr, netguard.ErrDenied) {
			t.Fatalf("内网目标 %s 应在拨号层被拒并给出 ErrDenied: %v", addr, derr)
		}
	}
}

// TestProbeModelsStillWorksOnReachableUpstream 校验关闭（测试进程默认态）时，
// 可达上游的 200 探测照常成功、401 照常按密钥无效分类：安全客户端不改变
// 既有状态码语义。
func TestProbeModelsStillWorksOnReachableUpstream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer unit-test-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer up.Close()

	svc := newProbeService(t)
	ep := llm.Endpoint{Type: llm.TypeOpenAICompatible, BaseURL: up.URL, APIKey: "unit-test-secret"}
	if err := svc.probeModelsEndpoint(context.Background(), ep); err != nil {
		t.Fatalf("200 上游探测应成功: %v", err)
	}

	bad := ep
	bad.APIKey = "wrong-key"
	err := svc.probeModelsEndpoint(context.Background(), bad)
	be := errs.From(err)
	if be == nil || be.HTTP != 403 {
		t.Fatalf("401 应按密钥无效（403）分类，得到 %v", err)
	}
}

// TestProbeClientTimeout 探测客户端有整体超时（30 秒），挂死的上游不会拖住
// 测试请求（这里用缩短的客户端实例验证行为存在，不等真实 30 秒）。
func TestProbeClientTimeout(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release // 挂住不回
	}))
	defer up.Close()
	defer close(release)

	svc := newProbeService(t)
	tr := svc.httpCli.Transport.(*http.Transport)
	svc.httpCli = &http.Client{Transport: tr, Timeout: 300 * time.Millisecond, CheckRedirect: svc.httpCli.CheckRedirect}

	ep := llm.Endpoint{Type: llm.TypeOpenAICompatible, BaseURL: up.URL, APIKey: "unit-test-secret"}
	if err := svc.probeModelsEndpoint(context.Background(), ep); err == nil {
		t.Fatal("挂死的上游应超时失败")
	}
}

// TestListOnlyReturnsOwnProviders 渠道列表只返回用户自己的渠道
// （全局渠道概念已移除；他人渠道不可见）。
func TestListOnlyReturnsOwnProviders(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.Nop())
	ctx := context.Background()

	own, err := svc.Create(ctx, unitTestUser, sampleCreate("自有渠道"))
	if err != nil {
		t.Fatal(err)
	}
	// 模拟他人渠道（迁移前的存量全局行归还原主后同样是「别人」的渠道）
	other := sampleCreate("他人渠道")
	enc, masked, cerr := svc.encryptKey("sk-other-unit-test-abcdef", "01970000-0000-7000-8000-00000000ffff")
	if cerr != nil {
		t.Fatal(cerr)
	}
	otherRow := Provider{
		ID:              "01970000-0000-7000-8000-00000000ffff",
		UserID:          nil, // 历史全局行（user_id 为 NULL）
		Name:            other.Name,
		Type:            other.Type,
		BaseURL:         normalizeBaseURL(other.BaseURL),
		APIKeyEncrypted: enc,
		APIKeyMasked:    masked,
		Capabilities:    CapabilityList(other.Capabilities),
		Models:          toModelRecords(other.Models),
		Status:          statusEnabled,
	}
	st.Create(ctx, &otherRow)

	rows, total, err := svc.List(ctx, unitTestUser, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ID != own.ID {
		t.Fatalf("列表只应返回本人的渠道，得到 total=%d rows=%v", total, rows)
	}
	if rows[0].APIKeyMasked != MaskKey("sk-unit-test-1234567890abcdef") {
		t.Fatalf("自有渠道应保持原掩码，得到 %q", rows[0].APIKeyMasked)
	}
}
