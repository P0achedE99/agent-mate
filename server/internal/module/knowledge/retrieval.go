package knowledge

import (
	"context"
	"net/http"
	"sort"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 混合检索的口径常量。
const (
	// searchCandidateLimit 是每库每路（向量/关键词）取回的候选数。
	searchCandidateLimit = 20
	// rrfK 是 RRF（Reciprocal Rank Fusion）的平滑常数。
	rrfK = 60
	// rerankCandidateLimit 是送重排序的融合候选上限。
	rerankCandidateLimit = 20
	// defaultTopK 是检索测试缺省的返回条数。
	defaultTopK = 8
)

// candidate 是融合阶段的一个候选分块。
type candidate struct {
	chunk       KnowledgeChunk
	docTitle    string
	kbName      string
	vectorHit   bool    // 是否出现在向量召回里（vector_score 输出用）
	similarity  float64 // 向量口径相似度（1 - 余弦距离）
	rrf         float64 // RRF 融合分
	rerankScore float64 // 重排序归一化分（执行了重排时有效）
}

// Search 是对话侧接入的检索入口（智能体挂载知识库的自动检索与
// knowledge_search 工具都走它）：检索测试端点请用 SearchTest。
func (s *Service) Search(ctx context.Context, userID string, kbIDs []string, req SearchRequest) ([]KnowledgeSearchHitDTO, error) {
	return s.search(ctx, userID, kbIDs, req, true)
}

// SearchTest 是检索测试端点的入口（POST /knowledge-bases/:kbId/search）：
// 与对话侧共用同一套混合检索，但按契约收紧两处——库不可访问（被删、他人
// 私有库）返回 404 而不是跳过（契约给该端点列了 404，面板要知道库没了）；
// top_k 是返回条数上限，严格截回，不做超量候选（面板没有二次过滤，多出的
// 条目就是违约的多余结果）。
func (s *Service) SearchTest(ctx context.Context, userID, kbID string, req SearchRequest) ([]KnowledgeSearchHitDTO, error) {
	kb, err := s.loadKB(ctx, userID, kbID)
	if err != nil {
		return nil, err
	}
	return s.search(ctx, userID, []string{kb.ID}, req, false)
}

// search 是两个入口共用的混合检索实现（overfetch 区分输出口径）：
//  1. 按各库锁定的向量模型把 query 向量化（同一（渠道, 模型）只调一次）；
//  2. 每库向量取前 20（余弦距离排序，带维度条件）；
//  3. 每库关键词取前 20（中文双字切分 + ts_rank_cd）；
//  4. 用 RRF（k=60）融合两路名次；
//  5. 库开启 rerank 且用户配置了重排序渠道时，对融合前 20 条重排序；
//  6. 输出 KnowledgeSearchHitDTO：score 归一到 0–1（有重排用重排分，否则用
//     融合名次的倒数），vector_score = 1 - 余弦距离，rerank_score 原样
//     （经 0–1 归一，见 normalizeScore）。
//
// 权限：校验每个库对调用者可访问（自己的或 visibility=shared）；不可访问
// 的库跳过（记一条 Info，不泄露存在性），其余库照常检索，全部不可访问时
// 返回空结果（检索测试端点在进入前已做可访问性校验，不会走到这里）。
func (s *Service) search(ctx context.Context, userID string, kbIDs []string, req SearchRequest, overfetch bool) ([]KnowledgeSearchHitDTO, error) {
	query := trimQuery(req.Query)
	if n := len([]rune(query)); n < 1 || n > 2000 {
		return nil, errInvalidQuery.WithUserMsg("query 长度须在 1 到 2000 字之间").WithDetail("query 超出长度范围")
	}
	topK := req.TopK
	if topK <= 0 {
		topK = defaultTopK
	}
	if topK > 50 {
		topK = 50
	}
	wantRerank := req.Rerank == nil || *req.Rerank
	if len(kbIDs) == 0 {
		return nil, errs.ErrNotFound
	}

	// ---- 权限与库加载 ----
	// 库不可访问（被删或取消共享）不再让整次检索失败：智能体可能同时挂
	// 多个库，其中一个变回私有不应拖垮其余库的检索——跳过并记一条 Info
	// （带库 ID，方便排查挂载悬空）；全部不可访问时返回空结果。其余错误
	// （存储故障等）仍按失败返回。
	kbs := make([]*KnowledgeBase, 0, len(kbIDs))
	kbByID := make(map[string]*KnowledgeBase, len(kbs))
	for _, id := range kbIDs {
		kb, err := s.loadKB(ctx, userID, id)
		if err != nil {
			if errs.From(err).HTTP != http.StatusNotFound {
				return nil, err
			}
			s.logger.Info().Str("knowledge_base_id", id).Msg("知识库不可访问，已跳过该库的检索")
			continue
		}
		kbs = append(kbs, kb)
		kbByID[kb.ID] = kb
	}
	if len(kbs) == 0 {
		return []KnowledgeSearchHitDTO{}, nil
	}

	// ---- 查询向量化：同一（渠道, 模型）只调一次 ----
	type modelKey struct{ provider, model string }
	queryVecs := make(map[modelKey]Vector, 1)
	vecForKB := func(kb *KnowledgeBase) (Vector, error) {
		key := modelKey{kb.EmbeddingProviderID, kb.EmbeddingModel}
		if v, ok := queryVecs[key]; ok {
			return v, nil
		}
		if s.models == nil {
			return nil, errNoEmbedding
		}
		e, err := s.models.EmbedderForModel(ctx, userID, key.provider, key.model)
		if err != nil {
			return nil, errNoEmbedding.WithDetail(err.Error())
		}
		vecs, _, err := e.Embed(ctx, key.model, []string{query})
		if err != nil || len(vecs) == 0 || len(vecs[0]) == 0 {
			return nil, errNoEmbedding.WithDetail("查询向量化失败")
		}
		if len(vecs[0]) != kb.EmbeddingDims {
			return nil, errInvalidQuery.WithUserMsg("向量模型返回的维度与知识库锁定的不一致，请重建知识库").
				WithDetail("查询向量维度与库不一致")
		}
		queryVecs[key] = vecs[0]
		return vecs[0], nil
	}

	// ---- 两路召回 + RRF 融合 ----
	byID := make(map[string]*candidate, searchCandidateLimit*2*len(kbs))
	add := func(sc ScoredChunk, kb *KnowledgeBase, vector bool, rank int) {
		c, ok := byID[sc.KnowledgeChunk.ID]
		if !ok {
			c = &candidate{chunk: sc.KnowledgeChunk, docTitle: sc.DocumentTitle, kbName: kb.Name}
			byID[sc.KnowledgeChunk.ID] = c
		}
		c.rrf += 1.0 / float64(rrfK+rank)
		if vector {
			c.vectorHit = true
			c.similarity = sc.Similarity
		}
	}
	for _, kb := range kbs {
		vec, err := vecForKB(kb)
		if err != nil {
			return nil, err
		}
		vecHits, err := s.st.VectorSearch(ctx, kb.ID, kb.EmbeddingDims, vec, searchCandidateLimit)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("向量检索失败: " + err.Error())
		}
		for i, h := range vecHits {
			add(h, kb, true, i+1)
		}
		kwHits, err := s.st.KeywordSearch(ctx, kb.ID, BuildTsQuery(BigramTokens(query)), searchCandidateLimit)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("关键词检索失败: " + err.Error())
		}
		for i, h := range kwHits {
			add(h, kb, false, i+1)
		}
	}

	fused := make([]*candidate, 0, len(byID))
	for _, c := range byID {
		fused = append(fused, c)
	}
	sort.SliceStable(fused, func(i, j int) bool { return fused[i].rrf > fused[j].rrf })
	if len(fused) > rerankCandidateLimit {
		fused = fused[:rerankCandidateLimit]
	}

	// ---- 可选重排序：请求要重排、候选所属库开了 rerank 且用户配置了渠道。
	// 两类「没重排」分开记日志：没有渠道是正常配置形态（Debug），渠道存在
	// 但调用失败是环境问题——静默降级会让 rerank_score 恒为 null 而没人知道
	// （Warn 级别，带渠道与模型 ID，定位是哪个模型不对），都不阻断检索。
	reranked := false
	if wantRerank && s.models != nil && kbSetNeedsRerank(kbByID, fused) {
		r, providerID, model, rerr := s.models.RerankerFor(ctx, userID)
		switch {
		case rerr != nil:
			s.logger.Debug().Str("detail", errs.From(rerr).Detail()).Msg("没有可用的重排序渠道，降级为融合排序")
		default:
			docs := make([]string, len(fused))
			for i, c := range fused {
				docs[i] = c.chunk.Content
			}
			scored, rerr := r.Rerank(ctx, model, query, docs, len(docs))
			if rerr == nil && len(scored) > 0 {
				applyRerankScores(fused, scored)
				reranked = true
			} else if rerr != nil {
				s.logger.Warn().Str("provider_id", providerID).Str("model_id", model).
					Str("detail", rerr.Error()).Msg("重排序调用失败，降级为融合排序")
			} else {
				s.logger.Warn().Str("provider_id", providerID).Str("model_id", model).
					Msg("重排序返回了空结果，降级为融合排序")
			}
		}
	}

	// ---- 输出 ----
	// 对话侧上限放宽到 topK*3（至少 12 条）：拿到候选后还要按分数阈值过滤，
	// 先按 topK 截断会让过滤后的条数常少于预期（无重排时尤甚）；多余条目
	// 由调用方过滤后自行截回 topK。检索测试端点不做超量——契约里 top_k 是
	// 「返回条数上限」，面板拿到的就是最终结果。
	outCap := topK
	if overfetch {
		outCap = topK * 3
		if outCap < 12 {
			outCap = 12
		}
	}
	out := make([]KnowledgeSearchHitDTO, 0, outCap)
	for i, c := range fused {
		if i >= outCap {
			break
		}
		hit := KnowledgeSearchHitDTO{
			ChunkID:           c.chunk.ID,
			DocumentID:        c.chunk.DocumentID,
			DocumentTitle:     c.docTitle,
			KnowledgeBaseID:   c.chunk.KnowledgeBaseID,
			KnowledgeBaseName: c.kbName,
			Content:           c.chunk.Content,
			Page:              c.chunk.Page,
			Section:           c.chunk.Section,
		}
		if reranked {
			hit.Score = clamp01(c.rerankScore)
			r := c.rerankScore
			hit.RerankScore = &r
		} else {
			hit.Score = 1.0 / float64(i+1) // 融合名次的倒数，恒在 (0, 1]
		}
		if c.vectorHit {
			v := c.similarity
			hit.VectorScore = &v
		}
		out = append(out, hit)
	}
	return out, nil
}

// kbSetNeedsRerank 判断融合候选里是否有至少一个库开启了重排序。
func kbSetNeedsRerank(kbByID map[string]*KnowledgeBase, fused []*candidate) bool {
	for _, c := range fused {
		if kb, ok := kbByID[c.chunk.KnowledgeBaseID]; ok && kb.Rerank {
			return true
		}
	}
	return false
}

// applyRerankScores 把重排序结果写回候选并按重排分降序重排。上游可能只
// 返回部分候选：未返回的保持融合分的相对顺序垫底，分数取结果集最小归一分。
func applyRerankScores(fused []*candidate, scored []llm.ScoredDoc) {
	scores := make([]float64, len(fused))
	returned := make([]bool, len(fused))
	lo, hi := 0.0, 0.0
	first := true
	for _, sd := range scored {
		if sd.Index < 0 || sd.Index >= len(fused) {
			continue
		}
		scores[sd.Index] = sd.Score
		returned[sd.Index] = true
		if first {
			lo, hi = sd.Score, sd.Score
			first = false
		} else {
			lo = min(lo, sd.Score)
			hi = max(hi, sd.Score)
		}
	}
	for i := range fused {
		if returned[i] {
			fused[i].rerankScore = normalizeScore(scores[i], lo, hi)
		} else {
			fused[i].rerankScore = 0
		}
	}
	sort.SliceStable(fused, func(i, j int) bool { return fused[i].rerankScore > fused[j].rerankScore })
}

// normalizeScore 把重排分归一到 [0,1]：原始分整体落在 [0,1] 时原样使用；
// 超出范围时在结果集内做 min-max 归一（max==min 时最高分 1、最低 0）。
func normalizeScore(v, min, max float64) float64 {
	if min >= 0 && max <= 1 {
		return v
	}
	if max == min {
		return 1
	}
	return (v - min) / (max - min)
}

// clamp01 把分数压回 [0,1]。
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// trimQuery 去掉查询首尾空白。
func trimQuery(q string) string {
	start, end := 0, len(q)
	for start < end && isSpaceByte(q[start]) {
		start++
	}
	for end > start && isSpaceByte(q[end-1]) {
		end--
	}
	return q[start:end]
}

// isSpaceByte 判断 ASCII 空白字节。
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}
