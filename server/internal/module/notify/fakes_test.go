package notify

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// ---- 单元测试的假实现：内存版 store 与发布器 ----

// fakeStore 是内存版数据访问，语义对齐 Repo：已读标记不覆盖、越权取不到、
// 修剪只删最旧的已读。
type fakeStore struct {
	mu   sync.Mutex
	rows map[string]Notification // 按 ID 索引
	// 记录 TrimOldestRead 的 keep 参数，供断言软上限的调用方式
	trimKeeps []int
	// createErr 非 nil 时 Create 返回它（模拟落库失败）
	createErr error
}

func newFakeStore() *fakeStore { return &fakeStore{rows: map[string]Notification{}} }

func (f *fakeStore) Create(_ context.Context, n *Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	f.rows[n.ID] = *n
	return nil
}

func (f *fakeStore) FindMergable(_ context.Context, userID, typ, mergeKey string) (*Notification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var best *Notification
	for _, r := range f.rows {
		if r.UserID != userID || r.Type != typ || r.MergeKey != mergeKey {
			continue
		}
		if r.ReadAt != nil || r.ResolvedAt != nil {
			continue
		}
		if best == nil || r.CreatedAt.After(best.CreatedAt) {
			cp := r
			best = &cp
		}
	}
	return best, nil
}

func (f *fakeStore) ApplyMerge(_ context.Context, id, title, body string, data Payload, createdAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok {
		return nil
	}
	n.Title, n.Body, n.Data, n.CreatedAt = title, body, data, createdAt
	f.rows[id] = n
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Notification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok || n.UserID != userID {
		return nil, nil
	}
	return &n, nil
}

func (f *fakeStore) Count(_ context.Context, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, r := range f.rows {
		if r.UserID == userID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CountUnread(_ context.Context, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, r := range f.rows {
		if r.UserID == userID && r.ReadAt == nil {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) List(_ context.Context, userID string, unreadOnly bool, offset, limit int) ([]Notification, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []Notification
	for _, r := range f.rows {
		if r.UserID != userID || (unreadOnly && r.ReadAt != nil) {
			continue
		}
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.After(all[j].CreatedAt)
		}
		return all[i].ID > all[j].ID
	})
	total := int64(len(all))
	if offset >= len(all) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], total, nil
}

func (f *fakeStore) MarkRead(_ context.Context, userID, id string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok || n.UserID != userID || n.ReadAt != nil {
		return false, nil
	}
	n.ReadAt = &at
	f.rows[id] = n
	return true, nil
}

func (f *fakeStore) MarkAllRead(_ context.Context, userID string, at time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, r := range f.rows {
		if r.UserID == userID && r.ReadAt == nil {
			t := at
			r.ReadAt = &t
			f.rows[id] = r
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok || n.UserID != userID {
		return false, nil
	}
	delete(f.rows, id)
	return true, nil
}

func (f *fakeStore) Clear(_ context.Context, userID string, before *time.Time, readOnly bool) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, r := range f.rows {
		if r.UserID != userID {
			continue
		}
		if readOnly && r.ReadAt == nil {
			continue
		}
		if before != nil && !r.CreatedAt.Before(*before) {
			continue
		}
		delete(f.rows, id)
		n++
	}
	return n, nil
}

func (f *fakeStore) TrimOldestRead(_ context.Context, userID string, keep int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trimKeeps = append(f.trimKeeps, keep)
	// 收集该用户的已读行，按 (created_at, id) 升序 = 最旧优先
	var read []Notification
	total := 0
	for _, r := range f.rows {
		if r.UserID != userID {
			continue
		}
		total++
		if r.ReadAt != nil {
			read = append(read, r)
		}
	}
	sort.Slice(read, func(i, j int) bool {
		if !read[i].CreatedAt.Equal(read[j].CreatedAt) {
			return read[i].CreatedAt.Before(read[j].CreatedAt)
		}
		return read[i].ID < read[j].ID
	})
	excess := total - keep
	if excess <= 0 {
		return 0, nil
	}
	var trimmed int64
	for _, r := range read {
		if excess <= 0 {
			break
		}
		delete(f.rows, r.ID)
		excess--
		trimmed++
	}
	return trimmed, nil
}

func (f *fakeStore) Cleanup(_ context.Context, readBefore, createdBefore, archivedBefore time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, r := range f.rows {
		if (r.ReadAt != nil && r.ReadAt.Before(readBefore)) ||
			r.CreatedAt.Before(createdBefore) ||
			(r.ArchivedAt != nil && r.ArchivedAt.Before(archivedBefore)) {
			delete(f.rows, id)
			n++
		}
	}
	return n, nil
}

// ---- 收件箱：语义对齐 Repo ----

// matchInboxFilter 内存版筛选：与 Repo 的 applyInboxFilter 同口径。
func matchInboxFilter(r Notification, fltr InboxFilter) bool {
	if fltr.Kind != "" {
		// notice 是兜底分类：映射表没登记的类型全算
		if fltr.Kind == KindNotice {
			if _, mapped := typeKinds[r.Type]; mapped {
				return false
			}
		} else if KindOf(r.Type) != fltr.Kind {
			return false
		}
	}
	if fltr.Type != "" && r.Type != fltr.Type {
		return false
	}
	switch fltr.State {
	case InboxStateOpen:
		if r.ArchivedAt != nil || r.ResolvedAt != nil {
			return false
		}
	case InboxStateResolved:
		if r.ArchivedAt != nil || r.ResolvedAt == nil {
			return false
		}
	case InboxStateArchived:
		if r.ArchivedAt == nil {
			return false
		}
	}
	return true
}

// inboxUrgentOpen 对齐 Repo 排序的第 0 组：未处理的待确认与提醒。
func inboxUrgentOpen(r Notification) bool {
	return r.ArchivedAt == nil && r.ResolvedAt == nil &&
		(r.Type == TypeConfirmRequired || r.Type == TypeReminderDue)
}

func (f *fakeStore) ListInbox(_ context.Context, userID string, fltr InboxFilter, offset, limit int) ([]Notification, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []Notification
	for _, r := range f.rows {
		if r.UserID == userID && matchInboxFilter(r, fltr) {
			all = append(all, r)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		ui, uj := inboxUrgentOpen(all[i]), inboxUrgentOpen(all[j])
		if ui != uj {
			return ui
		}
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.After(all[j].CreatedAt)
		}
		return all[i].ID > all[j].ID
	})
	total := int64(len(all))
	if offset >= len(all) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], total, nil
}

func (f *fakeStore) CountUnarchivedByType(_ context.Context, userID string) ([]TypeCount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	agg := map[string]*TypeCount{}
	for _, r := range f.rows {
		if r.UserID != userID || r.ArchivedAt != nil {
			continue
		}
		tc, ok := agg[r.Type]
		if !ok {
			tc = &TypeCount{Type: r.Type}
			agg[r.Type] = tc
		}
		tc.Total++
		if r.ReadAt == nil {
			tc.Unread++
		}
		if r.ResolvedAt == nil {
			tc.Open++
		}
	}
	out := make([]TypeCount, 0, len(agg))
	for _, tc := range agg {
		out = append(out, *tc)
	}
	return out, nil
}

func (f *fakeStore) MarkAllInboxRead(_ context.Context, userID string, at time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, r := range f.rows {
		if r.UserID == userID && r.ArchivedAt == nil && r.ReadAt == nil {
			t := at
			r.ReadAt = &t
			f.rows[id] = r
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) Archive(_ context.Context, userID, id string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok || n.UserID != userID || n.ArchivedAt != nil {
		return false, nil
	}
	n.ArchivedAt = &at
	f.rows[id] = n
	return true, nil
}

func (f *fakeStore) Restore(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok || n.UserID != userID || n.ArchivedAt == nil {
		return false, nil
	}
	n.ArchivedAt = nil
	f.rows[id] = n
	return true, nil
}

func (f *fakeStore) Resolve(_ context.Context, userID, id string, at time.Time, resolution string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.rows[id]
	if !ok || n.UserID != userID || n.ResolvedAt != nil {
		return false, nil
	}
	t := at
	r := resolution
	n.ResolvedAt = &t
	n.Resolution = &r
	f.rows[id] = n
	return true, nil
}

func (f *fakeStore) ArchiveAll(_ context.Context, userID string, fltr InboxFilter, at time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, r := range f.rows {
		if r.UserID != userID || r.ArchivedAt != nil || !matchInboxFilter(r, fltr) {
			continue
		}
		// 未处理的待确认与提醒不归档（对齐 Repo 的 NOT 条件）
		if r.ResolvedAt == nil &&
			(r.Type == TypeConfirmRequired || r.Type == TypeReminderDue) {
			continue
		}
		t := at
		r.ArchivedAt = &t
		f.rows[id] = r
		n++
	}
	return n, nil
}

func (f *fakeStore) countFor(userID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int
	for _, r := range f.rows {
		if r.UserID == userID {
			n++
		}
	}
	return n
}

// fakePublisher 是内存版发布器，记录每次调用；publishErr 非 nil 时返回它。
type fakePublisher struct {
	mu         sync.Mutex
	calls      []string // userID 列表（按调用顺序）
	payloads   []NotificationDTO
	publishErr error
}

func (p *fakePublisher) PublishNotificationReceived(_ context.Context, userID string, n NotificationDTO) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, userID)
	p.payloads = append(p.payloads, n)
	return p.publishErr
}

func (p *fakePublisher) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// stubVerifier 是假令牌校验器：恒通过并返回固定身份。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01962000-0000-7000-8000-000000000099"}, nil
}

// nopLogger 返回静默 logger。
func nopLogger() zerolog.Logger { return zerolog.Nop() }

// fixedNow 是测试用的固定时间源。
var fixedNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// newTestService 组装带假实现的 service。
func newTestService(st store, pub EventPublisher) *Service {
	svc := NewService(st, pub, nopLogger())
	svc.now = func() time.Time { return fixedNow }
	return svc
}
