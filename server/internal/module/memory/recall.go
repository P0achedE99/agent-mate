package memory

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 召回的口径（规划书 E 节第 5 步）：
//   - 整体预算 1.2 秒，各步超时相加不超预算；任何一步失败即返回错误，
//     由调用方降级为不带记忆，绝不拖慢回答。
//   - 向量取 20 条 → 重排序取前 12 → 打分 → 裁剪到 limit 条、
//     总长度约 600 token（按字符数估算）。
//   - 打分：相关度 × 重要度 × 时间衰减。画像与偏好不衰减；进行中的事按
//     最近提及时间半衰期 45 天；事件按创建时间半衰期 7 天。
const (
	recallBudget        = 1200 * time.Millisecond
	recallEmbedTimeout  = 500 * time.Millisecond
	recallSearchTimeout = 300 * time.Millisecond
	recallRerankTimeout = 400 * time.Millisecond
	recallVectorTopK    = 20
	recallRerankTopN    = 12
	recallMaxChars      = 600
	// recallMinRelevance 是进入结果的最低相关度：重排序得分与向量相似度
	// 共用这个保守下限（P2-B4：bge 系重排相关的分数普遍明显高于它，无
	// 关的普遍低于它；0.3 取两者都安全的保守值，未做真实语料标定）。
	recallMinRelevance = 0.3
	// recallPinnedMax 是置顶项最多带入的条数：置顶也要过相关度阈值，
	// 且不能挤占全部预算（P2-B4）。
	recallPinnedMax     = 3
	ongoingHalfLifeDays = 45.0
	eventHalfLifeDays   = 7.0
)

// Recalled 是召回结果：调用方（对话模块）注入提示词用的最小形状。
// Sensitive 为真表示这是敏感记忆（健康、财务、感情、隐私、联系方式等），
// 注入方渲染时应给它加「不要主动提起」的约束（P2-C3）。
type Recalled struct {
	ID        string
	Type      string
	Content   string
	Sensitive bool
}

// recallCandidate 是召回过程中的中间形状：记忆加上相关度与综合分。
type recallCandidate struct {
	memory    Memory
	relevance float64 // 相关度：重排序得分，无重排序时用向量相似度
	score     float64 // 综合分：相关度 × 重要度 × 时间衰减
	pinned    bool
}

// Recall 返回与当前提问最相关的记忆（已按预算裁剪）。
// agentID 决定检索哪个记忆池：自建且 memory_scope=isolated 的智能体只读它自己的
// 独立池，global、内置或查不到的智能体读全局池。
// 「不可用或不适用」一律返回空结果而不是错误：总开关关闭、目标池没有任何
// 生效中的记忆、没有配置向量渠道、有记忆但全都没有向量、候选为空——
// 这些情况不取向量、不重排、不消耗预算，对话侧也不必打降级日志。
// 只有真正的故障（存储出错、向量渠道已配置但上游调用失败）才返回错误，
// 由调用方降级为不带记忆并记录日志。
func (s *Service) Recall(ctx context.Context, userID, agentID, query, conversationTitle string, limit int) ([]Recalled, error) {
	if limit <= 0 {
		limit = recallRerankTopN
	}
	// 总开关关闭：不召回，返回空而不是错误（这是正常状态，无需降级）
	set, err := s.st.GetSettings(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("读取记忆开关失败: " + err.Error())
	}
	if set != nil && !set.Enabled {
		return []Recalled{}, nil
	}
	// 解析目标记忆池：isolated 读该智能体的池，其余读全局池
	poolAgentID, err := s.resolvePoolForAgent(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	// 目标池没有任何生效中的记忆：直接返回空——不取向量、不重排，省掉一次
	// 向量调用和一次可能超时的重排序
	counts, err := s.st.CountsByType(ctx, userID, agentPool(poolAgentID))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("统计记忆条数失败: " + err.Error())
	}
	if counts.Total == 0 {
		return []Recalled{}, nil
	}
	// 模型网关未接线：无向量可用，按「不适用」返回空
	if s.models == nil {
		s.logger.Debug().Msg("模型网关未接线，召回返回空")
		return []Recalled{}, nil
	}

	budgetCtx, cancel := context.WithTimeout(ctx, recallBudget)
	defer cancel()

	queryText := strings.TrimSpace(query + "\n" + conversationTitle)

	// 第 1 步：查询向量
	embedCtx, cancelEmbed := context.WithTimeout(budgetCtx, recallEmbedTimeout)
	embedder, embedModel, err := s.models.EmbedderFor(embedCtx, userID)
	if err != nil {
		cancelEmbed()
		// 没有配置向量渠道（按 404/未找到返回）：有记忆但无向量可用，
		// 返回空而不是错误；其余错误视为真故障向上抛
		if errs.From(err).HTTP == http.StatusNotFound {
			s.logger.Debug().Msg("未配置向量渠道，召回返回空")
			return []Recalled{}, nil
		}
		return nil, err
	}
	vecs, _, err := embedder.Embed(embedCtx, embedModel, []string{queryText})
	cancelEmbed()
	if err != nil {
		return nil, err
	}
	if len(vecs) == 0 || len(vecs[0]) == 0 {
		return []Recalled{}, nil
	}

	// 第 2 步：向量近邻取 20 条（只取目标池中生效的记忆）
	searchCtx, cancelSearch := context.WithTimeout(budgetCtx, recallSearchTimeout)
	near, err := s.st.Nearest(searchCtx, userID, poolAgentID, vecs[0], recallVectorTopK)
	cancelSearch()
	if err != nil {
		return nil, err
	}
	if len(near) == 0 {
		return []Recalled{}, nil
	}

	// 第 3 步：重排序取前 12；重排序渠道不可用时直接用向量相似度当相关度
	cands := make([]recallCandidate, 0, len(near))
	for _, n := range near {
		cands = append(cands, recallCandidate{
			memory:    n.Memory,
			relevance: n.Similarity,
			pinned:    n.Pinned,
		})
	}
	// 重排序是锦上添花：渠道没配置或调用失败/超时都退回向量相似度，
	// 不让整轮召回失败（P2-B4）。
	rerankCtx, cancelRerank := context.WithTimeout(budgetCtx, recallRerankTimeout)
	reranker, rerankModel, err := s.models.RerankerFor(rerankCtx, userID)
	if err != nil || reranker == nil {
		s.logger.Debug().Msg("重排序渠道不可用，召回退化为向量相似度")
	} else if err := s.applyRerank(rerankCtx, reranker, rerankModel, queryText, cands); err != nil {
		s.logger.Debug().Msg("重排序调用失败，相关度退回向量相似度")
	}
	cancelRerank()

	// 第 4 步：打分与裁剪
	now := s.now()
	for i := range cands {
		cands[i].score = scoreCandidate(cands[i], now)
	}
	recalled, usedIDs := trimRecalled(cands, limit, recallMaxChars)

	// 第 5 步：异步刷新最近使用时间（尽力而为，不阻塞响应）
	if len(usedIDs) > 0 {
		go func() {
			touchCtx, cancelTouch := context.WithTimeout(ctxx.WithUserID(context.WithoutCancel(ctx), userID), 3*time.Second)
			defer cancelTouch()
			if err := s.st.TouchUsed(touchCtx, userID, usedIDs); err != nil {
				s.logger.Debug().Msg("刷新记忆最近使用时间失败")
			}
		}()
	}
	return recalled, nil
}

// applyRerank 用重排序结果替换相关度。文档按候选顺序排列，返回的
// ScoredDoc.Index 对应文档下标。
func (s *Service) applyRerank(ctx context.Context, reranker llm.Reranker, model, query string, cands []recallCandidate) error {
	docs := make([]string, 0, len(cands))
	for _, c := range cands {
		docs = append(docs, c.memory.Content)
	}
	scores, err := reranker.Rerank(ctx, model, query, docs, len(docs))
	if err != nil {
		return err
	}
	for _, sc := range scores {
		if sc.Index >= 0 && sc.Index < len(cands) {
			cands[sc.Index].relevance = sc.Score
		}
	}
	return nil
}

// scoreCandidate 综合打分：相关度 × 重要度 × 时间衰减。
func scoreCandidate(c recallCandidate, now time.Time) float64 {
	decay := decayFactor(c.memory, now)
	return c.relevance * float64(c.memory.Importance) * decay
}

// decayFactor 按类型计算时间衰减：
// 画像与偏好不衰减；进行中的事按最近提及时间半衰期 45 天；事件按创建
// 时间半衰期 7 天。时间锚点缺失时按现在计（不衰减，宁可多召回）。
func decayFactor(m Memory, now time.Time) float64 {
	switch m.Type {
	case TypeProfile, TypePreference:
		return 1
	case TypeOngoing:
		anchor := now
		if m.LastMentionedAt != nil {
			anchor = *m.LastMentionedAt
		} else {
			anchor = m.UpdatedAt
		}
		if anchor.After(now) {
			anchor = now
		}
		days := now.Sub(anchor).Hours() / 24
		return math.Pow(0.5, days/ongoingHalfLifeDays)
	case TypeEvent:
		anchor := m.CreatedAt
		if anchor.After(now) {
			anchor = now
		}
		days := now.Sub(anchor).Hours() / 24
		return math.Pow(0.5, days/eventHalfLifeDays)
	default:
		return 1
	}
}

// trimRecalled 裁剪召回结果：置顶项也要过最低相关度阈值且最多带入
// recallPinnedMax 条，其余按分数从高到低；条数不超过 limit、总长度不
// 超过 maxChars 字符，放不下的条目截断到剩余预算（P2-B4）。
func trimRecalled(cands []recallCandidate, limit, maxChars int) ([]Recalled, []string) {
	// 先按相关度阈值过滤（置顶同样要过），再排序
	eligible := make([]recallCandidate, 0, len(cands))
	for _, c := range cands {
		if c.relevance >= recallMinRelevance {
			eligible = append(eligible, c)
		}
	}
	sorted := make([]recallCandidate, len(eligible))
	copy(sorted, eligible)
	sort.SliceStable(sorted, func(i, j int) bool {
		pi, pj := sorted[i].pinned, sorted[j].pinned
		if pi != pj {
			return pi // 置顶在前（但都过了阈值，且受数量上限约束）
		}
		return sorted[i].score > sorted[j].score
	})
	out := make([]Recalled, 0, min(limit, len(sorted)))
	ids := make([]string, 0, len(out))
	used, pinnedUsed := 0, 0
	for _, c := range sorted {
		if len(out) >= limit {
			break
		}
		if c.pinned {
			if pinnedUsed >= recallPinnedMax {
				continue // 置顶带入有上限（P2-B4）
			}
			pinnedUsed++
		}
		n := utf8.RuneCountInString(c.memory.Content)
		take := n
		if used+take > maxChars {
			// 放不下：截断到剩余预算（P2-B4）。截断后不足 40 字就没意义
			// 了，跳过这条试下一条；天然短的记忆整条放行。
			take = maxChars - used
			if take < 40 {
				continue
			}
		}
		used += take
		content := c.memory.Content
		if take < n {
			content = truncateRunes(content, take)
		}
		out = append(out, Recalled{ID: c.memory.ID, Type: c.memory.Type, Content: content, Sensitive: c.memory.Sensitive})
		ids = append(ids, c.memory.ID)
	}
	return out, ids
}
