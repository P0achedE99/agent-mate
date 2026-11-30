package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
)

// discover_test.go：发现协议用例——两种传输的成功路径（含分页）、鉴权头
// 随请求发出、超时、响应超限、工具与 schema 截断、JSON-RPC 错误。假服务器
// 的环回地址经注入的解析器绕过公网校验（参照工具执行器测试的做法）。

// TestDiscoverStreamableSuccess Streamable HTTP 成功路径：initialize →
// initialized → tools/list（两页游标分页）；status 置 ok、discovered_at
// 更新、last_error 清空、工具按契约形状落库。
func TestDiscoverStreamableSuccess(t *testing.T) {
	desc := "读取文件"
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		pages: [][]wireToolJSON{
			{
				{Name: "read_file", Description: &desc, InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
				{Name: "no_schema", Description: nil, InputSchema: nil},
			},
			{
				{Name: "write_file", Description: &desc, InputSchema: json.RawMessage(`{"type":"object"}`)},
			},
		},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("fs")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	if dto.DiscoveredAt != nil || dto.Status != StatusNeverConnected {
		t.Fatalf("创建后应从未连接: %+v", dto)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusOK || after.LastError != nil || after.DiscoveredAt == nil {
		t.Fatalf("应为 ok: %+v", after)
	}
	if len(after.Tools) != 3 {
		t.Fatalf("两页共 3 个工具: %+v", after.Tools)
	}
	if after.Tools[0].Name != "read_file" || after.Tools[0].Description == nil || *after.Tools[0].Description != desc {
		t.Fatalf("工具应原样透传: %+v", after.Tools[0])
	}
	if string(after.Tools[0].InputSchema) != `{"type":"object","properties":{"path":{"type":"string"}}}` {
		t.Fatalf("input_schema 应原样保存: %s", after.Tools[0].InputSchema)
	}
	// 服务器没给 inputSchema 的工具补空对象（契约要求 input_schema 是对象）
	if string(after.Tools[1].InputSchema) != `{"type":"object"}` {
		t.Fatalf("缺失 schema 应补空对象: %s", after.Tools[1].InputSchema)
	}
	if after.Tools[2].Name != "write_file" {
		t.Fatalf("第二页工具应在清单里: %+v", after.Tools[2])
	}
}

// TestDiscoverStreamableSSEResponse Streamable HTTP 允许服务器用
// text/event-stream 回响应：同样应能完成发现。
func TestDiscoverStreamableSSEResponse(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		initSSE: true,
		pages:   [][]wireToolJSON{{{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("sse-resp")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusOK || len(after.Tools) != 1 || after.Tools[0].Name != "t" {
		t.Fatalf("SSE 形态响应应成功: %+v", after)
	}
}

// TestDiscoverSSESuccess SSE 传输成功路径：GET 建流拿 endpoint，POST 收
// 请求，响应从持久流按 id 领取；分页同样工作。
func TestDiscoverSSESuccess(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newSSEFake(t, sseConfig{
		pages: [][]wireToolJSON{
			{{Name: "sse_tool", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			{{Name: "sse_tool2", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("sse")
	req.Transport = TransportSSE
	req.URL = publicStyleURL(t, up.URL) + "/sse"
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusOK || after.LastError != nil {
		t.Fatalf("SSE 发现应成功: %+v", after)
	}
	if len(after.Tools) != 2 || after.Tools[0].Name != "sse_tool" || after.Tools[1].Name != "sse_tool2" {
		t.Fatalf("SSE 工具清单不对: %+v", after.Tools)
	}
}

// TestDiscoverSendsAuthHeader 鉴权头随每个请求发出（GET 流与 POST 都带）。
func TestDiscoverSendsAuthHeader(t *testing.T) {
	t.Run("streamable", func(t *testing.T) {
		svc, _ := newTestService(t)
		d := NewDiscoverer(zerolog.Nop())
		up := newStreamableFake(t, streamableConfig{
			auth:  unitTestHeader,
			pages: [][]wireToolJSON{{{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
		})
		injectLoopback(t, d, up.URL)
		svc.SetDiscoverer(d)
		req := sampleCreate("auth-streamable")
		req.URL = publicStyleURL(t, up.URL)
		dto, err := svc.Create(context.Background(), testUserA, req)
		if err != nil {
			t.Fatal(err)
		}
		after, err := svc.Discover(context.Background(), testUserA, dto.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != StatusOK || len(after.Tools) != 1 {
			t.Fatalf("带鉴权头应发现成功: %+v", after)
		}
	})
	t.Run("sse", func(t *testing.T) {
		svc, _ := newTestService(t)
		d := NewDiscoverer(zerolog.Nop())
		up := newSSEFake(t, sseConfig{
			auth:  unitTestHeader,
			pages: [][]wireToolJSON{{{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
		})
		injectLoopback(t, d, up.URL)
		svc.SetDiscoverer(d)
		req := sampleCreate("auth-sse")
		req.Transport = TransportSSE
		req.URL = publicStyleURL(t, up.URL) + "/sse"
		dto, err := svc.Create(context.Background(), testUserA, req)
		if err != nil {
			t.Fatal(err)
		}
		after, err := svc.Discover(context.Background(), testUserA, dto.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != StatusOK || len(after.Tools) != 1 {
			t.Fatalf("带鉴权头应发现成功: %+v", after)
		}
	})
}

// TestDiscoverAuthHeaderRejected 鉴权头不对时假上游回 401：按发现失败
// 处理并记录中文原因（证明鉴权头确实随请求发出）。
func TestDiscoverAuthHeaderRejected(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{auth: "Bearer expect-" + unitTestHeader})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("wrong-auth")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, derr := svc.Discover(context.Background(), testUserA, dto.ID)
	if derr != nil {
		t.Fatalf("401 应进 last_error: %v", derr)
	}
	if after.Status != StatusError || after.LastError == nil || !strings.Contains(*after.LastError, "401") {
		t.Fatalf("应记录 401 失败: %+v", after.LastError)
	}
}

// TestDiscoverTimeout 上下文到期（单次发现总超时口径）收敛成中文超时说明。
func TestDiscoverTimeout(t *testing.T) {
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{
		initDelay: 2 * time.Second, // 远超用例的 50ms 预算
		pages:     [][]wireToolJSON{{{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
	})
	injectLoopback(t, d, up.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := d.Discover(ctx, TransportStreamableHTTP, up.URL, "")
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("应超时且中文说明: %v", err)
	}
}

// TestDiscoverBodyLimit 响应超过 1 MiB 按发现失败处理。
func TestDiscoverBodyLimit(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{oversize: true})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("big")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, derr := svc.Discover(context.Background(), testUserA, dto.ID)
	if derr != nil {
		t.Fatalf("超限应进 last_error 不进状态码: %v", derr)
	}
	if after.Status != StatusError || after.LastError == nil || !strings.Contains(*after.LastError, "1 MiB") {
		t.Fatalf("超限说明应有 1 MiB: %+v", after.LastError)
	}
}

// TestDiscoverToolsCapped 工具数截到 128；超 32 KiB 的 input_schema 整体
// 替换成合法的截断标记对象（截断产物必须是合法 JSON：此前按字节硬截出
// 未闭合的字符串，落库的 Value() 序列化失败、该服务器永远无法发现成功）。
func TestDiscoverToolsCapped(t *testing.T) {
	svc, st := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	// 130 个工具，其中一个带 40 KiB 的 schema
	tools := make([]wireToolJSON, 0, 130)
	for i := 0; i < 130; i++ {
		tools = append(tools, wireToolJSON{
			Name:        "tool_" + strconv.Itoa(i),
			InputSchema: json.RawMessage(`{"type":"object"}`),
		})
	}
	tools[5] = wireToolJSON{
		Name:        "big",
		InputSchema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("字", 20<<10) + `"}`),
	}
	up := newStreamableFake(t, streamableConfig{pages: [][]wireToolJSON{tools}})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("cap")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusOK {
		t.Fatalf("应成功: %+v", after.LastError)
	}
	if len(after.Tools) != maxTools {
		t.Fatalf("工具数应截到 %d: %d", maxTools, len(after.Tools))
	}
	var big *McpServerTool
	for i := range after.Tools {
		if after.Tools[i].Name == "big" {
			big = &after.Tools[i]
		}
	}
	if big == nil {
		t.Fatal("带大 schema 的工具应在截断后的清单里")
	}
	if string(big.InputSchema) != `{"type":"object","x-truncated":true}` {
		t.Fatalf("超限 schema 应替换成合法的截断标记对象: %s", big.InputSchema)
	}
	// 落库形态必须可序列化（jsonb 的 Value() 路径）：任一工具的 schema 不
	// 合法都会让整行写入 500
	raw := st.svcs[testUserA+"|"+dto.ID]
	if _, err := json.Marshal(toDTO(*raw)); err != nil {
		t.Fatalf("toDTO 应可完整序列化: %v", err)
	}
	if _, err := raw.Tools.Value(); err != nil {
		t.Fatalf("tools 列的 Value 应可序列化: %v", err)
	}
}

// TestDiscoverToolFieldsCapped name 截到 128 字符、description 截到 8 KiB
// （上游数据不可信，超限值不能原样进库与 DTO）。
func TestDiscoverToolFieldsCapped(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	longName := strings.Repeat("甲", 200)
	longDesc := strings.Repeat("乙", 10<<10)
	up := newStreamableFake(t, streamableConfig{
		pages: [][]wireToolJSON{{
			{Name: longName, Description: &longDesc, InputSchema: json.RawMessage(`{"type":"object"}`)},
		}},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)
	req := sampleCreate("fields-cap")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusOK || len(after.Tools) != 1 {
		t.Fatalf("应成功: %+v", after)
	}
	if utf8.RuneCountInString(after.Tools[0].Name) != maxToolNameRunes {
		t.Fatalf("name 应截到 %d 字符: %d", maxToolNameRunes, utf8.RuneCountInString(after.Tools[0].Name))
	}
	if after.Tools[0].Description == nil || len(*after.Tools[0].Description) > maxToolDescBytes {
		t.Fatalf("description 应截到 %d 字节以内: %v", maxToolDescBytes, after.Tools[0].Description)
	}
}

// TestDiscoverToolsTotalSizeCapped tools 总大小超 512 KiB 时停止收录并追加
// 截断标记（tools 是落库的 jsonb 列，总大小不设上限会被大清单撑爆行）。
func TestDiscoverToolsTotalSizeCapped(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	// 每个工具的 schema 约 8 KiB：80 个约 640 KiB，超 512 KiB 上限
	tools := make([]wireToolJSON, 0, 80)
	for i := 0; i < 80; i++ {
		tools = append(tools, wireToolJSON{
			Name:        "tool_" + strconv.Itoa(i),
			InputSchema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("丙", 4<<10) + `"}`),
		})
	}
	up := newStreamableFake(t, streamableConfig{pages: [][]wireToolJSON{tools}})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)
	req := sampleCreate("size-cap")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != StatusOK {
		t.Fatalf("应成功: %+v", after.LastError)
	}
	if len(after.Tools) == 0 {
		t.Fatal("截断后至少应保留部分工具")
	}
	last := after.Tools[len(after.Tools)-1]
	if last.Name != "[工具清单过长，已截断]" || last.Description == nil ||
		string(last.InputSchema) != `{"type":"object","x-truncated":true}` {
		t.Fatalf("末尾应有截断标记: %+v", last)
	}
	b, err := json.Marshal(after.Tools)
	if err != nil {
		t.Fatalf("截断后的清单应是合法 JSON: %v", err)
	}
	if len(b) > maxToolsJSONBytes {
		t.Fatalf("总大小应在上限附近: %d", len(b))
	}
}

// TestDiscoverJSONRPCError tools/list 回 JSON-RPC 错误对象：进 last_error。
func TestDiscoverJSONRPCError(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newStreamableFake(t, streamableConfig{toolsError: true})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)

	req := sampleCreate("err")
	req.URL = publicStyleURL(t, up.URL)
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, derr := svc.Discover(context.Background(), testUserA, dto.ID)
	if derr != nil {
		t.Fatalf("上游错误应进 last_error: %v", derr)
	}
	if after.Status != StatusError || after.LastError == nil || !strings.Contains(*after.LastError, "method not found") {
		t.Fatalf("应记录上游错误: %+v", after.LastError)
	}
}

// TestDiscoverSSEReaderGoroutineExits SSE 持久流的读取协程在通道满时不得
// 永久阻塞：服务器灌入超过通道容量的响应（客户端不读），会话关闭后协程
// 应退出（此前两处无 ctx 的阻塞发送会把协程连着响应体一起泄漏到进程结束）。
func TestDiscoverSSEReaderGoroutineExits(t *testing.T) {
	mux := http.NewServeMux()
	msgs := make(chan []byte, 128)
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flush := func() {
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		}
		_, _ = io.WriteString(w, "event: endpoint\ndata: /message\n\n")
		flush()
		for {
			select {
			case m := <-msgs:
				_, _ = io.WriteString(w, "event: message\ndata: "+string(m)+"\n\n")
				flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		if req.Method == methodInitialize {
			msgs <- initResponse(req.ID)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	up := httptest.NewUnstartedServer(mux)
	up.Start()
	t.Cleanup(up.Close)

	d := NewDiscoverer(zerolog.Nop())
	d.allowIP = func(net.IP) bool { return true }
	d.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}
	client := d.client(discoverTimeout)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	baseline := runtime.NumGoroutine()
	sess, err := d.beginSession(ctx, client, TransportSSE, up.URL+"/sse", "", verbDiscover)
	if err != nil {
		t.Fatalf("握手应成功: %v", err)
	}
	// 灌入远超通道容量（8）的响应，客户端不读：读取协程应卡在发送上
	for i := 0; i < 40; i++ {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 100 + i,
			"result": map[string]any{"filler": strings.Repeat("x", 64)},
		})
		msgs <- payload
		time.Sleep(2 * time.Millisecond)
	}
	// 关会话（关响应体 + 解除发送阻塞）：协程必须退出
	sess.close()
	cancel()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline+1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("SSE 读取协程应在会话关闭后退出: baseline=%d now=%d", baseline, runtime.NumGoroutine())
}

// TestDiscoverSSESkipsMismatchedID 持久流上先到的乱序响应（id 不匹配）应
// 被跳过而不是把本次调用判失败：服务器可能对早先断掉的请求补投递响应。
func TestDiscoverSSESkipsMismatchedID(t *testing.T) {
	svc, _ := newTestService(t)
	d := NewDiscoverer(zerolog.Nop())
	up := newSSEFake(t, sseConfig{
		strayFirst: true,
		pages:      [][]wireToolJSON{{{Name: "t", InputSchema: json.RawMessage(`{"type":"object"}`)}}},
	})
	injectLoopback(t, d, up.URL)
	svc.SetDiscoverer(d)
	req := sampleCreate("stray")
	req.Transport = TransportSSE
	req.URL = publicStyleURL(t, up.URL) + "/sse"
	dto, err := svc.Create(context.Background(), testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	after, err := svc.Discover(context.Background(), testUserA, dto.ID)
	if err != nil {
		t.Fatalf("乱序响应应被跳过并完成发现: %v", err)
	}
	if after.Status != StatusOK || len(after.Tools) != 1 || after.Tools[0].Name != "t" {
		t.Fatalf("跳过乱序响应后应成功: %+v", after)
	}
}
