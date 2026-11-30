// trace.go 是调试模式的运行轨迹（设置里的「调试模式」开关后面，默认关闭）：
// 一次生成的「上下文组装快照 + 逐轮模型调用与工具调用全文 + 汇总」落库到
// message_traces，经 GET /conversations/{id}/messages/{id}/trace 按消息读取。
//
// 记录口径：
//   - 只在所有者的调试模式偏好打开时记录（生成开始时读一次偏好；无头运行
//     走同一条路径，不另开口子）；关着不写，不产生额外存储。
//   - 轨迹内容全部是用户自己的数据（用户自己的智能体提示词、注入的用户
//     记忆 / 知识库分块 / 技能包、模型与工具的往来全文），可以落库展示。
//   - 落库与消息收尾分开写：轨迹写失败只记警告，绝不能影响消息本身——
//     这条硬要求优先于「与消息状态更新同一事务」的偏好。
//   - 「导出全部数据」不导出轨迹（调试数据、单条几十 KB），导出分节说明
//     里也不提；注销清理显式删除（有外键级联也照删，防万一）。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gorm.io/gorm"
)

// 轨迹内容的大小上限：单条轨迹可能几十 KB，各段截断保证不失控。
const (
	// traceMemoryPreviewRunes 是记忆条目内容预览的字符上限。
	traceMemoryPreviewRunes = 80
	// traceKnowledgePreviewRunes 是知识库分块内容预览的字符上限。
	traceKnowledgePreviewRunes = 120
	// traceToolResultMaxBytes 是单次工具调用结果全文的字节上限（超出截断
	// 并把 result_truncated 置 true）。
	traceToolResultMaxBytes = 4 << 10
	// traceMaxEvents 是诊断事件的条数上限（防异常轮次刷爆轨迹）。
	traceMaxEvents = 32
)

// 系统提示词分段名（轨迹与契约描述共用这套叫法）。
const (
	traceSegPersona     = "智能体人设"
	traceSegMemory      = "记忆"
	traceSegFamiliarity = "熟悉度事实行"
	traceSegSummary     = "摘要"
	traceSegKnowledge   = "知识库"
	traceSegSkills      = "技能包"
	traceSegMain        = "主对话说明"
	traceSegTools       = "工具说明"
	traceSegTone        = "语气"
)

// 诊断事件名（契约 MessageTraceEvent）。
const (
	traceEventToolSkipped     = "tool_skipped"
	traceEventContextTrimmed  = "context_trimmed"
	traceEventMemoryFailed    = "memory_recall_failed"
	traceEventKnowledgeFailed = "knowledge_search_failed"
	traceEventKBListFailed    = "knowledge_kb_list_failed"
	traceEventSkillFailed     = "skill_load_failed"
)

// ---- trace 列的 JSON 结构（与契约 MessageTrace* Schema 一致） ----

// traceSegment 是系统提示词的一个分段（名称 + 字符数）。
type traceSegment struct {
	Name  string `json:"name"`
	Chars int    `json:"chars"`
}

// traceMemory 是注入的一条记忆（内容预览截断到 80 字）。
type traceMemory struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Preview string `json:"preview"`
}

// traceKnowledgeChunk 是注入的一个知识库分块（内容预览截断到 120 字）。
type traceKnowledgeChunk struct {
	KnowledgeBaseID string   `json:"knowledge_base_id"`
	DocumentID      string   `json:"document_id"`
	ChunkID         string   `json:"chunk_id"`
	Score           *float64 `json:"score"`
	Preview         string   `json:"preview"`
}

// traceSkill 是注入正文的一条技能包。对话侧经触发词按名称命中，技能包 ID
// 不经过这条链路，ID 恒为 null（契约允许）。
type traceSkill struct {
	ID   *string `json:"id"`
	Name string  `json:"name"`
}

// traceHistory 是历史回放统计。
type traceHistory struct {
	ReplayedMessages int  `json:"replayed_messages"`
	EstimatedTokens  int  `json:"estimated_tokens"`
	TrimmedMessages  int  `json:"trimmed_messages"`
	SummaryUsed      bool `json:"summary_used"`
}

// traceEvent 是一条诊断事件（名称 + 一句中文说明）。
type traceEvent struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// traceContext 是上下文组装快照。
type traceContext struct {
	Segments        []traceSegment        `json:"system_prompt_segments"`
	Memories        []traceMemory         `json:"memories"`
	KnowledgeChunks []traceKnowledgeChunk `json:"knowledge_chunks"`
	Skills          []traceSkill          `json:"skills"`
	History         traceHistory          `json:"history"`
	SystemPrompt    string                `json:"system_prompt"`
	Events          []traceEvent          `json:"events"`
}

// traceToolCall 是一次工具调用的全文记录（结果截断到 4 KB）。被跳过的
// 调用（轮数上限 / 运行被停止）同样落在所属轮次的明细里，Skipped 为 true。
type traceToolCall struct {
	CallID          string          `json:"call_id"`
	ToolName        string          `json:"tool_name"`
	Arguments       json.RawMessage `json:"arguments"`
	Success         bool            `json:"success"`
	Skipped         bool            `json:"skipped"`
	Result          string          `json:"result"`
	ResultTruncated bool            `json:"result_truncated"`
	DurationMS      int64           `json:"duration_ms"`
}

// traceRound 是一轮模型调用及其工具执行。
type traceRound struct {
	Round        int             `json:"round"`
	Model        string          `json:"model"`
	InputTokens  int             `json:"input_tokens"`
	OutputTokens int             `json:"output_tokens"`
	Cost         *string         `json:"cost"`
	DurationMS   int64           `json:"duration_ms"`
	FinishReason string          `json:"finish_reason"`
	ToolCalls    []traceToolCall `json:"tool_calls"`
}

// traceTotals 是整次生成的汇总。费用生成时无法计算（金额事后对账才有），
// 恒为 null，字段保留给将来。
type traceTotals struct {
	Rounds       int     `json:"rounds"`
	MaxRounds    int     `json:"max_rounds"`
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Cost         *string `json:"cost"`
	DurationMS   int64   `json:"duration_ms"`
	FinalStatus  string  `json:"final_status"`
	Error        *string `json:"error"`
}

// messageTracePayload 是 trace 列的值类型（契约 MessageTracePayload）。
type messageTracePayload struct {
	Context traceContext `json:"context"`
	Rounds  []traceRound `json:"rounds"`
	Totals  traceTotals  `json:"totals"`
}

// Value 实现 driver.Valuer（trace jsonb 列）。
func (p messageTracePayload) Value() (any, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("运行轨迹序列化失败: %w", err)
	}
	return string(b), nil
}

// Scan 实现 sql.Scanner（trace jsonb 列）。
func (p *messageTracePayload) Scan(v any) error {
	raw, err := jsonbBytes(v)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, p); err != nil {
		return fmt.Errorf("运行轨迹反序列化失败: %w", err)
	}
	return nil
}

// MessageTraceRow 是 message_traces 表的行模型：一条助手消息至多一条轨迹。
type MessageTraceRow struct {
	MessageID      string              `gorm:"column:message_id;type:uuid;primaryKey"`
	ConversationID string              `gorm:"column:conversation_id;type:uuid"`
	UserID         string              `gorm:"column:user_id;type:uuid"`
	Trace          messageTracePayload `gorm:"column:trace;type:jsonb"`
	CreatedAt      time.Time           `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (MessageTraceRow) TableName() string { return "message_traces" }

// MessageTraceDTO 对应契约 MessageTrace。
type MessageTraceDTO struct {
	MessageID      string              `json:"message_id"`
	ConversationID string              `json:"conversation_id"`
	Trace          messageTracePayload `json:"trace"`
	CreatedAt      time.Time           `json:"created_at"`
}

// traceStore 是轨迹落库与读取的最小数据访问（*Repo 实现）。独立成窄接口
// 而不动 store 主接口：与 userDataStore 同一做法，既有假实现不受影响。
type traceStore interface {
	// CreateMessageTrace 写入一条轨迹。轨迹只在收尾写一次（消息 ID 是主键，
	// 一次生成对应一条新建的助手消息），重复写是异常路径：按错误返回并由
	// 调用方记警告，不用 upsert 掩盖。
	CreateMessageTrace(ctx context.Context, row *MessageTraceRow) error
	// GetMessageTrace 按消息 ID 取轨迹；不存在返回 (nil, nil)。
	GetMessageTrace(ctx context.Context, messageID string) (*MessageTraceRow, error)
}

// traceAccess 取轨迹数据访问。生产实现（*Repo）带这些方法，类型断言即得。
func (s *Service) traceAccess() (traceStore, error) {
	if ts, ok := any(s.st).(traceStore); ok {
		return ts, nil
	}
	return nil, errors.New("会话模块的运行轨迹能力未接线（store 未实现 traceStore）")
}

// CreateMessageTrace 实现 traceStore：裸 INSERT（消息 ID 是主键，重复写
// 返回主键冲突错误，由调用方记警告——不用 upsert 掩盖异常路径）。
func (r *Repo) CreateMessageTrace(ctx context.Context, row *MessageTraceRow) error {
	return r.db.WithContext(ctx).Create(row).Error
}

// GetMessageTrace 实现 traceStore。
func (r *Repo) GetMessageTrace(ctx context.Context, messageID string) (*MessageTraceRow, error) {
	var row MessageTraceRow
	err := r.db.WithContext(ctx).Where("message_id = ?", messageID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// 确保新增方法落在 *Repo 上（编译期检查 traceStore 的实现）。
var _ traceStore = (*Repo)(nil)

// ---- 调试模式偏好的读取（经已有的 PreferencesGateway，users 表归 auth 读） ----

// debugModeEnabled 读用户的调试模式偏好（读取接口用；生成路径的开关在
// readPreferences 里随语气一起读）。网关未接线（单测）或读取失败一律按
// 关闭处理：轨迹是排障数据，不能因它拖慢或中断生成，只记一条警告。
func (s *Service) debugModeEnabled(ctx context.Context, userID string) bool {
	if s.preferences == nil {
		return false
	}
	_, debug, err := s.preferences.ReadPreferences(ctx, userID)
	if err != nil {
		s.log.Warn().Err(err).Str("user_id", userID).Msg("读取调试模式偏好失败，按关闭处理")
		return false
	}
	return debug
}

// ---- 轨迹采集器（一次生成一个实例） ----

// traceCollector 汇集一次生成的轨迹数据。采集点分散在 runGeneration /
// buildContext / 运行器的单轮回调里，全部在生成的主 goroutine 执行；
// 锁只作防御（确认回调等旁路 goroutine 未来若写事件也不会竞争）。
// 所有方法都对 nil 接收者安全：调试模式关闭时采集器为 nil，采集点是
// 空操作，普通路径零开销。
type traceCollector struct {
	mu        sync.Mutex
	startedAt time.Time
	ctxData   traceContext
	rounds    []traceRound
}

// newTraceCollector 创建采集器（只在调试模式打开时调用）。
func newTraceCollector() *traceCollector {
	return &traceCollector{
		startedAt: time.Now(),
		ctxData: traceContext{
			Segments:        []traceSegment{},
			Memories:        []traceMemory{},
			KnowledgeChunks: []traceKnowledgeChunk{},
			Skills:          []traceSkill{},
			Events:          []traceEvent{},
		},
	}
}

// noteSegment 记一个系统提示词分段（空文本不记：没注入的段不出现在列表里）。
func (c *traceCollector) noteSegment(name, text string) {
	if c == nil || text == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ctxData.Segments = append(c.ctxData.Segments, traceSegment{Name: name, Chars: utf8.RuneCountInString(text)})
}

// noteSystemPrompt 记最终系统提示词全文（调试时最有用的一块）。
func (c *traceCollector) noteSystemPrompt(text string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ctxData.SystemPrompt = text
}

// noteMemories 记实际注入的记忆条目（kept 是过滤与截断后的注入清单）。
func (c *traceCollector) noteMemories(kept []Recalled) {
	if c == nil || len(kept) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range kept {
		c.ctxData.Memories = append(c.ctxData.Memories, traceMemory{
			ID:      m.ID,
			Type:    m.Type,
			Preview: tracePreviewLine(m.Content, traceMemoryPreviewRunes),
		})
	}
}

// noteKnowledge 记自动检索注入的知识库分块。
func (c *traceCollector) noteKnowledge(refs []knowledgeRef) {
	if c == nil || len(refs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range refs {
		c.ctxData.KnowledgeChunks = append(c.ctxData.KnowledgeChunks, traceKnowledgeChunk{
			KnowledgeBaseID: r.hit.KnowledgeBaseID,
			DocumentID:      r.hit.DocumentID,
			ChunkID:         r.hit.ChunkID,
			Score:           knowledgeTraceScore(r.hit),
			Preview:         truncateRunesN(lineFold(r.hit.Content), traceKnowledgePreviewRunes),
		})
	}
}

// noteSkills 记触发词命中并注入正文的技能包。
func (c *traceCollector) noteSkills(hits []SkillHit) {
	if c == nil || len(hits) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range hits {
		c.ctxData.Skills = append(c.ctxData.Skills, traceSkill{Name: h.Name})
	}
}

// noteHistory 记历史回放统计，并在裁剪发生时补一条诊断事件。
func (c *traceCollector) noteHistory(replayed, tokens, trimmed int, summaryUsed bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ctxData.History = traceHistory{
		ReplayedMessages: replayed,
		EstimatedTokens:  tokens,
		TrimmedMessages:  trimmed,
		SummaryUsed:      summaryUsed,
	}
	if trimmed > 0 {
		c.noteEventLocked(traceEventContextTrimmed, fmt.Sprintf("历史回放超出 token 预算，裁掉了 %d 条消息", trimmed))
	}
}

// noteEvent 记一条诊断事件（超出条数上限后丢弃，防异常轮次刷爆轨迹）。
func (c *traceCollector) noteEvent(name, detail string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteEventLocked(name, detail)
}

// noteEventLocked 是 noteEvent 的锁内实现，调用方必须已持有 c.mu。
func (c *traceCollector) noteEventLocked(name, detail string) {
	if len(c.ctxData.Events) >= traceMaxEvents {
		return
	}
	c.ctxData.Events = append(c.ctxData.Events, traceEvent{Name: name, Detail: detail})
}

// addRound 记一轮运行（运行器的单轮回调）：换算工具调用（结果截断到 4 KB），
// 被跳过的调用补一条诊断事件。
func (c *traceCollector) addRound(rt agentkit.RoundTrace) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	round := traceRound{
		Round:        rt.Round,
		Model:        rt.Model,
		InputTokens:  rt.InputTokens,
		OutputTokens: rt.OutputTokens,
		Cost:         rt.Cost,
		DurationMS:   rt.DurationMS,
		FinishReason: rt.FinishReason,
		ToolCalls:    make([]traceToolCall, 0, len(rt.Tools)),
	}
	for _, t := range rt.Tools {
		result, truncated := traceTruncateResult(t.Content)
		round.ToolCalls = append(round.ToolCalls, traceToolCall{
			CallID:          t.CallID,
			ToolName:        t.ToolName,
			Arguments:       rawJSON(t.Arguments),
			Success:         t.Success,
			Skipped:         t.Skipped,
			Result:          result,
			ResultTruncated: truncated,
			DurationMS:      t.DurationMS,
		})
		if t.Skipped {
			c.noteEventLocked(traceEventToolSkipped,
				fmt.Sprintf("工具「%s」未执行：%s", t.ToolName, t.Summary))
		}
	}
	c.rounds = append(c.rounds, round)
}

// finalize 汇总生成完整轨迹（收尾时调用一次）。轮数与 token 以运行器的
// 累计口径为准（res.Rounds / res.Usage），逐轮明细以采集到的为准。
// nil 接收者返回空轨迹（防御：调试关闭时不会被调到）。
func (c *traceCollector) finalize(res agentkit.RunResult, p *genParams, status string, errMsg *string) messageTracePayload {
	if c == nil {
		return messageTracePayload{Totals: traceTotals{FinalStatus: status, Error: errMsg}}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	limit := maxRounds
	if p.taskMaxRounds > 0 {
		limit = p.taskMaxRounds
	}
	rounds := c.rounds
	if rounds == nil {
		rounds = []traceRound{}
	}
	return messageTracePayload{
		Context: c.ctxData,
		Rounds:  rounds,
		Totals: traceTotals{
			Rounds:       res.Rounds,
			MaxRounds:    limit,
			InputTokens:  res.Usage.InputTokens,
			OutputTokens: res.Usage.OutputTokens,
			Cost:         nil,
			DurationMS:   time.Since(c.startedAt).Milliseconds(),
			FinalStatus:  status,
			Error:        errMsg,
		},
	}
}

// traceWriteTimeout 是轨迹落库的独立超时：轨迹与消息落库、会话时间刷新、
// 标题任务共用收尾阶段，慢写不能挤掉后续步骤（调试数据最多等 2 秒）。
var traceWriteTimeout = 2 * time.Second

// saveMessageTrace 在收尾时落库轨迹（调试模式打开时 p.trace 非 nil）。
// 与消息落库分开写且失败只记警告：轨迹写失败绝不能影响消息本身。使用
// 独立的短超时上下文，不吃收尾共享预算。
func (s *Service) saveMessageTrace(p *genParams, res agentkit.RunResult, status string, errMsg *string) {
	if p.trace == nil {
		return
	}
	ts, err := s.traceAccess()
	if err != nil {
		s.log.Warn().Err(err).Str("message_id", p.assistantMsgID).Msg("运行轨迹能力未接线，本次轨迹未落库")
		return
	}
	wctx, cancel := context.WithTimeout(context.Background(), traceWriteTimeout)
	defer cancel()
	row := &MessageTraceRow{
		MessageID:      p.assistantMsgID,
		ConversationID: p.conversationID,
		UserID:         p.userID,
		Trace:          p.trace.finalize(res, p, status, errMsg),
		CreatedAt:      time.Now().UTC(),
	}
	if err := ts.CreateMessageTrace(wctx, row); err != nil {
		s.log.Warn().Err(err).Str("message_id", p.assistantMsgID).Msg("运行轨迹落库失败（不影响消息本身）")
	}
}

// GetMessageTrace 读取一条助手消息的运行轨迹。三种情况同口径 404（契约）：
// 消息不存在或不属于本人；没有轨迹（调试模式当时没开、不是助手消息等）；
// 当前调试模式已关闭——不区分，避免拿 404 探测调试开关或轨迹的存在性。
func (s *Service) GetMessageTrace(ctx context.Context, userID, conversationID, messageID string) (MessageTraceDTO, error) {
	conv, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return MessageTraceDTO{}, err
	}
	if !validUUID(messageID) {
		return MessageTraceDTO{}, errs.ErrNotFound.WithDetail("消息不存在")
	}
	m, err := s.st.GetMessageInConversation(ctx, conv.ID, messageID)
	if err != nil {
		return MessageTraceDTO{}, errs.ErrInternal.WithDetail("查询消息失败: " + err.Error())
	}
	if m == nil {
		return MessageTraceDTO{}, errs.ErrNotFound.WithDetail("消息不存在")
	}
	if !s.debugModeEnabled(ctx, userID) {
		return MessageTraceDTO{}, errs.ErrNotFound.WithDetail("消息不存在")
	}
	ts, err := s.traceAccess()
	if err != nil {
		return MessageTraceDTO{}, errs.ErrInternal.WithDetail(err.Error())
	}
	row, err := ts.GetMessageTrace(ctx, messageID)
	if err != nil {
		return MessageTraceDTO{}, errs.ErrInternal.WithDetail("查询运行轨迹失败: " + err.Error())
	}
	if row == nil {
		return MessageTraceDTO{}, errs.ErrNotFound.WithDetail("消息不存在")
	}
	return MessageTraceDTO{
		MessageID:      row.MessageID,
		ConversationID: row.ConversationID,
		Trace:          row.Trace,
		CreatedAt:      row.CreatedAt,
	}, nil
}

// ---- 小工具 ----

// tracePreviewLine 把内容折成单行（与记忆注入的折行同一防御）后按字符截断。
func tracePreviewLine(s string, n int) string {
	return truncateRunesN(lineFold(s), n)
}

// lineFold 把换行、制表符与 Unicode 行 / 段分隔符折成空格（预览与注入块
// 同一套折行，保证轨迹里的预览不会带出结构性换行）。
func lineFold(s string) string {
	r := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ", "\u2028", " ", "\u2029", " ")
	return strings.TrimSpace(r.Replace(s))
}

// traceTruncateResult 把工具结果全文截断到 4 KB（按字节），返回内容与
// 是否被截断。截断点最多回退 3 字节找 UTF-8 字符边界（多字节字符最长
// 4 字节，前缀里即便有零星非法字节也不影响尾部边界）。
func traceTruncateResult(s string) (string, bool) {
	if len(s) <= traceToolResultMaxBytes {
		return s, false
	}
	cut := traceToolResultMaxBytes
	for cut > 0 && cut > traceToolResultMaxBytes-3 && isUTF8Continuation(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// isUTF8Continuation 判断字节是否是 UTF-8 多字节序列的后续字节（10xxxxxx）。
func isUTF8Continuation(b byte) bool {
	return b&0xC0 == 0x80
}

// knowledgeTraceScore 取轨迹里展示的得分：有重排分取重排分，否则向量
// 相似度；都没有为 nil（与契约 MessageTraceKnowledgeChunk.score 的口径一致）。
func knowledgeTraceScore(h KnowledgeHit) *float64 {
	if h.RerankScore != nil {
		return h.RerankScore
	}
	return h.VectorScore
}
