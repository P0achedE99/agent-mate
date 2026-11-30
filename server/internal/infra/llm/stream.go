package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// errIdleTimeout 标记流式读取空闲超时。
var errIdleTimeout = errors.New("流式读取空闲超时")

// idleReader 给底层响应体加"读空闲超时"：每次 Read 前重置定时器，
// 连续 timeout 没有任何数据就取消请求并报错。推理模型出首字慢由
// 响应头超时兜底，这里只防"流挂死"。
type idleReader struct {
	r       io.ReadCloser
	timeout time.Duration
	timer   *time.Timer
	timed   atomic.Bool
}

func newIdleReader(r io.ReadCloser, d time.Duration, cancel context.CancelFunc) *idleReader {
	ir := &idleReader{r: r, timeout: d}
	ir.timer = time.AfterFunc(d, func() {
		ir.timed.Store(true)
		cancel()
	})
	return ir
}

func (ir *idleReader) Read(p []byte) (int, error) {
	ir.timer.Reset(ir.timeout)
	n, err := ir.r.Read(p)
	if n > 0 {
		ir.timer.Reset(ir.timeout)
	}
	if err != nil && ir.timed.Load() {
		return n, errIdleTimeout
	}
	return n, err
}

func (ir *idleReader) Close() error {
	ir.timer.Stop()
	return ir.r.Close()
}

// toolAccum 累积一个工具调用的分片参数（按 index 聚合）。
type toolAccum struct {
	id   string
	name string
	args strings.Builder
	seen bool
}

// streamSession 是一次流式消费的会话状态。apiKey 是本渠道的明文密钥，
// 只用于流内上游错误原文的脱敏，不参与请求构造。
type streamSession struct {
	opts     llmtypes.RequestOptions
	emit     func(llmtypes.StreamEvent)
	tools    map[int]*toolAccum
	started  bool
	finish   llmtypes.FinishReason
	usage    *llmtypes.Usage
	sawChunk bool
	apiKey   string
}

// consumeStream 读取 SSE 流并下发统一事件。按行读、按空行切事件，
// 不假设一个 TCP 包恰好是一行；事件里多个 data: 行按 SSE 规范拼接。
func (c *openaiClient) consumeStream(ctx context.Context, call *httpCall, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	defer call.cancel()
	body := newIdleReader(call.resp.Body, idleReadTimeout, call.cancel)
	defer body.Close()

	s := &streamSession{opts: opts, emit: emit, tools: map[int]*toolAccum{}, apiKey: c.ep.APIKey}
	var dataLines []string
	done := false

	flushEvent := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if payload == "[DONE]" {
			done = true
			return nil
		}
		return s.handleChunk([]byte(payload))
	}

	rd := bufio.NewReaderSize(body, 64*1024)
	for {
		line, rerr := rd.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "":
			// 空行：一个 SSE 事件结束
			if err := flushEvent(); err != nil {
				return s.usage, err
			}
			if done {
				return s.endOfStream()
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
				s.emitError(ErrKindTimeout, "模型服务响应中断（空闲超时），已停止接收")
				return s.usage, withKind(errConnFailed, ErrKindTimeout).WithDetail("流式读取空闲超时")
			}
			if errors.Is(rerr, io.EOF) {
				// 收尾：EOF 前可能还有未以空行结尾的最后一个事件
				if err := flushEvent(); err != nil {
					return s.usage, err
				}
				return s.endOfStream()
			}
			if errors.Is(rerr, context.Canceled) {
				s.emitError(ErrKindCanceled, "请求已取消")
				return s.usage, withKind(errs.ErrServiceDirty, ErrKindCanceled).WithDetail("流式读取被取消")
			}
			s.emitError(ErrKindNetwork, "模型服务的响应流中断，请稍后再试")
			return s.usage, withKind(errStreamBroken, ErrKindNetwork).WithDetail("读取流失败: " + rerr.Error())
		}
	}
}

// endOfStream 处理流正常结束：发完工具调用完成事件与结束事件。
// 上游没给 finish_reason（异常提前断开）视为流损坏。错误标注网络类别，
// 与 pumpSSE 的其他断流分支保持一致，观察记录不致错归为 upstream。
func (s *streamSession) endOfStream() (*llmtypes.Usage, error) {
	if !s.sawChunk {
		err := withKind(errStreamBroken, ErrKindNetwork).WithDetail("上游流在返回任何数据前就结束了")
		s.emitError(ErrKindNetwork, "模型服务未返回任何数据，请稍后再试")
		return nil, err
	}
	if s.finish == "" {
		err := withKind(errStreamBroken, ErrKindNetwork).WithDetail("上游流在结束前没有给出 finish_reason")
		s.emitError(ErrKindNetwork, "模型服务的响应流提前结束，请稍后再试")
		return s.usage, err
	}
	s.emitToolCompletes()
	if s.usage != nil {
		s.emit(llmtypes.UsageEvent(*s.usage))
	}
	s.emit(llmtypes.FinishEvent(s.finish, s.usage))
	return s.usage, nil
}

// handleChunk 处理一个 data 事件（一个 OpenAI 流式数据块的 JSON）。
func (s *streamSession) handleChunk(payload []byte) error {
	var chunk chatResponse
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return errStreamBroken.WithDetail("流式数据块不是合法 JSON: " + trimDetail(maskSecrets(string(payload), s.apiKey)))
	}
	if chunk.Error != nil {
		msg := wireErrText(chunk.Error)
		// 上游原文脱敏后透出给用户（余额不足、鉴权失败等要对得上号），
		// 错误细节与用户文案用同一份脱敏结果（日志里不落密钥）
		shown := upstreamErrText(msg, s.apiKey)
		s.emitError(ErrKindUpstream, shown)
		return errUpstreamBad.WithUserMsg(shown).WithDetail("流中收到上游错误: " + shown)
	}
	if !s.started {
		s.started = true
		s.sawChunk = true
		model := chunk.Model
		if model == "" {
			model = s.opts.Model
		}
		s.emit(llmtypes.MessageStart(model))
	} else {
		s.sawChunk = true
	}
	for _, ch := range chunk.Choices {
		if ch.FinishReason != "" {
			s.finish = llmtypes.FinishReason(ch.FinishReason)
		}
		if ch.Delta == nil {
			continue
		}
		d := ch.Delta
		if d.ReasoningContent != "" {
			s.emit(llmtypes.ReasoningDelta(d.ReasoningContent))
		} else if d.Reasoning != "" {
			s.emit(llmtypes.ReasoningDelta(d.Reasoning))
		}
		if d.Content != "" {
			s.emit(llmtypes.ContentDelta(d.Content))
		}
		for _, tc := range d.ToolCalls {
			acc := s.tools[tc.Index]
			if acc == nil {
				acc = &toolAccum{seen: true}
				s.tools[tc.Index] = acc
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function.Name != "" {
				acc.name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				acc.args.WriteString(tc.Function.Arguments)
			}
			s.emit(llmtypes.ToolCallDelta(tc.Index, tc.ID, tc.Function.Name, tc.Function.Arguments))
		}
	}
	if u := chunk.Usage.toUsage(); u != nil {
		s.usage = u
	}
	return nil
}

// emitToolCompletes 按 index 升序为每个累积过的工具调用发完成事件。
func (s *streamSession) emitToolCompletes() {
	if len(s.tools) == 0 {
		return
	}
	idx := make([]int, 0, len(s.tools))
	for i := range s.tools {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		acc := s.tools[i]
		s.emit(llmtypes.ToolCallComplete(i, llmtypes.ToolCall{ID: acc.id, Name: acc.name, Arguments: acc.args.String()}))
	}
}

// emitError 下发错误事件。
func (s *streamSession) emitError(kind, message string) {
	if s.emit == nil {
		return
	}
	s.emit(llmtypes.ErrorEvent(kind, message))
}
