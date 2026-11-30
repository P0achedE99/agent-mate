package knowledge

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 内存版 store（单测用，不连数据库）----

// fakeStore 是 store 接口的内存实现：向量检索用 Go 里的余弦相似度、
// 关键词检索用双字词元集合匹配，行为与真实 SQL 路径对齐（包括
// pending→processing 的条件更新互斥与事务整体替换分块）。
type fakeStore struct {
	mu     sync.Mutex
	kbs    map[string]*KnowledgeBase
	docs   map[string]*KnowledgeDocument
	chunks map[string][]KnowledgeChunk // document_id → 分块（chunk_index 升序）
	// saveErrOn 按文档 ID 注入 SaveDoc 失败（换源补偿等失败路径用）
	saveErrOn map[string]error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		kbs:       map[string]*KnowledgeBase{},
		docs:      map[string]*KnowledgeDocument{},
		chunks:    map[string][]KnowledgeChunk{},
		saveErrOn: map[string]error{},
	}
}

func (f *fakeStore) CreateKB(_ context.Context, kb *KnowledgeBase) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kb.ID == "" {
		kb.ID = idgen.NewID()
	}
	f.kbs[kb.ID] = kb
	return nil
}

func (f *fakeStore) GetKB(_ context.Context, id string) (*KnowledgeBase, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kb, ok := f.kbs[id]; ok {
		cp := *kb
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) CountAccessibleKBs(_ context.Context, userID string, ids []string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, id := range ids {
		if kb, ok := f.kbs[id]; ok && (kb.UserID == userID || kb.Visibility == VisibilityShared) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListKBs(_ context.Context, userID string, fl ListFilter, offset, limit int) ([]KnowledgeBase, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []KnowledgeBase
	for _, kb := range f.kbs {
		visible := false
		switch fl.Scope {
		case ScopeMine:
			visible = kb.UserID == userID
		case ScopeShared:
			visible = kb.Visibility == VisibilityShared && kb.UserID != userID
		default:
			visible = kb.UserID == userID || kb.Visibility == VisibilityShared
		}
		if !visible {
			continue
		}
		if fl.Q != "" && !strings.Contains(strings.ToLower(kb.Name), strings.ToLower(strings.Trim(fl.Q, "%"))) &&
			!strings.Contains(strings.ToLower(kb.Description), strings.ToLower(strings.Trim(fl.Q, "%"))) {
			continue
		}
		all = append(all, *kb)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
			return all[i].UpdatedAt.After(all[j].UpdatedAt)
		}
		return all[i].ID < all[j].ID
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

func (f *fakeStore) SaveKB(_ context.Context, kb *KnowledgeBase) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.kbs[kb.ID]; !ok {
		return errDocGone
	}
	cp := *kb
	f.kbs[kb.ID] = &cp
	return nil
}

func (f *fakeStore) DeleteKB(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kbs, id)
	return nil
}

func (f *fakeStore) DocumentCounts(_ context.Context, kbIDs []string) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int64{}
	for _, id := range kbIDs {
		for _, d := range f.docs {
			if d.KnowledgeBaseID == id {
				out[id]++
			}
		}
	}
	return out, nil
}

func (f *fakeStore) ChunkCounts(_ context.Context, kbIDs []string) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int64{}
	for _, id := range kbIDs {
		for _, d := range f.docs {
			if d.KnowledgeBaseID != id {
				continue
			}
			out[id] += int64(len(f.chunks[d.ID]))
		}
	}
	return out, nil
}

func (f *fakeStore) DocStatusCounts(_ context.Context, kbIDs []string) (map[string]map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]map[string]int64{}
	for _, id := range kbIDs {
		m := map[string]int64{}
		for _, d := range f.docs {
			if d.KnowledgeBaseID == id {
				m[d.Status]++
			}
		}
		out[id] = m
	}
	return out, nil
}

func (f *fakeStore) CreateDoc(_ context.Context, d *KnowledgeDocument) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.ID == "" {
		d.ID = idgen.NewID()
	}
	cp := *d
	f.docs[d.ID] = &cp
	return nil
}

func (f *fakeStore) GetDoc(_ context.Context, id string) (*KnowledgeDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.docs[id]; ok {
		cp := *d
		return &cp, nil
	}
	return nil, nil
}

// FindDocBySourceURL 取库内指定来源链接的最新一个文档（剪藏的重复检测）；
// 不存在返回 (nil, nil)。
func (f *fakeStore) FindDocBySourceURL(_ context.Context, kbID, sourceURL string) (*KnowledgeDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var best *KnowledgeDocument
	for _, d := range f.docs {
		if d.KnowledgeBaseID != kbID || d.SourceURL == nil || *d.SourceURL != sourceURL {
			continue
		}
		if best == nil || d.CreatedAt.After(best.CreatedAt) || (d.CreatedAt.Equal(best.CreatedAt) && d.ID > best.ID) {
			cp := *d
			best = &cp
		}
	}
	return best, nil
}

func (f *fakeStore) ListDocs(_ context.Context, kbID string, fl DocListFilter, offset, limit int) ([]KnowledgeDocument, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []KnowledgeDocument
	for _, d := range f.docs {
		if d.KnowledgeBaseID != kbID {
			continue
		}
		if fl.Status != "" && d.Status != fl.Status {
			continue
		}
		if fl.Q != "" && !strings.Contains(d.Title, strings.Trim(fl.Q, "%")) {
			continue
		}
		all = append(all, *d)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.After(all[j].CreatedAt)
		}
		return all[i].ID < all[j].ID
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

func (f *fakeStore) SaveDoc(_ context.Context, d *KnowledgeDocument) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.saveErrOn[d.ID]; ok && e != nil {
		return e
	}
	if _, ok := f.docs[d.ID]; !ok {
		return errDocGone
	}
	cp := *d
	f.docs[d.ID] = &cp
	return nil
}

// ClaimDoc 与真实 SQL 同构：pending→processing 条件更新，只有一个成功。
func (f *fakeStore) ClaimDoc(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.Status != StatusPending {
		return false, nil
	}
	d.Status = StatusProcessing
	d.Attempts++
	d.Stage = nil
	d.Progress = 0
	d.UpdatedAt = time.Now().UTC()
	return true, nil
}

func (f *fakeStore) MarkPending(_ context.Context, id string, nextAttemptAt *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.Status != StatusProcessing {
		return nil
	}
	d.Status = StatusPending
	d.Stage = nil
	d.Progress = 0
	d.NextAttemptAt = nextAttemptAt
	d.UpdatedAt = time.Now().UTC()
	return nil
}

func (f *fakeStore) SetDocsPending(_ context.Context, kbID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, d := range f.docs {
		if d.KnowledgeBaseID == kbID {
			d.Status = StatusPending
			d.Stage = nil
			d.Progress = 0
			d.Attempts = 0
			d.NextAttemptAt = nil
			d.UpdatedAt = time.Now().UTC()
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) DeleteDoc(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.docs, id)
	delete(f.chunks, id)
	return nil
}

func (f *fakeStore) DeleteDocsByKB(_ context.Context, kbID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, d := range f.docs {
		if d.KnowledgeBaseID == kbID {
			delete(f.docs, id)
			delete(f.chunks, id)
		}
	}
	return nil
}

func (f *fakeStore) ListDocIDs(_ context.Context, kbID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id, d := range f.docs {
		if d.KnowledgeBaseID == kbID {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeStore) ListDocFileIDs(_ context.Context, kbID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, d := range f.docs {
		if d.KnowledgeBaseID == kbID && d.FileID != nil && !seen[*d.FileID] {
			seen[*d.FileID] = true
			out = append(out, *d.FileID)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeStore) ListDuePending(_ context.Context, now time.Time, staleAfter time.Duration, limit int) ([]KnowledgeDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []KnowledgeDocument
	for _, d := range f.docs {
		if d.Status != StatusPending {
			continue
		}
		due := d.NextAttemptAt != nil && !d.NextAttemptAt.After(now)
		missed := d.NextAttemptAt == nil && !d.UpdatedAt.After(now.Add(-staleAfter))
		if due || missed {
			out = append(out, *d)
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeStore) ListStuckProcessing(_ context.Context, stuckBefore time.Time, limit int) ([]KnowledgeDocument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []KnowledgeDocument
	for _, d := range f.docs {
		if d.Status == StatusProcessing && d.UpdatedAt.Before(stuckBefore) {
			out = append(out, *d)
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *fakeStore) UpdateProgress(_ context.Context, id, stage string, progress int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[id]
	if !ok || d.Status != StatusProcessing {
		return errDocGone
	}
	s := stage
	d.Stage = &s
	d.Progress = progress
	d.UpdatedAt = time.Now().UTC()
	return nil
}

func (f *fakeStore) ReplaceChunks(_ context.Context, doc *KnowledgeDocument, chunks []KnowledgeChunk) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.docs[doc.ID]
	if !ok {
		return errDocGone
	}
	rows := make([]KnowledgeChunk, len(chunks))
	copy(rows, chunks)
	sort.Slice(rows, func(i, j int) bool { return rows[i].ChunkIndex < rows[j].ChunkIndex })
	f.chunks[doc.ID] = rows
	now := time.Now().UTC()
	d.Status = StatusReady
	d.Stage = nil
	d.Progress = 100
	d.ErrorCode = nil
	d.ErrorMessage = nil
	d.PageCount = doc.PageCount
	d.ChunkCount = len(chunks)
	d.TokenCount = doc.TokenCount
	d.CharCount = doc.CharCount
	d.OCRApplied = doc.OCRApplied
	d.Title = doc.Title
	processed := now
	d.ProcessedAt = &processed
	d.UpdatedAt = now
	return nil
}

func (f *fakeStore) ListChunksByDoc(_ context.Context, docID string, offset, limit int) ([]KnowledgeChunk, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := append([]KnowledgeChunk(nil), f.chunks[docID]...)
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

func (f *fakeStore) GetChunk(_ context.Context, id string) (*KnowledgeChunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rows := range f.chunks {
		for _, c := range rows {
			if c.ID == id {
				cp := c
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func (f *fakeStore) NeighborContents(_ context.Context, docID string, chunkIndex int) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var before, after string
	for _, c := range f.chunks[docID] {
		switch c.ChunkIndex {
		case chunkIndex - 1:
			before = c.Content
		case chunkIndex + 1:
			after = c.Content
		}
	}
	return before, after, nil
}

func (f *fakeStore) DeleteChunksByKB(_ context.Context, kbID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for docID, d := range f.docs {
		if d.KnowledgeBaseID == kbID {
			delete(f.chunks, docID)
		}
	}
	return nil
}

func (f *fakeStore) DeleteChunksByDoc(_ context.Context, docID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.chunks, docID)
	return nil
}

func (f *fakeStore) CountOtherDocsByFile(_ context.Context, fileID, excludeDocID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for id, d := range f.docs {
		if id != excludeDocID && d.FileID != nil && *d.FileID == fileID {
			n++
		}
	}
	return n, nil
}

// sortedDocIDs 返回排序后的文档 ID（map 遍历顺序随机，排序保证
// 平分情况下的结果确定，测试不抖动）。
func (f *fakeStore) sortedDocIDs(kbID string) []string {
	ids := make([]string, 0, len(f.docs))
	for id, d := range f.docs {
		if d.KnowledgeBaseID == kbID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// VectorSearch 与真实路径对齐：按库与维度过滤后算余弦相似度排序。
func (f *fakeStore) VectorSearch(_ context.Context, kbID string, dims int, query Vector, limit int) ([]ScoredChunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	type row struct {
		sc  ScoredChunk
		sim float64
		seq int
	}
	var rows []row
	seq := 0
	for _, docID := range f.sortedDocIDs(kbID) {
		d := f.docs[docID]
		for _, c := range f.chunks[docID] {
			if c.EmbeddingDims != dims {
				continue
			}
			rows = append(rows, row{
				sc:  ScoredChunk{KnowledgeChunk: c, DocumentTitle: d.Title},
				sim: CosineSimilarity(query, c.Embedding),
				seq: seq,
			})
			seq++
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].sim != rows[j].sim {
			return rows[i].sim > rows[j].sim
		}
		return rows[i].seq < rows[j].seq
	})
	out := make([]ScoredChunk, 0, limit)
	for i, r := range rows {
		if i >= limit {
			break
		}
		r.sc.Similarity = r.sim
		out = append(out, r.sc)
	}
	return out, nil
}

// KeywordSearch 与真实路径对齐：查询词元去重后 ≤6 个取 AND、更多取 OR，
// 命中数多的排前面。
func (f *fakeStore) KeywordSearch(_ context.Context, kbID string, tsQuery string, limit int) ([]ScoredChunk, error) {
	if tsQuery == "" {
		return nil, nil
	}
	andMode := !strings.Contains(tsQuery, "|")
	want := parseFakeTsQuery(tsQuery)
	f.mu.Lock()
	defer f.mu.Unlock()
	type row struct {
		sc  ScoredChunk
		hit int
		seq int
	}
	var rows []row
	seq := 0
	for _, docID := range f.sortedDocIDs(kbID) {
		d := f.docs[docID]
		for _, c := range f.chunks[docID] {
			have := map[string]bool{}
			for _, t := range BigramTokens(c.Content) {
				have[t] = true
			}
			hit := 0
			ok := true
			for _, t := range want {
				if have[t] {
					hit++
				} else if andMode {
					ok = false
					break
				}
			}
			if !ok || (!andMode && hit == 0) {
				continue
			}
			rows = append(rows, row{sc: ScoredChunk{KnowledgeChunk: c, DocumentTitle: d.Title}, hit: hit, seq: seq})
			seq++
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].hit != rows[j].hit {
			return rows[i].hit > rows[j].hit
		}
		return rows[i].seq < rows[j].seq
	})
	out := make([]ScoredChunk, 0, limit)
	for i, r := range rows {
		if i >= limit {
			break
		}
		r.sc.Rank = i + 1
		out = append(out, r.sc)
	}
	return out, nil
}

// parseFakeTsQuery 从 BuildTsQuery 产出的串里取回词元（测试辅助）。
func parseFakeTsQuery(q string) []string {
	var out []string
	for _, part := range strings.Split(q, " & ") {
		for _, p := range strings.Split(part, " | ") {
			p = strings.Trim(strings.TrimSpace(p), "'")
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func (f *fakeStore) WithTx(ctx context.Context, fn func(tx store) error) error {
	return fn(f) // 内存实现没有隔离，直接执行
}

// 编译期断言：fakeStore 实现完整 store 接口。
var _ store = (*fakeStore)(nil)

// ---- 模型网关假实现 ----

// fakeEmbedder 按关键词给正交维度的确定性向量：keywordDims 里的关键词各占
// 一维（出现计 1），其余分量 0。向量检索的排序由它完全决定，可预测。
type fakeEmbedder struct {
	dims        int
	keywordDims []string
}

func (e *fakeEmbedder) embedOf(text string) Vector {
	v := make(Vector, e.dims)
	lower := strings.ToLower(text)
	for i, kw := range e.keywordDims {
		if i >= e.dims {
			break
		}
		if strings.Contains(lower, kw) {
			v[i] = 1
		}
	}
	return v
}

// Embed 实现 llm.Embedder。
func (e *fakeEmbedder) Embed(_ context.Context, _ string, input []string) ([][]float32, *llmtypes.Usage, error) {
	out := make([][]float32, 0, len(input))
	for _, t := range input {
		out = append(out, e.embedOf(t))
	}
	return out, nil, nil
}

// fakeReranker 按「重排标记词」出现给分（分数刻意 >1，验证归一化）。
type fakeReranker struct {
	marker string
	base   float64
}

func (r *fakeReranker) Rerank(_ context.Context, _, _ string, documents []string, _ int) ([]llm.ScoredDoc, error) {
	out := make([]llm.ScoredDoc, 0, len(documents))
	for i, d := range documents {
		score := 0.1
		if strings.Contains(d, r.marker) {
			score = r.base + float64(len(documents)-i)*0.1
		}
		out = append(out, llm.ScoredDoc{Index: i, Score: score, Document: d})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out, nil
}

// fakeModels 是 EmbedModelGateway 的假实现。
type fakeModels struct {
	embedder  *fakeEmbedder
	provider  string
	modelID   string
	reranker  *fakeReranker
	embedErr  error
	rerankErr error
}

func (m *fakeModels) EmbedderFor(_ context.Context, _ string) (llm.Embedder, string, string, error) {
	if m.embedErr != nil {
		return nil, "", "", m.embedErr
	}
	return m.embedder, m.provider, m.modelID, nil
}

func (m *fakeModels) EmbedderForModel(_ context.Context, _, providerID, modelID string) (llm.Embedder, error) {
	if m.embedErr != nil {
		return nil, m.embedErr
	}
	if providerID != "" && providerID != m.provider {
		return nil, errs.ErrNotFound
	}
	// embed-2 是同渠道的另一个模型（换模型重建索引用例）
	if modelID != "" && modelID != m.modelID && modelID != "embed-2" {
		return nil, errs.ErrNotFound
	}
	return m.embedder, nil
}

func (m *fakeModels) RerankerFor(_ context.Context, _ string) (llm.Reranker, string, string, error) {
	if m.rerankErr != nil {
		return nil, "", "", m.rerankErr
	}
	if m.reranker == nil {
		return nil, "", "", errs.ErrNotFound
	}
	return m.reranker, "99999999-9999-9999-9999-999999999998", "rerank-model", nil
}

// ---- 其余网关假实现 ----

type fakeFiles struct {
	files map[string]DocumentFileMeta
	// marks / releases 记录「长期保留」开关的调用（断言入库 / 移除联动）
	marks    []string
	releases []string
	markErr  error
}

func (f *fakeFiles) GetDocumentFile(_ context.Context, _ string, fileID string) (DocumentFileMeta, error) {
	if m, ok := f.files[fileID]; ok {
		return m, nil
	}
	return DocumentFileMeta{}, errs.ErrNotFound
}

func (f *fakeFiles) MarkPersistent(_ context.Context, _ string, fileID string) error {
	if f.markErr != nil {
		return f.markErr
	}
	f.marks = append(f.marks, fileID)
	return nil
}

func (f *fakeFiles) ReleasePersistent(_ context.Context, _ string, fileID string) error {
	f.releases = append(f.releases, fileID)
	return nil
}

type fakeObjects struct {
	data map[string][]byte
}

func (f *fakeObjects) GetObject(_ context.Context, key string, w io.Writer) (int64, error) {
	if d, ok := f.data[key]; ok {
		n, err := w.Write(d)
		return int64(n), err
	}
	return 0, fmt.Errorf("对象不存在: %s", key)
}

// fakeParser 假解析器：pages 非空时返回固定页；failKinds 里的类型直接
// 报「暂不支持的格式」；都没有时退回内置纯文本解析器行为。
type fakeParser struct {
	pages      []ParsedPage
	suspicious bool
	failKinds  map[string]bool
}

func (p *fakeParser) Extract(ctx context.Context, kind string, r io.ReaderAt, size int64) (*ParsedSource, error) {
	if p.failKinds[kind] {
		return nil, errUnsupportedFormat.WithDetail("假解析器拒绝 " + kind)
	}
	if p.pages != nil {
		charCount := 0
		for _, pg := range p.pages {
			charCount += len([]rune(pg.Text))
		}
		return &ParsedSource{Pages: p.pages, CharCount: charCount, Suspicious: p.suspicious}, nil
	}
	return builtinParser{}.Extract(ctx, kind, r, size)
}

type fakeOCR struct {
	pages   []OCRPage
	hasChan bool
	fail    bool
	calls   int
}

func (o *fakeOCR) HasOCRChannel(_ context.Context, _ string) bool { return o.hasChan }

func (o *fakeOCR) RecognizerFor(_ context.Context, _ string) (Recognizer, error) {
	if !o.hasChan {
		return nil, errs.ErrNotFound
	}
	return o, nil
}

func (o *fakeOCR) Recognize(_ context.Context, _ string, _ []byte) ([]OCRPage, error) {
	o.calls++
	if o.fail {
		return nil, fmt.Errorf("OCR 渠道临时故障")
	}
	return o.pages, nil
}

type fakeFetch struct {
	hasChan bool
	title   string
	content string
}

func (f *fakeFetch) HasFetchChannel(_ context.Context, _ string) bool { return f.hasChan }

func (f *fakeFetch) FetchPage(_ context.Context, _, _ string) (string, string, error) {
	return f.title, f.content, nil
}

type fakeEvent struct {
	UserID string
	Type   string
	DocID  string
}

type fakeEvents struct {
	mu     sync.Mutex
	events []fakeEvent
}

func (f *fakeEvents) PublishDocumentUpdated(_ context.Context, userID string, doc KnowledgeDocumentDTO) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// 事件名与包装在装配层适配器里；本假实现只可能收到文档进度事件，
	// 记成固定类型供 count 按事件名统计。
	f.events = append(f.events, fakeEvent{UserID: userID, Type: "knowledge_document.updated", DocID: doc.ID})
	return nil
}

func (f *fakeEvents) count(eventType string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.events {
		if e.Type == eventType {
			n++
		}
	}
	return n
}

type fakeMounts struct {
	count     int64
	unmounted int
}

func (m *fakeMounts) CountMountingAgents(_ context.Context, _ string) (int64, error) {
	return m.count, nil
}

func (m *fakeMounts) UnmountFromAgents(_ context.Context, _ string) (int64, error) {
	n := m.count
	m.count = 0
	m.unmounted++
	return n, nil
}

type fakeMQ struct {
	mu     sync.Mutex
	bodies []string
	fail   bool
}

func (m *fakeMQ) Publish(_ context.Context, _ string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return fmt.Errorf("队列不可用")
	}
	m.bodies = append(m.bodies, string(body))
	return nil
}

func (m *fakeMQ) published() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// ---- 测试装配辅助 ----

func testLogger() zerolog.Logger { return zerolog.Nop() }

// newTestService 组装一套带假实现的服务；各依赖按需传 nil 测降级分支。
// events 与 mq 用假实现并返回给调用方断言。
func newTestService(st store, files FileSource, objects ObjectStore, models EmbedModelGateway,
	fetch WebFetchGateway, ocr OCRGateway, parser SourceParser,
	events EventPublisher, mounts AgentMountGateway, mq MQPublisher) *Service {
	return NewService(st, files, objects, models, fetch, ocr, parser, events, mounts, mq, testLogger())
}

// defaultModels 返回一套默认的向量模型假实现：4 维、两个正交关键词。
// provider 用 UUID 形式（知识库表的 embedding_provider_id 是 uuid 列，
// 集成测试直写真实库）。
func defaultModels() *fakeModels {
	return &fakeModels{
		embedder: &fakeEmbedder{dims: 4, keywordDims: []string{"猫", "狗"}},
		provider: "99999999-9999-9999-9999-999999999999",
		modelID:  "embed-1",
		reranker: &fakeReranker{marker: "重排命中", base: 2.5},
	}
}

// newPrivateKB 走一次真实建库（含维度探测），省去用例里的重复样板。
func newPrivateKB(t *testing.T, s *Service, userID string) KnowledgeBaseDTO {
	t.Helper()
	dto, err := s.CreateKB(context.Background(), userID, KnowledgeBaseCreateRequest{
		Name: "测试库-" + idgen.NewID()[:8],
	})
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	return dto
}
