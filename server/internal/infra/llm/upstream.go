package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 本文件是各协议适配器共用的上游调用底座：POST 发送与流开始前的重试、
// SSE 逐事件泵读、响应体读取与错误归类、用量观察上报。
// 协议相关的部分（请求体形状、流内事件语义）留在各适配器文件里。

// httpCall 是一次成功的上游响应，cancel 释放本次请求的内部 context。
type httpCall struct {
	resp   *http.Response
	cancel context.CancelFunc
}

// retryDecision 描述一次失败是否可重试、如何重试。
type retryDecision struct {
	retry     bool
	immediate bool // stream_options 降级：立即重试，不退避、不占网络重试额度
}

// attemptState 记录一轮请求里的重试状态。
type attemptState struct {
	networkRetries int            // 流开始前的网络/限流/5xx 重试次数
	soFallbackUsed bool           // stream_options 降级是否已用过
	includeUsage   bool           // 是否携带 stream_options
	retryAfter     *time.Duration // 上游 Retry-After，命中时优先于指数退避
}

// headerSetter 由各适配器实现：给请求补各自的协议头（认证、版本、内容类型）。
type headerSetter func(*http.Request)

// postWithRetry 向指定 URL 发送 POST 并处理流开始前的两类重试：
//   - 收到响应前的网络错误、429、5xx：指数退避，至多 2 次，尊重 Retry-After；
//   - soFallback 为 true 时（仅 OpenAI 兼容协议），400 且错误信息明确提到
//     stream_options：去掉该字段重试一次。
//
// apiKey 是本渠道的明文密钥：非 2xx 的上游原文组装用户说明前要用它脱敏。
func postWithRetry(ctx context.Context, hc *http.Client, url string, payload []byte, setHeaders headerSetter, apiKey string, soFallback bool) (*httpCall, error) {
	st := attemptState{includeUsage: bytes.Contains(payload, []byte(`"stream_options"`))}
	attempts := 0
	for {
		call, dec, err := postOnce(ctx, hc, url, payload, &st, setHeaders, apiKey, soFallback)
		if err == nil {
			return call, nil
		}
		if !dec.retry {
			return nil, err
		}
		attempts++
		// 总尝试上限：初始 + 网络重试 2 次 + stream_options 降级 1 次
		if attempts > retryMax+1 || (!dec.immediate && st.networkRetries >= retryMax) {
			return nil, err
		}
		if !dec.immediate {
			if werr := waitBackoff(ctx, &st); werr != nil {
				return nil, werr
			}
		}
	}
}

// postOnce 执行一次 POST。失败时返回是否可重试；成功时调用方负责 call.cancel()。
func postOnce(ctx context.Context, hc *http.Client, url string, payload []byte, st *attemptState, setHeaders headerSetter, apiKey string, soFallback bool) (*httpCall, retryDecision, error) {
	ictx, cancel := context.WithCancel(ctx)
	if !st.includeUsage && st.soFallbackUsed {
		// stream_options 降级重试：从请求体里摘掉该字段
		payload = removeStreamOptions(payload)
	}
	req, err := http.NewRequestWithContext(ictx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, retryDecision{}, errs.ErrInternal.WithDetail("构造请求失败: " + err.Error())
	}
	setHeaders(req)

	resp, err := hc.Do(req)
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			return nil, retryDecision{}, withKind(errs.ErrServiceDirty, ErrKindCanceled).WithDetail("请求已取消")
		}
		if isTimeout(err) {
			return nil, retryDecision{retry: true}, withKind(errConnFailed, ErrKindTimeout).WithDetail("连接或等待响应头超时: " + err.Error())
		}
		return nil, retryDecision{retry: true}, withKind(errConnFailed, ErrKindNetwork).WithDetail("请求失败: " + err.Error())
	}
	if resp.StatusCode == http.StatusOK {
		return &httpCall{resp: resp, cancel: cancel}, retryDecision{}, nil
	}
	// 非 2xx：读一小段错误体用于分类与日志，随后关掉连接
	body, _ := readAllLimited(resp.Body)
	_ = resp.Body.Close()
	cancel()
	// 上游原文（余额不足、鉴权失败、限流、参数错误等）先脱敏再使用：同一份
	// 文本既进用户说明（WithUserMsg）也进日志细节，两处都不能带出密钥。
	// 截断在脱敏之后做——密钥经常落在报文中后段，先截断会把跨过截断点的
	// 密钥前半截带进日志
	rawMsg := parseErrorBody(body)
	upErrMsg := trimDetail(maskSecrets(rawMsg, apiKey))
	be, kind := mapUpstreamStatus(resp.StatusCode)
	detail := "上游返回 " + strconv.Itoa(resp.StatusCode) + ": " + upErrMsg
	userMsg := upstreamStatusText(resp.StatusCode, rawMsg, apiKey)
	// 400 且明确不接受 stream_options：去掉后立即降级重试一次
	if resp.StatusCode == http.StatusBadRequest && soFallback && st.includeUsage && !st.soFallbackUsed && mentionsStreamOptions(upErrMsg) {
		st.includeUsage = false
		st.soFallbackUsed = true
		return nil, retryDecision{retry: true, immediate: true}, withKind(be, kind).WithDetail("上游不接受 stream_options，降级重试")
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		st.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, retryDecision{retry: true}, withKind(be.WithUserMsg(userMsg), kind).WithDetail(detail)
	}
	return nil, retryDecision{}, withKind(be.WithUserMsg(userMsg), kind).WithDetail(detail)
}

// waitBackoff 等待下次重试的间隔：优先上游 Retry-After，否则指数退避。
func waitBackoff(ctx context.Context, st *attemptState) error {
	delay := retryBaseDelay << st.networkRetries
	if st.retryAfter != nil {
		delay = *st.retryAfter
	}
	if delay > retryAfterCap {
		delay = retryAfterCap
	}
	st.networkRetries++
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return withKind(errs.ErrServiceDirty, ErrKindCanceled).WithDetail("等待重试期间请求被取消")
	case <-t.C:
		return nil
	}
}

// readAllLimited 读取响应体，上限 1MB，防止异常上游拖垮内存。
func readAllLimited(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, 1<<20))
}

// mapReadErr 把读响应体的失败映射为业务错误，取消与超时单独归类。
func mapReadErr(err error) error {
	if errors.Is(err, errIdleTimeout) {
		return withKind(errConnFailed, ErrKindTimeout).WithDetail("读取上游响应超时（空闲超过上限）")
	}
	if errors.Is(err, context.Canceled) {
		return withKind(errs.ErrServiceDirty, ErrKindCanceled).WithDetail("请求已取消")
	}
	return withKind(errStreamBroken, ErrKindNetwork).WithDetail(err.Error())
}

// mapUpstreamStatus 把上游 HTTP 状态映射为业务错误与类别。
func mapUpstreamStatus(status int) (*errs.Error, string) {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return errUpstreamAuth, ErrKindAuth
	case status == http.StatusTooManyRequests:
		return errUpstreamLimited, ErrKindRateLimited
	default:
		return errUpstreamBad, ErrKindUpstream
	}
}

// parseErrorBody 解析 {"error":{"message","code"}} 形状的错误体，
// 兼容顶层 message 字段；解析不出就原样返回响应体。这里不做截断——
// 截断由调用方在脱敏之后统一做（trimDetail / trimUserText），密钥跨过
// 截断点时先截断会把密钥前半截带进日志。Anthropic 与 Gemini 的非 2xx
// 错误体都是这个形状的外层。
func parseErrorBody(body []byte) string {
	if len(body) == 0 {
		return "（无响应体）"
	}
	var shaped struct {
		Error   *wireError `json:"error"`
		Message string     `json:"message"`
	}
	if err := json.Unmarshal(body, &shaped); err == nil {
		if shaped.Error != nil && shaped.Error.Message != "" {
			return shaped.Error.Message
		}
		if shaped.Message != "" {
			return shaped.Message
		}
	}
	return string(body)
}

// parseRetryAfter 解析 Retry-After（秒数或 HTTP 日期），解析不出返回 nil。
func parseRetryAfter(v string) *time.Duration {
	if v == "" {
		return nil
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs >= 0 {
		d := time.Duration(secs) * time.Second
		return &d
	}
	if t, err := http.ParseTime(strings.TrimSpace(v)); err == nil {
		d := time.Until(t)
		if d < 0 {
			d = 0
		}
		return &d
	}
	return nil
}

// isTimeout 判断传输层错误是否为超时类（连接、TLS、响应头等待）。
func isTimeout(err error) bool {
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) {
		return ne.Timeout()
	}
	return false
}

// observeCall 上报一次调用记录。记录只含模型、类别、耗时、用量与成功与否，
// 不含请求体与密钥；观察者为 nil 时（未接入用量模块）直接跳过。
func observeCall(obs Observer, ctx context.Context, kind CallKind, model string, start time.Time, usage *llmtypes.Usage, err error) {
	if obs == nil {
		return
	}
	obs.OnCall(ctx, CallRecord{Kind: kind, Model: model, Duration: time.Since(start), Usage: usage, Success: err == nil, ErrKind: classify(err)})
}

// pumpSSE 逐事件读取 SSE 流，把每个事件的 data 载荷交给 handle 处理。
// 按行读、按空行切事件，不假设一个 TCP 包恰好是一行；一个事件里的多个
// data: 行按 SSE 规范拼接。event:/id:/retry: 字段忽略：Anthropic 与 Gemini
// 的事件类型都编码在 data JSON 自身里。读失败按空闲超时/取消/断流归类，
// 与 OpenAI 流路径发同一套错误事件与错误包。
func pumpSSE(body io.Reader, emit func(llmtypes.StreamEvent), handle func(payload []byte) error) error {
	rd := bufio.NewReaderSize(body, 64*1024)
	var dataLines []string
	flushEvent := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		return handle([]byte(payload))
	}
	for {
		line, rerr := rd.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "":
			// 空行：一个 SSE 事件结束
			if err := flushEvent(); err != nil {
				return err
			}
		case strings.HasPrefix(trimmed, ":"):
			// 注释行，忽略
		case strings.HasPrefix(trimmed, "data:"):
			dataLines = append(dataLines, strings.TrimLeft(strings.TrimPrefix(trimmed, "data:"), " "))
		default:
			// event:/id:/retry: 等其他字段，忽略
		}
		if rerr != nil {
			if errors.Is(rerr, errIdleTimeout) {
				emit(llmtypes.ErrorEvent(ErrKindTimeout, "模型服务响应中断（空闲超时），已停止接收"))
				return withKind(errConnFailed, ErrKindTimeout).WithDetail("流式读取空闲超时")
			}
			if errors.Is(rerr, io.EOF) {
				// 收尾：EOF 前可能还有未以空行结尾的最后一个事件
				return flushEvent()
			}
			if errors.Is(rerr, context.Canceled) {
				emit(llmtypes.ErrorEvent(ErrKindCanceled, "请求已取消"))
				return withKind(errs.ErrServiceDirty, ErrKindCanceled).WithDetail("流式读取被取消")
			}
			emit(llmtypes.ErrorEvent(ErrKindNetwork, "模型服务的响应流中断，请稍后再试"))
			return withKind(errStreamBroken, ErrKindNetwork).WithDetail("读取流失败: " + rerr.Error())
		}
	}
}

// parseToolInputJSON 把统一消息里的工具参数 JSON 字符串还原成对象形态：
// Anthropic 的 input 与 Gemini 的 args 都要求对象，空串、null、解析失败，
// 以及合法但非对象的 JSON（[1,2]、"x"、42 等）一律给空对象，
// 保证回传历史不会被上游拒绝。OpenAI 路径不经此函数（原样透传字符串）。
func parseToolInputJSON(args string) json.RawMessage {
	s := strings.TrimSpace(args)
	if s == "" {
		return json.RawMessage(`{}`)
	}
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return json.RawMessage(`{}`)
	}
	if _, ok := v.(map[string]any); !ok {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(s)
}

// splitDataURI 拆 data URI 图片地址：返回 MIME 类型与 base64 载荷；
// 非 base64 形态返回 false。
func splitDataURI(uri string) (mime, data string, ok bool) {
	const prefix = "data:"
	if !strings.HasPrefix(uri, prefix) {
		return "", "", false
	}
	rest := uri[len(prefix):]
	const marker = ";base64,"
	semi := strings.Index(rest, marker)
	if semi < 0 {
		return "", "", false
	}
	return rest[:semi], rest[semi+len(marker):], true
}
