package memory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 测试用固定 ID（字典序即时间序） ----

func testID(n int) string {
	return fmt.Sprintf("01960000-0000-7000-8000-%012d", n)
}

var (
	testUserID  = testID(1)
	testOtherID = testID(3)
	testConvID  = testID(10)
	testAgentID = testID(20)
)

// ---- 假仓储：内存实现 store 接口 ----

type fakeStore struct {
	mu       sync.Mutex
	memories map[string]*Memory
	settings map[string]*MemorySettings
	profiles map[string]*UserProfile
	// failCreate 为真时 Create 返回错误（失败路径测试用）
	failCreate bool
	// failNearest 为真时 Nearest 返回错误（存储故障测试用）
	failNearest bool
	// killIDs 里的行在 GetByIDForUpdate 时「刚刚被并发删除」（返回 nil），
	// 但 GetByID/FindByHashes 仍能读到——模拟整合分类之后、落库之前行
	// 被删掉的竞态（P2-B2 的测试钩子）。
	killIDs map[string]bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		memories: map[string]*Memory{},
		settings: map[string]*MemorySettings{},
		profiles: map[string]*UserProfile{},
		killIDs:  map[string]bool{},
	}
}

func samePool(a, b *string) bool {
	as, bs := "", ""
	if a != nil {
		as = *a
	}
	if b != nil {
		bs = *b
	}
	return as == bs
}

func matchPoolFilter(agentID *string, pool PoolFilter) bool {
	if pool.AllPools {
		return true
	}
	return samePool(agentID, pool.AgentID)
}

func (f *fakeStore) Create(_ context.Context, m *Memory) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCreate {
		return fmt.Errorf("注入的写入失败")
	}
	for _, old := range f.memories {
		if old.UserID == m.UserID && samePool(old.AgentID, m.AgentID) && old.ContentHash == m.ContentHash {
			return fmt.Errorf("唯一约束冲突 (user_id, agent_id, content_hash)")
		}
	}
	if m.ID == "" {
		m.ID = testID(len(f.memories) + 100)
	}
	cp := *m
	cp.AgentID = cloneStrPtr(m.AgentID)
	f.memories[m.ID] = &cp
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.memories[id]
	if !ok || m.UserID != userID {
		return nil, nil
	}
	cp := *m
	return &cp, nil
}

func (f *fakeStore) List(_ context.Context, userID string, fl ListFilter, offset, limit int) ([]Memory, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []Memory
	for _, m := range f.memories {
		if m.UserID != userID {
			continue
		}
		if !samePool(m.AgentID, fl.AgentID) {
			continue
		}
		if fl.Status != "" && m.Status != fl.Status {
			continue
		}
		if fl.Type != "" && m.Type != fl.Type {
			continue
		}
		if fl.Q != "" && !strings.Contains(strings.ToLower(m.Content), strings.ToLower(strings.Trim(fl.Q, "%"))) {
			continue
		}
		if fl.PinnedOnly && !m.Pinned {
			continue
		}
		all = append(all, *m)
	}
	// 置顶优先、更新时间倒序
	sort.Slice(all, func(i, j int) bool {
		if all[i].Pinned != all[j].Pinned {
			return all[i].Pinned
		}
		return all[i].UpdatedAt.After(all[j].UpdatedAt)
	})
	total := int64(len(all))
	if offset > len(all) {
		offset = len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], total, nil
}

func (f *fakeStore) Save(_ context.Context, m *Memory) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, ok := f.memories[m.ID]
	if !ok || old.UserID != m.UserID {
		return errRowGone // 忠实于真实 Repo：更新 0 行不是插入（P2-B2）
	}
	cp := *m
	f.memories[m.ID] = &cp
	return nil
}

func (f *fakeStore) GetByIDForUpdate(ctx context.Context, userID, id string) (*Memory, error) {
	f.mu.Lock()
	if f.killIDs[id] {
		f.mu.Unlock()
		return nil, nil // 竞态钩子：这一行刚被并发删除
	}
	f.mu.Unlock()
	return f.GetByID(ctx, userID, id) // 假仓储没有锁，语义同 GetByID
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.memories[id]
	if !ok || m.UserID != userID {
		return false, nil
	}
	delete(f.memories, id)
	return true, nil
}

func (f *fakeStore) Clear(_ context.Context, userID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, m := range f.memories {
		if m.UserID == userID {
			delete(f.memories, id)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListActive(_ context.Context, userID string, pool PoolFilter, limit int) ([]Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Memory
	for _, m := range f.memories {
		if m.UserID == userID && m.Status == StatusActive && matchPoolFilter(m.AgentID, pool) {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) FindByHashes(_ context.Context, userID string, poolAgentID *string, hashes []string) (map[string]Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]Memory{}
	for _, h := range hashes {
		for _, m := range f.memories {
			if m.UserID == userID && samePool(m.AgentID, poolAgentID) && m.ContentHash == h {
				out[h] = *m
			}
		}
	}
	return out, nil
}

func (f *fakeStore) Nearest(_ context.Context, userID string, poolAgentID *string, vec Vector, limit int) ([]ScoredMemory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNearest {
		return nil, fmt.Errorf("注入的近邻查询失败")
	}
	var out []ScoredMemory
	for _, m := range f.memories {
		if m.UserID != userID || !samePool(m.AgentID, poolAgentID) || m.Status != StatusActive || len(m.Embedding) == 0 {
			continue
		}
		out = append(out, ScoredMemory{Memory: *m, Similarity: CosineSimilarity(vec, m.Embedding)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Similarity > out[j].Similarity })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) ListActiveWithEmbedding(_ context.Context, userID string, pool PoolFilter, limit int) ([]Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Memory
	for _, m := range f.memories {
		if m.UserID == userID && m.Status == StatusActive && matchPoolFilter(m.AgentID, pool) && len(m.Embedding) > 0 {
			out = append(out, *m)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) TouchUsed(_ context.Context, userID string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	for _, id := range ids {
		if m, ok := f.memories[id]; ok && m.UserID == userID {
			cp := *m
			cp.LastUsedAt = &now
			f.memories[id] = &cp
		}
	}
	return nil
}

func (f *fakeStore) GetSettings(_ context.Context, userID string) (*MemorySettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.settings[userID]; ok {
		cp := *s
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) UpsertSettings(_ context.Context, userID string, enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings[userID] = &MemorySettings{UserID: userID, Enabled: enabled, UpdatedAt: time.Now().UTC()}
	return nil
}

func (f *fakeStore) CountsByType(_ context.Context, userID string, pool PoolFilter) (MemoryCountsDTO, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out MemoryCountsDTO
	for _, m := range f.memories {
		if m.UserID != userID || m.Status != StatusActive || !matchPoolFilter(m.AgentID, pool) {
			continue
		}
		switch m.Type {
		case TypeProfile:
			out.Profile++
		case TypePreference:
			out.Preference++
		case TypeOngoing:
			out.Ongoing++
		case TypeEvent:
			out.Event++
		}
		out.Total++
	}
	return out, nil
}

func (f *fakeStore) ListIsolatedPools(_ context.Context) ([]IsolatedPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[IsolatedPool]bool{}
	var out []IsolatedPool
	for _, m := range f.memories {
		if m.AgentID != nil && *m.AgentID != "" {
			p := IsolatedPool{UserID: m.UserID, AgentID: *m.AgentID}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UserID != out[j].UserID {
			return out[i].UserID < out[j].UserID
		}
		return out[i].AgentID < out[j].AgentID
	})
	return out, nil
}

func (f *fakeStore) DeleteByAgent(_ context.Context, userID, agentID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, m := range f.memories {
		if m.UserID == userID && m.AgentID != nil && *m.AgentID == agentID {
			delete(f.memories, id)
			n++
		}
	}
	return n, nil
}

// MigratePoolToGlobal 按仓储语义把独立池并入全局池：内容哈希已存在于
// 全局池的丢弃，其余搬过去（agent_id 置 NULL），返回迁移条数。
func (f *fakeStore) MigratePoolToGlobal(_ context.Context, userID, agentID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var moved int64
	for id, m := range f.memories {
		if m.UserID != userID || m.AgentID == nil || *m.AgentID != agentID {
			continue
		}
		dup := false
		for _, g := range f.memories {
			if g.UserID == userID && g.AgentID == nil && g.ContentHash == m.ContentHash {
				dup = true
				break
			}
		}
		if dup {
			delete(f.memories, id) // 冲突条目按「跳过」处理，源行删除
			continue
		}
		m.AgentID = nil
		moved++
	}
	return moved, nil
}

func (f *fakeStore) GetProfile(_ context.Context, userID string) (*UserProfile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.profiles[userID]
	if !ok {
		return nil, nil
	}
	cp := *p
	return &cp, nil
}

func (f *fakeStore) UpsertProfile(_ context.Context, p *UserProfile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *p
	f.profiles[p.UserID] = &cp
	return nil
}

func (f *fakeStore) ListUsersNeedingProfileRefresh(_ context.Context, after string, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	maxUpd := map[string]time.Time{}
	for _, m := range f.memories {
		if m.Status != StatusActive || m.AgentID != nil {
			continue
		}
		if m.Type != TypeProfile && m.Type != TypePreference && m.Type != TypeOngoing {
			continue
		}
		if m.UserID <= after {
			continue
		}
		if cur, ok := maxUpd[m.UserID]; !ok || m.UpdatedAt.After(cur) {
			maxUpd[m.UserID] = m.UpdatedAt
		}
	}
	var out []string
	for uid, latest := range maxUpd {
		p := f.profiles[uid]
		if p != nil && p.Source == ProfileSourceManual {
			continue
		}
		if p != nil && p.GeneratedAt != nil && !latest.After(*p.GeneratedAt) {
			continue
		}
		out = append(out, uid)
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// fakeAgents 是单元测试用的假智能体网关。
type fakeAgents struct {
	mu     sync.Mutex
	agents map[string]map[string]AgentMemoryInfo // userID -> agentID -> info
	global map[string]AgentMemoryInfo            // 内置智能体（不区分用户）
	err    error
}

func newFakeAgents() *fakeAgents {
	return &fakeAgents{
		agents: map[string]map[string]AgentMemoryInfo{},
		global: map[string]AgentMemoryInfo{},
	}
}

func (f *fakeAgents) addCustom(userID, agentID, scope string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.agents[userID] == nil {
		f.agents[userID] = map[string]AgentMemoryInfo{}
	}
	f.agents[userID][agentID] = AgentMemoryInfo{ID: agentID, IsBuiltin: false, MemoryScope: scope}
}

func (f *fakeAgents) removeCustom(userID, agentID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.agents[userID] != nil {
		delete(f.agents[userID], agentID)
	}
}

func (f *fakeAgents) addBuiltin(agentID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.global[agentID] = AgentMemoryInfo{ID: agentID, IsBuiltin: true, MemoryScope: MemoryScopeGlobal}
}

func (f *fakeAgents) GetAgent(_ context.Context, userID, agentID string) (*AgentMemoryInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if b, ok := f.global[agentID]; ok {
		cp := b
		return &cp, nil
	}
	if um := f.agents[userID]; um != nil {
		if a, ok := um[agentID]; ok {
			cp := a
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeStore) ArchiveStaleOngoing(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	now := time.Now().UTC()
	for _, m := range f.memories {
		anchor := m.UpdatedAt
		if m.LastMentionedAt != nil {
			anchor = *m.LastMentionedAt
		}
		if m.Status == StatusActive && m.Type == TypeOngoing && !m.Pinned && !m.Explicit && anchor.Before(before) {
			cp := *m
			cp.Status = StatusArchived
			cp.ArchivedAt = &now
			f.memories[m.ID] = &cp
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListActiveWithEmbeddingAll(_ context.Context, limit int) ([]Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Memory
	for _, m := range f.memories {
		if m.Status == StatusActive && len(m.Embedding) > 0 {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) ListUsersWithEmbedding(_ context.Context, after string, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, m := range f.memories {
		if m.Status == StatusActive && len(m.Embedding) > 0 && !seen[m.UserID] && m.UserID > after {
			seen[m.UserID] = true
			out = append(out, m.UserID)
		}
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) ListUsersWithActiveMemories(_ context.Context, after string, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, m := range f.memories {
		if m.Status == StatusActive && !seen[m.UserID] && m.UserID > after {
			seen[m.UserID] = true
			out = append(out, m.UserID)
		}
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) ListEmbeddingBacklog(_ context.Context, userID, model string, limit int) ([]Memory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Memory
	for _, m := range f.memories {
		if m.UserID != userID || m.Status != StatusActive {
			continue
		}
		if len(m.Embedding) == 0 || m.EmbeddingModel != model {
			out = append(out, *m)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) DeleteArchivedBefore(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, m := range f.memories {
		if m.Status == StatusArchived && !m.Pinned && !m.Explicit && m.ArchivedAt != nil && m.ArchivedAt.Before(before) {
			delete(f.memories, id)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) WithTx(_ context.Context, fn func(tx store) error) error {
	// 假仓储没有事务，直接以自身执行（保存的可观察性更好）
	return fn(f)
}

// mustGet 供测试断言取行。
func (f *fakeStore) mustGet(id string) *Memory {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.memories[id]
	if !ok {
		return nil
	}
	cp := *m
	return &cp
}

// mustCount 统计当前行数。
func (f *fakeStore) mustCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.memories)
}

// ---- 假对话网关 ----

type fakeChat struct {
	mu           sync.Mutex
	conv         ChatConversation
	convNotFound bool // 置真时 GetConversation 返回 404（会话已删）
	msgs         []ChatMessage
	after        string
	scheduled    string
	nextAttempt  time.Time // 非零时模拟失败退避未到期（P2-1 的退避跳过测试用）
	claimedAt    time.Time // 非零时作为领取时间返回（清空判定的口径测试用）
	candidates   []ExtractionCandidate
	finished     []finishCall
	released     []finishCall // ReleaseMemoryExtraction 的调用记录
	claimErr     error
}

type finishCall struct {
	conversationID string
	untilMessageID string
	ok             bool
}

func (f *fakeChat) ClaimMemoryExtractions(_ context.Context, _ time.Time, _ int) ([]ExtractionCandidate, error) {
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return f.candidates, nil
}

func (f *fakeChat) FinishMemoryExtraction(_ context.Context, conversationID, untilMessageID string, ok bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, finishCall{conversationID, untilMessageID, ok})
	return nil
}

func (f *fakeChat) ReleaseMemoryExtraction(_ context.Context, conversationID, untilMessageID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, finishCall{conversationID, untilMessageID, false})
	return nil
}

func (f *fakeChat) MessagesBetween(_ context.Context, _, _, _ string) ([]ChatMessage, error) {
	return f.msgs, nil
}

func (f *fakeChat) MemoryExtractionState(_ context.Context, _, _ string) (ExtractionState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ExtractionState{AfterMessageID: f.after, ScheduledUntil: f.scheduled, NextAttemptAt: f.nextAttempt, ClaimedAt: f.claimedAt}, nil
}

func (f *fakeChat) GetConversation(_ context.Context, _, _ string) (ChatConversation, error) {
	if f.convNotFound {
		return ChatConversation{}, notFoundErr
	}
	return f.conv, nil
}

// ---- 假模型网关：向量、重排序、对话模型全部脚本化 ----

type fakeModels struct {
	embed     llm.Embedder
	rerank    llm.Reranker
	chat      ChatModel
	embedErr  error
	rerankErr error
	chatErr   error
}

func (f *fakeModels) EmbedderFor(context.Context, string) (llm.Embedder, string, error) {
	if f.embedErr != nil {
		return nil, "", f.embedErr
	}
	return f.embed, "test-embed-model", nil
}

func (f *fakeModels) RerankerFor(context.Context, string) (llm.Reranker, string, error) {
	if f.rerankErr != nil {
		return nil, "", f.rerankErr
	}
	return f.rerank, "test-rerank-model", nil
}

func (f *fakeModels) ChatFor(context.Context, string, string) (ChatModel, string, error) {
	if f.chatErr != nil {
		return nil, "", f.chatErr
	}
	return f.chat, "test-chat-model", nil
}

// fakeEmbedder 用脚本化的确定性向量（按输入匹配，没匹配到给单位向量）。
type fakeEmbedder struct {
	mu    sync.Mutex
	fixed map[string]Vector
	calls int
}

// vec1024 构造 1024 维向量：前若干维取 lead，其余补零（真库的列是
// vector(1024)，维度必须一致才能落库）。
func vec1024(lead ...float32) Vector {
	v := make(Vector, 1024)
	copy(v, lead)
	return v
}

func (e *fakeEmbedder) Embed(_ context.Context, _ string, input []string) ([][]float32, *llmtypes.Usage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	out := make([][]float32, 0, len(input))
	for _, s := range input {
		if v, ok := e.fixed[s]; ok {
			out = append(out, []float32(v))
			continue
		}
		out = append(out, vec1024(1))
	}
	return out, &llmtypes.Usage{InputTokens: 1, OutputTokens: 0, TotalTokens: 1}, nil
}

// fakeReranker 按脚本返回固定排序，未命中脚本时保持原顺序、分数递减。
type fakeReranker struct {
	mu    sync.Mutex
	calls int
}

func (r *fakeReranker) Rerank(_ context.Context, _, _ string, documents []string, topN int) ([]llm.ScoredDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	out := make([]llm.ScoredDoc, 0, len(documents))
	for i := range documents {
		out = append(out, llm.ScoredDoc{Index: i, Score: 1 - float64(i)/float64(len(documents)+1), Document: documents[i]})
	}
	if len(out) > topN {
		out = out[:topN]
	}
	return out, nil
}

// fakeRerankerOrder 按脚本给每个下标打分（召回「排序确实按相关度」的断言用）。
type fakeRerankerOrder struct {
	scores []float64
}

func (r *fakeRerankerOrder) Rerank(_ context.Context, _, _ string, documents []string, topN int) ([]llm.ScoredDoc, error) {
	out := make([]llm.ScoredDoc, 0, len(documents))
	for i := range documents {
		score := 0.0
		if i < len(r.scores) {
			score = r.scores[i]
		}
		out = append(out, llm.ScoredDoc{Index: i, Score: score, Document: documents[i]})
	}
	if len(out) > topN {
		out = out[:topN]
	}
	return out, nil
}

// fakeRerankerErr 是永远失败的重排序假实现（重排失败降级测试用）。
type fakeRerankerErr struct{}

func (r *fakeRerankerErr) Rerank(_ context.Context, _, _ string, _ []string, _ int) ([]llm.ScoredDoc, error) {
	return nil, fmt.Errorf("注入的重排序失败")
}

// fakeChatModel 返回脚本化的回复序列；调用历史供断言提示词内容。
type fakeChatModel struct {
	mu      sync.Mutex
	replies []string // 依次消费；耗尽后重复最后一个
	prompts []string
}

func (m *fakeChatModel) Chat(_ context.Context, msgs []llmtypes.Message, _ llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var userPart string
	for _, msg := range msgs {
		// system 与 user 都记下来：重试时的「只输出 JSON」提醒在 system 里
		userPart += msg.Content + "\n"
	}
	m.prompts = append(m.prompts, userPart)
	reply := m.replies[len(m.replies)-1]
	if len(m.replies) > 1 {
		reply = m.replies[0]
		m.replies = m.replies[1:]
	}
	return &llmtypes.Message{Role: llmtypes.RoleAssistant, Content: reply}, &llmtypes.Usage{TotalTokens: 10}, nil
}

// ---- 假队列发布器 ----

type fakeMQ struct {
	mu        sync.Mutex
	published [][]byte
	failNext  bool
	failAt    int // 1 起：第几次发布失败；0 表示不失败
	calls     int
}

func (f *fakeMQ) Publish(_ context.Context, _ string, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failNext || (f.failAt > 0 && f.calls == f.failAt) {
		f.failNext = false
		return fmt.Errorf("注入的发布失败")
	}
	cp := append([]byte(nil), body...)
	f.published = append(f.published, cp)
	return nil
}

// fakeKV 是内存版键值存储（整理游标的续跑测试用）。history 记录每次 Set
// 的值（按时间序），供断言游标推进过程。
type fakeKV struct {
	mu      sync.Mutex
	store   map[string]string
	history []string
}

func newFakeKV() *fakeKV { return &fakeKV{store: map[string]string{}} }

func (f *fakeKV) Get(_ context.Context, key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.store[key]
}

func (f *fakeKV) Set(_ context.Context, key, val string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store[key] = val
	f.history = append(f.history, val)
	return nil
}

func (f *fakeKV) Del(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.store, key)
	return nil
}

// stubVerifier 永远通过，身份固定为指定用户。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: testID(99)}, nil
}

// notFoundErr 模拟对话模块的 404（会话已删）。
var notFoundErr = errs.ErrNotFound.WithDetail("会话不存在")

// nopLogger 返回测试用的静默 logger。
func nopLogger() zerolog.Logger { return zerolog.Nop() }
