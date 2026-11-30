package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// RoundTraceDone 单轮回调的测试：五个轮次出口各发射一次（最终回答轮、
// 工具轮、轮数上限跳过轮、模型报错轮、被停止轮）；回调里的结果是回填给
// 模型的全文；回调 panic 不拖垮运行；nil 回调是空操作。

// traceLog 收集 RoundTrace 回调。
type traceLog struct {
	mu     sync.Mutex
	rounds []RoundTrace
}

func (l *traceLog) done(rt RoundTrace) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rounds = append(l.rounds, rt)
}

func (l *traceLog) snapshot() []RoundTrace {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]RoundTrace(nil), l.rounds...)
}

// TestRoundTraceFinalRound 最终回答轮：一次回调，reason=stop，无工具明细。
func TestRoundTraceFinalRound(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("最终回答", &llmtypes.Usage{InputTokens: 11, OutputTokens: 7})}}
	log := &traceLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages:       []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
		Emit:           func(Event) {},
		RoundTraceDone: log.done,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.Rounds != 1 {
		t.Fatalf("Rounds = %d", res.Rounds)
	}
	rounds := log.snapshot()
	if len(rounds) != 1 {
		t.Fatalf("应回调一次，得到 %d 次: %+v", len(rounds), rounds)
	}
	rt := rounds[0]
	if rt.Round != 1 || rt.Model != "fake-model" || rt.FinishReason != ReasonStop {
		t.Fatalf("轮次轨迹不对: %+v", rt)
	}
	if rt.InputTokens != 11 || rt.OutputTokens != 7 {
		t.Fatalf("单轮 token 不对: %+v", rt)
	}
	if rt.Cost != nil {
		t.Fatal("生成时费用不可知，cost 应为 nil")
	}
	if len(rt.Tools) != 0 {
		t.Fatalf("最终回答轮不应有工具明细: %+v", rt.Tools)
	}
	if rt.DurationMS < 0 {
		t.Fatalf("模型调用耗时应非负: %d", rt.DurationMS)
	}
}

// TestRoundTraceToolRound 工具轮：明细带结果全文、入参原文与执行耗时。
func TestRoundTraceToolRound(t *testing.T) {
	long := &stubTool{name: "long", fn: func(_ context.Context, _ json.RawMessage) (ToolResult, error) {
		return ToolResult{Content: strings.Repeat("全", 500), Summary: "一句话摘要"}, nil
	}}
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "call-1", Name: "long", Arguments: `{"n":1}`}),
		textRound("完成", nil),
	}}
	log := &traceLog{}
	r := NewRunner(fm, RunnerOptions{})
	if _, err := r.Run(context.Background(), RunRequest{
		Messages:       []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "调工具"}},
		Tools:          []Tool{long},
		Emit:           func(Event) {},
		RoundTraceDone: log.done,
	}); err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	rounds := log.snapshot()
	if len(rounds) != 2 {
		t.Fatalf("应回调两次（工具轮 + 最终轮），得到 %d 次", len(rounds))
	}
	first := rounds[0]
	if first.FinishReason != "tool_calls" || first.Round != 1 {
		t.Fatalf("第一轮口径不对: %+v", first)
	}
	if len(first.Tools) != 1 {
		t.Fatalf("工具轮应有 1 条明细: %+v", first.Tools)
	}
	tc := first.Tools[0]
	if tc.CallID != "call-1" || tc.ToolName != "long" || !tc.Success || tc.Skipped {
		t.Fatalf("工具明细头不对: %+v", tc)
	}
	// 结果是回填给模型的全文（不是 80 字摘要），入参保留原文 JSON
	if tc.Content != strings.Repeat("全", 500) || tc.Summary != "一句话摘要" {
		t.Fatalf("结果应为全文: len=%d summary=%q", len(tc.Content), tc.Summary)
	}
	if string(tc.Arguments) != `{"n":1}` {
		t.Fatalf("入参应为原文: %s", tc.Arguments)
	}
	if tc.DurationMS < 0 {
		t.Fatalf("工具耗时应非负: %d", tc.DurationMS)
	}
	// 第二轮（最终回答）没有工具明细
	if len(rounds[1].Tools) != 0 || rounds[1].FinishReason != ReasonStop {
		t.Fatalf("最终轮轨迹不对: %+v", rounds[1])
	}
}

// TestRoundTraceSkipAtLimit 到轮数上限的轮：调用以 skipped 明细落到该轮。
func TestRoundTraceSkipAtLimit(t *testing.T) {
	tool := &stubTool{name: "echo"}
	// MaxRounds=1：第 1 轮执行工具，第 2 轮模型仍要调工具 → 跳过，第 3 轮总结
	fm := &fakeModel{rounds: []fakeRound{
		toolRound(llmtypes.ToolCall{ID: "call-1", Name: "echo", Arguments: `{}`}),
		toolRound(llmtypes.ToolCall{ID: "call-2", Name: "echo", Arguments: `{}`}),
		textRound("总结", nil),
	}}
	log := &traceLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages:       []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "调工具"}},
		Tools:          []Tool{tool},
		Emit:           func(Event) {},
		MaxRounds:      1,
		RoundTraceDone: log.done,
	})
	if err != nil {
		t.Fatalf("Run 返回错误：%v", err)
	}
	if res.FinishReason != ReasonLength {
		t.Fatalf("上限触发的总结轮应按 length 收尾: %s", res.FinishReason)
	}
	rounds := log.snapshot()
	if len(rounds) != 3 {
		t.Fatalf("应回调三次，得到 %d 次: %+v", len(rounds), rounds)
	}
	skip := rounds[1]
	if skip.Round != 2 || skip.FinishReason != "tool_calls" {
		t.Fatalf("跳过轮口径不对: %+v", skip)
	}
	if len(skip.Tools) != 1 || !skip.Tools[0].Skipped || skip.Tools[0].CallID != "call-2" {
		t.Fatalf("被跳过的调用应落在该轮明细（skipped 标记）: %+v", skip.Tools)
	}
	if skip.Tools[0].DurationMS != 0 {
		t.Fatalf("未执行的调用耗时应为 0: %+v", skip.Tools[0])
	}
	if !strings.Contains(skip.Tools[0].Content, "未执行") {
		t.Fatalf("跳过说明应回填到结果: %q", skip.Tools[0].Content)
	}
}

// TestRoundTraceModelError 模型报错轮：reason=error，仍回调一次。
func TestRoundTraceModelError(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{
		{stream: func(_ context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
			emit(llmtypes.MessageStart("fake-model"))
			return nil, errors.New("上游连接中断")
		}},
	}}
	log := &traceLog{}
	r := NewRunner(fm, RunnerOptions{})
	res, runErr := r.Run(context.Background(), RunRequest{
		Messages:       []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
		Emit:           func(Event) {},
		RoundTraceDone: log.done,
	})
	if runErr == nil {
		t.Fatal("Run 应返回模型错误")
	}
	if res.Rounds != 1 {
		t.Fatalf("Rounds = %d", res.Rounds)
	}
	rounds := log.snapshot()
	if len(rounds) != 1 || rounds[0].FinishReason != "error" || rounds[0].Round != 1 {
		t.Fatalf("报错轮轨迹不对: %+v", rounds)
	}
}

// TestRoundTraceStopped 被停止的轮：模型流中途取消，reason=stopped。
func TestRoundTraceStopped(t *testing.T) {
	stop := make(chan struct{})
	fm := &fakeModel{rounds: []fakeRound{
		{stream: func(ctx context.Context, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
			emit(llmtypes.MessageStart("fake-model"))
			emit(llmtypes.ContentDelta("写到一半"))
			<-ctx.Done() // 停止即取消运行上下文，模型流随之中断
			return nil, ctx.Err()
		}},
	}}
	log := &traceLog{}
	r := NewRunner(fm, RunnerOptions{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(stop)
	}()
	res, err := r.Run(context.Background(), RunRequest{
		Messages:       []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "慢慢写"}},
		Emit:           func(Event) {},
		Stop:           stop,
		RoundTraceDone: log.done,
	})
	if err != nil {
		t.Fatalf("停止不算错误：%v", err)
	}
	if res.FinishReason != ReasonStopped {
		t.Fatalf("结束原因应为 stopped: %s", res.FinishReason)
	}
	rounds := log.snapshot()
	if len(rounds) != 1 || rounds[0].FinishReason != ReasonStopped || rounds[0].Round != 1 {
		t.Fatalf("被停止轮的轨迹不对: %+v", rounds)
	}
}

// TestRoundTracePanicSafe 回调 panic 不拖垮运行（与事件回调同一待遇）。
func TestRoundTracePanicSafe(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("回答", nil)}}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
		Emit:     func(Event) {},
		RoundTraceDone: func(RoundTrace) {
			panic("采集回调的异常不能外泄")
		},
	})
	if err != nil {
		t.Fatalf("回调 panic 不应影响运行：%v", err)
	}
	if res.Message.Content != "回答" {
		t.Fatalf("运行结果不对: %q", res.Message.Content)
	}
}

// TestRoundTraceNilHook nil 回调是空操作（现有调用方不采集时零开销）。
func TestRoundTraceNilHook(t *testing.T) {
	fm := &fakeModel{rounds: []fakeRound{textRound("回答", nil)}}
	r := NewRunner(fm, RunnerOptions{})
	res, err := r.Run(context.Background(), RunRequest{
		Messages: []llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
		Emit:     func(Event) {},
	})
	if err != nil || res.Message.Content != "回答" {
		t.Fatalf("不采集的运行应照常: %v %q", err, res.Message.Content)
	}
}
