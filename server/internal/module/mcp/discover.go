package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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

// 发现与工具调用的约束（契约与任务口径）：
//   - 单次发现总超时 15 秒，对话里单次工具调用总超时 30 秒；
//   - 响应体上限 1 MiB（每个 HTTP 响应 / 每条 SSE 事件）；
//   - 工具数上限 128，单个 name 截到 128 字符、description 截到 8 KiB、
//     单个 input_schema 超 32 KiB 整体替换为带截断标记的空对象，
//     tools 总大小上限 512 KiB（超出后停止收录并追加截断标记）；
//   - 连接必须走安全客户端（netguard：解析→逐 IP 公网校验→拨校验过的 IP）。
const (
	discoverTimeout      = 15 * time.Second
	maxDiscoverBodyBytes = int64(1 << 20) // 1 MiB
	maxTools             = 128
	maxSchemaBytes       = 32 << 10  // 32 KiB
	maxListPages         = 32        // tools/list 分页轮数上限（防服务器用游标拖时间）
	maxToolNameRunes     = 128       // 契约 McpServerTool.name 的 maxLength
	maxToolDescBytes     = 8 << 10   // 单个 description 上限
	maxToolsJSONBytes    = 512 << 10 // tools 列的落库总大小上限
)

// callToolTimeout 是对话里单次工具调用的总超时。用变量便于测试缩短
// （生产 30 秒，与超时文案里的秒数一致）。
var callToolTimeout = 30 * time.Second

// MCP 传输的 JSON-RPC 方法名与握手参数（协议版本取 2024-11-05：Streamable
// HTTP 与 SSE 传输都支持的基线）。
const (
	methodInitialize   = "initialize"
	methodInitialized  = "notifications/initialized"
	methodToolsList    = "tools/list"
	methodToolsCall    = "tools/call"
	mcpProtocolVersion = "2024-11-05"
	mcpClientName      = "agentmate"
	mcpClientVersion   = "1.0.0"
	headerMcpSessionID = "Mcp-Session-Id"
	// headerMcpProtocolVersion 是 initialize 之后的请求都应携带的协议版本头
	// （Streamable HTTP 规范：服务器按它识别本轮会话用的协议版本）。
	headerMcpProtocolVersion = "Mcp-Protocol-Version"
)

// 流程动词：错误文案按场景区分（发现的 last_error 与工具调用给模型的说明），
// 超时预算秒数也随之不同。
const (
	verbDiscover = "发现"
	verbCall     = "调用"
)

// Discoverer 是带 SSRF 防护的 MCP 工具发现器：协议只用标准库实现
// （JSON-RPC 2.0），不引第三方 SDK。
//
//   - Streamable HTTP：POST 端点，Accept 同时带 json 与 event-stream（服务器
//     可以任选其一回响应）；先 initialize，再发 initialized 通知，再 tools/list
//     （处理 nextCursor 分页）；会话经 Mcp-Session-Id 响应头保持。
//   - SSE：GET 端点建立事件流，等 endpoint 事件拿到后续 POST 的地址；请求
//     仍走 POST，响应从这条持久事件流上按 JSON-RPC id 领取（部分实现也直接
//     在 POST 响应体里回 JSON，两种都兼容）。
//
// resolve / allowIP / rawDial 供测试注入（httptest 的假上游是环回地址，真实
// 校验必拒；注入后解析→校验→拨校验过的 IP 的流程原样走）。生产构造全部为 nil。
type Discoverer struct {
	logger  zerolog.Logger
	resolve func(ctx context.Context, host string) ([]net.IP, error)
	allowIP func(net.IP) bool
	rawDial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewDiscoverer 构造发现器（生产用：真实解析与公网校验）。
func NewDiscoverer(logger zerolog.Logger) *Discoverer {
	return &Discoverer{logger: logger.With().Str("module", "mcp").Logger()}
}

// client 构造安全 HTTP 客户端：不跟随重定向（3xx 按失败处理，避免跨源把
// 鉴权头带去别处），超时即单次流程（发现或工具调用）的总超时。
func (d *Discoverer) client(timeout time.Duration) *http.Client {
	return netguard.NewSafeClient(timeout, true, netguard.DialHooks{
		Resolve: d.resolve, AllowIP: d.allowIP, RawDial: d.rawDial,
	})
}

// Discover 连接 MCP 服务器并拉取工具清单。失败返回错误：SSRF 拒绝可经
// errors.Is(err, netguard.ErrDenied) 识别（上层转 422/13602），其余转成
// status=error 的中文 last_error。
func (d *Discoverer) Discover(ctx context.Context, transport, endpoint, authHeader string) ([]McpServerTool, error) {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	client := d.client(discoverTimeout)
	sess, err := d.beginSession(ctx, client, transport, endpoint, authHeader, verbDiscover)
	if err != nil {
		return nil, err
	}
	defer sess.close()
	return d.listTools(ctx, client, sess.postURL, authHeader, sess.session, sess.in)
}

// CallTool 在指定 MCP 服务器上执行一次工具调用（tools/call）：与发现共用
// 同一套握手与传输实现，总超时 30 秒。结果归一成文本内容与非文本内容计数；
// 服务器把结果标记为失败（isError）时按失败处理。SSRF 拒绝同样可经
// errors.Is(err, netguard.ErrDenied) 识别。
func (d *Discoverer) CallTool(ctx context.Context, transport, endpoint, authHeader, toolName string, args json.RawMessage) (*toolCallOutcome, error) {
	ctx, cancel := context.WithTimeout(ctx, callToolTimeout)
	defer cancel()
	client := d.client(callToolTimeout)
	sess, err := d.beginSession(ctx, client, transport, endpoint, authHeader, verbCall)
	if err != nil {
		return nil, err
	}
	defer sess.close()
	// 模型给的参数必须原样透传；非法 JSON 按空对象传（服务器侧参数校验会拒绝）
	if len(args) == 0 || !json.Valid(args) {
		args = json.RawMessage("{}")
	}
	params := map[string]any{"name": toolName, "arguments": args}
	resp, _, err := d.call(ctx, client, sess.postURL, authHeader, sess.session, 2, methodToolsCall, params, sess.in, true, verbCall)
	if err != nil {
		return nil, err
	}
	var res toolsCallResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		return nil, errors.New("tools/call 响应格式不正确")
	}
	return &toolCallOutcome{content: res.Content, isError: res.IsError}, nil
}

// mcpSession 是完成 initialize 握手后的会话材料：后续请求的 POST 地址与
// 服务器下发的 Mcp-Session-Id；SSE 传输还有一条持久事件流（in 同时承载
// 匹配响应与流关闭错误），用完要经 close 关闭底层连接（Streamable HTTP
// 的 close 会发 DELETE 终止会话）。
type mcpSession struct {
	postURL string
	session string
	in      <-chan sseIn
	close   func()
}

// beginSession 建立传输连接并完成 initialize → initialized 握手，返回后续
// 请求的会话。两种传输的握手流程一致（Streamable HTTP 的 POST 地址即端点；
// SSE 先从 endpoint 事件拿地址），发现与工具调用共用这一段协议代码。
// Streamable HTTP 的会话用完发 DELETE 终止（服务器据此释放会话资源）。
func (d *Discoverer) beginSession(ctx context.Context, client *http.Client, transport, endpoint, auth, verb string) (*mcpSession, error) {
	switch transport {
	case TransportStreamableHTTP:
		_, session, err := d.call(ctx, client, endpoint, auth, "", 1, methodInitialize, initializeParams, nil, false, verb)
		if err != nil {
			return nil, err
		}
		if err := d.notify(ctx, client, endpoint, auth, session, methodInitialized, verb); err != nil {
			return nil, err
		}
		return &mcpSession{postURL: endpoint, session: session, close: func() {
			d.terminateSession(client, endpoint, auth, session)
		}}, nil
	case TransportSSE:
		return d.beginSessionSSE(ctx, client, endpoint, auth, verb)
	default:
		return nil, errors.New("不支持的传输协议")
	}
}

// terminateSession 发 DELETE 终止 Streamable HTTP 会话（规范口径：客户端
// 决定会话结束时向端点发带 Mcp-Session-Id 的 DELETE）。尽力而为：短超时、
// 任何失败都忽略——会话由服务器超时回收，终止失败不影响本次流程结果。
func (d *Discoverer) terminateSession(client *http.Client, endpoint, auth, session string) {
	if session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set(headerMcpSessionID, session)
	req.Header.Set(headerMcpProtocolVersion, mcpProtocolVersion)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscoverBodyBytes))
	_ = resp.Body.Close()
}

// beginSessionSSE 是 SSE 传输的握手：GET 端点建立事件流等 endpoint 事件拿到
// 后续 POST 的地址；之后的响应都从这条持久流上按 JSON-RPC id 领取（部分实现
// 也直接在 POST 响应体里回 JSON，两种都兼容）。
func (d *Discoverer) beginSessionSSE(ctx context.Context, client *http.Client, endpoint, auth, verb string) (*mcpSession, error) {
	resp, err := d.openSSE(ctx, client, endpoint, auth, verb)
	if err != nil {
		return nil, err
	}
	events := newSSEStream(resp.Body)
	var postURL string
	for {
		ev, ok := events.next()
		if !ok {
			resp.Body.Close()
			return nil, streamClosedError(events, "事件流在收到端点地址前已关闭")
		}
		if ev.name == "endpoint" {
			if postURL = resolveEndpoint(endpoint, ev.data); postURL == "" {
				resp.Body.Close()
				return nil, errors.New("事件流里的端点地址不合法")
			}
			break
		}
		// 其余事件（注释、日志等）在握手前没有用处，跳过
	}

	// endpoint 之后的响应都从这条持久流上来：后台把事件转进通道，请求发出后
	// 按 JSON-RPC id 领取（in 同时承载流关闭错误）。通道满时发送随 stop/ctx
	// 退出：否则一次超量的响应会把协程永久卡在发送上，连着响应体一起泄漏。
	stop := make(chan struct{})
	in := make(chan sseIn, 8)
	go func() {
		for {
			ev, ok := events.next()
			if !ok {
				select {
				case in <- sseIn{err: streamClosedError(events, "事件流已关闭")}:
				case <-stop:
				case <-ctx.Done():
				}
				close(in)
				return
			}
			if ev.data == "" {
				continue
			}
			var m jsonRpcResponse
			if err := json.Unmarshal([]byte(ev.data), &m); err != nil {
				continue // 非 JSON-RPC 消息（日志等）忽略
			}
			if m.Result == nil && m.Error == nil {
				continue // 服务器发来的通知/请求，不是对本端请求的响应
			}
			select {
			case in <- sseIn{msg: &m}:
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	_, session, err := d.call(ctx, client, postURL, auth, "", 1, methodInitialize, initializeParams, in, false, verb)
	if err != nil {
		close(stop)
		resp.Body.Close()
		return nil, err
	}
	if err := d.notify(ctx, client, postURL, auth, session, methodInitialized, verb); err != nil {
		close(stop)
		resp.Body.Close()
		return nil, err
	}
	return &mcpSession{postURL: postURL, session: session, in: in, close: func() {
		close(stop) // 先解除后台协程的发送阻塞，再关流
		resp.Body.Close()
	}}, nil
}

// streamClosedError 组装「事件流提前结束」的错误：底层读取出错（超长事件、
// 网络中断）时给出准确原因，正常关流才用调用方给的默认文案。
func streamClosedError(events *sseStream, fallback string) error {
	if err := events.errOf(); err != nil {
		return err
	}
	return errors.New(fallback)
}

// ---- JSON-RPC 2.0 消息 ----

// jsonRpcRequest 是发出的请求；通知（无 id）用通知专用结构，避免 id 出现。
type jsonRpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// jsonRpcNotification 是通知（JSON-RPC 2.0 规定通知不带 id）。
type jsonRpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// jsonRpcResponse 是收到的响应；ID 保留原始 JSON 便于与请求精确比对
// （id 规定是整数或字符串，这里自己发的一律是整数）。
type jsonRpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *jsonRpcError   `json:"error"`
}

// jsonRpcError 是响应里的 error 对象。
type jsonRpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// sseIn 是持久 SSE 流上的一条投递：匹配的响应或流关闭错误。
type sseIn struct {
	msg *jsonRpcResponse
	err error
}

// toolsListResult 是 tools/list 的 result。
type toolsListResult struct {
	Tools      []wireTool `json:"tools"`
	NextCursor string     `json:"nextCursor"`
}

// toolsCallResult 是 tools/call 的 result：content 是内容数组（文本、图片、
// 资源等）；isError 为 true 表示工具执行失败（协议调用本身成功）。
type toolsCallResult struct {
	Content []wireContent `json:"content"`
	IsError bool          `json:"isError"`
}

// wireContent 是 content 数组的一个元素：文本内容只取 text，其余类型只计数。
type wireContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// toolCallOutcome 是一次工具调用的归一结果。
type toolCallOutcome struct {
	content []wireContent
	isError bool
}

// wireTool 是 tools/list 里的一个工具（MCP 协议字段为驼峰 inputSchema，
// 落库前转成契约的 input_schema）。
type wireTool struct {
	Name        string          `json:"name"`
	Description *string         `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// initializeParams 是 initialize 握手参数：只声明客户端身份，不申请任何
// 服务端能力（发现只需要 tools）。
var initializeParams = map[string]any{
	"protocolVersion": mcpProtocolVersion,
	"capabilities":    map[string]any{},
	"clientInfo":      map[string]any{"name": mcpClientName, "version": mcpClientVersion},
}

// ---- 请求的发送与响应领取 ----

// listTools 拉取工具清单，处理 nextCursor 分页；工具数截到 maxTools，
// tools 总大小截到 maxToolsJSONBytes（超出后停止收录并追加截断标记，
// tools 列是落库的 jsonb，不设总上限会被大清单撑爆行）。in 为 nil 时响应
// 从 POST 体领取（Streamable HTTP），否则从持久 SSE 流领取。
func (d *Discoverer) listTools(ctx context.Context, client *http.Client, endpoint, auth, session string, in <-chan sseIn) ([]McpServerTool, error) {
	tools := make([]McpServerTool, 0, 8)
	totalBytes := 0
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxListPages {
			return nil, errors.New("工具清单分页轮数过多，已中止")
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		resp, _, err := d.call(ctx, client, endpoint, auth, session, int64(page+2), methodToolsList, params, in, true, verbDiscover)
		if err != nil {
			return nil, err
		}
		var res toolsListResult
		if err := json.Unmarshal(resp.Result, &res); err != nil {
			return nil, errors.New("tools/list 响应格式不正确")
		}
		for _, wt := range res.Tools {
			if len(tools) >= maxTools {
				return tools, nil // 超过上限截断（契约允许的上限即终点）
			}
			tool := toServerTool(wt)
			size, serr := toolJSONSize(tool)
			if serr != nil {
				return nil, errors.New("工具清单序列化失败")
			}
			if totalBytes+size > maxToolsJSONBytes {
				tools = append(tools, truncatedToolsMarker(len(tools)))
				return tools, nil
			}
			totalBytes += size
			tools = append(tools, tool)
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return tools, nil
}

// toolJSONSize 返回一个工具落库形态的 JSON 大小（估算 tools 列的占用）。
func toolJSONSize(t McpServerTool) (int, error) {
	b, err := json.Marshal(t)
	if err != nil {
		return 0, err
	}
	return len(b), nil
}

// truncatedToolsMarker 是 tools 总大小超限的收尾标记：一个不会与真实工具
// 混淆的占位条目（input_schema 用 x-truncated 标记，与单个 schema 截断
// 同一约定），让用户在清单里直接看到「还有工具没有收录」。
func truncatedToolsMarker(kept int) McpServerTool {
	desc := "工具清单过大，仅保存了前 " + strconv.Itoa(kept) + " 个工具，其余未收录"
	return McpServerTool{
		Name:        "[工具清单过长，已截断]",
		Description: &desc,
		InputSchema: json.RawMessage(`{"type":"object","x-truncated":true}`),
	}
}

// call 发一条 JSON-RPC 请求并领取响应。in 为 nil 时（Streamable HTTP）从
// 本次 POST 的响应体领取（application/json 直读；text/event-stream 则在该
// 响应流里找匹配 id 的消息）；in 非 nil 时（SSE 传输）POST 响应体里没有
// 匹配响应就等持久事件流。afterInit 表示本次请求在 initialize 之后：这样的
// 请求按规范带 Mcp-Protocol-Version 头。返回的 session 是响应头下发的
// Mcp-Session-Id（可能为空）。notify 之外的所有消息都走这里。verb 是流程
// 动词（错误文案按场景区分：发现 / 调用）。
func (d *Discoverer) call(ctx context.Context, client *http.Client, endpoint, auth, session string, id int64, method string, params any, in <-chan sseIn, afterInit bool, verb string) (*jsonRpcResponse, string, error) {
	body, err := json.Marshal(jsonRpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, session, errors.New("请求序列化失败")
	}
	resp, err := d.post(ctx, client, endpoint, auth, session, body, afterInit, verb)
	if err != nil {
		return nil, session, err
	}
	if sess := resp.Header.Get(headerMcpSessionID); sess != "" {
		session = sess
	}
	ct := resp.Header.Get("Content-Type")

	// 响应走 SSE 流（Streamable HTTP 允许）：在这条响应流里找匹配 id 的消息
	if strings.Contains(ct, "text/event-stream") {
		defer resp.Body.Close()
		m, err := waitResponseByID(newSSEStream(resp.Body), id)
		return m, session, err
	}

	raw, rerr := readLimitedBody(resp.Body, maxDiscoverBodyBytes, verb)
	resp.Body.Close()
	if rerr != nil {
		return nil, session, rerr
	}
	if m := inlineResponse(raw, id); m != nil {
		m2, err := checkResponse(m, id)
		return m2, session, err
	}
	// POST 响应体里没有匹配响应（可能是 202 空体回执）：SSE 传输从持久流等
	if in == nil {
		return nil, session, errors.New("MCP 服务器未返回响应")
	}
	// 持久流上可能有先前请求的迟到响应：id 不匹配的跳过继续等（流关闭或
	// 上下文到期才放弃），不把乱序当失败
	for {
		select {
		case <-ctx.Done():
			return nil, session, discoverTimeoutError(ctx, verb)
		case item, ok := <-in:
			if !ok {
				return nil, session, errors.New("事件流已关闭")
			}
			if item.err != nil {
				return nil, session, item.err
			}
			if !matchID(item.msg, id) {
				continue
			}
			m, err := checkResponse(item.msg, id)
			return m, session, err
		}
	}
}

// notify 发一条通知（无 id，无响应）。服务器按约定回 202（或 200 空体），
// 内容不解析；非 2xx 视为失败。通知都发生在 initialize 之后，带协议版本头。
func (d *Discoverer) notify(ctx context.Context, client *http.Client, endpoint, auth, session, method, verb string) error {
	body, err := json.Marshal(jsonRpcNotification{JSONRPC: "2.0", Method: method})
	if err != nil {
		return errors.New("请求序列化失败")
	}
	resp, err := d.post(ctx, client, endpoint, auth, session, body, true, verb)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscoverBodyBytes))
	return nil
}

// post 发出 POST 请求并做状态码把关：不跟随重定向，3xx 与 4xx/5xx 一律
// 按流程失败处理（文案不回显上游原文，避免夹带怪字符进 last_error）。
// afterInit 为 true 时按规范带 Mcp-Protocol-Version 头。
func (d *Discoverer) post(ctx context.Context, client *http.Client, endpoint, auth, session string, body []byte, afterInit bool, verb string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("端点地址不合法")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if session != "" {
		req.Header.Set(headerMcpSessionID, session)
	}
	if afterInit {
		req.Header.Set(headerMcpProtocolVersion, mcpProtocolVersion)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, describeTransportError(ctx, err, verb)
	}
	if resp.StatusCode >= 300 {
		n := resp.StatusCode
		resp.Body.Close()
		return nil, fmt.Errorf("MCP 服务器返回了状态码 %d", n)
	}
	return resp, nil
}

// openSSE 建立 SSE 传输的事件流（GET + Accept: text/event-stream）。
func (d *Discoverer) openSSE(ctx context.Context, client *http.Client, endpoint, auth, verb string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("端点地址不合法")
	}
	req.Header.Set("Accept", "text/event-stream")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, describeTransportError(ctx, err, verb)
	}
	if resp.StatusCode >= 300 {
		n := resp.StatusCode
		resp.Body.Close()
		return nil, fmt.Errorf("MCP 服务器返回了状态码 %d", n)
	}
	return resp, nil
}

// inlineResponse 从 POST 响应体里解析出匹配 id 的响应（部分实现直接在
// POST 响应里回 JSON）；解析不出或 id 不匹配返回 nil（交由持久流兜底）。
func inlineResponse(raw []byte, id int64) *jsonRpcResponse {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var m jsonRpcResponse
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if !matchID(&m, id) {
		return nil
	}
	return &m
}

// waitResponseByID 在一条 SSE 流里找匹配 id 的响应（Streamable HTTP 用
// SSE 回响应时，流里是单个响应；读到流尾都没有按失败处理）。
func waitResponseByID(events *sseStream, id int64) (*jsonRpcResponse, error) {
	for {
		ev, ok := events.next()
		if !ok {
			return nil, errors.New("MCP 服务器未返回响应")
		}
		if ev.data == "" {
			continue
		}
		var m jsonRpcResponse
		if err := json.Unmarshal([]byte(ev.data), &m); err != nil {
			continue
		}
		if matchID(&m, id) {
			return checkResponse(&m, id)
		}
	}
}

// matchID 判断响应的 id 是否与请求匹配（自己发的 id 一律是整数）。
func matchID(m *jsonRpcResponse, id int64) bool {
	if len(m.ID) == 0 {
		return false
	}
	var n int64
	if err := json.Unmarshal(m.ID, &n); err != nil {
		return false
	}
	return n == id
}

// errUpstreamRejected 是「服务器回了 JSON-RPC 错误对象」的哨兵：错误原文
// 是上游数据，可能夹带注入内容——发现路径把它（截断）记进 last_error，
// 工具调用路径经 errors.Is 识别后只回固定中文说明，原文只进日志。
var errUpstreamRejected = errors.New("MCP 服务器返回错误")

// checkResponse 校验响应：错误对象转成中文说明（上游原文截断，防夹带怪
// 字符进 last_error）；缺 result 视为格式不正确。
func checkResponse(m *jsonRpcResponse, id int64) (*jsonRpcResponse, error) {
	if m.Error != nil {
		msg := m.Error.Message
		if utf8.RuneCountInString(msg) > 200 {
			msg = string([]rune(msg)[:200]) + "…"
		}
		return nil, fmt.Errorf("%w：%s", errUpstreamRejected, msg)
	}
	if m.Result == nil {
		return nil, errors.New("MCP 服务器响应缺少 result")
	}
	return m, nil
}

// toServerTool 把协议里的工具转成落库形态，并按上限收敛（上游数据不可信，
// 超限值会一路撑到数据库层）：
//   - name 截到 128 字符（契约 maxLength）；空名截完仍是空时给占位名；
//   - description 超 8 KiB 按字节截（UTF-8 字符边界收），仍可为 null；
//   - input_schema 缺失或 null 补空对象；超 32 KiB 不做半截 JSON（截断产物
//     不是合法 JSON，落库的 Value() 会序列化失败、该服务器永远无法发现成功），
//     整体替换为带 x-truncated 标记的空对象。
func toServerTool(wt wireTool) McpServerTool {
	name := truncateRunes(wt.Name, maxToolNameRunes)
	if name == "" {
		name = "[未命名工具]"
	}
	var desc *string
	if wt.Description != nil {
		d := truncateBytes(*wt.Description, maxToolDescBytes)
		desc = &d
	}
	schema := wt.InputSchema
	if len(schema) == 0 || string(bytes.TrimSpace(schema)) == "null" {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	if len(schema) > maxSchemaBytes {
		schema = json.RawMessage(`{"type":"object","x-truncated":true}`)
	}
	// 服务器给的 schema 可能不是 JSON 对象（协议要求是，但上游数据不可信）：
	// 非对象一律换成空对象，保证落库的 jsonb 合法且 input_schema 是对象
	if !jsonIsObject(schema) {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	return McpServerTool{Name: name, Description: desc, InputSchema: schema}
}

// truncateRunes 按字符数截断（按 rune 切，不产生半个多字节字符）。
func truncateRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)
	return string(rs[:n])
}

// truncateBytes 按字节数截断并收到 UTF-8 字符边界（截后的内容可能切断
// 多字节字符，逐字节回退到合法边界）。
func truncateBytes(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	cut := s[:n]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// jsonIsObject 判断一段 JSON 是否为对象（协议要求 input_schema 是对象）。
func jsonIsObject(raw json.RawMessage) bool {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false
	}
	_, ok := v.(map[string]any)
	return ok
}

// ---- SSE 流解析 ----

// sseEvent 是一个 SSE 事件（event 名可为空；多行 data 用换行拼接）。
type sseEvent struct {
	name string
	data string
}

// sseStream 按 SSE 格式（text/event-stream）逐事件读取。
type sseStream struct {
	sc *bufio.Scanner
}

// newSSEStream 构造流读取器；单事件（一行）上限 1 MiB。
func newSSEStream(r io.Reader) *sseStream {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), int(maxDiscoverBodyBytes))
	return &sseStream{sc: sc}
}

// next 读出下一个完整事件（空行分隔）；流结束或读取出错返回 (_, false)。
// 超长行被 Scanner 以错误终止，同样按流结束处理（发现失败）。
func (s *sseStream) next() (sseEvent, bool) {
	ev := sseEvent{}
	hasData := false
	for s.sc.Scan() {
		line := s.sc.Text()
		switch {
		case line == "":
			if hasData || ev.name != "" {
				return ev, true
			}
		case strings.HasPrefix(line, ":"):
			// 注释行，忽略
		case strings.HasPrefix(line, "event:"):
			ev.name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data := strings.TrimPrefix(line, "data:")
			data = strings.TrimPrefix(data, " ")
			if hasData {
				ev.data += "\n"
			}
			ev.data += data
			hasData = true
		default:
			// id:、retry: 等其它字段与发现无关，忽略
		}
	}
	return ev, false
}

// errOf 返回流的读取错误（超长事件、网络读失败等），正常读到流尾返回 nil。
// 超长事件单独给文案（与 1 MiB 的响应体上限一致），其余读错误给通用说明，
// 不透传底层错误原文（错误串会带地址）。
func (s *sseStream) errOf() error {
	if err := s.sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("SSE 事件超过 %s 上限", formatBytes(int64(maxDiscoverBodyBytes)))
		}
		return errors.New("读取事件流失败")
	}
	return nil
}

// formatBytes 把字节数格式化成人类可读的大小（1 MiB、512 KiB 等）。
func formatBytes(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return strconv.FormatInt(n/(1<<20), 10) + " MiB"
	case n >= 1<<10 && n%(1<<10) == 0:
		return strconv.FormatInt(n/(1<<10), 10) + " KiB"
	default:
		return strconv.FormatInt(n, 10) + " 字节"
	}
}

// resolveEndpoint 把 endpoint 事件里的地址（可能是相对路径）按 SSE 端点
// 解析成绝对地址；解析不出返回空串。
func resolveEndpoint(base, data string) string {
	data = strings.TrimSpace(data)
	if data == "" {
		return ""
	}
	ref, err := url.Parse(data)
	if err != nil {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return b.ResolveReference(ref).String()
}

// ---- 读取与错误收敛 ----

// readLimitedBody 读取最多 limit 字节；超过按「响应超限」失败。
func readLimitedBody(r io.Reader, limit int64, verb string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, discoverTimeoutError(nil, verb)
		}
		return nil, errors.New("读取响应失败")
	}
	if int64(len(b)) > limit {
		return nil, errors.New("响应超过 1 MiB 上限")
	}
	return b, nil
}

// describeTransportError 把传输层错误收敛成中文说明。SSRF 拒绝原样返回
// （上层用 errors.Is 转 13602）；解析失败（ErrResolve）不是拒绝，给「解析
// 失败」的说明——真实部署里域名打错、过期或 DNS 故障都走这里，按普通
// 连接失败记进 last_error。其余不给内网类型等细节，也不透传原文（错误串里
// 会带完整地址）。verb 是流程动词，取消与超时文案随场景区分。
func describeTransportError(ctx context.Context, err error, verb string) error {
	if errors.Is(err, netguard.ErrDenied) {
		return err
	}
	if errors.Is(err, netguard.ErrResolve) {
		return errors.New("目标域名解析失败，请检查服务器地址")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New(verb + "已取消")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New(flowTimeoutText(verb))
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errors.New(flowTimeoutText(verb))
	}
	return errors.New("连接失败，无法访问 MCP 服务器，请检查地址与网络")
}

// discoverTimeoutError 归一「上下文到期」错误。
func discoverTimeoutError(ctx context.Context, verb string) error {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return errors.New(verb + "已取消")
	}
	return errors.New(flowTimeoutText(verb))
}

// flowTimeoutText 是超时文案（秒数来自各自流程的总超时预算，不是敏感信息）。
func flowTimeoutText(verb string) string {
	if verb == verbCall {
		return "调用超时（超过 30 秒）"
	}
	return "发现超时（超过 15 秒）"
}
