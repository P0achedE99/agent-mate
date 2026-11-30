package todo

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 假 store：内存行 + 与 SQL 相同的条件更新语义（领取互斥、失败退避的
// 回写条件）。SQL 语义本身由集成测试连真实 PostgreSQL 验证，这里保证
// 服务层的投递循环逻辑可离线测。----

type fakeStore struct {
	mu   sync.Mutex
	rows map[string]*Task
}

func newFakeStore() *fakeStore { return &fakeStore{rows: map[string]*Task{}} }

func (f *fakeStore) put(t *Task) *Task {
	cp := *t
	f.rows[t.ID] = &cp
	return &cp
}

func (f *fakeStore) Create(_ context.Context, t *Task) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.put(t)
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.rows[id]
	if !ok || t.UserID != userID {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

func (f *fakeStore) GetByIDAny(_ context.Context, id string) (*Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.rows[id]
	if !ok {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

func (f *fakeStore) List(_ context.Context, userID string, fl ListFilter, offset, limit int) ([]Task, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Task
	for _, t := range f.rows {
		if t.UserID != userID {
			continue
		}
		if fl.Status != "" && fl.Status != "all" && t.Status != fl.Status {
			continue
		}
		if fl.Q != "" && !contains(t.Title, likeToSub(fl.Q)) && !contains(t.Notes, likeToSub(fl.Q)) {
			continue
		}
		if fl.From != nil && (t.DueAt == nil || t.DueAt.Before(*fl.From)) {
			continue
		}
		if fl.To != nil && (t.DueAt == nil || t.DueAt.After(*fl.To)) {
			continue
		}
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool {
		l, r := out[i], out[j]
		switch {
		case l.RemindAt == nil && r.RemindAt != nil:
			return false
		case l.RemindAt != nil && r.RemindAt == nil:
			return true
		case l.RemindAt != nil && r.RemindAt != nil && !l.RemindAt.Equal(*r.RemindAt):
			return l.RemindAt.Before(*r.RemindAt)
		}
		return l.CreatedAt.Before(r.CreatedAt)
	})
	total := int64(len(out))
	if offset >= len(out) {
		return nil, total, nil
	}
	out = out[offset:]
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, total, nil
}

func contains(s, sub string) bool {
	return strings.Contains(s, sub)
}

// likeToSub 把服务层传来的 ILIKE 模式（前后 % 包裹、通配符已转义）还原成
// 普通子串，假 store 用简单包含判断近似 SQL 的 ILIKE 语义。
func likeToSub(pattern string) string {
	s := strings.TrimSuffix(strings.TrimPrefix(pattern, "%"), "%")
	r := strings.NewReplacer(`\%`, `%`, `\_`, `_`, `\\`, `\`)
	return r.Replace(s)
}

func (f *fakeStore) Save(_ context.Context, t *Task) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.rows[t.ID]; !ok {
		return errRowGone
	}
	f.put(t)
	return nil
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.rows[id]
	if !ok || t.UserID != userID {
		return false, nil
	}
	delete(f.rows, id)
	return true, nil
}

// dueOK 复刻 ListDueIDs / ClaimDelivery 共用的到期与可投递条件。
func (f *fakeStore) dueOK(t *Task, now time.Time) bool {
	if t.Status != StatusPending || t.RemindAt == nil || t.DeliveryClaimedAt != nil {
		return false
	}
	if t.RemindAt.After(now) {
		return false
	}
	if t.DeliveryStatus == DeliveryScheduled {
		return true
	}
	return t.DeliveryStatus == DeliveryFailed && t.NextAttemptAt != nil && !t.NextAttemptAt.After(now)
}

func (f *fakeStore) ReleaseStuckClaims(_ context.Context, stuckBefore time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, t := range f.rows {
		if t.Status == StatusPending && t.DeliveryClaimedAt != nil && t.DeliveryClaimedAt.Before(stuckBefore) {
			t.DeliveryClaimedAt = nil
			f.put(t)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListDueIDs(_ context.Context, now time.Time, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var due []*Task
	for _, t := range f.rows {
		if f.dueOK(t, now) {
			due = append(due, t)
		}
	}
	sort.Slice(due, func(i, j int) bool { return due[i].RemindAt.Before(*due[j].RemindAt) })
	if len(due) > limit {
		due = due[:limit]
	}
	ids := make([]string, 0, len(due))
	for _, t := range due {
		ids = append(ids, t.ID)
	}
	return ids, nil
}

func (f *fakeStore) ClaimDelivery(_ context.Context, id string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.rows[id]
	if !ok || !f.dueOK(t, now) {
		return false, nil
	}
	t.DeliveryClaimedAt = &now
	f.put(t)
	return true, nil
}

func (f *fakeStore) MarkSent(_ context.Context, t *Task, claimedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.rows[t.ID]
	if !ok || cur.Status != StatusPending || cur.DeliveryClaimedAt == nil || !cur.DeliveryClaimedAt.Equal(claimedAt) {
		return errRowGone
	}
	f.put(t)
	return nil
}

func (f *fakeStore) MarkFailed(_ context.Context, id string, claimedAt time.Time, attempts int, next *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.rows[id]
	if !ok || cur.Status != StatusPending || cur.DeliveryClaimedAt == nil || !cur.DeliveryClaimedAt.Equal(claimedAt) {
		return errRowGone
	}
	cur.DeliveryStatus = DeliveryFailed
	cur.DeliveryAttempts = attempts
	cur.NextAttemptAt = next
	cur.DeliveryClaimedAt = nil
	f.put(cur)
	return nil
}

func (f *fakeStore) ReleaseClaim(_ context.Context, id string, claimedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.rows[id]
	if !ok || cur.DeliveryClaimedAt == nil || !cur.DeliveryClaimedAt.Equal(claimedAt) {
		return errRowGone
	}
	cur.DeliveryClaimedAt = nil
	f.put(cur)
	return nil
}

// ---- 假 Notifier ----

type fakeNotifier struct {
	mu    sync.Mutex
	calls []NotificationIn
	users []string
	err   error
}

func (f *fakeNotifier) Notify(_ context.Context, userID string, in NotificationIn) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	f.users = append(f.users, userID)
	return f.err
}

func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// ---- 假模型网关与假对话模型（一句话解析用）----

type fakeChatModel struct {
	reply string
	err   error

	mu      sync.Mutex
	prompt  string // 最后一轮的完整提示词（基准时区断言用）
	userCtx string // 调用 ctx 里的用户 ID（未用到的能力保持空）
}

func (f *fakeChatModel) Chat(_ context.Context, msgs []llmtypes.Message, _ llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, nil, f.err
	}
	for _, m := range msgs {
		f.prompt += m.Content + "\n"
	}
	return &llmtypes.Message{Content: f.reply}, nil, nil
}

type fakeModelGateway struct {
	chat ChatModel
	err  error
}

func (g fakeModelGateway) DefaultChatFor(_ context.Context, _ string) (ChatModel, string, error) {
	if g.err != nil {
		return nil, "", g.err
	}
	return g.chat, "parse-model", nil
}

// ---- 构造辅助 ----

// newTestService 用假 store 与假 notifier 构造服务，时间源固定为 now。
func newTestService(st store, n Notifier, m ModelGateway, now time.Time) *Service {
	s := NewService(st, n, m, zerolog.Nop())
	s.now = func() time.Time { return now }
	return s
}

// pendingTask 造一条已到期的进行中任务（已设提醒，待投递）。
func pendingTask(userID, title string, remindAt time.Time) *Task {
	return &Task{
		ID:             fmt.Sprintf("task-%s", title),
		UserID:         userID,
		Title:          title,
		Notes:          "备注内容",
		RemindAt:       &remindAt,
		Status:         StatusPending,
		DeliveryStatus: DeliveryScheduled,
		Source:         SourceManual,
	}
}

// mustCreate 走服务层创建一条任务，失败直接终止测试。
func mustCreate(t *testing.T, s *Service, userID string, req TaskCreateRequest) TaskDTO {
	t.Helper()
	dto, err := s.Create(context.Background(), userID, req, SourceManual)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	return dto
}
