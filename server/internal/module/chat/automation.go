// automation.go 是会话模块的无头运行入口（规划书 M3）：建一个归档会话、
// 用该智能体的模型配置与工具跑一轮（用户消息 = 调用方给定的 prompt），把
// 会话 ID、助手消息 ID、正文、用量与工具调用摘要交回给调用方——automation、
// agenttask、汇报总结都经 registry 的适配器调用它，不感知本模块内部结构。
//
// 与交互式生成的差异只有三点：会话以归档状态创建（不污染侧栏最近会话，
// 用户仍可从任务 / 运行记录点进去看完整回答）；没有人订阅事件流
// （runGeneration 天然会把事件写进 Redis Stream，保持现状，不新开推流）；
// 总时长上限由调用方传入（自动化缺省 120 秒，子 agent 任务缺省 90 分钟），
// 超时后调用方把记录标为 timeout。
//
// 无头运行的两个模式：
//   - 自动化（Headless=true，Confirmable=false）：敏感的自定义与 MCP 工具、
//     生图工具一律不装配——用户不在场，确认等不到，生图按张计费。
//   - 子 agent 任务（Headless=true，Confirmable=true）：敏感工具照常装配，
//     遇到 confirm.required 时经 OnConfirmRequired 通知任务侧「暂停并询问」，
//     本轮运行随即停止（工具调用按拒绝回填）；用户批准后续跑由任务侧发起。
//
// 断点续跑：ResumeConversationID 非空时不再新建会话，在既有会话上追加一条
// 用户消息继续跑（已完成步骤保留，StepOffset 让新步骤的序号接在后面）。
// 记忆召回照常；抽取与摘要按各自原有的触发条件走，本入口不额外触发。
package chat

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// HeadlessRunTimeout 是无头运行的总时长缺省上限：调用方不传时生效。
const HeadlessRunTimeout = 120 * time.Second

// HeadlessRunInput 是无头运行一次的入参。
type HeadlessRunInput struct {
	// AgentID 是运行使用的智能体（归属校验在本模块完成，非本人或内置
	// 智能体一律 404）。续跑时为空：沿用会话已绑定的智能体。
	AgentID string
	// Title 是会话标题（如「自动化 · 每日晨报」）；续跑时忽略。
	Title string
	// Prompt 是用户消息正文：定时与手动触发就是自动化自己的 prompt；
	// webhook 触发由调用方拼上「不可信数据」的说明与 payload；续跑时是
	// 继续执行的指示（目标回顾 + 用户新的 guidance）。
	Prompt string
	// Headless 打开无头工具策略：生图 / 生视频工具不装配——用户不在场，
	// 不能替用户花钱；敏感工具是否装配由 Confirmable 决定。
	Headless bool
	// Confirmable 是「任务模式」开关：敏感的自定义与 MCP 工具照常装配，
	// 遇到确认时经 OnConfirmRequired 交给任务侧暂停并询问。只在 Headless
	// 下有意义；自动化等无人值守的运行保持 false（确认等不到）。
	Confirmable bool
	// UntrustedInput 是无头工具策略的「不可信输入」级别：prompt 里含外部
	// 系统发来的数据（webhook 触发）时打开，再收掉会写用户数据的工具
	//（todo_manage / expense_manage——外部数据可能指挥模型乱写用户数据）。
	// 定时与手动触发的 prompt 是用户自己写的，不开。
	UntrustedInput bool
	// Timeout 是本次运行的总时长上限；<=0 时用 HeadlessRunTimeout。
	Timeout time.Duration
	// ResumeConversationID 非空时在既有会话上续跑（不新建会话；Prompt 作为
	// 新的用户消息接在会话最新消息之后），为空时新建归档会话。
	ResumeConversationID string
	// StepOffset 是续跑时步骤序号的偏移（已完成步骤数），让同一任务的
	// 步骤 index 连续不重复。
	StepOffset int
	// OnStep 是步骤回调（每步报两次：running 与终态）；可空。
	OnStep func(HeadlessStep)
	// OnUsage 是逐轮用量回调（单轮口径、金额在途为空）：只做统计累计，
	// 轮间判定统一走 OnCheckpoint；可空。
	OnUsage func(HeadlessUsage)
	// OnConfirmRequired 是敏感调用出现时的回调（只在 Confirmable 下触发）：
	// 任务侧据此暂停任务并询问用户，本轮随即按停止收口；可空。
	OnConfirmRequired func(HeadlessConfirm) error
	// OnStart 是会话就绪的回调（新建或续用之后、生成开始之前）：任务侧
	// 据此保存断点续跑的会话引用，运行中途的暂停才有恢复的载体；可空。
	OnStart func(conversationID string)
	// MaxRounds 是任务给定的轮数上限（>0 时覆盖缺省传入运行器；上限触发
	// 的总结轮由运行器按 length 收口并映射成 tool_limit）；0 用运行器缺省。
	MaxRounds int
	// ExecApproved 是续跑开始时由服务端直接执行的已批准调用（原参数）；
	// 可空。执行结果注入续跑上下文（模型不再复现参数，也不再弹出确认）。
	ExecApproved *ExecApprovedCall
	// OnCheckpoint 是每轮循环顶部的检查钩子（任务侧轮间判定：暂停 /
	// 取消 / 费用上限按已对账累计判定），返回 true 表示停止运行；可空。
	OnCheckpoint func() bool
}

// HeadlessToolSummary 是一个工具调用的摘要（名称与成败）。
type HeadlessToolSummary struct {
	Name    string
	Success bool
}

// HeadlessRunResult 是无头运行一轮的结果。Status 取消息状态的会话侧口径：
// completed / stopped / failed / timeout（timeout 是 failed 的特例，按
// 落库的错误文案 genTimeoutMessage 区分，两处同源）。
type HeadlessRunResult struct {
	ConversationID     string
	AssistantMessageID string
	Content            string
	Usage              *MessageUsageDTO
	ToolCalls          []HeadlessToolSummary
	DurationMS         int64
	Status             string
	ErrorMessage       string
	// FinishReason 是映射后的结束原因（stop / length / tool_limit /
	// cancelled）；任务侧据此识别「到达轮数上限」（tool_limit）。
	FinishReason string
	// Rounds 是本次运行执行过工具的轮数（不含轮数上限触发的总结轮；任务
	// 侧回填 rounds_used，口径是已用轮数不超过上限）。
	Rounds     int
	ToolRounds int // 同 Rounds（字段名与运行器结果对齐，适配层直读）
	// PausedForConfirm 非空表示本轮因敏感操作确认而停止（任务侧按
	// paused+confirm 收口，pending 记录待确认的调用要素）。
	PausedForConfirm *HeadlessConfirm
}

// RunHeadless 无头运行一轮：建（或续用）归档会话 → 落用户消息与助手占位 →
// 复用生成主流程同步跑完（工具循环、收尾落库与交互式完全一致）→ 读回终态。
// 与 SendMessage 的差异：没有 SSE 客户端在泵事件，runGeneration 在本协程
// 同步执行，返回即终态已落库。
func (s *Service) RunHeadless(ctx context.Context, userID string, in HeadlessRunInput) (HeadlessRunResult, error) {
	var agent *AgentProfile
	var conv *Conversation
	if in.ResumeConversationID != "" {
		// 续跑：会话必须存在且属于该用户；智能体沿用会话绑定（入参的
		// AgentID 忽略——子 agent 与派发它的智能体相同，会话里已经绑定好）
		if !validUUID(in.ResumeConversationID) {
			return HeadlessRunResult{}, errs.ErrNotFound.WithDetail("会话不存在")
		}
		c, err := s.st.GetConversation(ctx, userID, in.ResumeConversationID)
		if err != nil {
			return HeadlessRunResult{}, errs.ErrInternal.WithDetail("查询会话失败: " + err.Error())
		}
		if c == nil {
			return HeadlessRunResult{}, errs.ErrNotFound
		}
		conv = c
		a, err := s.agents.Get(ctx, userID, conv.AgentID)
		if err != nil {
			return HeadlessRunResult{}, err
		}
		agent = a
	} else {
		if !validUUID(in.AgentID) {
			return HeadlessRunResult{}, errs.ErrNotFound.WithDetail("智能体不存在")
		}
		a, err := s.agents.Get(ctx, userID, in.AgentID)
		if err != nil {
			return HeadlessRunResult{}, err
		}
		agent = a
		// 归档会话：复用创建路径（变量过滤照旧），只多带归档标记；不广播
		// conversation.updated——没有人应该在侧栏或同步流里看到无头会话
		c, err := s.Create(ctx, userID, CreateRequest{AgentID: in.AgentID, Title: in.Title, Archived: true, Silent: true})
		if err != nil {
			return HeadlessRunResult{}, err
		}
		conv = s.conversationOf(c)
	}
	res, err := s.resolveChatModel(ctx, userID, agent.ProviderID, agent.ModelID)
	if err != nil {
		return HeadlessRunResult{}, err
	}
	if in.OnStart != nil {
		in.OnStart(conv.ID)
	}
	start := time.Now()
	userMsgID := idgen.NewID()
	asstMsgID := idgen.NewID()
	hub := newGenHub(s.redis, genStreamKey(asstMsgID), 0, s.log)
	act := &activeGen{
		conversationID: conv.ID,
		userID:         userID,
		messageID:      asstMsgID,
		startedAt:      start, // 无头运行同样进在途统计：开始时刻与耗时计时同源
		stop:           make(chan struct{}),
		hub:            hub,
	}
	if !s.actives.register(act) {
		hub.close()
		return HeadlessRunResult{}, errs.ErrRateLimited.WithDetail("并发生成数达到上限")
	}
	if !s.acquireGenLock(ctx, conv.ID, asstMsgID) {
		s.actives.unregister(act)
		hub.close()
		return HeadlessRunResult{}, errGenerating
	}
	// 续跑的用户消息接在会话最新消息之后（分支链与缺省发送同口径）；新
	// 会话只有这一轮：根分支不回溯历史
	parentID, root := "", true
	if in.ResumeConversationID != "" {
		parentID, root = s.proactiveParent(ctx, conv.ID)
	}
	userMsg := Message{
		ID:             userMsgID,
		ConversationID: conv.ID,
		UserID:         userID,
		Role:           RoleUser,
		Content:        in.Prompt,
		Attachments:    AttachmentList{},
		Status:         StatusCompleted,
		IsRoot:         root,
		CreatedAt:      time.Now().UTC(),
	}
	if parentID != "" {
		pid := parentID
		userMsg.ParentMessageID = &pid
	}
	asstMsg := Message{
		ID:             asstMsgID,
		ConversationID: conv.ID,
		UserID:         userID,
		Role:           RoleAssistant,
		Status:         StatusGenerating,
		CreatedAt:      userMsg.CreatedAt,
	}
	asstMsg.ParentMessageID = &userMsgID
	model := res.ModelID
	asstMsg.Model = &model
	if err := s.st.InsertMessagePair(ctx, &userMsg, &asstMsg); err != nil {
		s.actives.unregister(act)
		s.releaseGenLock(conv.ID, asstMsgID)
		hub.close()
		return HeadlessRunResult{}, errs.ErrInternal.WithDetail("写入消息失败: " + err.Error())
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = HeadlessRunTimeout
	}
	p := genParams{
		userID:            userID,
		conversationID:    conv.ID,
		assistantMsgID:    asstMsgID,
		assistantParentID: userMsg.ID,
		userMsgID:         userMsg.ID,
		userText:          in.Prompt,
		userAtts:          AttachmentList{},
		rootBranch:        root,
		agent:             agent,
		res:               res,
		title:             conv.Title,
		variables:         map[string]string{},
		memoryEnabled:     conv.MemoryEnabled && agentMemoryEnabled(agent),
		recallQuery:       in.Prompt,
		knowledgeQuery:    in.Prompt,
		cites:             newCitationPool(),
		hub:               hub,
		act:               act,
		runTimeout:        timeout,
		headless:          in.Headless,
		untrusted:         in.UntrustedInput,
		baseCtx:           ctx,
		requestID:         idgen.NewID(),
		// 子 agent 任务模式挂钩：步骤回调、逐轮用量回调、敏感确认询问、
		// 轮间检查钩子与放行凭证（都只在无头任务运行里非空；交互式与
		// 自动化不受影响）
		steps:             newStepEmitter(in.OnStep, in.StepOffset),
		onUsage:           in.OnUsage,
		confirmTask:       in.Confirmable,
		onConfirmRequired: in.OnConfirmRequired,
		execApproved:      in.ExecApproved,
		checkRound:        in.OnCheckpoint,
		taskMaxRounds:     in.MaxRounds,
	}
	// 事件流的 message.start 与交互式同序（先于运行器的任何事件）；没有人
	// 订阅，只进 Redis Stream（保留期内可用于排查），到期自然清理
	hub.publish("message.start", messageStartData{MessageID: asstMsgID, Model: res.ModelID})
	// 同步执行生成：超时、panic 的兜底都在 runGeneration 内部（落库失败、
	// 释放登记与锁），返回即终态
	s.runGeneration(&p)

	out := HeadlessRunResult{ConversationID: conv.ID, AssistantMessageID: asstMsgID}
	out.DurationMS = time.Since(start).Milliseconds()
	if p.stoppedForConfirm != nil {
		c := *p.stoppedForConfirm
		out.PausedForConfirm = &c
	}
	m, err := s.st.GetMessageInConversation(context.Background(), conv.ID, asstMsgID)
	if err != nil || m == nil {
		if err != nil {
			s.log.Error().Err(err).Str("message_id", asstMsgID).Msg("无头运行读回助手消息失败")
		}
		out.Status = StatusFailed
		out.ErrorMessage = "生成结果保存失败，请稍后在运行记录里重试"
		return out, nil
	}
	out.Content = m.Content
	out.Usage = m.Usage
	for _, tc := range m.ToolCalls {
		success := false
		if tc.Success != nil {
			success = *tc.Success
		}
		out.ToolCalls = append(out.ToolCalls, HeadlessToolSummary{Name: tc.ToolName, Success: success})
	}
	switch m.Status {
	case StatusCompleted, StatusStopped:
		out.Status = m.Status
	default:
		// failed 与（落库失败的）generating 都按失败收口；错误文案是
		// genTimeoutMessage 的是总时长上限截断，标为 timeout
		out.Status = StatusFailed
		if m.ErrorMessage != nil {
			out.ErrorMessage = *m.ErrorMessage
			if *m.ErrorMessage == genTimeoutMessage {
				out.Status = "timeout"
			}
		}
		if out.ErrorMessage == "" {
			out.ErrorMessage = "生成失败，请稍后在运行记录里查看"
		}
	}
	out.Rounds = p.toolRounds
	out.ToolRounds = p.toolRounds
	// tool_limit 只认运行器的上限信号：上限触发的总结轮固定按 length 收尾
	// 且模型调用次数会超过上限（mapFinishReasonStatic 的既有口径），恰好
	// 在最后一轮自然收尾的运行不会误判成上限暂停
	out.FinishReason = mapFinishReasonStatic(&p, p.finish)
	return out, nil
}

// conversationOf 把会话 DTO 折回表行（无头运行内部使用；只取本入口用到的
// 字段，其余为零值即可——生成主流程不读它们）。
func (s *Service) conversationOf(c ConversationDTO) *Conversation {
	return &Conversation{
		ID:            c.ID,
		UserID:        "",
		AgentID:       c.AgentID,
		Title:         c.Title,
		Archived:      c.Archived,
		MemoryEnabled: c.MemoryEnabled,
	}
}

// DeleteArchivedConversation 删除一个归档会话（自动化模块修剪运行历史时
// 的配套窄接口）：只删确实带归档标记且属于该用户的会话——用户可见的
// 普通会话永远不会被这里删掉。不是归档会话、或会话还在生成中时静默跳过
// （返回 nil）：修剪路径不因残留会话失败，下一轮修剪还有机会。
func (s *Service) DeleteArchivedConversation(ctx context.Context, userID, conversationID string) error {
	c, err := s.st.GetConversation(ctx, userID, conversationID)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询会话失败: " + err.Error())
	}
	if c == nil || !c.Archived {
		return nil
	}
	if s.generationInFlight(ctx, conversationID) {
		return nil
	}
	if _, err := s.st.DeleteConversation(ctx, userID, conversationID); err != nil {
		return errs.ErrInternal.WithDetail("删除会话失败: " + err.Error())
	}
	return nil
}
