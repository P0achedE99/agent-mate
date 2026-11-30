package knowledge

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// searchFixture 是检索测试的公共装置：一个库、两个文档、四个分块
// （向量与关键词各有可预测的排序）。
type searchFixture struct {
	svc      *Service
	st       *fakeStore
	models   *fakeModels
	kb       KnowledgeBaseDTO
	docCat   string
	docDog   string
	chunkIDs map[string]string // 内容标记 → 分块 ID
}

// newSearchFixture 建库并直接往假 store 里放分块（绕过流水线，聚焦检索）。
func newSearchFixture(t *testing.T) *searchFixture {
	t.Helper()
	st := newFakeStore()
	models := defaultModels()
	svc := newTestService(st, nil, nil, models, nil, nil, nil, &fakeEvents{}, nil, &fakeMQ{})
	userID := "11111111-1111-1111-1111-111111111111"
	kb := newPrivateKB(t, svc, userID)

	docCat := "文档-猫"
	docDog := "文档-狗"
	catDocID, dogDocID := "22222222-2222-2222-2222-222222222221", "22222222-2222-2222-2222-222222222222"
	st.docs[catDocID] = &KnowledgeDocument{ID: catDocID, KnowledgeBaseID: kb.ID, UserID: userID, Title: docCat, Status: StatusReady}
	st.docs[dogDocID] = &KnowledgeDocument{ID: dogDocID, KnowledgeBaseID: kb.ID, UserID: userID, Title: docDog, Status: StatusReady}

	mk := func(content string, vec Vector, index int) KnowledgeChunk {
		return KnowledgeChunk{
			ID:              idgen4Test(),
			KnowledgeBaseID: kb.ID,
			DocumentID:      catDocID,
			UserID:          userID,
			ChunkIndex:      index,
			Content:         content,
			Embedding:       vec,
			EmbeddingDims:   4,
		}
	}
	catID := idgen4Test()
	dogID := idgen4Test()
	catChunk := mk("关于猫的习性描述", models.embedder.embedOf("猫"), 0)
	catChunk.ID = catID
	catChunk.DocumentID = catDocID
	dogChunk := mk("关于狗的习性描述", models.embedder.embedOf("狗"), 0)
	dogChunk.ID = dogID
	dogChunk.DocumentID = dogDocID
	// 关键词独有的分块：不包含向量检索关键词的向量（零向量），但正文
	// 带独特词，关键词检索能命中
	bothChunk := mk("猫和狗的对比", Vector{1, 1, 0, 0}, 1)
	rareChunk := mk("一段讲到冷门词锯鳐的正文", Vector{0, 0, 0, 0}, 2)
	st.chunks[catDocID] = []KnowledgeChunk{catChunk, bothChunk, rareChunk}
	st.chunks[dogDocID] = []KnowledgeChunk{dogChunk}

	return &searchFixture{
		svc:    svc,
		st:     st,
		models: models,
		kb:     kb,
		chunkIDs: map[string]string{
			"猫": catID,
			"狗": dogID,
			"锯": rareChunk.ID,
		},
		docCat: docCat,
		docDog: docDog,
	}
}

func idgen4Test() string { return idgen.NewID() }

func TestSearchVectorOrdering(t *testing.T) {
	fx := newSearchFixture(t)
	fx.models.reranker = nil // 本用例聚焦融合排序（重排渠道未配置 → 降级）
	hits, err := fx.svc.Search(context.Background(), "11111111-1111-1111-1111-111111111111",
		[]string{fx.kb.ID}, SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) == 0 {
		t.Fatalf("应有命中")
	}
	if hits[0].ChunkID != fx.chunkIDs["猫"] {
		t.Fatalf("向量检索第一名应是猫分块: %s", hits[0].ChunkID)
	}
	if hits[0].VectorScore == nil || *hits[0].VectorScore <= 0.99 {
		t.Fatalf("vector_score 应为 1（同向）: %v", hits[0].VectorScore)
	}
	if hits[0].Score <= 0 || hits[0].Score > 1 {
		t.Fatalf("score 应在 (0,1]: %v", hits[0].Score)
	}
	// 未配置重排序渠道时 rerank_score 为 null
	if hits[0].RerankScore != nil {
		t.Fatalf("未重排时 rerank_score 应为 null")
	}
}

func TestSearchKeywordFusion(t *testing.T) {
	fx := newSearchFixture(t)
	fx.models.reranker = nil
	// 查询「锯鳐」：向量零向量无法区分，关键词路应把它顶到第一
	hits, err := fx.svc.Search(context.Background(), "11111111-1111-1111-1111-111111111111",
		[]string{fx.kb.ID}, SearchRequest{Query: "锯鳐"})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) == 0 || hits[0].ChunkID != fx.chunkIDs["锯"] {
		t.Fatalf("关键词命中应排第一: %+v", hits)
	}
}

func TestSearchRerank(t *testing.T) {
	fx := newSearchFixture(t)
	// 给「狗」分块的正文带上重排标记词，让重排序把它顶到第一
	for docID, rows := range fx.st.chunks {
		for i := range rows {
			if rows[i].ID == fx.chunkIDs["狗"] {
				rows[i].Content += " 重排命中"
			}
		}
		fx.st.chunks[docID] = rows
	}
	userID := "11111111-1111-1111-1111-111111111111"
	// 猫查询的向量路把猫排第一，重排后狗应反超
	hits, err := fx.svc.Search(context.Background(), userID, []string{fx.kb.ID}, SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) < 2 {
		t.Fatalf("应至少两条命中")
	}
	if hits[0].ChunkID != fx.chunkIDs["狗"] {
		t.Fatalf("重排序应把狗顶到第一: %s", hits[0].ChunkID)
	}
	if hits[0].RerankScore == nil || *hits[0].RerankScore < 0 || *hits[0].RerankScore > 1 {
		t.Fatalf("rerank_score 应归一到 [0,1]: %v", hits[0].RerankScore)
	}
	if hits[0].Score < 0 || hits[0].Score > 1 {
		t.Fatalf("score 应在 [0,1]: %v", hits[0].Score)
	}
	if hits[0].Score != *hits[0].RerankScore {
		t.Fatalf("有重排时 score 应等于归一化重排分")
	}
}

func TestSearchRerankDisabledByKB(t *testing.T) {
	fx := newSearchFixture(t)
	userID := "11111111-1111-1111-1111-111111111111"
	// 库关闭 rerank：即便请求要重排也不调（渠道在，但库级开关为关）
	fx.st.mu.Lock()
	fx.st.kbs[fx.kb.ID].Rerank = false
	fx.st.mu.Unlock()
	hits, err := fx.svc.Search(context.Background(), userID, []string{fx.kb.ID}, SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) == 0 || hits[0].ChunkID != fx.chunkIDs["猫"] {
		t.Fatalf("关闭重排后按融合名次排序，猫应第一")
	}
	if hits[0].RerankScore != nil {
		t.Fatalf("关闭重排不应有 rerank_score")
	}
}

func TestSearchAccessDenied(t *testing.T) {
	fx := newSearchFixture(t)
	// 别人访问私有库 → 该库不可访问，整次检索不再失败：跳过后返回空结果
	other := "33333333-3333-3333-3333-333333333333"
	hits, err := fx.svc.Search(context.Background(), other, []string{fx.kb.ID}, SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("不可访问的库应跳过而非让整次检索失败: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("全部库不可访问应返回空: %+v", hits)
	}

	// 一个可访问 + 一个不可访问：可访问的库照常检索（别人的共享库对
	// fixture 所有者开放读，他人的私有库被跳过）
	otherPrivate, err := fx.svc.CreateKB(context.Background(), other, KnowledgeBaseCreateRequest{Name: "他人私有库"})
	if err != nil {
		t.Fatalf("建他人私有库失败: %v", err)
	}
	shared, err := fx.svc.CreateKB(context.Background(), other, KnowledgeBaseCreateRequest{
		Name: "他人共享库", Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("建共享库失败: %v", err)
	}
	docID := idgen4Test()
	fx.st.docs[docID] = &KnowledgeDocument{ID: docID, KnowledgeBaseID: shared.ID, UserID: other,
		Title: "共享文档", Status: StatusReady}
	fx.st.chunks[docID] = []KnowledgeChunk{{
		ID: idgen4Test(), KnowledgeBaseID: shared.ID, DocumentID: docID, UserID: other,
		ChunkIndex: 0, Content: "共享库里的猫分块",
		Embedding: fx.models.embedder.embedOf("猫"), EmbeddingDims: 4,
	}}
	userID := "11111111-1111-1111-1111-111111111111"
	hits, err = fx.svc.Search(context.Background(), userID, []string{otherPrivate.ID, shared.ID}, SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("混合可访问性不应让检索失败: %v", err)
	}
	if len(hits) == 0 || hits[0].KnowledgeBaseID != shared.ID {
		t.Fatalf("应只返回可访问库的命中: %+v", hits)
	}
}

// 对话侧入口（Search）输出上限放宽为 topK*3（至少 12 条）：对话侧拿到候选
// 后要按分数阈值过滤，检索侧不先按 topK 截断，避免过滤后常少于预期条数；
// 多余条目由对话侧过滤后自行截回。
func TestSearchOverfetchForThresholdFilter(t *testing.T) {
	fx := newSearchFixture(t)
	fx.models.reranker = nil
	userID := "11111111-1111-1111-1111-111111111111"
	hits, err := fx.svc.Search(context.Background(), userID, []string{fx.kb.ID}, SearchRequest{Query: "猫", TopK: 1})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	// top_k=1 但库里 4 块全部作为候选返回，由调用方过滤后截回
	if len(hits) != 4 {
		t.Fatalf("应超量返回全部 4 块候选，得到 %d", len(hits))
	}
	// 排序不受影响：向量第一名仍是猫分块
	if hits[0].ChunkID != fx.chunkIDs["猫"] {
		t.Fatalf("超量返回不应打乱排序: %s", hits[0].ChunkID)
	}
}

// 检索测试端点（SearchTest）严格截回 top_k（契约：top_k 是返回条数上限）：
// 与对话侧的超量候选口径不同（见 TestSearchOverfetchForThresholdFilter）。
func TestSearchTestStrictTopK(t *testing.T) {
	fx := newSearchFixture(t)
	fx.models.reranker = nil
	userID := "11111111-1111-1111-1111-111111111111"
	hits, err := fx.svc.SearchTest(context.Background(), userID, fx.kb.ID, SearchRequest{Query: "猫", TopK: 1})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("top_k=1 应严格返回 1 条，得到 %d", len(hits))
	}
	if hits[0].ChunkID != fx.chunkIDs["猫"] {
		t.Fatalf("截回的应是相关度最高的猫分块: %s", hits[0].ChunkID)
	}
}

// 检索测试端点（SearchTest）的可访问性：他人私有库返回 404，而不是像对话
// 侧那样跳过后给 200 空结果（契约给该端点列了 404；对话侧口径见
// TestSearchAccessDenied）。
func TestSearchTestInaccessibleKBNotFound(t *testing.T) {
	fx := newSearchFixture(t)
	other := uidB
	_, err := fx.svc.SearchTest(context.Background(), other, fx.kb.ID, SearchRequest{Query: "猫"})
	if errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人私有库应 404: %v", err)
	}
}

func TestSearchValidation(t *testing.T) {
	fx := newSearchFixture(t)
	userID := "11111111-1111-1111-1111-111111111111"
	if _, err := fx.svc.Search(context.Background(), userID, []string{fx.kb.ID}, SearchRequest{Query: ""}); err == nil {
		t.Fatalf("空 query 应拒绝")
	}
	long := make([]rune, 2001)
	for i := range long {
		long[i] = '字'
	}
	if _, err := fx.svc.Search(context.Background(), userID, []string{fx.kb.ID}, SearchRequest{Query: string(long)}); err == nil {
		t.Fatalf("超长 query 应拒绝")
	}
}

func TestChunkPreviewAndDetail(t *testing.T) {
	fx := newSearchFixture(t)
	userID := "11111111-1111-1111-1111-111111111111"
	// 预览（文本）：450 字按 200 字符应切 3 块（chunk_size 下限 200）
	chunks, err := fx.svc.PreviewChunks(context.Background(), userID, fx.kb.ID,
		PreviewChunksRequest{Text: strPtr(strings.Repeat("字", 450)), Chunking: &ChunkingRequest{ChunkSize: intPtr(200)}})
	if err != nil {
		t.Fatalf("预览失败: %v", err)
	}
	if len(chunks) != 3 {
		t.Fatalf("450 字按 200 字符应切 3 块，got %d", len(chunks))
	}
	// 预览分块不落库
	if total := len(fx.st.chunks); total != 2 {
		t.Fatalf("预览不应写库，现有文档分块组数: %d", total)
	}
	// text 与 file_id 同时给 → 422
	if _, err := fx.svc.PreviewChunks(context.Background(), userID, fx.kb.ID,
		PreviewChunksRequest{Text: strPtr("文本"), FileID: strPtr("44444444-4444-4444-4444-444444444444")}); err == nil {
		t.Fatalf("text 与 file_id 二选一应校验")
	}

	// 分块详情：相邻正文（用库里已有的猫分块）
	rows := fx.st.chunks["22222222-2222-2222-2222-222222222221"]
	if len(rows) < 2 {
		t.Fatalf("装置应有多个分块")
	}
	detail, err := fx.svc.GetChunkDetail(context.Background(), userID, fx.kb.ID, rows[1].ID)
	if err != nil {
		t.Fatalf("分块详情失败: %v", err)
	}
	if detail.ContextBefore == nil || *detail.ContextBefore != rows[0].Content {
		t.Fatalf("context_before 不对: %v", detail.ContextBefore)
	}
	// 首个分块 context_before 为 null
	first, err := fx.svc.GetChunkDetail(context.Background(), userID, fx.kb.ID, rows[0].ID)
	if err != nil {
		t.Fatalf("分块详情失败: %v", err)
	}
	if first.ContextBefore != nil {
		t.Fatalf("首块 context_before 应为 null")
	}
}

func strPtr(s string) *string { return &s }

func intPtr(i int) *int { return &i }
