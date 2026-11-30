// 历史对话问答的两个隐式工具（I3）：用户问「我之前问过……」「上次那个
// 报错怎么解决的」时，智能体先用 history_search 在本人历史消息里找相关片段，
// 再用 history_read 读命中消息前后的上下文，回答时说明出自哪个会话、哪一天。
// 与 memory_manage 同类的隐式工具：不在 EnabledTool 枚举里、智能体不可勾选，
// 但不受「只在主对话」的限制——所有会话里都可用（回溯历史不分会话）；
// 不可信输入的无头运行不装配（外部 payload 可能借工具翻用户历史）。
// 每次生成各最多调用 5 次（防循环空转）。数据访问走本模块自己的仓储
// （会话与消息本来就是 chat 模块的表），检索复用全局搜索的 ILIKE 口径；
// 仓库里没有消息向量检索的基础设施，语义召回无从叠加，不做。工具是无共享
// 状态的纯调用，无需加锁。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 两个历史工具的模型侧名称（隐式工具，不在 builtinToolNames /
// EnabledTool 枚举里）。
const (
	agentToolHistorySearch = "history_search"
	agentToolHistoryRead   = "history_read"
)

// historyToolMaxCalls 是每个工具每次生成允许的调用次数上限（防循环）。
const historyToolMaxCalls = 5

// 历史工具的参数口径：检索条数默认 8、上限 20；读取窗口默认前后各 6 条、
// 上限 20。检索词下限 2 个字与全局搜索的正文口径一致（单字命中太泛）。
const (
	historyToolDefaultLimit  = 8
	historyToolMaxLimit      = 20
	historyToolQueryMaxRunes = 200
	historyReadDefaultWindow = 6
	historyReadMaxWindow     = 20
	// historySnippetRunes 是命中片段前后各取的字符数（简报口径：约 80 字）。
	historySnippetRunes = 80
	// historyItemMaxRunes 是 history_read 结果里单条消息正文的截断上限：
	// 窗口最大 41 条，逐条全量会把上下文撑爆，截到 600 字足够看清一段问答。
	historyItemMaxRunes = 600
	// historyReadBudgetRunes 是 history_read 单次结果的总正文预算（超出从
	// 末尾丢条目）：与 knowledge_search 工具的 token 预算同一思路。
	historyReadBudgetRunes = 12000
)

// historyToolDescription 是 history_search 给模型看的说明：何时调用、
// 找到后用 history_read 读上下文、找不到如实说、回答注明出处。
const historySearchToolDescription = "在用户本人以前的历史对话里检索消息。当用户问起以前聊过的内容" +
	"（「我之前问过……吗」「上次那个 Python 报错是怎么解决的」「我什么时候说过……」）时先用它找。" +
	"query 是检索关键词（2 到 200 字）；找到相关消息后通常再用 history_read 读它前后的上下文再回答；" +
	"只在当前对话里就能答出的问题不必调用。检索不到就如实告诉用户没有找到，不要编造过去对话的内容；" +
	"引用结果时说明出自哪个会话、哪一天。"

// historyReadToolDescription 是 history_read 给模型看的说明。
const historyReadToolDescription = "读取用户历史对话里某条消息前后的上下文。先用 history_search 找到相关消息，" +
	"再用 message_id（或 conversation_id）读它前后各 window 条消息（按时间正序），带着会话标题；" +
	"只返回用户自己的对话。"

// historySearchParams 是 history_search 的参数 schema。
const historySearchParams = `{"type":"object","properties":{` +
	`"query":{"type":"string","minLength":2,"maxLength":200,"description":"检索关键词，2 到 200 字，尽量用用户提到过的原词"},` +
	`"limit":{"type":"integer","minimum":1,"maximum":20,"description":"返回条数上限，默认 8，最大 20"},` +
	`"include_current":{"type":"boolean","description":"是否把当前会话也纳入检索，默认 false"}}` +
	`,"required":["query"]}`

// historyReadParams 是 history_read 的参数 schema。
const historyReadParams = `{"type":"object","properties":{` +
	`"conversation_id":{"type":"string","description":"会话 ID（与 message_id 二选一）；单独给时读该会话最近的消息"},` +
	`"message_id":{"type":"string","description":"消息 ID（与 conversation_id 二选一，都给时以 message_id 为准）"},` +
	`"window":{"type":"integer","minimum":1,"maximum":20,"description":"读取目标消息前后各多少条，默认 6，最大 20"}}}`

// historyRoleLabel 是消息角色在结果文本里的中文标签。
func historyRoleLabel(role string) string {
	if role == RoleAssistant {
		return "助手"
	}
	return "用户"
}

// historyTimeOf 把消息时间格式化成结果文本里的展示口径（固定 UTC+8，与
// 工具结果里其他时间一致）。
func historyTimeOf(t time.Time) string {
	return t.In(toolTZCN).Format("2006-01-02 15:04")
}

// historySnippet 取 content 里首次命中 q 处前后各约 80 字的片段（大小写
// 不敏感、按字符裁剪）；未命中时回原文开头（窗口里出现的消息就是命中）。
func historySnippet(content, q string) string {
	idx := strings.Index(strings.ToLower(content), strings.ToLower(q))
	if idx < 0 {
		idx = 0
	}
	rs := []rune(content)
	start := idx - historySnippetRunes
	if start < 0 {
		start = 0
	}
	end := idx + len([]rune(q)) + historySnippetRunes
	if end > len(rs) {
		end = len(rs)
	}
	s := string(rs[start:end])
	if start > 0 {
		s = "…" + s
	}
	if end < len(rs) {
		s += "…"
	}
	return s
}

// historySearchTool 装配 history_search（非敏感）。guard 是本轮的调用计数
// （buildTools 每轮新建）。
func (s *Service) historySearchTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolHistorySearch, historySearchToolDescription,
		json.RawMessage(historySearchParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execHistorySearch(ctx, p, guard, args)
		})
}

// historyReadTool 装配 history_read（非敏感）。
func (s *Service) historyReadTool(p *genParams, guard *callCounter) agentkit.Tool {
	return agentkit.NewFuncTool(agentToolHistoryRead, historyReadToolDescription,
		json.RawMessage(historyReadParams), false,
		func(ctx context.Context, args json.RawMessage) (agentkit.ToolResult, error) {
			return s.execHistoryRead(ctx, p, guard, args)
		})
}

// execHistorySearch 是 history_search 的执行体：检索本人的历史消息（默认
// 排除当前会话），结果按时间倒序返回命中片段、角色、会话与消息 ID、时间。
func (s *Service) execHistorySearch(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里检索历史的次数已达上限（%d 次），请先把结果告诉用户", historyToolMaxCalls)
	}
	var a struct {
		Query          string `json:"query"`
		Limit          *int   `json:"limit"`
		IncludeCurrent bool   `json:"include_current"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		msg := "参数不合法："
		if f := toolJSONField(err); f != "" {
			msg += f + " 字段的 JSON 类型不对，请按参数说明传值；"
		}
		return agentkit.ToolResult{}, errors.New(msg + "query 必填（2 到 200 字）")
	}
	query := strings.TrimSpace(a.Query)
	if n := utf8.RuneCountInString(query); n < 2 || n > historyToolQueryMaxRunes {
		return agentkit.ToolResult{}, fmt.Errorf("query 需为 2 到 %d 字的检索关键词", historyToolQueryMaxRunes)
	}
	limit := historyToolDefaultLimit
	if a.Limit != nil {
		if *a.Limit < 1 || *a.Limit > historyToolMaxLimit {
			return agentkit.ToolResult{}, fmt.Errorf("limit 需在 1 到 %d 之间", historyToolMaxLimit)
		}
		limit = *a.Limit
	}
	exclude := p.conversationID
	if a.IncludeCurrent {
		exclude = ""
	}
	rows, err := s.st.SearchHistoryMessages(ctx, p.userID, query, exclude, limit)
	if err != nil {
		ev := s.log.Warn().Err(err).Str("detail", errs.From(err).Detail())
		if p.conversationID != "" {
			ev = ev.Str("conversation_id", p.conversationID)
		}
		ev.Msg("历史消息检索失败")
		return agentkit.ToolResult{}, errors.New("历史对话检索失败，请稍后再试")
	}
	if len(rows) == 0 {
		return agentkit.ToolResult{
			Content: "没有在用户的历史对话里找到与「" + query + "」相关的消息。" +
				"请如实告诉用户没有找到相关记录，不要编造过去对话的内容。",
			Summary: "历史检索「" + truncateRunesN(query, 30) + "」无结果",
		}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "在用户的历史对话里找到 %d 条相关消息（按时间从新到旧）：", len(rows))
	for i, r := range rows {
		fmt.Fprintf(&b, "\n\n%d. 会话《%s》（conversation_id：%s）\n   消息 ID：%s｜%s｜%s\n   片段：%s",
			i+1, truncateRunesN(r.Title, 60), r.ConversationID,
			r.MessageID, historyRoleLabel(r.Role), historyTimeOf(r.CreatedAt),
			historySnippet(r.Content, query))
	}
	b.WriteString("\n\n需要看某条消息前后的完整对话时，用 history_read 按 message_id 读取上下文；" +
		"回答里引用时说明出自哪个会话、哪一天。")
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("历史检索「%s」返回 %d 条命中", truncateRunesN(query, 30), len(rows)),
	}, nil
}

// execHistoryRead 是 history_read 的执行体：conversation_id 与 message_id
// 二选一（都给以 message_id 为准），读锚点消息前后各 window 条（按时间正序），
// 只限本人。
func (s *Service) execHistoryRead(ctx context.Context, p *genParams, guard *callCounter, args json.RawMessage) (agentkit.ToolResult, error) {
	if guard != nil && !guard.allow() {
		return agentkit.ToolResult{}, fmt.Errorf("这轮回答里读取历史的次数已达上限（%d 次），请先把结果告诉用户", historyToolMaxCalls)
	}
	var a struct {
		ConversationID string `json:"conversation_id"`
		MessageID      string `json:"message_id"`
		Window         *int   `json:"window"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return agentkit.ToolResult{}, errors.New("参数不合法：conversation_id 与 message_id 二选一，window 可选（1 到 20）")
	}
	window := historyReadDefaultWindow
	if a.Window != nil {
		if *a.Window < 1 || *a.Window > historyReadMaxWindow {
			return agentkit.ToolResult{}, fmt.Errorf("window 需在 1 到 %d 之间", historyReadMaxWindow)
		}
		window = *a.Window
	}
	a.ConversationID = strings.TrimSpace(a.ConversationID)
	a.MessageID = strings.TrimSpace(a.MessageID)
	if a.ConversationID == "" && a.MessageID == "" {
		return agentkit.ToolResult{}, errors.New("需要 conversation_id 或 message_id（至少一个）")
	}
	// 锚点：给了 message_id 以它为准（会话 ID 从消息本身带出），否则锚在
	// 该会话最近的一条消息上（读会话的最近一段）
	anchorID, convID := "", a.ConversationID
	if a.MessageID != "" {
		m, err := s.st.GetMessage(ctx, p.userID, a.MessageID)
		if err != nil {
			ev := s.log.Warn().Err(err).Str("detail", errs.From(err).Detail())
			if p.conversationID != "" {
				ev = ev.Str("conversation_id", p.conversationID)
			}
			ev.Str("message_id", a.MessageID).Msg("历史消息读取失败")
			return agentkit.ToolResult{}, errors.New("历史对话读取失败，请稍后再试")
		}
		if m == nil {
			return agentkit.ToolResult{
				Content: "没有找到这条消息，或它不属于当前用户。",
				Summary: "历史读取：消息不存在",
			}, nil
		}
		anchorID, convID = m.ID, m.ConversationID
	}
	// 会话标题：GetConversation 自带归属过滤（别人的会话按不存在处理），
	// conversation_id 路径在这里挡越权，message_id 路径只是补标题
	conv, err := s.st.GetConversation(ctx, p.userID, convID)
	if err != nil {
		ev := s.log.Warn().Err(err).Str("detail", errs.From(err).Detail())
		if p.conversationID != "" {
			ev = ev.Str("conversation_id", p.conversationID)
		}
		ev.Msg("历史会话读取失败")
		return agentkit.ToolResult{}, errors.New("历史对话读取失败，请稍后再试")
	}
	if conv == nil {
		return agentkit.ToolResult{
			Content: "没有找到这个会话，或它不属于当前用户。",
			Summary: "历史读取：会话不存在",
		}, nil
	}
	convTitle := conv.Title
	if a.MessageID == "" {
		// 只给会话 ID：锚点取会话最新一条消息；空会话如实说明
		last, _, err := s.st.ListMessagesDesc(ctx, convID, "", 1)
		if err != nil {
			return agentkit.ToolResult{}, errors.New("历史对话读取失败，请稍后再试")
		}
		if len(last) == 0 {
			return agentkit.ToolResult{
				Content: "这个会话里还没有消息。",
				Summary: "历史读取：会话为空",
			}, nil
		}
		anchorID = last[0].ID
	}
	rows, err := s.st.ListMessagesAround(ctx, convID, anchorID, window)
	if err != nil {
		ev := s.log.Warn().Err(err).Str("detail", errs.From(err).Detail())
		if p.conversationID != "" {
			ev = ev.Str("conversation_id", p.conversationID)
		}
		ev.Msg("历史消息上下文读取失败")
		return agentkit.ToolResult{}, errors.New("历史对话读取失败，请稍后再试")
	}
	if len(rows) == 0 {
		return agentkit.ToolResult{
			Content: "没有找到这条消息所在的对话内容。",
			Summary: "历史读取：上下文为空",
		}, nil
	}
	// 总预算控制：超出预算的更早条目整条丢弃（保持时间正序，最新的都在）
	start := 0
	total := 0
	for i := len(rows) - 1; i >= 0; i-- {
		total += utf8.RuneCountInString(rows[i].Content)
		if total > historyReadBudgetRunes {
			start = i + 1
			break
		}
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString(fmt.Sprintf("（会话《%s》的更早 %d 条消息超出预算未显示，时间正序显示其余部分）\n", convTitle, start))
	} else {
		fmt.Fprintf(&b, "会话《%s》（conversation_id：%s）里的对话（按时间正序，共 %d 条）：\n", convTitle, convID, len(rows))
	}
	for _, m := range rows[start:] {
		if m.Content == "" {
			continue // 失败/停止且没有正文的占位消息不展示
		}
		fmt.Fprintf(&b, "\n[%s %s] %s", historyRoleLabel(m.Role), historyTimeOf(m.CreatedAt),
			truncateRunesN(m.Content, historyItemMaxRunes))
	}
	return agentkit.ToolResult{
		Content: b.String(),
		Summary: fmt.Sprintf("读取历史对话《%s》的上下文（%d 条）", truncateRunesN(convTitle, 30), len(rows)),
	}, nil
}
