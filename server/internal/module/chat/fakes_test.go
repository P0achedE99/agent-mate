package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 测试用固定 ID（字典序即时间序，满足游标分页与分支链的假设） ----

func testID(n int) string {
	return fmt.Sprintf("01960000-0000-7000-8000-%012d", n)
}

var (
	testUserID  = testID(1)
	testAgentID = testID(2)
	testOtherID = testID(3)
)

// ---- 假仓储：内存实现 store 接口 ----

type fakeStore struct {
	mu        sync.Mutex
	convs     map[string]*Conversation
	msgs      map[string]*Message
	feedbacks map[string]*MessageFeedback
	folders   map[string]*Folder
	// attTexts 是附件提取文本缓存的内存实现（attachment_texts 表）
	attTexts map[string]*AttachmentText
	// deletedTexts 记录 DeleteAttachmentText 的调用（读不到文件时清理残留
	// 记录的断言用）
	deletedTexts map[string]bool
	// attContentFetches 是 GetAttachmentTextContent 的调用计数（行缓存复用
	// 的断言用）
	attContentFetches int
	nextMsg           int
	nextConv          int
	// failUpdateMsg / blockUpdateMsg 是收尾健壮性测试的注入点
	failUpdateMsg  bool
	blockUpdateMsg chan struct{}
	// memoryClaims 记录已领取的会话（并发领取测试断言用）
	memoryClaims map[string]string
	// traceRows 是运行轨迹的内存实现（message_traces 表，键为消息 ID）
	traceRows map[string]*MessageTraceRow
	// failTrace 置 true 时 CreateMessageTrace 返回错误：轨迹写失败不能影响
	// 消息本身的断言用
	failTrace bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		convs:        map[string]*Conversation{},
		msgs:         map[string]*Message{},
		feedbacks:    map[string]*MessageFeedback{},
		folders:      map[string]*Folder{},
		attTexts:     map[string]*AttachmentText{},
		deletedTexts: map[string]bool{},
		traceRows:    map[string]*MessageTraceRow{},
	}
}

// ---- traceStore 的内存实现（运行轨迹，trace.go） ----

// CreateMessageTrace 实现 traceStore（failTrace 时返回错误；同消息重复写
// 与生产实现同语义：拒绝，不用 upsert 掩盖）。
func (f *fakeStore) CreateMessageTrace(_ context.Context, row *MessageTraceRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failTrace {
		return errors.New("unit-test: 轨迹写入失败注入")
	}
	if _, dup := f.traceRows[row.MessageID]; dup {
		return errors.New("unit-test: 该消息的轨迹已存在")
	}
	cp := *row
	f.traceRows[row.MessageID] = &cp
	return nil
}

// GetMessageTrace 实现 traceStore；不存在返回 (nil, nil)。
func (f *fakeStore) GetMessageTrace(_ context.Context, messageID string) (*MessageTraceRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.traceRows[messageID]
	if row == nil {
		return nil, nil
	}
	cp := *row
	return &cp, nil
}

// traceCount 返回已落库的轨迹条数（断言用）。
func (f *fakeStore) traceCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.traceRows)
}

// 编译期断言：fakeStore 实现运行轨迹的数据访问。
var _ traceStore = (*fakeStore)(nil)

// attContentFetches 统计 GetAttachmentTextContent 的调用次数：read_attachment
// 行缓存复用的断言用（同一文档的重复读取不应整行重读）。
func (f *fakeStore) attContentFetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attContentFetches
}

func (f *fakeStore) CreateConversation(_ context.Context, c *Conversation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.ID == "" {
		f.nextConv++
		c.ID = testID(1000 + f.nextConv)
	}
	cp := *c
	f.convs[c.ID] = &cp
	return nil
}

func (f *fakeStore) GetConversation(_ context.Context, userID, id string) (*Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[id]
	if !ok || c.UserID != userID {
		return nil, nil
	}
	cp := *c
	return &cp, nil
}

func (f *fakeStore) ListConversations(_ context.Context, userID string, fl listFilter, offset, limit int) ([]Conversation, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []Conversation
	for _, c := range f.convs {
		if c.UserID != userID {
			continue
		}
		if fl.Archived != c.Archived {
			continue
		}
		if fl.Pinned && !c.Pinned {
			continue
		}
		if s := strings.TrimSpace(fl.Search); s != "" && !strings.Contains(c.Title, s) {
			continue
		}
		rows = append(rows, *c)
	}
	// 主对话恒第一，置顶在后，其余按最近消息时间倒序（空按创建时间）——
	// 与真实仓储的 is_main DESC, pinned DESC, COALESCE(...) DESC 同口径
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.IsMain != b.IsMain {
			return a.IsMain
		}
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		at, bt := a.LastMessageAt, b.LastMessageAt
		if (at == nil) != (bt == nil) {
			return at != nil
		}
		if at != nil && bt != nil && !at.Equal(*bt) {
			return at.After(*bt)
		}
		return a.CreatedAt.After(b.CreatedAt)
	})
	total := int64(len(rows))
	if offset > len(rows) {
		offset = len(rows)
	}
	end := offset + limit
	if end > len(rows) {
		end = len(rows)
	}
	return rows[offset:end], total, nil
}

func (f *fakeStore) UpdateConversation(_ context.Context, c *Conversation, fields map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.convs[c.ID]
	if !ok || cur.UserID != c.UserID {
		return nil
	}
	applyConversationFields(cur, fields)
	return nil
}

func (f *fakeStore) DeleteConversation(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[id]
	if !ok || c.UserID != userID {
		return false, nil
	}
	delete(f.convs, id)
	for mid, m := range f.msgs {
		if m.ConversationID == id {
			delete(f.msgs, mid)
		}
	}
	for fid := range f.feedbacks {
		if _, ok := f.msgs[fid]; !ok {
			delete(f.feedbacks, fid)
		}
	}
	return true, nil
}

func (f *fakeStore) TouchConversation(_ context.Context, id string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.convs[id]; ok {
		t := at
		c.LastMessageAt = &t
		c.UpdatedAt = at
	}
	return nil
}

func (f *fakeStore) CASConversationTitle(_ context.Context, id, expect, title string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[id]
	if !ok || c.Title != expect {
		return false, nil
	}
	c.Title = title
	return true, nil
}

func (f *fakeStore) CountByAgent(_ context.Context, userID, agentID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, c := range f.convs {
		if c.UserID == userID && c.AgentID == agentID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListIDsByAgent(_ context.Context, userID, agentID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for id, c := range f.convs {
		if c.UserID == userID && c.AgentID == agentID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (f *fakeStore) FileAttached(_ context.Context, userID, fileID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs {
		if m.UserID != userID {
			continue
		}
		for _, a := range m.Attachments {
			if a.FileID == fileID {
				return true, nil
			}
		}
	}
	return false, nil
}

func (f *fakeStore) InsertMessage(_ context.Context, m *Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.ID == "" {
		f.nextMsg++
		m.ID = testID(2000 + f.nextMsg)
	}
	cp := *m
	f.msgs[m.ID] = &cp
	return nil
}

func (f *fakeStore) InsertMessagePair(ctx context.Context, user, asst *Message) error {
	if err := f.InsertMessage(ctx, user); err != nil {
		return err
	}
	return f.InsertMessage(ctx, asst)
}

func (f *fakeStore) ListMessageLinks(_ context.Context, conversationID string) ([]MessageLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []MessageLink
	for _, m := range f.msgs {
		if m.ConversationID != conversationID {
			continue
		}
		rows = append(rows, MessageLink{ID: m.ID, ParentMessageID: m.ParentMessageID, IsRoot: m.IsRoot})
	}
	// 与真实仓储一致：按 ID 升序（uuid v7 时间有序）
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows, nil
}

func (f *fakeStore) ListMessagesByIDs(_ context.Context, ids []string) ([]Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	byID := make(map[string]Message, len(f.msgs))
	for _, m := range f.msgs {
		byID[m.ID] = *m
	}
	out := make([]Message, 0, len(ids))
	// 与真实仓储一致：按 ID 升序返回（链上 ID 本身升序）
	ordered := append([]string(nil), ids...)
	sort.Strings(ordered)
	for _, id := range ordered {
		if m, ok := byID[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeStore) GetMessage(_ context.Context, userID, id string) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.msgs[id]
	if !ok || m.UserID != userID {
		return nil, nil
	}
	cp := *m
	return &cp, nil
}

func (f *fakeStore) GetMessageInConversation(_ context.Context, conversationID, id string) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.msgs[id]
	if !ok || m.ConversationID != conversationID {
		return nil, nil
	}
	cp := *m
	return &cp, nil
}

func (f *fakeStore) GetMainConversation(_ context.Context, userID string) (*Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.convs {
		if c.UserID == userID && c.IsMain {
			cp := *c
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeStore) GetMessageByDedupeKey(_ context.Context, conversationID, dedupeKey string) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs {
		if m.ConversationID == conversationID && m.DedupeKey != nil && *m.DedupeKey == dedupeKey {
			cp := *m
			return &cp, nil
		}
	}
	return nil, nil
}

// countConvs 统计满足条件的会话数（主对话测试断言用）。
func (f *fakeStore) countConvs(pred func(*Conversation) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.convs {
		if pred(c) {
			n++
		}
	}
	return n
}

// countMsgs 统计满足条件的消息数（幂等投递测试断言用）。
func (f *fakeStore) countMsgs(pred func(*Message) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.msgs {
		if pred(m) {
			n++
		}
	}
	return n
}

// setPinned 置顶一条会话（列表排序测试用）。
func (f *fakeStore) setPinned(id string, pinned bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.convs[id]; ok {
		c.Pinned = pinned
	}
}

// setArchived 归档一条会话（提醒落点解析测试用）。
func (f *fakeStore) setArchived(id string, archived bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.convs[id]; ok {
		c.Archived = archived
	}
}

func (f *fakeStore) ListMessagesDesc(_ context.Context, conversationID, beforeID string, limit int) ([]Message, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []Message
	for _, m := range f.msgs {
		if m.ConversationID != conversationID {
			continue
		}
		if beforeID != "" && m.ID >= beforeID {
			continue
		}
		rows = append(rows, *m)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

func (f *fakeStore) ListMessagesAsc(_ context.Context, conversationID string) ([]Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []Message
	for _, m := range f.msgs {
		if m.ConversationID == conversationID {
			rows = append(rows, *m)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows, nil
}

// SearchHistoryMessages 检索本人的历史消息（history_search 工具的假实现）：
// 按 user_id 隔离、可选排除一个会话、按时间倒序（created_at 降序、id 降序）
// 截 limit 条，正文包含大小写不敏感的查询词。
func (f *fakeStore) SearchHistoryMessages(_ context.Context, userID, q string, excludeConversationID string, limit int) ([]HistoryMessageRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []HistoryMessageRow
	needle := strings.ToLower(q)
	for _, m := range f.msgs {
		if m.UserID != userID || !strings.Contains(strings.ToLower(m.Content), needle) {
			continue
		}
		if excludeConversationID != "" && m.ConversationID == excludeConversationID {
			continue
		}
		rows = append(rows, HistoryMessageRow{
			MessageID:      m.ID,
			ConversationID: m.ConversationID,
			Role:           m.Role,
			Content:        m.Content,
			Title:          f.convs[m.ConversationID].Title,
			CreatedAt:      m.CreatedAt,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
			return rows[i].CreatedAt.After(rows[j].CreatedAt)
		}
		return rows[i].MessageID > rows[j].MessageID
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// ListMessagesAround 取会话内锚点消息前后各 window 条（含锚点，id 升序）；
// 锚点不存在或不属于该会话返回 (nil, nil)。
func (f *fakeStore) ListMessagesAround(_ context.Context, conversationID, anchorID string, window int) ([]Message, error) {
	rows, err := f.ListMessagesAsc(context.Background(), conversationID)
	if err != nil {
		return nil, err
	}
	idx := -1
	for i, m := range rows {
		if m.ID == anchorID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil
	}
	lo := idx - window
	if lo < 0 {
		lo = 0
	}
	hi := idx + window + 1
	if hi > len(rows) {
		hi = len(rows)
	}
	return append([]Message(nil), rows[lo:hi]...), nil
}

func (f *fakeStore) FirstMessageByRole(_ context.Context, conversationID, role string) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var best *Message
	for _, m := range f.msgs {
		if m.ConversationID != conversationID || m.Role != role {
			continue
		}
		if best == nil || m.ID < best.ID {
			best = m
		}
	}
	if best == nil {
		return nil, nil
	}
	cp := *best
	return &cp, nil
}

func (f *fakeStore) UpdateMessage(ctx context.Context, id string, fields map[string]any) error {
	// 收尾健壮性测试的注入点：模拟落库失败或数据库挂起
	if f.failUpdateMsg {
		return errs.ErrInternal.WithDetail("注入的落库失败")
	}
	if ch := f.blockUpdateMsg; ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.msgs[id]
	if !ok {
		return nil
	}
	applyMessageFields(m, fields)
	return nil
}

func (f *fakeStore) UpsertFeedback(_ context.Context, fb *MessageFeedback) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cur, ok := f.feedbacks[fb.MessageID]; ok {
		cur.Rating = fb.Rating
		cur.UpdatedAt = time.Now().UTC()
		return nil
	}
	cp := *fb
	f.feedbacks[fb.MessageID] = &cp
	return nil
}

func (f *fakeStore) DeleteFeedback(_ context.Context, messageID, userID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fb, ok := f.feedbacks[messageID]
	if !ok || fb.UserID != userID {
		return false, nil
	}
	delete(f.feedbacks, messageID)
	return true, nil
}

// FeedbackByIDs 批量取当前用户对一组消息的反馈。
func (f *fakeStore) FeedbackByIDs(_ context.Context, userID string, messageIDs []string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for _, id := range messageIDs {
		if fb, ok := f.feedbacks[id]; ok && fb.UserID == userID {
			out[id] = fb.Rating
		}
	}
	return out, nil
}

// DeleteMessageCascade 删除消息及其全部后代与反馈，刷新会话最近消息时间。
func (f *fakeStore) DeleteMessageCascade(_ context.Context, userID, messageID string) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.msgs[messageID]
	if !ok || m.UserID != userID {
		return false, "", nil
	}
	convID := m.ConversationID
	ids := f.descendantIDsLocked(userID, messageID)
	for id := range ids {
		delete(f.feedbacks, id)
		delete(f.msgs, id)
	}
	// 最近消息时间 = 剩余消息的最大创建时间，没有消息时置空
	c := f.convs[convID]
	if c != nil {
		var latest *time.Time
		for _, mm := range f.msgs {
			if mm.ConversationID == convID && (latest == nil || mm.CreatedAt.After(*latest)) {
				t := mm.CreatedAt
				latest = &t
			}
		}
		c.LastMessageAt = latest
		c.UpdatedAt = time.Now().UTC()
	}
	return true, convID, nil
}

// descendantIDsLocked 收集消息及其全部后代（调用方已持锁），与
// ListDescendantMessageIDs 共用。
func (f *fakeStore) descendantIDsLocked(userID, messageID string) map[string]bool {
	ids := map[string]bool{messageID: true}
	for changed := true; changed; {
		changed = false
		for id, mm := range f.msgs {
			if mm.UserID != userID || ids[id] {
				continue
			}
			if mm.ParentMessageID != nil && ids[*mm.ParentMessageID] {
				ids[id] = true
				changed = true
			}
		}
	}
	return ids
}

// ---- 假仓储：附件提取文本缓存（attachment_texts，迁移 000031） ----

// AttachmentFileIDsOfConversation 收集会话全部消息附件里的文件 ID。
func (f *fakeStore) AttachmentFileIDsOfConversation(_ context.Context, userID, conversationID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, m := range f.msgs {
		if m.ConversationID != conversationID || m.UserID != userID {
			continue
		}
		for _, att := range m.Attachments {
			ids = appendIfMissing(ids, att.FileID)
		}
	}
	return ids, nil
}

// ListDescendantMessageIDs 收集消息及其全部后代的 ID。
func (f *fakeStore) ListDescendantMessageIDs(_ context.Context, userID, messageID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.msgs[messageID]; !ok {
		return nil, nil
	}
	ids := f.descendantIDsLocked(userID, messageID)
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	return out, nil
}

// AttachmentFileIDsOfMessages 收集一组消息附件里的文件 ID。
func (f *fakeStore) AttachmentFileIDsOfMessages(_ context.Context, userID string, messageIDs []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	set := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		set[id] = true
	}
	var ids []string
	for _, m := range f.msgs {
		if m.UserID != userID || !set[m.ID] {
			continue
		}
		for _, att := range m.Attachments {
			ids = appendIfMissing(ids, att.FileID)
		}
	}
	return ids, nil
}

// appendIfMissing 去重追加（收集方法的顺序无关，只为结果稳定）。
func appendIfMissing(ids []string, id string) []string {
	for _, cur := range ids {
		if cur == id {
			return ids
		}
	}
	return append(ids, id)
}

// ---- 假仓储：附件提取文本缓存（attachment_texts，迁移 000031） ----

func (f *fakeStore) GetAttachmentText(_ context.Context, userID, fileID string) (*AttachmentText, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.attTexts[fileID]
	if !ok || row.UserID != userID {
		return nil, nil
	}
	cp := *row
	return &cp, nil
}

// GetAttachmentTextContent 取整行（含正文与摘要列），与真实仓储的差别只在
// Select 范围；内存实现里两者等价。
func (f *fakeStore) GetAttachmentTextContent(_ context.Context, userID, fileID string) (*AttachmentText, error) {
	f.mu.Lock()
	f.attContentFetches++
	f.mu.Unlock()
	return f.GetAttachmentText(context.Background(), userID, fileID)
}

// UpdateAttachmentSummaryStatus 条件流转摘要状态，模拟真实仓储的条件更新：
// 当前状态等于 from 才生效；to=ready 时写入摘要正文。
func (f *fakeStore) UpdateAttachmentSummaryStatus(_ context.Context, userID, fileID, from, to string, summary *string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.attTexts[fileID]
	if !ok || row.UserID != userID || row.SummaryStatus != from {
		return false, nil
	}
	row.SummaryStatus = to
	if summary != nil {
		s := *summary
		row.Summary = &s
	}
	row.UpdatedAt = time.Now().UTC()
	return true, nil
}

func (f *fakeStore) UpsertAttachmentText(_ context.Context, row *AttachmentText) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cur, ok := f.attTexts[row.FileID]; ok {
		// 模拟真实 upsert：summary / summary_status 保留原值
		row.Summary, row.SummaryStatus = cur.Summary, cur.SummaryStatus
		row.CreatedAt = cur.CreatedAt
	}
	cp := *row
	f.attTexts[row.FileID] = &cp
	return nil
}

func (f *fakeStore) DeleteAttachmentText(_ context.Context, userID, fileID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedTexts[fileID] = true
	row, ok := f.attTexts[fileID]
	if !ok || row.UserID != userID {
		return false, nil
	}
	delete(f.attTexts, fileID)
	return true, nil
}

// deletedText 查询 DeleteAttachmentText 是否被调用过（测试断言用）。
func (f *fakeStore) deletedText(fileID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deletedTexts[fileID]
}

func (f *fakeStore) DeleteUnreferencedAttachmentTexts(_ context.Context, userID string, fileIDs []string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var deleted int64
	for _, fid := range fileIDs {
		row, ok := f.attTexts[fid]
		if !ok || row.UserID != userID {
			continue
		}
		if f.fileReferencedLocked(userID, fid) {
			continue
		}
		delete(f.attTexts, fid)
		deleted++
	}
	return deleted, nil
}

// fileReferencedLocked 判断某文件是否仍出现在该用户任一消息的附件里
// （调用方已持锁）。
func (f *fakeStore) fileReferencedLocked(userID, fileID string) bool {
	for _, m := range f.msgs {
		if m.UserID != userID {
			continue
		}
		for _, att := range m.Attachments {
			if att.FileID == fileID {
				return true
			}
		}
	}
	return false
}

// ---- 假仓储：文件夹 ----

func (f *fakeStore) CreateFolder(_ context.Context, fo *Folder) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fo.ID == "" {
		f.nextConv++
		fo.ID = testID(5000 + f.nextConv)
	}
	if fo.CreatedAt.IsZero() {
		now := time.Now().UTC()
		fo.CreatedAt = now
		fo.UpdatedAt = now
	}
	cp := *fo
	f.folders[fo.ID] = &cp
	return nil
}

func (f *fakeStore) GetFolder(_ context.Context, userID, id string) (*Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fo, ok := f.folders[id]
	if !ok || fo.UserID != userID {
		return nil, nil
	}
	cp := *fo
	return &cp, nil
}

func (f *fakeStore) ListFolders(_ context.Context, userID string) ([]Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []Folder
	for _, fo := range f.folders {
		if fo.UserID == userID {
			rows = append(rows, *fo)
		}
	}
	// 与真实仓储一致：created_at ASC, id ASC（同一时刻创建的按 ID 序稳定排列）
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
			return rows[i].CreatedAt.Before(rows[j].CreatedAt)
		}
		return rows[i].ID < rows[j].ID
	})
	return rows, nil
}

func (f *fakeStore) RenameFolder(_ context.Context, userID, id, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fo, ok := f.folders[id]; ok && fo.UserID == userID {
		fo.Name = name
		fo.UpdatedAt = time.Now().UTC()
	}
	return nil
}

func (f *fakeStore) DeleteFolder(_ context.Context, userID, id string) (bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fo, ok := f.folders[id]
	if !ok || fo.UserID != userID {
		return false, nil, nil
	}
	delete(f.folders, id)
	var moved []string
	for _, c := range f.convs {
		if c.UserID == userID && c.FolderID != nil && *c.FolderID == id {
			moved = append(moved, c.ID)
			c.FolderID = nil
		}
	}
	return true, moved, nil
}

func (f *fakeStore) CountFolders(_ context.Context, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, fo := range f.folders {
		if fo.UserID == userID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) FolderNameExists(_ context.Context, userID, name, excludeID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, fo := range f.folders {
		if fo.UserID == userID && fo.Name == name && id != excludeID {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) GetConversationAny(_ context.Context, id string) (*Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[id]
	if !ok {
		return nil, nil
	}
	cp := *c
	return &cp, nil
}

func (f *fakeStore) ClaimMemoryCandidates(ctx context.Context, idleBefore time.Time, limit int, excludeAgentIDs []string) ([]MemoryClaimRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	excluded := map[string]struct{}{}
	for _, id := range excludeAgentIDs {
		excluded[id] = struct{}{}
	}
	latestOf := func(id string) string {
		var best string
		for _, m := range f.msgs {
			if m.ConversationID == id && m.ID > best {
				best = m.ID
			}
		}
		return best
	}
	var out []MemoryClaimRow
	for _, c := range f.convs {
		if len(out) >= limit {
			break
		}
		if !c.MemoryEnabled || c.MemoryExtractScheduledUntil != nil {
			continue
		}
		if _, skip := excluded[c.AgentID]; skip {
			continue
		}
		if c.MemoryExtractNextAttemptAt != nil && c.MemoryExtractNextAttemptAt.After(now) {
			continue
		}
		last := c.LastMessageAt
		if last == nil {
			t := c.CreatedAt
			last = &t
		}
		if !last.Before(idleBefore) {
			continue
		}
		latest := latestOf(c.ID)
		if latest == "" {
			continue
		}
		if c.MemoryExtractedUntil != nil && *c.MemoryExtractedUntil >= latest {
			continue
		}
		// 最新一条助手消息还在生成中：跳过
		var asstStatus string
		for _, m := range f.msgs {
			if m.ConversationID == c.ID && m.Role == RoleAssistant && m.ID > asstStatus && m.ID != "" {
				// 找 ID 最大的助手消息状态
			}
		}
		var latestAsst *Message
		for _, m := range f.msgs {
			if m.ConversationID == c.ID && m.Role == RoleAssistant {
				if latestAsst == nil || m.ID > latestAsst.ID {
					latestAsst = m
				}
			}
		}
		if latestAsst != nil && latestAsst.Status == StatusGenerating {
			continue
		}
		_ = asstStatus
		out = append(out, MemoryClaimRow{ID: c.ID, UserID: c.UserID, LatestMessageID: latest})
	}
	return out, nil
}

func (f *fakeStore) ClaimMemoryMark(ctx context.Context, conversationID, latestMessageID string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[conversationID]
	if !ok || c.MemoryExtractScheduledUntil != nil {
		return false, nil
	}
	if f.memoryClaims == nil {
		f.memoryClaims = map[string]string{}
	}
	f.memoryClaims[conversationID] = latestMessageID
	c.MemoryExtractScheduledUntil = strPtrOf(latestMessageID)
	c.MemoryExtractNextAttemptAt = nil
	at := now
	c.MemoryExtractClaimedAt = &at
	return true, nil
}

func (f *fakeStore) FinishMemoryExtraction(_ context.Context, conversationID, until string, ok bool, now time.Time) (bool, error) {
	fakeFinishTrace(conversationID, until, ok)
	f.mu.Lock()
	defer f.mu.Unlock()
	// 注意：不要用 ok 命名「会话存在」的临时变量，那会遮蔽 ok/fail 参数
	c, found := f.convs[conversationID]
	if !found {
		return false, nil
	}
	if ok {
		// 与真实 Repo 同口径：在途标记匹配，或标记已被释放而重投又成功
		//（只允许水位前进）
		if c.MemoryExtractScheduledUntil != nil && *c.MemoryExtractScheduledUntil != until {
			return false, nil
		}
		if c.MemoryExtractScheduledUntil == nil &&
			(c.MemoryExtractedUntil == nil || *c.MemoryExtractedUntil >= until) {
			return false, nil
		}
		u := until
		c.MemoryExtractedUntil = &u
		c.MemoryExtractFailures = 0
		c.MemoryExtractScheduledUntil = nil
		c.MemoryExtractNextAttemptAt = nil
		c.MemoryExtractClaimedAt = nil
		return true, nil
	}
	if c.MemoryExtractScheduledUntil == nil || *c.MemoryExtractScheduledUntil != until {
		return false, nil
	}
	c.MemoryExtractFailures++
	if c.MemoryExtractFailures >= 3 {
		u := until
		c.MemoryExtractedUntil = &u
		c.MemoryExtractFailures = 0
		c.MemoryExtractScheduledUntil = nil
		c.MemoryExtractNextAttemptAt = nil
		c.MemoryExtractClaimedAt = nil
		return true, nil
	}
	c.MemoryExtractScheduledUntil = nil
	c.MemoryExtractClaimedAt = nil
	at := now.Add(time.Duration(1<<uint(c.MemoryExtractFailures)) * time.Minute)
	c.MemoryExtractNextAttemptAt = &at
	return true, nil
}

func (f *fakeStore) ReleaseMemoryExtraction(_ context.Context, conversationID, until string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, found := f.convs[conversationID]
	if !found || c.MemoryExtractScheduledUntil == nil || *c.MemoryExtractScheduledUntil != until {
		return false, nil
	}
	c.MemoryExtractScheduledUntil = nil
	c.MemoryExtractClaimedAt = nil
	return true, nil
}

// PushMemoryWatermarksByAgent 与真实 SQL 同构：该智能体全部会话的水位推到
// 各自最新一条消息，清在途标记与领取时间；没有消息的会话保持原水位。
func (f *fakeStore) PushMemoryWatermarksByAgent(_ context.Context, agentID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var affected int64
	for _, c := range f.convs {
		if c.AgentID != agentID {
			continue
		}
		var latest string
		for _, m := range f.msgs {
			if m.ConversationID == c.ID && m.ID > latest {
				latest = m.ID
			}
		}
		if latest != "" {
			u := latest
			c.MemoryExtractedUntil = &u
		}
		c.MemoryExtractScheduledUntil = nil
		c.MemoryExtractClaimedAt = nil
		affected++
	}
	return affected, nil
}

func (f *fakeStore) ListMemoryStuck(_ context.Context, stuckBefore time.Time, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.convs {
		if c.MemoryExtractScheduledUntil == nil {
			continue
		}
		claimed := c.MemoryExtractClaimedAt
		if claimed == nil {
			// 领取时间不明（旧数据）按早已卡住处理，与真实 Repo 同口径
			t := time.Time{}
			claimed = &t
		}
		if claimed.Before(stuckBefore) {
			out = append(out, c.ID)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeStore) MessagesBetween(_ context.Context, conversationID, after, until string, limit int) ([]Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var rows []Message
	for _, m := range f.msgs {
		if m.ConversationID != conversationID {
			continue
		}
		if after != "" && m.ID <= after {
			continue
		}
		if until != "" && m.ID > until {
			continue
		}
		rows = append(rows, *m)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// ---- 假仓储：滚动摘要（迁移 000018） ----

func (f *fakeStore) ClaimSummaryMark(_ context.Context, conversationID string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[conversationID]
	if !ok || c.SummaryClaimedAt != nil {
		return false, nil
	}
	at := now
	c.SummaryClaimedAt = &at
	return true, nil
}

func (f *fakeStore) FinishSummary(_ context.Context, conversationID string, claimedAt time.Time, summaryText, uptoMessageID string, coveredCount int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[conversationID]
	if !ok || c.SummaryClaimedAt == nil || !c.SummaryClaimedAt.Equal(claimedAt) {
		return false, nil
	}
	u := uptoMessageID
	c.SummaryText = summaryText
	c.SummaryUptoMessageID = &u
	c.SummaryMsgCount = coveredCount
	c.SummaryClaimedAt = nil
	return true, nil
}

func (f *fakeStore) ReleaseSummaryClaim(_ context.Context, conversationID string, claimedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[conversationID]
	if !ok || c.SummaryClaimedAt == nil || !c.SummaryClaimedAt.Equal(claimedAt) {
		return false, nil
	}
	c.SummaryClaimedAt = nil
	return true, nil
}

func (f *fakeStore) ReleaseStuckSummaryClaims(_ context.Context, stuckBefore time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, c := range f.convs {
		if c.SummaryClaimedAt != nil && c.SummaryClaimedAt.Before(stuckBefore) {
			c.SummaryClaimedAt = nil
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CountConversationsByFolder(_ context.Context, userID string) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int64{}
	for _, c := range f.convs {
		if c.UserID == userID && !c.Archived && c.FolderID != nil {
			out[*c.FolderID]++
		}
	}
	return out, nil
}

// SearchConversations 全局搜索本人的会话（内存实现，语义与真实 SQL 对齐）：
// 标题恒匹配（不分归档）、消息正文只在查询不少于 2 个字时参与且只在该用户
// 最近 searchMessageWindow 条消息里找、每个会话取最近的一条命中消息，正文
// 命中优先于标题命中。按最近消息时间降序、同刻按 ID 降序，截 limit。
func (f *fakeStore) SearchConversations(_ context.Context, userID, q string, limit int) ([]ConversationSearchRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lower := strings.ToLower(q)
	rows := map[string]*ConversationSearchRow{}
	// 标题命中
	for _, c := range f.convs {
		if c.UserID != userID {
			continue
		}
		if strings.Contains(strings.ToLower(c.Title), lower) {
			rows[c.ID] = &ConversationSearchRow{
				ID:            c.ID,
				Title:         c.Title,
				LastMessageAt: c.LastMessageAt,
				CreatedAt:     c.CreatedAt,
				UpdatedAt:     c.UpdatedAt,
			}
		}
	}
	// 正文命中：与真实 SQL 同构，先把范围收窄到该用户最近 searchMessageWindow
	// 条消息（创建时间降序，同刻按 ID 降序），再取每个会话最近的一条命中
	if utf8.RuneCountInString(q) >= searchMinBodyRunes {
		var mine []Message
		for _, m := range f.msgs {
			if m.UserID == userID {
				mine = append(mine, *m)
			}
		}
		sort.Slice(mine, func(i, j int) bool {
			if !mine[i].CreatedAt.Equal(mine[j].CreatedAt) {
				return mine[i].CreatedAt.After(mine[j].CreatedAt)
			}
			return mine[i].ID > mine[j].ID
		})
		if len(mine) > searchMessageWindow {
			mine = mine[:searchMessageWindow]
		}
		latest := map[string]*Message{}
		for i := range mine {
			m := &mine[i]
			if !strings.Contains(strings.ToLower(m.Content), lower) {
				continue
			}
			if cur, ok := latest[m.ConversationID]; !ok || m.ID > cur.ID {
				latest[m.ConversationID] = m
			}
		}
		for _, m := range latest {
			c := f.convs[m.ConversationID]
			rows[m.ConversationID] = &ConversationSearchRow{
				ID:            m.ConversationID,
				Title:         c.Title,
				MessageID:     m.ID,
				Content:       m.Content,
				LastMessageAt: c.LastMessageAt,
				CreatedAt:     c.CreatedAt,
				UpdatedAt:     c.UpdatedAt,
			}
		}
	}
	out := make([]ConversationSearchRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		at, bt := searchSortTime(out[i]), searchSortTime(out[j])
		if !at.Equal(bt) {
			return at.After(bt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// firstAssistantMsg 取任意一条助手消息（并发安全）。
func (f *fakeStore) firstAssistantMsg() *Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs {
		if m.Role == RoleAssistant {
			cp := *m
			return &cp
		}
	}
	return nil
}

// snapshot 便于断言的字段读取。
func (f *fakeStore) conv(id string) *Conversation {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[id]
	if !ok {
		return nil
	}
	cp := *c
	return &cp
}

func (f *fakeStore) msg(id string) *Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.msgs[id]
	if !ok {
		return nil
	}
	cp := *m
	return &cp
}

// applyConversationFields 与 GORM Updates(map) 的字段名语义一致。
func applyConversationFields(c *Conversation, fields map[string]any) {
	for k, v := range fields {
		switch k {
		case "title":
			c.Title = v.(string)
		case "pinned":
			c.Pinned = v.(bool)
		case "archived":
			c.Archived = v.(bool)
		case "agent_id":
			c.AgentID = v.(string)
		case "variables":
			c.Variables = v.(VarMap)
		case "folder_id":
			if v == nil {
				c.FolderID = nil
			} else {
				s := v.(string)
				c.FolderID = &s
			}
		case "last_message_at":
			if v == nil {
				c.LastMessageAt = nil
			} else {
				t := v.(time.Time)
				c.LastMessageAt = &t
			}
		case "updated_at":
			c.UpdatedAt = v.(time.Time)
		case "memory_enabled":
			c.MemoryEnabled = v.(bool)
		case "memory_extracted_until":
			if s, ok := v.(string); ok {
				c.MemoryExtractedUntil = &s
			} else {
				c.MemoryExtractedUntil = nil
			}
		case "memory_extract_scheduled_until":
			if s, ok := v.(string); ok {
				c.MemoryExtractScheduledUntil = &s
			} else {
				c.MemoryExtractScheduledUntil = nil
			}
		case "memory_extract_failures":
			c.MemoryExtractFailures = v.(int)
		case "memory_extract_next_attempt_at":
			if t, ok := v.(time.Time); ok {
				c.MemoryExtractNextAttemptAt = &t
			} else {
				c.MemoryExtractNextAttemptAt = nil
			}
		case "memory_extract_claimed_at":
			if t, ok := v.(time.Time); ok {
				c.MemoryExtractClaimedAt = &t
			} else {
				c.MemoryExtractClaimedAt = nil
			}
		}
	}
}

// applyMessageFields 与 GORM Updates(map) 的字段名语义一致（nil 值写 NULL）。
func applyMessageFields(m *Message, fields map[string]any) {
	for k, v := range fields {
		switch k {
		case "content":
			m.Content = v.(string)
		case "reasoning_content":
			m.ReasoningContent = v.(string)
		case "tool_calls":
			m.ToolCalls = v.(ToolCallRecords)
		case "citations":
			m.Citations = v.(CitationList)
		case "attachments":
			m.Attachments = v.(AttachmentList)
		case "usage":
			m.Usage = v.(*MessageUsageDTO)
		case "finish_reason":
			m.FinishReason = v.(string)
		case "status":
			m.Status = v.(string)
		case "error_message":
			m.ErrorMessage = v.(*string)
		}
	}
}

// ---- 假智能体网关 ----

type fakeAgents struct {
	profile AgentProfile
	brief   AgentBriefDTO
	// briefByID / profileByID 非空时按智能体 ID 返回对应条目（切换智能体的
	// 变量过滤用），没命中时回退到 brief / profile。
	briefByID   map[string]AgentBriefDTO
	profileByID map[string]AgentProfile
	// getErr 非空时 Get 返回该错误（E4 的「智能体不存在」失败路径用）。
	getErr error
	// briefErr 非空时 Brief 返回该错误（智能体查不到时回退成只含 ID 的
	// 兜底摘要路径用）。
	briefErr error
	// memoryDisabled 是「关闭了记忆」的智能体 ID 集合（抽取领取排除用）。
	memoryDisabled []string
	// memoryErr 非空时 MemoryDisabledAgentIDs 返回该错误。
	memoryErr error
}

func (f *fakeAgents) Get(_ context.Context, _, agentID string) (*AgentProfile, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if p, ok := f.profileByID[agentID]; ok {
		return &p, nil
	}
	p := f.profile
	return &p, nil
}

func (f *fakeAgents) Brief(_ context.Context, agentID string) (AgentBriefDTO, error) {
	if f.briefErr != nil {
		return AgentBriefDTO{}, f.briefErr
	}
	if b, ok := f.briefByID[agentID]; ok {
		return b, nil
	}
	return f.brief, nil
}

func (f *fakeAgents) MemoryDisabledAgentIDs(_ context.Context) ([]string, error) {
	if f.memoryErr != nil {
		return nil, f.memoryErr
	}
	return f.memoryDisabled, nil
}

// ---- 假渠道网关 ----

type fakeChannels struct {
	res       ChatModelResolution
	resolveOK bool
	// resolveErr 非空时优先返回它（渠道提示语区分测试用：模型不在渠道里等）。
	resolveErr error
	observeN   atomic.Int64
}

func (f *fakeChannels) ResolveChatModel(_ context.Context, _, _, _ string) (ChatModelResolution, error) {
	if f.resolveErr != nil {
		return ChatModelResolution{}, f.resolveErr
	}
	if !f.resolveOK {
		return ChatModelResolution{}, errs.ErrNotFound.WithDetail("没有对话渠道")
	}
	return f.res, nil
}

func (f *fakeChannels) ResolveToolChannel(_ context.Context, _, _ string) (ChatModelResolution, error) {
	return ChatModelResolution{}, errs.ErrNotFound.WithDetail("没有工具渠道")
}

func (f *fakeChannels) Observe(_ string) llm.Observer {
	f.observeN.Add(1)
	return noopObserver{}
}

// noopObserver 是测试用的空观察者。
type noopObserver struct{}

func (noopObserver) OnCall(context.Context, llm.CallRecord) {}

// ---- 假文件网关 ----

type fakeFiles struct {
	files map[string]FileMeta
	url   string // Presign 返回的地址模板
	// expiryHook 拨动 ExpiryOf 的返回（fileID → 保留期信息，查不到返回 false）。
	expiryHook func(fileID string) (FileExpiry, bool)
}

func (f *fakeFiles) Get(_ context.Context, _, fileID string) (*FileMeta, error) {
	fi, ok := f.files[fileID]
	if !ok {
		return nil, errs.ErrNotFound.WithDetail("文件不存在")
	}
	return &fi, nil
}

func (f *fakeFiles) Presign(_ context.Context, _, fileID string, _ time.Duration) (string, error) {
	if _, ok := f.files[fileID]; !ok {
		return "", errs.ErrNotFound.WithDetail("文件不存在")
	}
	return f.url + fileID, nil
}

// ExpiryOf 实现 FileGateway：假实现按 expiryHook 返回（测试装置拨动，
// 模拟文件的预计过期时刻；未设钩子返回空，即「查不到」）。
func (f *fakeFiles) ExpiryOf(_ context.Context, _ string, fileIDs []string) (map[string]FileExpiry, error) {
	out := make(map[string]FileExpiry, len(fileIDs))
	for _, id := range fileIDs {
		if f.expiryHook == nil {
			continue
		}
		if e, ok := f.expiryHook(id); ok {
			out[id] = e
		}
	}
	return out, nil
}

// ---- 假队列 ----

type fakeMQ struct {
	mu        sync.Mutex
	published map[string][][]byte
	fail      bool
}

func (f *fakeMQ) Publish(_ context.Context, queue string, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errs.ErrInternal
	}
	f.published[queue] = append(f.published[queue], append([]byte(nil), body...))
	return nil
}

// ---- 假模型：脚本化的流式/非流式实现 ----

type fakeModel struct {
	mu    sync.Mutex
	calls atomic.Int64
	// script 是每次 ChatStream 调用按序消费的事件脚本；耗尽后重复最后一个脚本
	script [][]llmtypes.StreamEvent
	usage  llmtypes.Usage
	err    error
	// block 控制流挂起：close(release) 或 ctx 取消后才返回
	block   bool
	release chan struct{}
	// panicOnCall 非空时 ChatStream 直接 panic（收尾异常兜底的测试用）
	panicOnCall string
	// chatReply 是标题生成的非流式回复；chatErr 使其失败
	chatReply string
	chatErr   error
	// seenMsgs 记录收到的上下文（断言组装结果）
	seenMsgs [][]llmtypes.Message
	// lastOpts 记录最近一次非流式调用的请求选项（输出上限等断言用）
	lastOpts llmtypes.RequestOptions
}

func (m *fakeModel) ChatStream(ctx context.Context, msgs []llmtypes.Message, _ llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error) {
	m.calls.Add(1)
	m.mu.Lock()
	m.seenMsgs = append(m.seenMsgs, append([]llmtypes.Message(nil), msgs...))
	if m.panicOnCall != "" {
		p := m.panicOnCall
		m.mu.Unlock()
		panic(p)
	}
	script := m.script[0]
	if len(m.script) > 1 {
		m.script = m.script[1:]
	}
	block := m.block
	m.mu.Unlock()

	// 先发完脚本事件再挂起，便于断线/续传场景只消费到部分内容
	for _, ev := range script {
		emit(ev)
	}
	if block {
		// 真实模型的流式读取在 ctx 取消后必然返回取消错误，即使“放行”恰好
		// 同时就绪也不会再正常返回；select 对两个就绪通道是随机二选一，若
		// 选中 release 会把已受理的停止谎报成正常结束（finish_reason=stop），
		// 所以放行前后都要先看取消
		if err := ctx.Err(); err != nil {
			return &m.usage, err
		}
		select {
		case <-ctx.Done():
			return &m.usage, ctx.Err()
		case <-m.release:
			// 挂起期间停止可能已受理（ctx 已取消），放行后同样按取消返回
			if err := ctx.Err(); err != nil {
				return &m.usage, err
			}
		}
	}
	if m.err != nil {
		return &m.usage, m.err
	}
	u := m.usage
	return &u, nil
}

func (m *fakeModel) Chat(_ context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	m.calls.Add(1)
	m.mu.Lock()
	m.seenMsgs = append(m.seenMsgs, append([]llmtypes.Message(nil), msgs...))
	m.lastOpts = opts
	m.mu.Unlock()
	if m.chatErr != nil {
		return nil, nil, m.chatErr
	}
	return &llmtypes.Message{Role: llmtypes.RoleAssistant, Content: m.chatReply}, &llmtypes.Usage{InputTokens: 5, OutputTokens: 3}, nil
}

// lastChatOpts 返回最近一次非流式调用的请求选项。
func (m *fakeModel) lastChatOpts() llmtypes.RequestOptions {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastOpts
}

// lastSeenMsgs 返回最近一次调用收到的上下文。
func (m *fakeModel) lastSeenMsgs() []llmtypes.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.seenMsgs) == 0 {
		return nil
	}
	return m.seenMsgs[len(m.seenMsgs)-1]
}

// fakeFinishTrace 临时调试输出。
var fakeFinishTrace = func(conversationID, until string, ok bool) {}

// ---- 假自定义工具网关 ----

// fakeCustomTools 是 CustomToolGateway 的假实现：按工具 ID 返回预置的规格
// 与结果，记录调用次数与参数，供装配与确认流程断言。
type fakeCustomTools struct {
	mu    sync.Mutex
	specs map[string]CustomToolSpec
	// results 是执行成功的预置结果；execErr 非空时 Execute 返回它（参数
	// 校验失败等业务错误路径）；resolveErr 非空时 Resolve 返回它。
	results    map[string]CustomToolResult
	execErr    error
	resolveErr error
	resolveN   atomic.Int64
	execN      atomic.Int64
	lastArgs   json.RawMessage
	// block 非空时 Execute 阻塞直到 close(block)（确认流程的挂起场景用）。
	block chan struct{}
}

func newFakeCustomTools() *fakeCustomTools {
	return &fakeCustomTools{
		specs:   map[string]CustomToolSpec{},
		results: map[string]CustomToolResult{},
	}
}

// add 登记一个工具（默认非敏感），敏感标记由调用方改写。
func (f *fakeCustomTools) add(spec CustomToolSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[spec.ID] = spec
}

func (f *fakeCustomTools) setResult(toolID string, r CustomToolResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[toolID] = r
}

func (f *fakeCustomTools) Resolve(_ context.Context, _, toolID string) (*CustomToolSpec, error) {
	f.resolveN.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	if spec, ok := f.specs[toolID]; ok {
		return &spec, nil
	}
	return nil, errs.ErrNotFound.WithDetail("工具不存在")
}

func (f *fakeCustomTools) Execute(ctx context.Context, _, toolID string, args json.RawMessage) (CustomToolResult, error) {
	f.execN.Add(1)
	f.mu.Lock()
	block := f.block
	f.lastArgs = append([]byte(nil), args...)
	res, ok := f.results[toolID]
	execErr := f.execErr
	f.mu.Unlock()
	if execErr != nil {
		return CustomToolResult{}, execErr
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return CustomToolResult{}, errs.ErrInternal.WithDetail("执行被取消")
		}
	}
	if !ok {
		return CustomToolResult{}, errs.ErrNotFound.WithDetail("工具不存在")
	}
	return res, nil
}

// execCount 返回执行次数。
func (f *fakeCustomTools) execCount() int64 { return f.execN.Load() }

// ---- 假 MCP 网关 ----

// fakeMcpGateway 是 McpToolGateway 的假实现：按服务器 ID 返回预置的服务器
// 规格（已发现的工具清单），执行返回预置文本或错误。
type fakeMcpGateway struct {
	mu         sync.Mutex
	specs      map[string]*McpServerSpec // serverID → 服务器规格
	results    map[string]string         // serverID|toolName → 预置结果文本
	execErr    error                     // Execute 的注入错误（业务失败路径）
	resolveErr error
	lastArgs   json.RawMessage
	resolveN   atomic.Int64
	execN      atomic.Int64
}

func newFakeMcpGateway() *fakeMcpGateway {
	return &fakeMcpGateway{
		specs:   map[string]*McpServerSpec{},
		results: map[string]string{},
	}
}

// addServer 登记一台服务器（含已发现工具清单）。
func (f *fakeMcpGateway) addServer(spec McpServerSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[spec.ID] = &spec
}

// setText 预置一次执行的结果文本。
func (f *fakeMcpGateway) setText(serverID, toolName, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[serverID+"|"+toolName] = text
}

func (f *fakeMcpGateway) Resolve(_ context.Context, _, serverID string) (*McpServerSpec, error) {
	f.resolveN.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	if spec, ok := f.specs[serverID]; ok {
		cp := *spec
		return &cp, nil
	}
	return nil, errs.ErrNotFound.WithDetail("MCP 服务器不存在")
}

func (f *fakeMcpGateway) Execute(_ context.Context, _, serverID, toolName string, args json.RawMessage) (McpToolResult, error) {
	f.execN.Add(1)
	f.mu.Lock()
	f.lastArgs = append([]byte(nil), args...)
	text, ok := f.results[serverID+"|"+toolName]
	execErr := f.execErr
	f.mu.Unlock()
	if execErr != nil {
		return McpToolResult{}, execErr
	}
	if !ok {
		return McpToolResult{}, errs.ErrInternal.WithDetail("未预置结果")
	}
	return McpToolResult{Text: text}, nil
}

// ---- 假生图网关 ----

// fakeImageGen 是 ImageGenGateway 的假实现：Create 记录入参并按序号发任务
// ID；Get 按预置状态返回（支持按查询次数切换状态，模拟后台推进）。
type fakeImageGen struct {
	mu       sync.Mutex
	creates  []ImageGenInput
	statuses map[string]ImageGenStatus
	sequence int
	// flips 是「第 n 次 Get 后切换到目标状态」的脚本（jobID → {after, to}）
	flips map[string]flipPlan
	// nGets 记录每个任务的查询次数
	nGets map[string]int
	// cancelN 恒为 0（窄接口没有取消能力）：断言超时路径不触碰任务
	createErr error
}

type flipPlan struct {
	afterGets int
	to        ImageGenStatus
}

func newFakeImageGen() *fakeImageGen {
	return &fakeImageGen{
		statuses: map[string]ImageGenStatus{},
		flips:    map[string]flipPlan{},
		nGets:    map[string]int{},
	}
}

func (f *fakeImageGen) Create(_ context.Context, _ string, in ImageGenInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return "", f.createErr
	}
	f.sequence++
	id := testID(7000 + f.sequence)
	f.creates = append(f.creates, in)
	return id, nil
}

// setStatus 预置任务状态（不随查询变化）。
func (f *fakeImageGen) setStatus(jobID string, st ImageGenStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[jobID] = st
}

// flipAfter N 次 Get 后把任务切到目标状态（模拟后台完成）。
func (f *fakeImageGen) flipAfter(jobID string, afterGets int, to ImageGenStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flips[jobID] = flipPlan{afterGets: afterGets, to: to}
}

func (f *fakeImageGen) Get(_ context.Context, _, jobID string) (ImageGenStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nGets[jobID]++
	if plan, ok := f.flips[jobID]; ok && f.nGets[jobID] > plan.afterGets {
		f.statuses[jobID] = plan.to
		delete(f.flips, jobID)
	}
	if st, ok := f.statuses[jobID]; ok {
		return st, nil
	}
	return ImageGenStatus{Status: "running"}, nil
}

// createCount 返回创建次数。
func (f *fakeImageGen) createCount() int { return len(f.creates) }
