package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 默认参数值。
const (
	DefaultMaxRounds          = 8
	DefaultMaxToolConcurrency = 4
	DefaultToolTimeout        = 60 * time.Second
	DefaultConfirmTimeout     = 5 * time.Minute
)

// Runner 驱动一次回答的「模型 → 工具 → 模型」循环。
// Runner 本身无状态，可被多个 goroutine 并发使用（每个 Run 一个请求）。
type Runner struct {
	model              ChatModel
	maxToolConcurrency int
	toolTimeout        time.Duration
	confirmTimeout     time.Duration
}

// RunnerOptions 调整运行时的资源限制；零值字段取默认值。
type RunnerOptions struct {
	MaxToolConcurrency int           // 不敏感工具的并发执行上限，默认 4
	ToolTimeout        time.Duration // 单个工具的执行上限，默认 60 秒
	ConfirmTimeout     time.Duration // 等待用户确认的上限，默认 5 分钟
}

// NewRunner 构造运行时。
func NewRunner(model ChatModel, opts RunnerOptions) *Runner {
	r := &Runner{
		model:              model,
		maxToolConcurrency: opts.MaxToolConcurrency,
		toolTimeout:        opts.ToolTimeout,
		confirmTimeout:     opts.ConfirmTimeout,
	}
	if r.maxToolConcurrency <= 0 {
		r.maxToolConcurrency = DefaultMaxToolConcurrency
	}
	if r.toolTimeout <= 0 {
		r.toolTimeout = DefaultToolTimeout
	}
	if r.confirmTimeout <= 0 {
		r.confirmTimeout = DefaultConfirmTimeout
	}
	return r
}

// RunRequest 描述一次回答的全部输入。
type RunRequest struct {
	Messages  []llmtypes.Message // 完整上下文：系统提示、历史、本轮的用户消息
	Options   llmtypes.RequestOptions
	Tools     []Tool
	MaxRounds int             // 工具循环的轮数上限，小于等于 0 时取 8
	Emit      func(Event)     // 事件回调，传输层在这里写流；必须很快返回
	Stop      <-chan struct{} // 关闭即表示用户要求停止
	// Confirm 是敏感工具的确认回调：返回 true 才执行。为 nil 表示一律拒绝。
	Confirm func(ctx context.Context, call Event) (bool, error)
	// BeforeRound 是每轮循环顶部的检查钩子（后台任务在轮间做暂停 / 取消 /
	// 费用上限判定用）：返回 true 表示要求停止，运行与用户停止同一待遇
	// （保留已产出内容按 stopped 收尾）。为 nil 表示无需检查。
	BeforeRound func() bool
	// PerRoundUsage 打开逐轮的单轮用量事件（无头任务运行用——轮间统计与
	// 步骤下发靠它）；交互式流保持只有一个累计 usage 事件，不打开。
	PerRoundUsage bool
	// RoundTraceDone 是单轮轨迹回调（调试模式的运行轨迹采集用）：每轮
	// 「模型调用及其全部工具执行」完成后回调一次，发生在调用方 goroutine；
	// 模型报错、被停止、达到轮数上限的轮同样回调。回调里的结果是回填给
	// 模型的全文（调用方自行截断存储）。nil 表示不采集。
	RoundTraceDone func(RoundTrace)
}

// ToolTrace 是一次工具调用的轨迹数据（结果为回填给模型的全文，不做截断；
// 截断与落库形状由调用方决定）。
type ToolTrace struct {
	CallID     string          // 调用 ID
	ToolName   string          // 工具名
	Arguments  json.RawMessage // 入参 JSON
	Success    bool            // 是否成功
	Skipped    bool            // 未执行（轮数上限 / 运行被停止）
	Content    string          // 回填给模型的结果全文
	Summary    string          // 给用户看的一句话摘要
	DurationMS int64           // 执行耗时（毫秒；未执行为 0）
}

// RoundTrace 是一轮「模型调用及其工具执行」的轨迹数据。费用生成时无法
// 计算（金额事后对账），恒为 nil。
type RoundTrace struct {
	Round        int         // 轮次序号（从 1 起）
	Model        string      // 本轮模型名（网关未在流里声明时回退请求模型 ID）
	InputTokens  int         // 本轮输入 token
	OutputTokens int         // 本轮输出 token
	Cost         *string     // 本轮费用，恒为 nil
	DurationMS   int64       // 本轮模型调用耗时（毫秒）
	FinishReason string      // 本轮结束口径：tool_calls / stop / length / stopped / content_filter / error
	Tools        []ToolTrace // 本轮的全部工具调用（含被跳过的），按调用顺序
}

// emitRoundTrace 调用单轮轨迹回调并兜住 panic（与事件回调同一待遇：
// 采集故障不能拖垮运行）。
func emitRoundTrace(fn func(RoundTrace), rt RoundTrace) {
	if fn == nil {
		return
	}
	defer func() { _ = recover() }()
	fn(rt)
}

// RunResult 是一次运行的产物，可直接落库。
type RunResult struct {
	Message      llmtypes.Message // 最终的 assistant 消息（content、reasoning）
	ToolCalls    []ToolRecord     // 本次运行的全部工具调用记录
	Citations    []Citation       // 全部工具结果带来的引用，按出现顺序去重
	Usage        Usage            // 各轮累计
	FinishReason string           // stop / length / stopped
	Rounds       int              // 实际调用模型的次数（含轮数上限的总结轮）
	// ToolRounds 是执行过工具的轮数（不含总结轮）：任务侧的 rounds_used 口
	// 径用它——总结轮不计入，避免出现「已用 > 上限」的观感
	ToolRounds int
}

// isStopped 非阻塞地检查用户是否要求停止（Stop 关闭或 ctx 取消）。
func isStopped(ctx context.Context, stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// roundState 收集一轮模型流里产生的增量内容与工具调用。
type roundState struct {
	mu        sync.Mutex
	model     string
	content   string
	reasoning string
	calls     []llmtypes.ToolCall
	usage     *llmtypes.Usage
	finish    llmtypes.FinishReason
	streamErr *llmtypes.StreamError
}

// onStream 把模型网关的流式事件映射成运行时事件并累计内容。
func (rs *roundState) onStream(se llmtypes.StreamEvent, emit func(Event)) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	switch se.Type {
	case llmtypes.EventMessageStart:
		rs.model = se.Model
		emit(Event{Type: EventMessageStart, Model: se.Model})
	case llmtypes.EventReasoningDelta:
		rs.reasoning += se.ReasoningDelta
		emit(Event{Type: EventThinkingDelta, Text: se.ReasoningDelta})
	case llmtypes.EventContentDelta:
		rs.content += se.ContentDelta
		emit(Event{Type: EventMessageDelta, Text: se.ContentDelta})
	case llmtypes.EventToolCallDelta:
		// 参数增量不外发：等 tool_call_complete 拿到完整调用后再发 tool_call 事件
	case llmtypes.EventToolCallComplete:
		call := se.ToolCall
		rs.calls = append(rs.calls, call)
		emit(Event{
			Type:      EventToolCall,
			CallID:    call.ID,
			ToolName:  call.Name,
			Arguments: sanitizeJSONArgs(call.Arguments),
		})
	case llmtypes.EventUsage:
		if se.Usage != nil {
			u := *se.Usage
			rs.usage = &u
		}
	case llmtypes.EventFinish:
		if se.FinishReason != "" {
			rs.finish = se.FinishReason
		}
		if se.Usage != nil {
			u := *se.Usage
			rs.usage = &u
		}
	case llmtypes.EventError:
		if se.Error != nil {
			e := *se.Error
			rs.streamErr = &e
		}
	}
}

// Run 执行一次完整的回答流程，直到最终回答、停止或出错。
func (r *Runner) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	res := &RunResult{}
	maxRounds := req.MaxRounds
	if maxRounds <= 0 {
		maxRounds = DefaultMaxRounds
	}

	toolIdx := make(map[string]Tool, len(req.Tools))
	for _, t := range req.Tools {
		if t != nil {
			toolIdx[t.Name()] = t
		}
	}

	msgs := make([]llmtypes.Message, len(req.Messages))
	copy(msgs, req.Messages)

	opts := req.Options
	opts.Stream = true
	opts.Tools = ToolDefinitions(req.Tools)

	// Stop 关闭或父 ctx 取消都会取消 runCtx，正在进行的模型流与工具执行随之中断
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-req.Stop:
		case <-ctx.Done():
		case <-runCtx.Done():
		}
		cancel()
	}()

	emit := func(ev Event) { safeEmit(req.Emit, ev) }
	toolCtx := ToolContextFrom(ctx)

	var (
		records   []ToolRecord
		citations []Citation
		citSeen   = make(map[string]struct{})
		total     Usage
	)

	rounds := 0
	summaryRound := false
	for {
		// 检查钩子与用户停止同一待遇：调用方（后台任务）在轮间判定的暂停 /
		// 取消 / 费用上限都在这里生效，不打断正在执行的一轮
		if req.BeforeRound != nil && req.BeforeRound() {
			res.ToolCalls = records
			res.Citations = citations
			finalizeRun(res, emit, ReasonStopped)
			return res, nil
		}
		if isStopped(runCtx, req.Stop) {
			res.ToolCalls = records
			res.Citations = citations
			finalizeRun(res, emit, ReasonStopped)
			return res, nil
		}
		rounds++
		res.Rounds = rounds
		if !summaryRound {
			// 工具轮数先按本轮计入；本轮若是「到了上限不再执行」的那一轮，
			// 在下方回退（那一轮没有执行任何工具）
			res.ToolRounds = rounds
		}

		roundOpts := opts
		if summaryRound {
			// 总结轮不带工具，让模型基于已有的工具结果直接作答
			roundOpts.Tools = nil
			roundOpts.ToolChoice = &llmtypes.ToolChoice{Mode: llmtypes.ToolChoiceNone}
		}

		rs := &roundState{}
		roundStart := time.Now()
		retUsage, err := r.model.ChatStream(runCtx, msgs, roundOpts, func(se llmtypes.StreamEvent) { rs.onStream(se, emit) })
		roundModelMS := time.Since(roundStart).Milliseconds()
		roundUsage := rs.usage
		if roundUsage == nil {
			roundUsage = retUsage
		}
		if roundUsage != nil {
			total.InputTokens += roundUsage.InputTokens
			total.OutputTokens += roundUsage.OutputTokens
			// 每轮发一次「单轮」用量事件（金额不在在途提供——渠道金额事后
			// 对账才有）：仅无头任务运行打开（轮间统计与步骤下发用）；交互
			// 式流保持只有 finalizeRun 的累计口径一个 usage 事件
			if req.PerRoundUsage {
				emit(Event{Type: EventUsage, Usage: &Usage{
					InputTokens:  roundUsage.InputTokens,
					OutputTokens: roundUsage.OutputTokens,
					Cost:         nil,
				}})
			}
		}
		res.Usage = total

		// 本轮轨迹的模型侧字段（工具侧在两个执行分支里补齐后回调）。
		roundModel := rs.model
		if roundModel == "" {
			roundModel = opts.Model
		}
		roundTokens := func(rt *RoundTrace) {
			if roundUsage != nil {
				rt.InputTokens = roundUsage.InputTokens
				rt.OutputTokens = roundUsage.OutputTokens
			}
		}

		asst := llmtypes.Message{
			Role:      llmtypes.RoleAssistant,
			Content:   rs.content,
			Reasoning: rs.reasoning,
			ToolCalls: rs.calls,
		}

		// 有的网关用流内 error 事件报错但正常返回，同样按模型失败处理
		if err == nil && rs.streamErr != nil {
			err = errors.New("模型流返回错误事件")
		}

		if err != nil {
			if isStopped(runCtx, req.Stop) {
				// 停止不算错误：保留已产生的内容，按 stopped 收尾
				rt := RoundTrace{Round: rounds, Model: roundModel, DurationMS: roundModelMS, FinishReason: ReasonStopped}
				roundTokens(&rt)
				emitRoundTrace(req.RoundTraceDone, rt)
				res.Message = asst
				res.ToolCalls = records
				res.Citations = citations
				finalizeRun(res, emit, ReasonStopped)
				return res, nil
			}
			rt := RoundTrace{Round: rounds, Model: roundModel, DurationMS: roundModelMS, FinishReason: "error"}
			roundTokens(&rt)
			emitRoundTrace(req.RoundTraceDone, rt)
			re := classifyModelError(err, rs.streamErr)
			emit(Event{Type: EventError, Code: re.Category, Message: re.Message})
			res.Message = asst
			res.ToolCalls = records
			res.Citations = citations
			return res, re
		}

		if len(rs.calls) == 0 || summaryRound {
			reason := normalizeFinish(rs.finish)
			if summaryRound {
				// 轮数上限触发的总结轮固定按 length 收尾
				reason = ReasonLength
			}
			rt := RoundTrace{Round: rounds, Model: roundModel, DurationMS: roundModelMS, FinishReason: reason}
			roundTokens(&rt)
			emitRoundTrace(req.RoundTraceDone, rt)
			res.Message = asst
			res.ToolCalls = records
			res.Citations = citations
			finalizeRun(res, emit, reason)
			return res, nil
		}

		// 工具轮：先把带工具调用的 assistant 消息加入上下文，再执行工具
		msgs = append(msgs, asst)

		if rounds > maxRounds {
			// 已经执行满 maxRounds 轮工具、模型仍要调用工具：本轮不再执行，
			// 回填「未执行」后进入总结轮。上限的含义是「最多执行几轮工具」，
			// 所以第 maxRounds 轮的工具照常执行（上限为 1 时也能做一轮事）
			res.ToolRounds = rounds - 1
			skipped := make([]ToolTrace, 0, len(rs.calls))
			for _, c := range rs.calls {
				b := false
				summary := "已达工具调用轮数上限，本次未执行"
				emit(Event{Type: EventToolResult, CallID: c.ID, ToolName: c.Name, Success: &b, ResultSummary: summary, Skipped: true})
				records = append(records, ToolRecord{
					CallID:        c.ID,
					ToolName:      c.Name,
					Arguments:     sanitizeJSONArgs(c.Arguments),
					Success:       &b,
					ResultSummary: summary,
				})
				skipped = append(skipped, ToolTrace{
					CallID:    c.ID,
					ToolName:  c.Name,
					Arguments: sanitizeJSONArgs(c.Arguments),
					Content:   summary,
					Summary:   summary,
					Skipped:   true,
				})
				msgs = append(msgs, llmtypes.Message{
					Role:       llmtypes.RoleTool,
					Content:    "已达工具调用轮数上限，本次未执行该工具。请根据已有信息直接回答。",
					ToolCallID: c.ID,
				})
			}
			rt := RoundTrace{Round: rounds, Model: roundModel, DurationMS: roundModelMS, FinishReason: "tool_calls", Tools: skipped}
			roundTokens(&rt)
			emitRoundTrace(req.RoundTraceDone, rt)
			res.ToolCalls = records
			summaryRound = true
			continue
		}

		outcomes := r.execTools(runCtx, req.Stop, req.Confirm, toolCtx, rs.calls, toolIdx, emit)
		tools := make([]ToolTrace, 0, len(outcomes))
		for _, oc := range outcomes {
			tools = append(tools, ToolTrace{
				CallID:     oc.callID,
				ToolName:   oc.toolName,
				Arguments:  oc.args,
				Success:    oc.success,
				Skipped:    oc.skipped,
				Content:    oc.content,
				Summary:    oc.summary,
				DurationMS: oc.durationMS,
			})
			msgs = append(msgs, llmtypes.Message{
				Role:       llmtypes.RoleTool,
				Content:    oc.content,
				ToolCallID: oc.callID,
			})
			b := oc.success
			records = append(records, ToolRecord{
				CallID:        oc.callID,
				ToolName:      oc.toolName,
				Arguments:     oc.args,
				Success:       &b,
				ResultSummary: oc.summary,
			})
			for _, ct := range oc.citations {
				k := citationKey(ct)
				if _, dup := citSeen[k]; dup {
					continue
				}
				citSeen[k] = struct{}{}
				citations = append(citations, ct)
			}
		}
		rt := RoundTrace{Round: rounds, Model: roundModel, DurationMS: roundModelMS, FinishReason: "tool_calls", Tools: tools}
		roundTokens(&rt)
		emitRoundTrace(req.RoundTraceDone, rt)
		res.ToolCalls = records
		res.Citations = citations
	}
}

// toolOutcome 是一次工具调用的最终结果（成功、失败、拒绝或未执行）。
type toolOutcome struct {
	callID     string
	toolName   string
	args       json.RawMessage
	content    string
	summary    string
	success    bool
	skipped    bool // 没有执行（运行被停止）：对调用方是「跳过」而不是「失败」
	citations  []Citation
	durationMS int64 // 执行耗时（毫秒；未执行为 0）
}

// execTools 执行一轮的全部工具调用，返回值顺序与调用顺序一致。
// 不敏感工具并发执行（受 MaxToolConcurrency 限制），敏感工具逐个确认后执行；
// tool_result 事件在各工具完成时发出。事件回调始终在调用方 goroutine 里执行。
func (r *Runner) execTools(runCtx context.Context, stop <-chan struct{}, confirmFn func(context.Context, Event) (bool, error), toolCtx ToolContext, calls []llmtypes.ToolCall, tools map[string]Tool, emit func(Event)) []toolOutcome {
	outcomes := make([]toolOutcome, len(calls))
	resCh := make([]chan toolOutcome, len(calls))
	pending := make([]bool, len(calls))
	for i := range resCh {
		resCh[i] = make(chan toolOutcome, 1)
		pending[i] = true
	}
	sem := make(chan struct{}, r.maxToolConcurrency)

	emitResult := func(i int, oc toolOutcome) {
		b := oc.success
		emit(Event{
			Type:          EventToolResult,
			CallID:        oc.callID,
			ToolName:      oc.toolName,
			Success:       &b,
			ResultSummary: oc.summary,
			Skipped:       oc.skipped,
		})
		outcomes[i] = oc
		pending[i] = false
	}

	for i, c := range calls {
		tool := tools[c.Name]
		switch {
		case tool == nil:
			emitResult(i, toolOutcome{
				callID:   c.ID,
				toolName: c.Name,
				args:     sanitizeJSONArgs(c.Arguments),
				content:  "未知工具：" + c.Name + "。只能使用本次提供的工具。",
				summary:  "未知工具 " + c.Name,
			})
		case tool.Sensitive():
			ce := Event{
				Type:      EventConfirmRequired,
				CallID:    c.ID,
				ToolName:  c.Name,
				Arguments: sanitizeJSONArgs(c.Arguments),
			}
			emit(ce)
			allowed, stoppedNow := r.confirmCall(runCtx, stop, confirmFn, ce)
			switch {
			case stoppedNow:
				// 保持 pending，由下方停止兜底统一回填
			case !allowed:
				emitResult(i, toolOutcome{
					callID:   c.ID,
					toolName: c.Name,
					args:     sanitizeJSONArgs(c.Arguments),
					content:  "用户拒绝了这次操作",
					summary:  "用户已拒绝这次操作",
				})
			default:
				emitResult(i, r.execOne(runCtx, toolCtx, tool, c))
			}
		default:
			go func(i int, tool Tool, c llmtypes.ToolCall) {
				select {
				case sem <- struct{}{}:
				case <-runCtx.Done():
					resCh[i] <- toolOutcome{
						callID:   c.ID,
						toolName: c.Name,
						args:     normalizeArgs(c.Arguments),
						content:  "工具执行已取消",
						summary:  "工具执行已取消",
					}
					return
				}
				defer func() { <-sem }()
				resCh[i] <- r.execOne(runCtx, toolCtx, tool, c)
			}(i, tool, c)
		}
	}

	if isStopped(runCtx, stop) {
		// 停止：不再等待在途工具，未完成的调用统一按「已停止」回填
		for i, c := range calls {
			if pending[i] {
				emitResult(i, toolOutcome{
					callID:   c.ID,
					toolName: c.Name,
					args:     sanitizeJSONArgs(c.Arguments),
					content:  "已停止，本次未执行该工具",
					summary:  "已停止",
					skipped:  true,
				})
			}
		}
		return outcomes
	}
	for i := range calls {
		if pending[i] {
			emitResult(i, <-resCh[i])
		}
	}
	return outcomes
}

// execOne 执行单个工具，带上超时与 panic 兜底，把各种失败都整理成中文结果。
func (r *Runner) execOne(runCtx context.Context, toolCtx ToolContext, tool Tool, call llmtypes.ToolCall) toolOutcome {
	oc := toolOutcome{
		callID:   call.ID,
		toolName: call.Name,
		args:     sanitizeJSONArgs(call.Arguments),
	}
	execCtx, cancel := context.WithTimeout(WithToolContext(runCtx, toolCtx), r.toolTimeout)
	defer cancel()
	started := time.Now()

	var (
		tr  ToolResult
		err error
	)
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("工具内部出现异常：%v", p)
			}
		}()
		tr, err = tool.Execute(execCtx, normalizeArgs(call.Arguments))
	}()

	switch {
	case execCtx.Err() == context.DeadlineExceeded:
		oc.success = false
		oc.content = "工具执行超时（上限 " + r.toolTimeout.String() + "），请稍后重试"
		oc.summary = "工具执行超时"
	case err != nil && errors.Is(err, context.Canceled):
		oc.success = false
		oc.content = "工具执行已取消"
		oc.summary = "工具执行已取消"
	case err != nil:
		// 工具出错不中断运行：把中文错误说明回填给模型，让它决定下一步。
		// 文案经 toolErrText 收敛：业务错误只给中文说明，不带业务码与内部细节
		msg := toolErrText(err)
		oc.success = false
		oc.content = "工具执行失败：" + msg
		oc.summary = truncateRunes(msg, 80)
	default:
		oc.success = true
		oc.content = tr.Content
		oc.citations = tr.Citations
		oc.summary = tr.Summary
		if oc.summary == "" {
			oc.summary = truncateRunes(tr.Content, 80)
		}
	}
	oc.durationMS = time.Since(started).Milliseconds()
	return oc
}

// toolErrText 取工具错误里可以外发的文本：业务错误只取面向用户的中文说明
// （不带业务码与内部细节），其余是工具自己写的面向模型的参数校验文案。
func toolErrText(err error) string {
	var be *errs.Error
	if errors.As(err, &be) {
		return be.UserMsg
	}
	return err.Error()
}

// confirmCall 等待用户确认敏感工具的执行。
// 返回 (是否同意, 是否因停止而中断)。回调为 nil、返回 false 或返回错误都视为拒绝；
// 确认超时不算独立的拒绝依据：裁决点收敛在回调内部（chat 侧是确认登记项的
// 那把锁），运行器不得在超时分支抢先按拒绝回填——到期瞬间送达的用户回答
// 可能已落进登记，回调会按「已回答」裁决，这里必须等它的结论（回调 select
// 的就是 ctx.Done，ctx 结束后必然很快返回）。停止进行中时一律按停止中断，
// 由停止兜底统一回填「已停止」，避免并发收尾把在途确认记成拒绝。
func (r *Runner) confirmCall(runCtx context.Context, stop <-chan struct{}, fn func(context.Context, Event) (bool, error), ce Event) (bool, bool) {
	if fn == nil {
		return false, false
	}
	cctx, cancel := context.WithTimeout(runCtx, r.confirmTimeout)
	defer cancel()
	type confirmRes struct {
		ok  bool
		err error
	}
	ch := make(chan confirmRes, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- confirmRes{ok: false, err: fmt.Errorf("确认回调出现异常：%v", p)}
			}
		}()
		ok, err := fn(cctx, ce)
		ch <- confirmRes{ok: ok, err: err}
	}()
	select {
	case res := <-ch:
		if isStopped(runCtx, stop) {
			return false, true
		}
		return res.ok && res.err == nil, false
	case <-cctx.Done():
		if isStopped(runCtx, stop) {
			return false, true
		}
		// 确认超时：等回调给出结论再继续（见函数注释），不再就地判拒绝
		res := <-ch
		return res.ok && res.err == nil, false
	}
}

// normalizeFinish 把模型的结束原因映射成对外口径；缺省按正常结束处理。
func normalizeFinish(fr llmtypes.FinishReason) string {
	switch fr {
	case llmtypes.FinishLength:
		return ReasonLength
	case llmtypes.FinishContentFilter:
		return string(fr)
	default:
		return ReasonStop
	}
}

// finalizeRun 收尾：先发各轮累计的 usage，再发 message_done。
func finalizeRun(res *RunResult, emit func(Event), reason string) {
	emit(Event{
		Type:  EventUsage,
		Usage: &Usage{InputTokens: res.Usage.InputTokens, OutputTokens: res.Usage.OutputTokens},
	})
	emit(Event{Type: EventMessageDone, FinishReason: reason})
	res.FinishReason = reason
}
