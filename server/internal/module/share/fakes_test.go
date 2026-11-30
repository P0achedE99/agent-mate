// 单测假实现：不连数据库与 Redis，模拟 repo 语义与跨模块窄接口。
package share

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeRepo 是 repo 的内存实现，语义与真实 Repo 一致：
// 创建先撤销同会话的有效行、按摘要查、清理候选按时间条件筛。
type fakeRepo struct {
	shares  []*Share
	lookups int // ByTokenHash 被调用的次数（形状不对不查库的断言用）
	deleted []string
	now     func() time.Time
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{now: func() time.Time { return time.Now().UTC() }}
}

// CreateWithRevoke 模拟事务语义：同会话未撤销的行先写撤销时间并清空快照
// 与固化时刻（重新生成 = 对旧行做一次撤销），再插新行。
func (f *fakeRepo) CreateWithRevoke(_ context.Context, share *Share) error {
	for _, s := range f.shares {
		if s.ConversationID == share.ConversationID && s.RevokedAt == nil {
			t := f.now()
			s.RevokedAt = &t
			s.Snapshot = nil
			s.SnapshotAt = nil
		}
	}
	cp := *share
	f.shares = append(f.shares, &cp)
	return nil
}

// ActiveByConversation 返回该会话唯一的有效分享：未撤销且未过期。
func (f *fakeRepo) ActiveByConversation(_ context.Context, conversationID string) (*Share, error) {
	now := f.now()
	var found *Share
	for _, s := range f.shares {
		if s.ConversationID != conversationID || s.RevokedAt != nil {
			continue
		}
		if s.ExpiresAt != nil && !now.Before(*s.ExpiresAt) {
			continue
		}
		found = s
	}
	if found == nil {
		return nil, ErrShareMissing
	}
	return found, nil
}

// RevokeByConversation 撤销该会话全部未撤销的行，返回是否撤销了行。
// 与真实 Repo 同口径：撤销即清空快照（私有内容不随失效行滞留）。
func (f *fakeRepo) RevokeByConversation(_ context.Context, conversationID string) (bool, error) {
	now := f.now()
	revoked := false
	for _, s := range f.shares {
		if s.ConversationID == conversationID && s.RevokedAt == nil {
			t := now
			s.RevokedAt = &t
			s.Snapshot = nil
			s.SnapshotAt = nil
			revoked = true
		}
	}
	return revoked, nil
}

// FillSnapshot 模拟条件更新：只给还没有快照的有效行补写，返回影响行数。
// 已撤销/已过期的行不命中（撤销恰好把 snapshot 置回 NULL，没有这道守卫会
// 把快照补进失效行——与真实 Repo 的条件一一对应）；已有快照的行不动。
func (f *fakeRepo) FillSnapshot(_ context.Context, id string, content *SnapshotContent, at time.Time) (int64, error) {
	for _, s := range f.shares {
		if s.ID != id || s.Snapshot != nil || s.RevokedAt != nil {
			continue
		}
		if s.ExpiresAt != nil && !f.now().Before(*s.ExpiresAt) {
			continue
		}
		s.Snapshot = content
		t := at
		s.SnapshotAt = &t
		return 1, nil
	}
	return 0, nil
}

// ByTokenHash 按摘要查分享行（不区分有效与否，失效判定在 service）。
func (f *fakeRepo) ByTokenHash(_ context.Context, tokenHash string) (*Share, error) {
	f.lookups++
	for _, s := range f.shares {
		if s.TokenHash == tokenHash {
			return s, nil
		}
	}
	return nil, ErrShareMissing
}

// CleanupOldCandidates 满足「撤销超过 cutoff」「过期超过 cutoff」的行。
func (f *fakeRepo) CleanupOldCandidates(_ context.Context, revokedBefore, expiredBefore time.Time, limit int) ([]CleanupCandidate, error) {
	var out []CleanupCandidate
	for _, s := range f.shares {
		old := (s.RevokedAt != nil && s.RevokedAt.Before(revokedBefore)) ||
			(s.ExpiresAt != nil && s.ExpiresAt.Before(expiredBefore))
		if !old {
			continue
		}
		out = append(out, CleanupCandidate{ID: s.ID, ConversationID: s.ConversationID, UserID: s.UserID, RevokedAt: s.RevokedAt, ExpiresAt: s.ExpiresAt})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// CleanupPendingCheck 不满足时间条件的行（需逐行核对会话存在性）。
func (f *fakeRepo) CleanupPendingCheck(_ context.Context, cutoff time.Time, limit int) ([]CleanupCandidate, error) {
	var out []CleanupCandidate
	for _, s := range f.shares {
		recent := (s.RevokedAt == nil || !s.RevokedAt.Before(cutoff)) &&
			(s.ExpiresAt == nil || !s.ExpiresAt.Before(cutoff))
		if !recent {
			continue
		}
		out = append(out, CleanupCandidate{ID: s.ID, ConversationID: s.ConversationID, UserID: s.UserID, RevokedAt: s.RevokedAt, ExpiresAt: s.ExpiresAt})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// DeleteByIDs 记录删除，行不存在时静默（幂等）。
func (f *fakeRepo) DeleteByIDs(_ context.Context, ids []string) error {
	kept := make([]*Share, 0, len(f.shares))
	doomed := make(map[string]bool, len(ids))
	for _, id := range ids {
		doomed[id] = true
	}
	f.deleted = append(f.deleted, ids...)
	for _, s := range f.shares {
		if !doomed[s.ID] {
			kept = append(kept, s)
		}
	}
	f.shares = kept
	return nil
}

// ClearExpiredSnapshots 内存版语义与真实 SQL 一致：把已到期且未撤销行的
// 快照与固化时刻置空，单批 limit 上限，返回影响行数（幂等：已清空的不命中）。
func (f *fakeRepo) ClearExpiredSnapshots(_ context.Context, now time.Time, limit int) (int64, error) {
	var affected int64
	for _, s := range f.shares {
		if s.Snapshot == nil || s.ExpiresAt == nil || !s.ExpiresAt.Before(now) {
			continue
		}
		s.Snapshot = nil
		s.SnapshotAt = nil
		affected++
		if int(affected) >= limit {
			break
		}
	}
	return affected, nil
}

// fakeGateway 是 ConversationGateway 的内存实现：会话归属与对话模块同口径
// （不存在或不属于该用户一律 404）。listCalls 统计取消息次数：断言快照化
// 之后公开读取不再取消息。
type fakeGateway struct {
	conversations map[string]ConversationRef
	messages      map[string][]ChatMessage
	getCalls      int
	listCalls     int
}

func newFakeGateway() *fakeGateway {
	return &fakeGateway{
		conversations: map[string]ConversationRef{},
		messages:      map[string][]ChatMessage{},
	}
}

// GetConversation 实现 ConversationGateway。
func (g *fakeGateway) GetConversation(_ context.Context, userID, conversationID string) (ConversationRef, error) {
	g.getCalls++
	conv, ok := g.conversations[conversationID]
	if !ok || conv.UserID != userID {
		return ConversationRef{}, errs.ErrNotFound
	}
	return conv, nil
}

// ListMessagesAsc 实现 ConversationGateway。
func (g *fakeGateway) ListMessagesAsc(_ context.Context, userID, conversationID string) ([]ChatMessage, error) {
	g.listCalls++
	conv, ok := g.conversations[conversationID]
	if !ok || conv.UserID != userID {
		return nil, errs.ErrNotFound
	}
	return g.messages[conversationID], nil
}

// fakeAgents 是 AgentNamer 的内存实现：err 非空时恒返回错误（取不到名称的
// 降级用例），否则按 (agentID → 名称) 映射返回，未登记的返回默认名。
type fakeAgents struct {
	names map[string]string
	err   error
}

func (f fakeAgents) Name(_ context.Context, _, agentID string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if n, ok := f.names[agentID]; ok {
		return n, nil
	}
	return "默认智能体", nil
}

// stubLimiter 是 IPLimiter 的桩：allowed 为假时超限。
type stubLimiter struct {
	allowed bool
	calls   int
}

func (s *stubLimiter) Allow(_ context.Context, _ string) error {
	s.calls++
	if !s.allowed {
		return errs.ErrRateLimited
	}
	return nil
}

// stubVerifier 永远通过，身份固定为指定用户（handler 测试用）。
type stubVerifier struct{ userID string }

// VerifyAccess 实现 authmw.TokenVerifier。
func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID}, nil
}
