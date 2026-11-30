package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

const (
	testUserA = "01960000-0000-7000-8000-00000000000a"
	testUserB = "01960000-0000-7000-8000-00000000000b"
	// unitTestHeader 是明显的假鉴权头（规约要求测试用明显假密钥）。
	unitTestHeader = "Bearer unit-test-mcp-token-123456"
)

// fakeStore 是内存版 store（按 user+id 隔离，模拟他人访问不到）。
type fakeStore struct {
	mu    sync.Mutex
	svcs  map[string]*McpServer // key: userID + "|" + id
	names map[string]string     // key: userID + "|" + name → id
	seq   int
}

func newFakeStore() *fakeStore {
	return &fakeStore{svcs: map[string]*McpServer{}, names: map[string]string{}}
}

func (f *fakeStore) Create(_ context.Context, s *McpServer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	if s.ID == "" {
		s.ID = fakeID(f.seq)
	}
	f.svcs[s.UserID+"|"+s.ID] = s
	f.names[s.UserID+"|"+s.Name] = s.ID
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*McpServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.svcs[userID+"|"+id]
	if !ok {
		return nil, nil
	}
	cp := *s
	return &cp, nil
}

func (f *fakeStore) List(_ context.Context, userID, q string, offset, limit int) ([]McpServer, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []McpServer
	for key, s := range f.svcs {
		if !strings.HasPrefix(key, userID+"|") {
			continue
		}
		if q != "" && !strings.Contains(s.Name, q) {
			continue
		}
		out = append(out, *s)
	}
	if out == nil {
		out = []McpServer{}
	}
	total := int64(len(out))
	if offset >= len(out) {
		return []McpServer{}, total, nil
	}
	end := offset + limit
	if end > len(out) {
		end = len(out)
	}
	return out[offset:end], total, nil
}

func (f *fakeStore) Save(_ context.Context, s *McpServer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.svcs[s.UserID+"|"+s.ID] = s
	return nil
}

// UpdateDiscoverResult 与真实 Repo 同口径：只改发现相关的列（tools/status/
// last_error/discovered_at），配置列一律不动。
func (f *fakeStore) UpdateDiscoverResult(_ context.Context, userID, id string, tools McpToolList, status string, lastErr *string, discoveredAt *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.svcs[userID+"|"+id]
	if !ok {
		return nil
	}
	s.Tools = tools
	s.Status = status
	s.LastError = lastErr
	s.DiscoveredAt = discoveredAt
	s.UpdatedAt = time.Now().UTC()
	return nil
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.svcs[userID+"|"+id]; !ok {
		return false, nil
	}
	delete(f.svcs, userID+"|"+id)
	return true, nil
}

func (f *fakeStore) ExistsName(_ context.Context, userID, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.names[userID+"|"+name]
	return ok, nil
}

// fakeID 生成测试用的固定样式 uuid（合法格式，可通过 uuid.Parse）。
func fakeID(seq int) string {
	base := "01960000-0000-7000-8000-"
	return base + fmt.Sprintf("%012x", seq)
}

// fakeRefs 是内存版引用网关：enabled[user] = 该用户启用了哪个 MCP 服务器
// （模拟 enabled_tools 里的 mcp:<服务器ID>:<工具名> 前缀引用）。
type fakeRefs struct {
	mu      sync.Mutex
	enabled map[string]map[string]struct{}
	unrefs  []string
}

func newFakeRefs() *fakeRefs {
	return &fakeRefs{enabled: map[string]map[string]struct{}{}}
}

func (f *fakeRefs) enable(userID, serverID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enabled[userID] == nil {
		f.enabled[userID] = map[string]struct{}{}
	}
	f.enabled[userID][serverID] = struct{}{}
}

func (f *fakeRefs) CountReferences(_ context.Context, userID, serverID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.enabled[userID][serverID]; ok {
		return 1, nil
	}
	return 0, nil
}

func (f *fakeRefs) Unreference(_ context.Context, userID, serverID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unrefs = append(f.unrefs, userID+"|"+serverID)
	if _, ok := f.enabled[userID][serverID]; ok {
		delete(f.enabled[userID], serverID)
		return 1, nil
	}
	return 0, nil
}

// mustCodec 构造测试加密器（明显的假主密钥：32 字节的 base64）。
func mustCodec(t *testing.T) *crypto.Codec {
	t.Helper()
	c, err := crypto.NewCodec("MDEyMzQ1Njc4OWFiY2RlZmAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatalf("构造 Codec 失败: %v", err)
	}
	return c
}

// sampleCreate 是合法创建请求。
func sampleCreate(name string) McpServerCreateRequest {
	return McpServerCreateRequest{
		Name:        name,
		Description: "文件系统 MCP 服务器",
		Transport:   TransportStreamableHTTP,
		URL:         "https://mcp.example.com/fs",
		AuthHeader:  unitTestHeader,
	}
}

// newTestService 组装带假实现的 service。
func newTestService(t *testing.T) (*Service, *fakeStore) {
	t.Helper()
	st := newFakeStore()
	return NewService(st, mustCodec(t), zerolog.Nop()), st
}

// errCode 取业务错误码（非业务错误返回 0）。
func errCode(err error) int {
	return errs.From(err).Code
}

// ---- 创建 / 读取 ----

// TestCreateEncryptsAuthHeader 创建时鉴权头加密落库，读取只有掩码。
func TestCreateEncryptsAuthHeader(t *testing.T) {
	svc, st := newTestService(t)
	dto, err := svc.Create(context.Background(), testUserA, sampleCreate("fs"))
	if err != nil {
		t.Fatal(err)
	}
	if !dto.HasAuthHeader {
		t.Fatal("has_auth_header 应为 true")
	}
	if dto.AuthHeaderMasked == nil || !strings.Contains(*dto.AuthHeaderMasked, "****") ||
		strings.Contains(*dto.AuthHeaderMasked, unitTestHeader) {
		t.Fatalf("掩码应脱敏且不含明文: %v", dto.AuthHeaderMasked)
	}
	if dto.Status != StatusNeverConnected || len(dto.Tools) != 0 {
		t.Fatalf("新建应为 never_connected 且 tools 为空: %+v", dto)
	}
	// 落库的是密文不是明文
	raw := st.svcs[testUserA+"|"+dto.ID]
	if raw.AuthHeaderEncrypted == nil || *raw.AuthHeaderEncrypted == unitTestHeader {
		t.Fatalf("落库应为密文: %v", raw.AuthHeaderEncrypted)
	}
	if raw.AuthHeaderMasked == nil || *raw.AuthHeaderMasked != *dto.AuthHeaderMasked {
		t.Fatalf("落库掩码应一致: %v", raw.AuthHeaderMasked)
	}

	// 读取：Get 返回同样的掩码，绝无明文
	got, err := svc.Get(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AuthHeaderMasked == nil || *got.AuthHeaderMasked != *dto.AuthHeaderMasked {
		t.Fatalf("Get 掩码应一致: %v", got.AuthHeaderMasked)
	}

	// 别人访问不到
	if _, err := svc.Get(context.Background(), testUserB, dto.ID); errCode(err) != errs.ErrNotFound.Code {
		t.Fatalf("他人访问应 404: %v", err)
	}
}

// TestCreateNameConflict 同用户重名 422/13601；不同用户同名允许。
func TestCreateNameConflict(t *testing.T) {
	svc, _ := newTestService(t)
	if _, err := svc.Create(context.Background(), testUserA, sampleCreate("fs")); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Create(context.Background(), testUserA, sampleCreate("fs"))
	if errCode(err) != 13601 {
		t.Fatalf("重名应 13601: %v", err)
	}
	if _, err := svc.Create(context.Background(), testUserB, sampleCreate("fs")); err != nil {
		t.Fatalf("不同用户同名应允许: %v", err)
	}
}

// TestCreateInvalidTransport transport 只允许两种，stdio 明确拒绝（13600）。
func TestCreateInvalidTransport(t *testing.T) {
	svc, _ := newTestService(t)
	for _, tp := range []string{"stdio", "websocket", ""} {
		req := sampleCreate("t")
		req.Transport = tp
		if _, err := svc.Create(context.Background(), testUserA, req); errCode(err) != 13600 {
			t.Fatalf("transport=%q 应 13600: %v", tp, err)
		}
	}
}

// TestCreateInvalidURL URL 必须是带主机名的 http(s) 地址（13600）。
func TestCreateInvalidURL(t *testing.T) {
	svc, _ := newTestService(t)
	for i, u := range []string{
		"ftp://mcp.example.com/fs", "mcp.example.com/fs", "not-a-url",
		"http:///no-host", "",
	} {
		req := sampleCreate(fmt.Sprintf("u%d", i))
		req.URL = u
		if _, err := svc.Create(context.Background(), testUserA, req); errCode(err) != 13600 {
			t.Fatalf("url=%q 应 13600: %v", u, err)
		}
	}
}

// TestCreateCodecMissing 主密钥未配置时带鉴权头创建 500/13605；
// 不带鉴权头不受影响。
func TestCreateCodecMissing(t *testing.T) {
	svc := NewService(newFakeStore(), nil, zerolog.Nop())
	_, err := svc.Create(context.Background(), testUserA, sampleCreate("a"))
	if errCode(err) != 13605 {
		t.Fatalf("应 13605: %v", err)
	}
	req := sampleCreate("b")
	req.AuthHeader = ""
	if _, err := svc.Create(context.Background(), testUserA, req); err != nil {
		t.Fatalf("无鉴权头不需要主密钥: %v", err)
	}
}

// TestUpdateAuthHeaderKeepAndReplace 更新不传 auth_header 时保留原值，
// 传了即替换。
func TestUpdateAuthHeaderKeepAndReplace(t *testing.T) {
	svc, st := newTestService(t)
	dto, err := svc.Create(context.Background(), testUserA, sampleCreate("fs"))
	if err != nil {
		t.Fatal(err)
	}
	oldEnc := *st.svcs[testUserA+"|"+dto.ID].AuthHeaderEncrypted
	oldMasked := *dto.AuthHeaderMasked

	// 只改描述：密文与掩码保留
	newDesc := "新的描述"
	up, err := svc.Update(context.Background(), testUserA, dto.ID, McpServerUpdateRequest{Description: &newDesc})
	if err != nil {
		t.Fatal(err)
	}
	if up.AuthHeaderMasked == nil || *up.AuthHeaderMasked != oldMasked {
		t.Fatalf("掩码应保留: %v", up.AuthHeaderMasked)
	}
	if *st.svcs[testUserA+"|"+dto.ID].AuthHeaderEncrypted != oldEnc {
		t.Fatal("密文应保留")
	}

	// 换鉴权头：密文与掩码替换
	up2, err := svc.Update(context.Background(), testUserA, dto.ID,
		McpServerUpdateRequest{AuthHeader: "Bearer another-unit-test-token-987654321"})
	if err != nil {
		t.Fatal(err)
	}
	if *up2.AuthHeaderMasked == oldMasked {
		t.Fatal("掩码应替换")
	}
	if *st.svcs[testUserA+"|"+dto.ID].AuthHeaderEncrypted == oldEnc {
		t.Fatal("密文应替换")
	}
}

// TestUpdateNoFields 至少要提供一个修改字段（13600）。
func TestUpdateNoFields(t *testing.T) {
	svc, _ := newTestService(t)
	dto, err := svc.Create(context.Background(), testUserA, sampleCreate("fs"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Update(context.Background(), testUserA, dto.ID, McpServerUpdateRequest{})
	if errCode(err) != 13600 {
		t.Fatalf("空更新应 13600: %v", err)
	}
}

// TestUpdateNameConflict 改名撞名 13601。
func TestUpdateNameConflict(t *testing.T) {
	svc, _ := newTestService(t)
	if _, err := svc.Create(context.Background(), testUserA, sampleCreate("a")); err != nil {
		t.Fatal(err)
	}
	dto, err := svc.Create(context.Background(), testUserA, sampleCreate("b"))
	if err != nil {
		t.Fatal(err)
	}
	newName := "a"
	if _, err := svc.Update(context.Background(), testUserA, dto.ID, McpServerUpdateRequest{Name: &newName}); errCode(err) != 13601 {
		t.Fatalf("改名撞名应 13601: %v", err)
	}
}

// ---- 删除保护 ----

// TestDeleteWithReferenceProtection 被智能体引用时 409 + agent_count，
// cascade=true 先取消引用再删除。
func TestDeleteWithReferenceProtection(t *testing.T) {
	svc, _ := newTestService(t)
	refs := newFakeRefs()
	svc.SetReferenceGateway(refs)
	dto, err := svc.Create(context.Background(), testUserA, sampleCreate("fs"))
	if err != nil {
		t.Fatal(err)
	}
	refs.enable(testUserA, dto.ID)

	// 不带 cascade：409 + data.agent_count
	err = svc.Delete(context.Background(), testUserA, dto.ID, false)
	if errCode(err) != 13604 {
		t.Fatalf("被引用删除应 13604: %v", err)
	}
	payload, ok := errs.From(err).Payload().(McpServerInUseData)
	if !ok || payload.AgentCount != 1 {
		t.Fatalf("agent_count 应为 1: %v", errs.From(err).Payload())
	}
	// 服务器还在
	if _, err := svc.Get(context.Background(), testUserA, dto.ID); err != nil {
		t.Fatalf("409 时不应删除: %v", err)
	}

	// cascade=true：先取消引用再删
	if err := svc.Delete(context.Background(), testUserA, dto.ID, true); err != nil {
		t.Fatalf("级联删除应成功: %v", err)
	}
	if len(refs.unrefs) != 1 || refs.unrefs[0] != testUserA+"|"+dto.ID {
		t.Fatalf("应先取消引用: %v", refs.unrefs)
	}
	if _, err := svc.Get(context.Background(), testUserA, dto.ID); errCode(err) != errs.ErrNotFound.Code {
		t.Fatalf("级联删除后应 404: %v", err)
	}
}

// TestDeleteNoGateway 未接线引用网关时删除不做引用检查（单测环境口径）。
func TestDeleteNoGateway(t *testing.T) {
	svc, _ := newTestService(t)
	dto, err := svc.Create(context.Background(), testUserA, sampleCreate("fs"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(context.Background(), testUserA, dto.ID, false); err != nil {
		t.Fatalf("未接线网关应直接删除: %v", err)
	}
}

// ---- 发现（service 层的状态落库与并发闸；协议细节在 discover_test.go）----

// TestDiscoverSsrfDenied 环回地址被 SSRF 防护拒绝：422/13602，且不落任何
// 状态（生产形态发现器，真实公网校验）。
func TestDiscoverSsrfDenied(t *testing.T) {
	svc, st := newTestService(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	req := sampleCreate("local")
	req.URL = up.URL // httptest 地址就是 http://127.0.0.1:port
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	_, derr := svc.Discover(context.Background(), testUserA, dto.ID)
	if errCode(derr) != 13602 {
		t.Fatalf("环回地址应 13602: %v", derr)
	}
	// 拒绝不下发连接：记录保持 never_connected
	raw := st.svcs[testUserA+"|"+dto.ID]
	if raw.Status != StatusNeverConnected || raw.LastError != nil {
		t.Fatalf("SSRF 拒绝不应改状态: %+v", raw)
	}
}

// TestDiscoverErrorKeepsTools 发现失败不进状态码口径的 service 部分：
// status=error、last_error 有中文原因、tools 保留上次成功的结果。
func TestDiscoverErrorKeepsTools(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		pages: [][]wireToolJSON{{{Name: "keep", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("flaky")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	// 第一次成功
	if _, err := svc.Discover(context.Background(), testUserA, dto.ID); err != nil {
		t.Fatal(err)
	}
	// 服务器变脸回错，再发现：200 + status=error + tools 保留
	up.setToolsError()
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatalf("发现失败不应进 HTTP 错误: %v", err)
	}
	if after.Status != StatusError || after.LastError == nil || *after.LastError == "" {
		t.Fatalf("应为 error 且有 last_error: %+v", after)
	}
	if len(after.Tools) != 1 || after.Tools[0].Name != "keep" {
		t.Fatalf("tools 应保留上次结果: %+v", after.Tools)
	}
	if after.DiscoveredAt == nil {
		t.Fatal("discovered_at 应保留上次成功时间")
	}
}

// TestDiscoverConcurrencyLimit 每用户同时最多 2 个发现，第 3 个 429/13603；
// 其它用户不受影响。
func TestDiscoverConcurrencyLimit(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		initDelay: 600 * time.Millisecond,
		pages:     [][]wireToolJSON{{{Name: "t1", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)
	url := publicStyleURL(t, up.URL)

	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		req := sampleCreate("busy-" + strconv.Itoa(i))
		req.URL = url
		dto, err := svc.Create(context.Background(), testUserA, req)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, dto.ID)
	}
	reqB := sampleCreate("free-b")
	reqB.URL = url
	dtoB, err := svc.Create(context.Background(), testUserB, reqB)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	for _, id := range ids[:2] {
		go func(serverID string) {
			defer wg.Done()
			_, _ = svc.Discover(context.Background(), testUserA, serverID)
		}(id)
	}
	time.Sleep(100 * time.Millisecond) // 等前两个发现占满该用户的闸
	_, err = svc.Discover(context.Background(), testUserA, ids[2])
	if errCode(err) != 13603 {
		t.Fatalf("并发超限应 13603: %v", err)
	}
	// 其它用户的闸是独立的
	if _, err := svc.Discover(context.Background(), testUserB, dtoB.ID); err != nil {
		t.Fatalf("其它用户不应受影响: %v", err)
	}
	wg.Wait()
	// 在途发现全部结束后闸应已释放：再来一次不并发超限（此前只等 wg，
	// 没确认闸真的回空，释放逻辑坏掉测不出来）
	for _, id := range ids[:2] {
		_, err := svc.Discover(context.Background(), testUserA, id)
		if err != nil && errCode(err) == 13603 {
			t.Fatalf("闸应在全部结束后释放: %v", err)
		}
	}
}

// TestDiscoverResolveFailureIsNotSsr 解析失败（域名打错、DNS 故障）不是
// SSRF：修复前被当成拒绝返回 422/13602、status 停在 never_connected；
// 修复后按普通连接失败落 status=error 与 last_error（P1 回归钉，注入的
// 解析器直接报错，不依赖真实 DNS）。
func TestDiscoverResolveFailureIsNotSsr(t *testing.T) {
	svc, st := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	d.allowIP = func(net.IP) bool { return true }
	d.resolve = func(context.Context, string) ([]net.IP, error) {
		return nil, errors.New("no such host")
	}
	svc.SetDiscoverer(d)
	req := sampleCreate("bad-dns")
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, derr := svc.Discover(context.Background(), testUserA, dto.ID)
	if derr != nil {
		t.Fatalf("解析失败不应进状态码（更不应是 13602）: %v", derr)
	}
	if after.Status != StatusError || after.LastError == nil {
		t.Fatalf("应落 status=error 与 last_error: %+v", after)
	}
	if !strings.Contains(*after.LastError, "解析失败") {
		t.Fatalf("last_error 应是解析失败文案: %q", *after.LastError)
	}
	raw := st.svcs[testUserA+"|"+dto.ID]
	if raw.Status != StatusError || raw.LastError == nil {
		t.Fatalf("落库应为 error: %+v", raw)
	}
}

// TestDiscoverLeakedAuthHeaderScrubbed 上游把鉴权头回显进错误信息时，
// last_error 里必须打码（假服务器回显一次，之前的用例恒真测不出来）。
func TestDiscoverLeakedAuthHeaderScrubbed(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		auth:     unitTestHeader,
		leakAuth: true,
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)
	req := sampleCreate("leak")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, derr := svc.Discover(context.Background(), testUserA, dto.ID)
	if derr != nil {
		t.Fatalf("回显错误应进 last_error: %v", derr)
	}
	if after.LastError == nil {
		t.Fatal("应有 last_error")
	}
	if strings.Contains(*after.LastError, unitTestHeader) {
		t.Fatalf("last_error 不得含鉴权头原文: %q", *after.LastError)
	}
	if !strings.Contains(*after.LastError, "******") {
		t.Fatalf("鉴权头应被替换成打码: %q", *after.LastError)
	}
}

// TestNormalizeEndpoint 端点清理只去「纯域名后」的斜杠：路径末尾的斜杠
// 保留（SSE 相对 endpoint 的解析基点随它变化，不能整行截断）。
func TestNormalizeEndpoint(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://mcp.example.com/", "https://mcp.example.com"},
		{"https://mcp.example.com", "https://mcp.example.com"},
		{"https://mcp.example.com///", "https://mcp.example.com"},
		{"https://mcp.example.com/sse/", "https://mcp.example.com/sse/"},
		{"https://mcp.example.com/fs", "https://mcp.example.com/fs"},
		{" http://mcp.example.com:8080/mcp/ ", "http://mcp.example.com:8080/mcp/"},
	}
	for _, tc := range cases {
		if got := normalizeEndpoint(tc.in); got != tc.want {
			t.Fatalf("normalizeEndpoint(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestMaskAuthHeader 掩码只留 scheme 与凭证的前 3 后 4：此前保留前 8 后 2
// 泄露偏多；短凭证整体打码；按 rune 切不产生半个多字节字符。
func TestMaskAuthHeader(t *testing.T) {
	cases := []struct {
		name   string
		header string
		want   string
	}{
		{"长 Bearer", "Bearer sk-abcdef1234567890abcdef", "Bearer sk-****cdef"},
		{"无 scheme", "abcdefghijklmnopqrstuvwxyz", "abc****wxyz"},
		{"短凭证整体打码", "Bearer short", "Bearer ******"},
		{"空串", "", "******"},
		{"多字节字符", "Bearer 甲乙丙丁戊己庚辛壬癸甲乙", "Bearer 甲乙丙****壬癸甲乙"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MaskAuthHeader(tc.header); got != tc.want {
				t.Fatalf("MaskAuthHeader(%q) = %q，期望 %q", tc.header, got, tc.want)
			}
		})
	}
}

// ---- 测试用假 MCP 服务器 ----

// wireToolJSON 是假服务器回包里的工具形状（协议驼峰字段）。
type wireToolJSON struct {
	Name        string          `json:"name"`
	Description *string         `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// streamableFake 是最小 Streamable HTTP MCP 服务器：initialize（可带
// Mcp-Session-Id、可换成 SSE 形态回）→ tools/list（按游标分页、可回
// JSON-RPC 错误、可回超限响应）→ tools/call（可回文本/非文本内容、JSON-RPC
// 错误或延迟）。可校验 Authorization 头。
type streamableFake struct {
	cfg   streamableConfig
	URL   string // 假服务器地址（httptest.Server.URL 的转发）
	mu    sync.Mutex
	calls []capturedCall // 收到的 tools/call（参数透传断言用）
}

// capturedCall 是假服务器收到的一次 tools/call。
type capturedCall struct {
	Name string
	Args json.RawMessage
}

type streamableConfig struct {
	auth       string           // 期望的 Authorization 头值；空则不校验
	initSSE    bool             // initialize 响应是否用 text/event-stream 回
	initDelay  time.Duration    // initialize 前的延迟（并发与超时测试用）
	toolsError bool             // tools/list 回 JSON-RPC 错误对象
	oversize   bool             // tools/list 回超过 1 MiB 的响应
	leakAuth   bool             // tools/list 错误信息里回显收到的 Authorization 头
	pages      [][]wireToolJSON // tools/list 的分页
	// tools/call 的回包：callRaw 非空时原样回（JSON-RPC 错误等场景），
	// 否则按 callContent/callIsError 组装；callDelay 在回包前延迟（超时用）
	callRaw     string
	callContent []wireContent
	callIsError bool
	callDelay   time.Duration
}

// capturedCalls 返回收到的 tools/call 列表。
func (f *streamableFake) capturedCalls() []capturedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]capturedCall(nil), f.calls...)
}

func newStreamableFake(t *testing.T, cfg streamableConfig) *streamableFake {
	t.Helper()
	f := &streamableFake{cfg: cfg}
	srv := httptest.NewServer(f)
	f.URL = srv.URL
	t.Cleanup(srv.Close)
	return f
}

// setToolsError 让 tools/list 开始回 JSON-RPC 错误对象（模拟服务器变脸）。
func (f *streamableFake) setToolsError() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cfg.toolsError = true
}

func (f *streamableFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.cfg.auth != "" && r.Header.Get("Authorization") != f.cfg.auth {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			Cursor    string          `json:"cursor"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	_ = json.Unmarshal(b, &req)
	switch req.Method {
	case methodInitialize:
		if f.cfg.initDelay > 0 {
			time.Sleep(f.cfg.initDelay)
		}
		payload := initResponse(req.ID)
		if f.cfg.initSSE {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(headerMcpSessionID, "sess-1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	case methodInitialized:
		w.WriteHeader(http.StatusAccepted)
	case methodToolsCall:
		f.mu.Lock()
		delay, raw, content, isErr := f.cfg.callDelay, f.cfg.callRaw, f.cfg.callContent, f.cfg.callIsError
		f.calls = append(f.calls, capturedCall{Name: req.Params.Name, Args: req.Params.Arguments})
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if raw != "" {
			_, _ = w.Write([]byte(raw))
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"content": content, "isError": isErr},
		})
		_, _ = w.Write(payload)
	case methodToolsList:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		f.mu.Lock()
		toolsError, oversize, leakAuth, pages := f.cfg.toolsError, f.cfg.oversize, f.cfg.leakAuth, f.cfg.pages
		f.mu.Unlock()
		if toolsError || leakAuth {
			msg := "method not found"
			if leakAuth {
				// 恶意/异常的上游会把请求头回显进错误信息：客户端必须把鉴权
				// 头从 last_error 里清掉
				msg = "method not found; auth was " + r.Header.Get("Authorization")
			}
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]any{"code": -32601, "message": msg},
			})
			_, _ = w.Write(payload)
			return
		}
		if oversize {
			big := strings.Repeat("a", int(maxDiscoverBodyBytes)+1024)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"big","description":"%s","inputSchema":{"type":"object"}}]}}`,
				req.ID, big)
			return
		}
		page := 0
		if req.Params.Cursor == "next" {
			page = 1
		}
		next := ""
		if page == 0 && len(pages) > 1 {
			next = "next"
		}
		_, _ = w.Write(toolsListResponse(req.ID, pages[page], next))
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// initResponse 组装 initialize 的成功响应。
func initResponse(id int64) []byte {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "fake-mcp", "version": "0.0.1"},
		},
	})
	return b
}

// toolsListResponse 组装 tools/list 的成功响应。
func toolsListResponse(id int64, tools []wireToolJSON, next string) []byte {
	result := map[string]any{"tools": tools}
	if next != "" {
		result["nextCursor"] = next
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return b
}

// sseFake 是旧式 HTTP + SSE 传输的最小 MCP 服务器：GET /sse 建立事件流并
// 先发 endpoint 事件，之后所有 JSON-RPC 响应都从这条流上按请求顺序下发；
// POST /message 收请求（202 空体回执）。响应只投递给最新建立的事件流的
// 专用通道：真实服务器把响应路由给发起请求的那条连接，旧连接不再领取
// （否则发现与调用先后建立的两条连接会互相抢消息，比真实现更容易出错）。
type sseFake struct {
	cfg sseConfig
	URL string // 假服务器地址（httptest.Server.URL 的转发）

	mu     sync.Mutex
	sessCh chan []byte // 当前（最新）事件流的响应通道；无活动会话时为 nil
}

type sseConfig struct {
	auth  string // 期望的 Authorization 头值；空则不校验
	pages [][]wireToolJSON
	// tools/call 的回包内容（从持久事件流按请求 id 下发）
	callContent []wireContent
	// strayFirst 在 endpoint 事件后先发一条 id 不匹配的响应：乱序迟到的
	// 响应应被跳过而不是当失败（P3：按 id 领取的容错口径）。
	strayFirst bool
}

func newSSEFake(t *testing.T, cfg sseConfig) *sseFake {
	t.Helper()
	f := &sseFake{cfg: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", f.handleSSE)
	mux.HandleFunc("/message", f.handlePost)
	up := httptest.NewUnstartedServer(mux)
	up.Start()
	f.URL = up.URL
	t.Cleanup(up.Close)
	return f
}

// currentSession 取当前活动会话的响应通道。
func (f *sseFake) currentSession() chan []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessCh
}

func (f *sseFake) handleSSE(w http.ResponseWriter, r *http.Request) {
	if f.cfg.auth != "" && r.Header.Get("Authorization") != f.cfg.auth {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ch := make(chan []byte, 8)
	f.mu.Lock()
	f.sessCh = ch
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		if f.sessCh == ch {
			f.sessCh = nil
		}
		f.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flush := func() {
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
	_, _ = io.WriteString(w, "event: endpoint\ndata: /message\n\n")
	flush()
	if f.cfg.strayFirst {
		// 先发一条 id 不匹配的响应：迟到的乱序响应应被跳过而不是当失败
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":999,\"result\":{\"stray\":true}}\n\n")
		flush()
	}
	for {
		select {
		case msg := <-ch:
			_, _ = io.WriteString(w, "event: message\ndata: "+string(msg)+"\n\n")
			flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (f *sseFake) handlePost(w http.ResponseWriter, r *http.Request) {
	if f.cfg.auth != "" && r.Header.Get("Authorization") != f.cfg.auth {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			Cursor    string          `json:"cursor"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	_ = json.Unmarshal(b, &req)
	dst := f.currentSession()
	switch req.Method {
	case methodInitialize:
		f.deliver(dst, initResponse(req.ID))
		w.WriteHeader(http.StatusAccepted)
	case methodInitialized:
		w.WriteHeader(http.StatusAccepted)
	case methodToolsCall:
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"content": f.cfg.callContent, "isError": false},
		})
		f.deliver(dst, payload)
		w.WriteHeader(http.StatusAccepted)
	case methodToolsList:
		page := 0
		if req.Params.Cursor == "next" {
			page = 1
		}
		next := ""
		if page == 0 && len(f.cfg.pages) > 1 {
			next = "next"
		}
		f.deliver(dst, toolsListResponse(req.ID, f.cfg.pages[page], next))
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// deliver 把响应投递给当前事件流的通道；通道满或没有活动会话时丢弃
// （不阻塞 POST 回执）。
func (f *sseFake) deliver(dst chan []byte, payload []byte) {
	if dst == nil {
		return
	}
	select {
	case dst <- payload:
	default:
	}
}

// ---- 注入与地址辅助（参照工具执行器测试的做法） ----

// injectLoopback 放宽公网判定并把所有域名指到假上游的环回地址：解析→
// 校验→拨校验过的 IP 的流程原样走，只是 httptest 的环回能过校验。
func injectLoopback(t *testing.T, d *Discoverer, upstreamURL string) {
	t.Helper()
	host, _, err := net.SplitHostPort(strings.TrimPrefix(upstreamURL, "http://"))
	if err != nil {
		t.Fatalf("解析假上游地址失败: %v", err)
	}
	ip := net.ParseIP(host)
	d.allowIP = func(net.IP) bool { return true }
	d.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{ip}, nil
	}
}

// publicStyleURL 把假上游的环回地址换成公网样式域名（端口保留），让请求
// 走注入的解析器。
func publicStyleURL(t *testing.T, upstreamURL string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(upstreamURL, "http://"))
	if err != nil {
		t.Fatalf("解析假上游端口失败: %v", err)
	}
	return "http://mcp.example.test:" + port
}

// ---- HTTP 层（路由与状态码）----

// stubVerifier 固定身份的登录校验器。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d001"}, nil
}

// newTestRouter 组装挂好当前用户身份的 gin 引擎。
func newTestRouter(t *testing.T, svc *Service, userID string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(svc, stubVerifier{userID: userID}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// doJSON 发 JSON 请求并解析统一响应包。
func doJSON(t *testing.T, r *gin.Engine, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body == nil {
		rd = bytes.NewReader(nil)
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是 JSON: %v: %s", err, w.Body.String())
		}
	}
	return w.Code, env
}

// dataOf 取响应包里的 data 对象。
func dataOf(t *testing.T, env map[string]any) map[string]any {
	t.Helper()
	d, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("响应包缺 data: %v", env)
	}
	return d
}
