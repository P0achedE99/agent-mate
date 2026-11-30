// taskflow.go 是子 agent 任务（规划书 3.9 / T3–T6 第二棒）在会话模块里的
// 运行期挂钩：步骤回调（无头运行每一轮把「思考 / 工具调用 / 消息」报给
// 调用方）、逐轮用量回调（调用方在轮间做暂停 / 取消 / 费用判定）与敏感
// 操作「暂停并询问」。确认的应答跨进程：执行（Worker 进程）在 Redis 登记
// 待确认项，确认接口（接口服务进程）经既有 ConfirmToolCall 回答并写回
// 应答标记，再由装配层把决定转交任务模块续跑——单实例部署下两进程共享
// 同一个 Redis，登记只做凭据与幂等标记，状态真相始终在任务表里。
package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 步骤状态与类型（与契约 TaskStep 的取值一致；chat 侧自持一份字面量，
// 经 registry 适配映射到 agenttask 的常量，两包互不导入）。
const (
	StepTypeThink   = "think"
	StepTypeTool    = "tool"
	StepTypeMessage = "message"

	StepStatusRunning = "running"
	StepStatusDone    = "done"
	StepStatusFailed  = "failed"
	StepStatusSkipped = "skipped"
)

// HeadlessStep 是无头运行的一个步骤（与契约 TaskStep 同形；agenttask 侧
// 落 agent_task_steps 表并经 agent_task.progress 事件下发）。Type / Status
// 取值与契约一致：think / tool / message；running / done / failed / skipped。
type HeadlessStep struct {
	Index         int
	Type          string
	Title         string
	InputSummary  string
	OutputSummary string
	Status        string
	DurationMS    int64
}

// HeadlessStepFunc 是步骤回调。每步报两次（开始 running、结束 done/failed），
// 同一 Index 后写覆盖先写，调用方按 (任务, seq) 幂等落库。
type HeadlessStepFunc func(HeadlessStep)

// HeadlessUsage 是一次模型调用结束后的用量快照（Cost 为渠道返回的金额
// 字符串，元；渠道没给时为 nil——费用上限只在有金额时判定）。
type HeadlessUsage struct {
	Round        int
	InputTokens  int
	OutputTokens int
	Cost         *string
}

// HeadlessUsageFunc 是逐轮用量回调，返回 true 表示调用方要求停止运行
// （运行中暂停 / 取消 / 费用超限——都在轮间生效，不打断当前轮）。
type HeadlessUsageFunc func(HeadlessUsage) bool

// HeadlessApprovedCall 是凭证比对要素（工具名 + 参数规范化摘要）：校验
// 凭证与暂停时那次调用一致（digest 相同即同一操作）。服务端按原参数执行，
// 不再依赖模型复现参数。
type HeadlessApprovedCall struct {
	ToolName   string
	ArgsDigest string
}

// ExecApprovedCall 是续跑开始时由服务端直接执行的已批准调用（原参数）：
// 任务侧在发起运行前已把凭证从任务行原子领取并清除（至多执行一次），
// 运行侧按原参数执行并把结果注入续跑上下文（模型不再复现参数，也不再
// 弹出确认）。
type ExecApprovedCall struct {
	ToolName string
	ArgsJSON string
	Summary  string
}

// HeadlessConfirm 是一次待确认的敏感工具调用。
type HeadlessConfirm struct {
	ConversationID string    `json:"conversation_id"`
	CallID         string    `json:"call_id"`
	ToolName       string    `json:"tool_name"`
	Summary        string    `json:"summary"`
	ArgsDigest     string    `json:"args_digest"`
	ArgsJSON       string    `json:"args_json"`
	RequestedAt    time.Time `json:"requested_at"`
}

// argsDigest 把工具参数规范化成摘要指纹：反序列化后重排序序列化再取
// SHA-256 前缀——键序不同的同一参数得到同一指纹，参数有任何实质变化则
// 指纹不同（一次性放行凭证只认同一操作）。
func argsDigest(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(rawJSONOf(raw), &v); err != nil {
		v = map[string]any{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte("{}")
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// rawJSONOf 把参数整理成合法 JSON（空 / 非法按空对象）。
func rawJSONOf(raw json.RawMessage) json.RawMessage {
	if len(raw) > 0 && json.Valid(raw) {
		return raw
	}
	return json.RawMessage("{}")
}

// matchApprovedCall 判断一次调用是否命中放行凭证：工具名与参数摘要都一致
// 才算同一操作（凭证在消费回调里清除，天然只放行一次）。
func matchApprovedCall(approved *HeadlessApprovedCall, toolName string, args json.RawMessage) bool {
	if approved == nil || approved.ToolName == "" || approved.ArgsDigest == "" {
		return false
	}
	return approved.ToolName == toolName && approved.ArgsDigest == argsDigest(args)
}

// confirmSummaryKeys 是参数里允许进摘要值的字段（值本身可读且不敏感）：
// 其余键一律只报键名不报值——确认摘要要让人看懂要做什么，但不把可能的
// 密钥或大段正文带出去。
var confirmSummaryKeys = map[string]bool{
	"url": true, "query": true, "q": true, "title": true, "name": true,
	"path": true, "method": true, "server_id": true, "knowledge_base_id": true,
	"todo_id": true, "expense_id": true, "note_id": true, "automation_id": true,
}

// confirmSummarySensitiveKeys 是绝对不进摘要值的键名片段（命中即视为敏感）。
var confirmSummarySensitiveKeys = []string{
	"token", "secret", "password", "passwd", "api_key", "apikey", "authorization", "auth",
}

// confirmSummary 用工具名与参数构造一句可读的确认摘要：列出参数键名，
// 白名单字段的值截断带出，命中敏感片段或不在白名单的字段只报键名。
func confirmSummary(toolName string, args json.RawMessage) string {
	var m map[string]any
	_ = json.Unmarshal(rawJSONOf(args), &m)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		kl := strings.ToLower(k)
		sensitive := false
		for _, frag := range confirmSummarySensitiveKeys {
			if strings.Contains(kl, frag) {
				sensitive = true
				break
			}
		}
		if sensitive || !confirmSummaryKeys[kl] {
			parts = append(parts, k+"=…")
			continue
		}
		switch v := m[k].(type) {
		case string:
			s := strings.TrimSpace(v)
			if kl == "url" {
				// 去掉查询串：带密钥的地址（?api_key=…）不能进卡片与通知
				if i := strings.IndexByte(s, '?'); i >= 0 {
					s = s[:i]
				}
			}
			s = truncateStep(s, 60)
			if s == "" {
				parts = append(parts, k+"=…")
			} else {
				parts = append(parts, k+"="+s)
			}
		case float64, bool, nil:
			b, _ := json.Marshal(v)
			parts = append(parts, k+"="+string(b))
		default:
			parts = append(parts, k+"=…")
		}
	}
	if len(parts) == 0 {
		return "调用工具 " + toolName
	}
	return "调用工具 " + toolName + "（" + strings.Join(parts, ", ") + "）"
}

// HeadlessConfirmFunc 是敏感调用出现时的回调：任务侧据此暂停任务并询问
// 用户。返回错误不阻断「停止运行」——任务侧登记失败时本轮仍按拒绝收口，
// 由任务侧的周期兜底处理残留状态。
type HeadlessConfirmFunc func(HeadlessConfirm) error

// 步骤摘要的上限（契约：各 ≤ 200 字）；标题短一些够展示即可。
const (
	stepSummaryMaxRunes = 200
	stepTitleMaxRunes   = 60
)

// truncateStep 按 rune 截断步骤文本到上限（空串原样返回）。
func truncateStep(s string, limit int) string {
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > limit {
		return string([]rune(s)[:limit])
	}
	return s
}

// stepEmitter 把运行时事件折叠成步骤流：一轮「思考」从模型调用开始到
// 下一次工具调用或整轮结束；一个「工具」步骤从 tool_call 到 tool_result；
// 最后一条「消息」步骤是给用户的最终回答。所有步骤经 emit 回调交给调用方。
// 运行时事件全部来自运行器的单一 goroutine，互斥锁只防收尾兜底与事件并发。
type stepEmitter struct {
	mu             sync.Mutex
	emit           HeadlessStepFunc
	offset         int // 续跑时的序号偏移（已完成步骤数，同一任务内 index 连续）
	seq            int
	openThink      int                  // 打开中的思考步骤序号；0 表示没有
	openThinkTitle string               // 打开中的思考步骤的标题（收口时原样带回）
	openTools      map[string]*openStep // 打开中的工具步骤，按 call_id 归并（同一调用的确认与结果事件落到同一步）
}

// openStep 是一个打开中的工具步骤。
type openStep struct {
	index int
	start time.Time
	// title / input 是打开时回报的标题与输入摘要：步骤按「开始 / 结束」
	// 两次回报、同序号覆盖落库，收口那次必须把标题原样带回，否则会把
	// 开始时写入的标题与摘要清空（真实联调发现所有已完成步骤都没有标题）
	title string
	input string
}

func newStepEmitter(emit HeadlessStepFunc, offset int) *stepEmitter {
	return &stepEmitter{emit: emit, offset: offset, openTools: map[string]*openStep{}}
}

// beginThink 打开一轮思考步骤并立即以 running 状态回报（模型调用串行，
// 新思考开始前上一轮已在工具结果或收口处关闭）。
func (e *stepEmitter) beginThink(title string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closeThinkLocked(StepStatusDone, "")
	e.seq++
	e.openThink = e.offset + e.seq
	e.openThinkTitle = title
	e.reportLocked(StepTypeThink, e.openThink, title, "", "", StepStatusRunning, 0)
}

// endThink 收口打开中的思考步骤。
func (e *stepEmitter) endThink(success bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := StepStatusDone
	if !success {
		st = StepStatusFailed
	}
	e.closeThinkLocked(st, "")
}

// beginTool 打开一个工具步骤（按 call_id 归并；同一调用的重复事件不新开）。
func (e *stepEmitter) beginTool(callID, title, input string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closeThinkLocked(StepStatusDone, "")
	if _, ok := e.openTools[callID]; ok {
		return // 该调用已打开（如确认事件之后跟到的工具调用事件）
	}
	e.seq++
	op := &openStep{index: e.offset + e.seq, start: time.Now(), title: title, input: input}
	e.openTools[callID] = op
	e.reportLocked(StepTypeTool, op.index, title, input, "", StepStatusRunning, 0)
}

// endTool 按 call_id 收口工具步骤。
func (e *stepEmitter) endTool(callID string, success bool, output string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	op, ok := e.openTools[callID]
	if !ok {
		return
	}
	delete(e.openTools, callID)
	st := StepStatusDone
	if !success {
		st = StepStatusFailed
	}
	e.reportLocked(StepTypeTool, op.index, op.title, op.input, output, st, time.Since(op.start).Milliseconds())
}

// skipTool 把一个打开中的工具步骤按「跳过」收口：工具没有执行（轮数上限
// 到了或运行被停止），不是执行失败——给用户看「跳过」而不是红色的「失败」。
func (e *stepEmitter) skipTool(callID, output string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	op, ok := e.openTools[callID]
	if !ok {
		return
	}
	delete(e.openTools, callID)
	e.reportLocked(StepTypeTool, op.index, op.title, op.input, output, StepStatusSkipped, time.Since(op.start).Milliseconds())
}

// reportMessage 回报最后一条「消息」步骤（给用户的最终回答）：一次性以
// done 状态回报，没有 running 阶段；类型是 message 而不是 tool。
func (e *stepEmitter) reportMessage(title, output string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closeThinkLocked(StepStatusDone, "")
	e.seq++
	e.reportLocked(StepTypeMessage, e.offset+e.seq, title, "", output, StepStatusDone, 0)
}

// finish 收尾兜底：关闭任何打开中的步骤（超时 / 错误路径没有明确终态
// 事件，按 skipped 回报，不留在 running 状态误导客户端）。
func (e *stepEmitter) finish() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closeThinkLocked(StepStatusSkipped, "")
	for callID, op := range e.openTools {
		delete(e.openTools, callID)
		e.reportLocked(StepTypeTool, op.index, op.title, op.input, "", StepStatusSkipped, time.Since(op.start).Milliseconds())
	}
}

// closeThinkLocked 收口打开中的思考步骤（没有则空操作）。
func (e *stepEmitter) closeThinkLocked(status, output string) {
	if e.openThink == 0 {
		return
	}
	e.reportLocked(StepTypeThink, e.openThink, e.openThinkTitle, "", output, status, 0)
	e.openThink = 0
	e.openThinkTitle = ""
}

// reportLocked 组装并回报一个步骤（标题与摘要截断到契约上限）。
func (e *stepEmitter) reportLocked(kind string, index int, title, input, output, status string, duration int64) {
	if e.emit == nil {
		return
	}
	e.emit(HeadlessStep{
		Index:         index,
		Type:          kind,
		Title:         truncateStep(title, stepTitleMaxRunes),
		InputSummary:  truncateStep(input, stepSummaryMaxRunes),
		OutputSummary: truncateStep(output, stepSummaryMaxRunes),
		Status:        status,
		DurationMS:    duration,
	})
}

// 步骤标题（给客户端展示的中文短语，不含正文与提示词内容）。
const (
	stepTitleThink   = "分析思考"
	stepTitleMessage = "汇报结果"
)

// taskConfirmKey 是无头会话待确认项的 Redis 键（前缀 + 会话 ID + ":" +
// call_id，value 是 HeadlessConfirm JSON）。TTL = 确认等待上限 + 1 分钟
// 余量（覆盖确认接口与兜底扫描的处理时差）。
func taskConfirmKey(conversationID string) string { return "chat:taskconfirm:" + conversationID }

// taskConfirmAnswerKey 是一次确认的应答标记键（value "1"/"0"）。应答后
// 保留一段时间：确认接口按它判「重复回答」。
func taskConfirmAnswerKey(conversationID, callID string) string {
	return "chat:taskconfirm:ans:" + conversationID + ":" + callID
}

// taskConfirmExpiredKey 组装确认超时的墓碑键。
func taskConfirmExpiredKey(conversationID, callID string) string {
	return "chat:taskconfirm:expired:" + conversationID + ":" + callID
}

// taskCardRefKey 是确认卡片消息引用的映射键（无头会话 + call_id → 发起
// 对话与卡片消息）：回答与超时兜底据此把已答状态回写到那张卡片上（回写
// 的双方——投卡片与答确认——都在本模块，Redis 映射是改动最小的可靠接线）。
func taskCardRefKey(conversationID, callID string) string {
	return "chat:taskconfirm:card:" + conversationID + ":" + callID
}

// taskCardRef 是卡片消息的引用。
type taskCardRef struct {
	ConversationID string `json:"conversation_id"` // 卡片消息所在的发起对话
	MessageID      string `json:"message_id"`
	TaskID         string `json:"task_id"`
}

// storeTaskCardRef 投递确认卡片成功后登记引用（TTL 1 小时：回答与兜底都
// 发生在确认等待上限后的几分钟内，余量充足）。
func (s *Service) storeTaskCardRef(ctx context.Context, conversationID, callID string, ref taskCardRef) {
	if s.redis == nil {
		return
	}
	b, err := json.Marshal(ref)
	if err != nil {
		return
	}
	s.redis.Raw().Set(ctx, s.redis.Key(taskCardRefKey(conversationID, callID)), b, time.Hour)
}

// loadTaskCardRef 取卡片消息引用（没有登记时返回 ok=false）。
func (s *Service) loadTaskCardRef(ctx context.Context, conversationID, callID string) (taskCardRef, bool) {
	if s.redis == nil {
		return taskCardRef{}, false
	}
	raw := s.redis.Raw().Get(ctx, s.redis.Key(taskCardRefKey(conversationID, callID))).Val()
	if raw == "" {
		return taskCardRef{}, false
	}
	var ref taskCardRef
	if err := json.Unmarshal([]byte(raw), &ref); err != nil {
		return taskCardRef{}, false
	}
	return ref, true
}

// updateTaskConfirmCardByRef 把确认卡片的已答状态回写到卡片消息上：
// resolution 填上、actions 置空（客户端据此把卡片渲染为只读），并广播
// message.updated（与生成结果回挂同一套发布）。幂等由调用方保证——重复
// 回答（11520）在到达这里之前就被应答标记挡下。
func (s *Service) updateTaskConfirmCardByRef(ctx context.Context, userID string, ref taskCardRef, resolution string) {
	m, err := s.st.GetMessageInConversation(ctx, ref.ConversationID, ref.MessageID)
	if err != nil || m == nil {
		return // 卡片消息已删：无需回写
	}
	card := CardMap(m.Card)
	if card == nil {
		card = CardMap{}
	}
	card["resolution"] = resolution
	card["actions"] = []string{}
	if err := s.st.UpdateMessage(ctx, ref.MessageID, map[string]any{"card": card}); err != nil {
		return
	}
	s.publishSyncBestEffort(ctx, userID, "message.updated", messageUpdatedData{
		ConversationID: ref.ConversationID,
		Message:        toMessageDTO(*m),
	})
}

// ConfirmCardResolutions 是卡片回写的 resolution 取值（与契约一致）。
const (
	CardResolutionApproved = "approved"
	CardResolutionRejected = "rejected"
	CardResolutionExpired  = "expired"
)

// storeTaskConfirm 在 Redis 登记一次待确认项（跨进程确认的凭据）。TTL 与
// 运行器确认超时同源外加余量：超时后凭据自然失效，周期兜底会按拒绝续跑。
func (s *Service) storeTaskConfirm(ctx context.Context, c HeadlessConfirm) {
	if s.redis == nil {
		return
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	s.redis.Raw().Set(ctx, s.redis.Key(taskConfirmKey(c.ConversationID)+":"+c.CallID), b, s.confirmWait()+time.Minute)
}

// ConfirmWait 是敏感确认的等待上限：进程内等待、无头任务的凭据 TTL 与任务
// 侧的超时兜底共用这一个值（三处口径一致，晚到的回答才能得到与兜底一致的
// 「已超时」答复而不是被静默丢弃）。装配未给值时用运行器缺省。
func (s *Service) ConfirmWait() time.Duration {
	if s.confirmTimeout > 0 {
		return s.confirmTimeout
	}
	return confirmDefaultTimeout
}

// confirmWait 是内部取值口径（同 ConfirmWait）。
func (s *Service) confirmWait() time.Duration { return s.ConfirmWait() }

// answerTaskConfirm 回答一次跨进程的待确认项（确认接口路径）：登记存在
// 才接受回答，写入应答标记并返回 true。返回 (false, nil) 表示没有待确认
// 项（不是本路径的调用）；应答标记已存在返回重复错误。Redis 不可用时
// 返回 false（退回既有的进程内口径）。
func (s *Service) answerTaskConfirm(ctx context.Context, conversationID, callID string, approve bool) (bool, error) {
	if s.redis == nil {
		return false, nil
	}
	key := s.redis.Key(taskConfirmKey(conversationID) + ":" + callID)
	ansKey := s.redis.Key(taskConfirmAnswerKey(conversationID, callID))
	expKey := s.redis.Key(taskConfirmExpiredKey(conversationID, callID))
	// 凭据过期即删（TTL 到点）。这里只认「证据」：待确认凭据在 → 可回答；
	// 应答标记在 → 重复回答；超时墓碑在 → 明确的「已超时」（任务侧兜底
	// 收口时写入）；三者皆无 → handled=false，调用方保持 11521 口径
	//（交互式确认的 call_id 不存在 / 已结束 / 已超时都不受任务路径影响）
	if s.redis.Raw().Get(ctx, key).Val() != "" {
		v := "0"
		if approve {
			v = "1"
		}
		if s.redis.Raw().SetNX(ctx, ansKey, v, s.confirmWait()+5*time.Minute).Val() {
			// 凭据用完即删：周期兜底与恢复路径不会再看到它
			s.redis.Raw().Del(ctx, key)
			return true, nil
		}
		return true, errConfirmRepeated
	}
	if s.redis.Raw().Get(ctx, ansKey).Val() != "" {
		// 凭据已答后删除：应答标记还在 TTL 窗口内 → 重复回答（11520）
		return true, errConfirmRepeated
	}
	if s.redis.Raw().Get(ctx, expKey).Val() != "" {
		return true, errConfirmTaskExpired
	}
	return false, nil
}

// confirmDefaultTimeout 与运行器缺省确认超时一致（装配未显式给出时使用）。
const confirmDefaultTimeout = 5 * time.Minute
