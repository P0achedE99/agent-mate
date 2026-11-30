// proactive.go 是主动消息的投递入口（规划书 T1/T6，主对话第一棒）：待办
// 提醒、自动化结果、子 agent 汇报等系统消息以助手身份写进会话，经同步通道
// `message.appended` 推给在线设备；离线设备上线拉消息列表时自然补齐。
// 不调用模型：正文由调用方给定（提醒用固定模板，第二棒的自动化结果同理）。
// 投递与会话生成共用同一把 Redis 会话锁：拿得到就把消息插在两轮生成之间，
// 顺序更自然；拿不到（生成中且等满上限）照样插入——提醒的准时性优先于
// 消息顺序，宁可让下轮生成晚一点看到它。
package chat

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// ProactiveInput 是一条主动消息的入参（PostProactive 用）。
type ProactiveInput struct {
	// Origin 是消息来源：reminder / automation / task_report / system 之一
	// （chat 留给普通对话，传入即拒绝）。
	Origin string
	// Content 是消息正文（助手身份），1 到 8000 字。
	Content string
	// Card 是操作卡片（提醒的完成 / 推迟按钮等），可空；序列化后不超过
	// 16 KiB。
	Card map[string]any
	// DedupeKey 是幂等键：非空且该会话里已有同键消息时直接返回那条，不再
	// 插入（同一轮投递重试共用一键；重复提醒每次到点的键不同）。会话内
	// 唯一由部分唯一索引兜底。
	DedupeKey string
	// LockWait 覆盖与生成互斥的等待上限（0 用缺省 20 秒）：子 agent 任务
	// 的汇报按简报口径最多等 60 秒——会话正在生成时等这一轮结束再发。
	LockWait time.Duration
}

// 主动消息的边界：正文 8000 字、卡片 16 KiB、锁自持 30 秒（插入只在持锁
// 窗口内发生，TTL 只防持有方崩溃后锁不释放）。
const (
	proactiveMaxContentRunes = 8000
	proactiveMaxCardBytes    = 16 << 10
	proactiveLockTTL         = 30 * time.Second
	// proactiveLockPoll 是等待锁的重试间隔。
	proactiveLockPoll = 200 * time.Millisecond
)

// proactiveLockWait 是与会话生成互斥的等待上限（简报口径 20 秒）。用变量
// 便于集成测试缩短（与 genTimeout 同一做法）。
var proactiveLockWait = 20 * time.Second

// messageAppendedData 对应契约 MessageAppendedEventData。
type messageAppendedData struct {
	ConversationID string     `json:"conversation_id"`
	Message        MessageDTO `json:"message"`
}

// PostProactive 向会话投递一条主动消息（待办提醒、自动化、子 agent 汇报等
// 经窄接口调用）。幂等：DedupeKey 非空且该会话已有同键消息时原样返回那条。
// 与会话里的生成互斥：最多等 20 秒，等不到照常插入（见文件头注释）。发布
// 同步事件失败只记日志，不影响落库（客户端上线补拉）。
func (s *Service) PostProactive(ctx context.Context, userID, conversationID string, in ProactiveInput) (MessageDTO, error) {
	// 1. 归属与入参校验：别人的会话写不进（mustGetConversation 统一 404）
	c, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return MessageDTO{}, err
	}
	if !validProactiveOrigin(in.Origin) {
		return MessageDTO{}, errInvalidProactive.WithDetail("origin 只支持 reminder、automation、task、task_report、system")
	}
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return MessageDTO{}, errInvalidProactive.WithDetail("content 不能为空")
	}
	if utf8.RuneCountInString(content) > proactiveMaxContentRunes {
		return MessageDTO{}, errInvalidProactive.WithDetail("content 不能超过 8000 字")
	}
	if len(in.Card) > 0 {
		b, merr := json.Marshal(in.Card)
		if merr != nil {
			return MessageDTO{}, errInvalidProactive.WithDetail("card 序列化失败: " + merr.Error())
		}
		if len(b) > proactiveMaxCardBytes {
			return MessageDTO{}, errInvalidProactive.WithDetail("card 序列化后超过 16 KiB")
		}
	}
	// 2. 幂等快路径：同键消息已在，直接复用（拿锁之前先查，绝大多数重复
	// 投递在这里返回，不与生成抢锁）
	dedupeKey := strings.TrimSpace(in.DedupeKey)
	if dedupeKey != "" {
		if m, gerr := s.st.GetMessageByDedupeKey(ctx, c.ID, dedupeKey); gerr != nil {
			return MessageDTO{}, errs.ErrInternal.WithDetail("查询幂等键失败: " + gerr.Error())
		} else if m != nil {
			return toMessageDTO(*m), nil
		}
	}
	// 3. 与生成互斥：拿会话生成锁（最多等 20 秒），拿不到照样插入
	lockValue := idgen.NewID()
	wait := in.LockWait
	if wait <= 0 {
		wait = proactiveLockWait
	}
	locked := s.acquireGenLockWait(ctx, c.ID, lockValue, wait)
	if locked {
		defer s.releaseGenLock(c.ID, lockValue)
	}
	// 拿到锁后补一次幂等检查（等锁期间别的实例可能已插入同键消息）
	if dedupeKey != "" {
		if m, gerr := s.st.GetMessageByDedupeKey(ctx, c.ID, dedupeKey); gerr != nil {
			return MessageDTO{}, errs.ErrInternal.WithDetail("查询幂等键失败: " + gerr.Error())
		} else if m != nil {
			return toMessageDTO(*m), nil
		}
	}
	// 4. 组装并插入：助手身份、已完成、按会话最新消息接链（与缺省发送同
	// 口径），空会话首条为根。接链失败不阻塞插入（parent 为空的消息按
	// 「接在前一条之前」的既有兜底参与回溯）。
	parentID, root := s.proactiveParent(ctx, c.ID)
	m := Message{
		ConversationID: c.ID,
		UserID:         userID,
		Role:           RoleAssistant,
		Content:        content,
		Origin:         in.Origin,
		Status:         StatusCompleted,
		IsRoot:         root,
		CreatedAt:      time.Now().UTC(),
	}
	if parentID != "" {
		pid := parentID
		m.ParentMessageID = &pid
	}
	if len(in.Card) > 0 {
		m.Card = CardMap(in.Card)
	}
	if dedupeKey != "" {
		key := dedupeKey
		m.DedupeKey = &key
	}
	if err := s.st.InsertMessage(ctx, &m); err != nil {
		// 并发绕过快路径撞了幂等唯一索引：重读返回已有的那条
		if dedupeKey != "" && isUniqueViolation(err) {
			if existing, gerr := s.st.GetMessageByDedupeKey(ctx, c.ID, dedupeKey); gerr == nil && existing != nil {
				return toMessageDTO(*existing), nil
			}
		}
		return MessageDTO{}, errs.ErrInternal.WithDetail("写入主动消息失败: " + err.Error())
	}
	// 5. 刷新会话最近消息时间（列表排序与「有新消息」的展示依据）
	if terr := s.st.TouchConversation(ctx, c.ID, m.CreatedAt); terr != nil {
		s.log.Warn().Err(terr).Str("conversation_id", c.ID).Msg("主动消息刷新会话时间失败")
	}
	// 6. 推给在线设备：message.appended（发布失败只记日志，上线补拉兜底）
	dto := toMessageDTO(m)
	s.publishSyncBestEffort(ctx, userID, "message.appended", messageAppendedData{
		ConversationID: c.ID,
		Message:        dto,
	})
	return dto, nil
}

// validProactiveOrigin 校验主动消息的来源：chat 是普通对话的专属来源，
// 主动消息不接受。
func validProactiveOrigin(origin string) bool {
	switch origin {
	case OriginReminder, OriginAutomation, OriginTask, OriginTaskReport, OriginSystem:
		return true
	}
	return false
}

// proactiveParent 定位主动消息的挂链点：会话最新一条消息（与缺省发送同
// 口径）；空会话返回 (空串, true)，消息成为根节点。查询失败按空会话兜底，
// 不阻塞投递。
func (s *Service) proactiveParent(ctx context.Context, conversationID string) (string, bool) {
	rows, _, err := s.st.ListMessagesDesc(ctx, conversationID, "", 1)
	if err != nil || len(rows) == 0 {
		return "", true
	}
	return rows[0].ID, false
}

// acquireGenLockWait 尝试拿会话生成锁，最多等 wait 时长（主动消息与生成
// 互斥的口径：等得到就插在两轮生成之间，等不到照常插入）。redis 为 nil
// （单测）时视为立即拿到。
func (s *Service) acquireGenLockWait(ctx context.Context, conversationID, value string, wait time.Duration) bool {
	if s.redis == nil {
		return true
	}
	deadline := time.Now().Add(wait)
	key := s.redis.Key(genLockKey(conversationID))
	for {
		if s.redis.Raw().SetNX(ctx, key, value, proactiveLockTTL).Val() {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(proactiveLockPoll):
		}
	}
}

// AutomationRunDelivery 是自动化结果回对话的一次投递（automation 模块经
// 窄接口调用，注册文件适配）：正文与卡片要素由调用方给定，卡片形状、来源
// 标记与幂等键在本模块固定。
type AutomationRunDelivery struct {
	// AutomationID / AutomationName 是自动化的 ID 与名称（卡片展示用）。
	AutomationID   string
	AutomationName string
	// RunID 是运行记录 ID（幂等键的一部分：同一轮投递重试只发一条）。
	RunID string
	// Status 是运行记录的终态（success / failed / timeout / skipped）。
	Status string
	// Content 是消息正文：成功是运行输出，失败是中文的失败说明。
	Content string
}

// DeliverAutomationRun 把一条到达终态的自动化运行结果作为主动消息送回对话
// （主对话第二棒）：来源会话还在且未归档就回原会话，否则落到用户的主对话
// （没有会顺手建，与提醒同一做法）。正文以助手身份落库，卡片
// type=automation_run，幂等键 automation_run:<run_id>——重复投递（同一
// 运行的重试）只会落一条消息。
func (s *Service) DeliverAutomationRun(ctx context.Context, userID, sourceConversationID string, in AutomationRunDelivery) (MessageDTO, error) {
	target, err := s.ResolveReminderTarget(ctx, userID, sourceConversationID)
	if err != nil {
		return MessageDTO{}, err
	}
	return s.PostProactive(ctx, userID, target, ProactiveInput{
		Origin: OriginAutomation,
		// 正文兜底：终态消息不能是空正文（PostProactive 会拒绝），调用方
		// 漏给失败说明时退化为一句通用文案
		Content: proactiveAutomationContent(in),
		Card: map[string]any{
			"type":            "automation_run",
			"automation_id":   in.AutomationID,
			"run_id":          in.RunID,
			"status":          in.Status,
			"automation_name": in.AutomationName,
		},
		DedupeKey: "automation_run:" + in.RunID,
	})
}

// proactiveAutomationContent 组装自动化结果消息的正文：非空原样返回（截到
// 主动消息的正文上限内），空则按终态给一句中文兜底。
func proactiveAutomationContent(in AutomationRunDelivery) string {
	if c := strings.TrimSpace(in.Content); c != "" {
		return truncateRunesN(c, proactiveMaxContentRunes)
	}
	if in.Status == "success" {
		return "「" + in.AutomationName + "」运行完成（没有返回内容）。"
	}
	return "「" + in.AutomationName + "」这次没有执行成功，详情可在自动化页面的运行记录里查看。"
}

// ResolveReminderTarget 为提醒类投递解析落点会话（todo 模块经窄接口调用，
// 注册文件适配）：来源会话还在且未归档就回原会话；否则落到用户的主对话
// （没有会顺手建）。返回会话 ID。查询带用户过滤（GetConversation）：「别
// 人的会话」与「不存在的会话」同按不存在处理——既不泄露会话存在性，也
// 不会把本该落主对话的投递变成 404（写入侧 mustGetConversation 只兜住越权
// 写入，兜不住这里的存在性探针）。
func (s *Service) ResolveReminderTarget(ctx context.Context, userID, sourceConversationID string) (string, error) {
	if sourceConversationID != "" {
		if !validUUID(sourceConversationID) {
			// 非法 ID 直接当不存在处理，避免打到数据库报 500
			sourceConversationID = ""
		} else if c, err := s.st.GetConversation(ctx, userID, sourceConversationID); err != nil {
			return "", errs.ErrInternal.WithDetail("查询来源会话失败: " + err.Error())
		} else if c != nil && !c.Archived {
			return c.ID, nil
		}
	}
	main, err := s.MainConversation(ctx, userID)
	if err != nil {
		return "", err
	}
	return main.ID, nil
}
