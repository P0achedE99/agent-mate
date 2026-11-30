package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 标题生成的参数（任务简报 I 节）。
const (
	titleMaxRunes       = 12 // 标题最多 12 个字
	titleMaxOutputToken = 24
)

// titleTask 是队列里的一条标题生成任务。
type titleTask struct {
	ConversationID string `json:"conversation_id"`
	UserID         string `json:"user_id"`
}

// HandleTitleTask 消费标题生成任务：取会话的第一条用户消息与第一条助手消息，
// 用会话智能体对应的模型做一次非流式调用生成标题；只有标题仍是「新对话」时
// 才更新（带条件的更新保证并发安全），更新后发 conversation.updated 事件。
// 幂等：标题已不是默认值时直接成功返回；失败返回错误让消息重试。
func (s *Service) HandleTitleTask(ctx context.Context, body []byte) error {
	var t titleTask
	if err := json.Unmarshal(body, &t); err != nil {
		// 消息体损坏不是暂时性错误，重试也不会好：直接丢弃（返回 nil）
		s.log.Warn().Err(err).Msg("标题任务消息体解析失败，丢弃")
		return nil
	}
	if !validUUID(t.ConversationID) || !validUUID(t.UserID) {
		s.log.Warn().Msg("标题任务字段不合法，丢弃")
		return nil
	}

	conv, err := s.st.GetConversation(ctx, t.UserID, t.ConversationID)
	if err != nil {
		return errs.ErrInternal.WithDetail("标题任务查询会话失败: " + err.Error())
	}
	if conv == nil {
		s.log.Info().Str("conversation_id", t.ConversationID).Msg("标题任务的会话不存在，跳过")
		return nil
	}
	// 只有标题还是默认值才需要起名；并发场景下后到的任务在这里自然幂等
	if conv.Title != DefaultTitle {
		return nil
	}

	// 第一条用户消息与第一条助手消息作为标题素材
	userMsg, err := s.st.FirstMessageByRole(ctx, conv.ID, RoleUser)
	if err != nil {
		return errs.ErrInternal.WithDetail("标题任务查询用户消息失败: " + err.Error())
	}
	asstMsg, err := s.st.FirstMessageByRole(ctx, conv.ID, RoleAssistant)
	if err != nil {
		return errs.ErrInternal.WithDetail("标题任务查询助手消息失败: " + err.Error())
	}
	if userMsg == nil || asstMsg == nil {
		return nil // 素材不足，等下次问答再派发
	}

	// 会话智能体对应的模型（解析方式与对话一致），带用量观察者与用户上下文
	agent, err := s.agents.Get(ctx, t.UserID, conv.AgentID)
	if err != nil {
		// 智能体已被删除：标题生成不出来，直接跳过任务——返回错误只会
		// 重试三次后进死信队列，没有任何收益
		if errs.From(err).HTTP == http.StatusNotFound {
			return nil
		}
		return err
	}
	res, err := s.resolveChatModel(ctx, t.UserID, agent.ProviderID, agent.ModelID)
	if err != nil {
		// 渠道解析失败里的两类配置缺口（没有渠道 11502、模型不在渠道里
		// 11516）：与上面「智能体已被删除」同理，返回错误只会重试后进死信
		// 队列，没有收益；用户补好渠道/模型后下一轮问答会重新派发任务。
		// 两类的修法不同（配渠道 vs 改模型），日志按码区分并带上码
		be := errs.From(err)
		if be.Code == errNoChatChannel.Code || be.Code == errModelNotInChannel.Code {
			msg := "标题任务没有可用的对话渠道，跳过"
			if be.Code == errModelNotInChannel.Code {
				msg = "标题任务的模型不在对话渠道的模型列表里，跳过"
			}
			s.log.Info().Str("conversation_id", t.ConversationID).Int("code", be.Code).Msg(msg)
			return nil
		}
		return err
	}
	model, err := s.factory(ctx, res)
	if err != nil {
		return errs.ErrInternal.WithDetail("标题任务构造模型失败: " + err.Error())
	}

	callCtx := ctxx.WithUserID(ctx, t.UserID)
	msgs := []llmtypes.Message{
		{Role: llmtypes.RoleSystem, Content: "你是会话标题生成器，只输出标题本身，不加任何前缀、引号或解释。"},
		{Role: llmtypes.RoleUser, Content: "用不超过 12 个字概括这段对话的主题，只输出标题。\n\n用户：" +
			truncateTitleSource(userMsg.Content) + "\n\n助手：" + truncateTitleSource(asstMsg.Content)},
	}
	reply, _, err := model.Chat(callCtx, msgs, llmtypes.RequestOptions{
		Model:           res.ModelID,
		MaxOutputTokens: titleMaxOutputToken,
	})
	if err != nil {
		return err // 暂时性失败：返回错误让消息重试
	}
	title := sanitizeTitle(reply.Content)
	if title == "" || title == DefaultTitle {
		return nil // 没产出有效标题：不更新，也不无限重试
	}

	// 带条件的更新保证并发安全：标题被并发改过（比如用户手动改名）就不再覆盖
	changed, err := s.st.CASConversationTitle(ctx, conv.ID, DefaultTitle, title)
	if err != nil {
		return errs.ErrInternal.WithDetail("标题更新失败: " + err.Error())
	}
	if !changed {
		return nil
	}
	// 更新后广播会话更新（自动命名完成）
	if fresh, err := s.st.GetConversation(ctx, t.UserID, t.ConversationID); err == nil && fresh != nil {
		dto := toConversationDTO(*fresh, s.briefBestEffort(ctx, fresh.AgentID))
		s.attachSummaryState(ctx, fresh, &dto)
		s.publishSyncBestEffort(ctx, t.UserID, "conversation.updated", conversationUpdatedData{
			ConversationID: fresh.ID,
			Action:         "updated",
			Conversation:   &dto,
		})
	}
	return nil
}

// truncateTitleSource 截断标题素材，避免超长消息把标题调用撑爆。
func truncateTitleSource(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "（无正文）"
	}
	const limit = 400
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

// sanitizeTitle 清理模型输出的标题：去掉首尾空白与包裹引号、截掉换行后的内容、
// 限制在 12 个字以内。
func sanitizeTitle(s string) string {
	s = strings.TrimSpace(s)
	// 只取第一行（模型可能带解释）
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	s = strings.Trim(s, "\"'“”「」『』【】《》")
	if utf8.RuneCountInString(s) > titleMaxRunes {
		s = string([]rune(s)[:titleMaxRunes])
	}
	return s
}
