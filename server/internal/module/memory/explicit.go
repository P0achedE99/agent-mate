package memory

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 显式遗忘（ForgetByQuery）的打分与直接删除门控：
//   - 相关度低于 forgetCandidateMinRelevance 的记忆不纳入候选；
//   - 只有 top-1 达到 forgetDirectDeleteMinRelevance，且要么仅此一条、要么
//     比次高候选高出至少 forgetDominanceMargin，才直接删除，否则只返回候选
//     清单让调用方向用户确认，避免误删。
const (
	forgetVectorTopK               = 10
	forgetMaxCandidates            = 5
	forgetCandidateMinRelevance    = 0.40
	forgetDirectDeleteMinRelevance = 0.65
	forgetDominanceMargin          = 0.15
)

// preferenceSignals 是「偏好」类一句话的轻量启发特征（无需为判类型多调一次模型）：
// 命中任一词判为 preference，否则归入 profile。
var preferenceSignals = []string{
	"偏好", "习惯", "希望", "喜欢", "不喜欢", "讨厌", "倾向", "偏向",
	"先给结论", "不要表情", "别发表情", "不要用表情", "带注释", "加注释",
	"用中文", "用英文", "用英语", "回答时", "回复时", "写代码时", "回答要", "回复要",
	"简洁", "简短", "详细一点", "语气", "口吻", "风格", "格式", "不要用", "别用", "尽量",
	"prefer", "preference", "dislike", "concise", "no emoji", "bullet point",
}

// inferExplicitType 在不调用模型的前提下判定显式记住的类型：
// 一句话能明显看出是偏好记 preference，否则默认记 profile。
func inferExplicitType(content string) string {
	lower := strings.ToLower(strings.TrimSpace(content))
	for _, sig := range preferenceSignals {
		if strings.Contains(lower, sig) {
			return TypePreference
		}
	}
	return TypeProfile
}

// RememberExplicit 显式记住一条记忆（规划书 E6，供 HTTP 接口与对话工具共用）。
// agentID 为空走全局池；非空时按智能体范围解析（isolated 进其独立池，global
// 或内置进全局池；不存在或不属于本人返回 404）。内容走与手动新增完全相同的
// 净化、硬拦截与指令形校验，成功后 explicit=true、pinned=true。
func (s *Service) RememberExplicit(ctx context.Context, userID, agentID, content string) (MemoryDTO, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return MemoryDTO{}, errInvalidMemory.WithUserMsg("content 不能为空").WithDetail("content 为空")
	}
	if utf8.RuneCountInString(trimmed) > maxContentRunes {
		return MemoryDTO{}, errInvalidMemory.WithUserMsg("content 不能超过 200 个字符").WithDetail("content 超长")
	}
	poolAgentID, err := s.resolveExplicitPool(ctx, userID, agentID)
	if err != nil {
		return MemoryDTO{}, err
	}
	memType := inferExplicitType(trimmed)
	return s.createExplicitMemory(ctx, userID, poolAgentID, memType, trimmed)
}

// ForgetByQuery 按描述在对应记忆池中查找并尝试忘掉记忆（规划书 E6，供 HTTP 接口
// 与对话工具共用）。只有 top-1 明显高于其余且过阈值时才直接删除该条；否则不删，
// 返回候选列表供调用方向用户确认；未命中任何相近记忆时返回 not_found 与空列表。
func (s *Service) ForgetByQuery(ctx context.Context, userID, agentID, query string) (ForgetResultDTO, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return ForgetResultDTO{}, errInvalidMemory.WithUserMsg("query 不能为空").WithDetail("query 为空")
	}
	if utf8.RuneCountInString(trimmed) > maxContentRunes {
		return ForgetResultDTO{}, errInvalidMemory.WithUserMsg("query 不能超过 200 个字符").WithDetail("query 超长")
	}
	poolAgentID, err := s.resolveExplicitPool(ctx, userID, agentID)
	if err != nil {
		return ForgetResultDTO{}, err
	}

	cands, err := s.findForgetCandidates(ctx, userID, poolAgentID, trimmed)
	if err != nil {
		return ForgetResultDTO{}, err
	}
	now := s.now()
	eligible := make([]recallCandidate, 0, len(cands))
	for i := range cands {
		if cands[i].relevance < forgetCandidateMinRelevance {
			continue
		}
		cands[i].score = scoreCandidate(cands[i], now)
		eligible = append(eligible, cands[i])
	}
	if len(eligible) == 0 {
		return ForgetResultDTO{
			Status:     ForgetStatusNotFound,
			Deleted:    nil,
			Candidates: []MemoryDTO{},
		}, nil
	}

	sort.SliceStable(eligible, func(i, j int) bool {
		if eligible[i].relevance != eligible[j].relevance {
			return eligible[i].relevance > eligible[j].relevance
		}
		if eligible[i].score != eligible[j].score {
			return eligible[i].score > eligible[j].score
		}
		return eligible[i].memory.UpdatedAt.After(eligible[j].memory.UpdatedAt)
	})
	if len(eligible) > forgetMaxCandidates {
		eligible = eligible[:forgetMaxCandidates]
	}

	top := eligible[0]
	unambiguous := top.relevance >= forgetDirectDeleteMinRelevance &&
		(len(eligible) == 1 || top.relevance-eligible[1].relevance >= forgetDominanceMargin)
	if unambiguous {
		deleted, err := s.st.Delete(ctx, userID, top.memory.ID)
		if err != nil {
			return ForgetResultDTO{}, errs.ErrInternal.WithDetail("删除记忆失败: " + err.Error())
		}
		if !deleted {
			return ForgetResultDTO{
				Status:     ForgetStatusNotFound,
				Deleted:    nil,
				Candidates: []MemoryDTO{},
			}, nil
		}
		dto := toDTO(top.memory)
		return ForgetResultDTO{
			Status:     ForgetStatusDeleted,
			Deleted:    &dto,
			Candidates: []MemoryDTO{},
		}, nil
	}

	out := make([]MemoryDTO, 0, len(eligible))
	for _, c := range eligible {
		out = append(out, toDTO(c.memory))
	}
	return ForgetResultDTO{
		Status:     ForgetStatusAmbiguous,
		Deleted:    nil,
		Candidates: out,
	}, nil
}

// findForgetCandidates 在指定池中寻找与 query 相近的生效记忆：
// 优先复用召回链路（向量近邻 + 可选重排序）；当未配置向量渠道或该池暂无
// 带向量的记忆时，降级为归一化文本匹配，保证手动刚存的记忆也能被忘掉。
func (s *Service) findForgetCandidates(ctx context.Context, userID string, poolAgentID *string, query string) ([]recallCandidate, error) {
	if s.models != nil {
		embedder, embedModel, err := s.models.EmbedderFor(ctx, userID)
		if err != nil {
			if errs.From(err).HTTP != http.StatusNotFound {
				return nil, err
			}
		} else if embedder != nil {
			vecs, _, verr := embedder.Embed(ctx, embedModel, []string{query})
			if verr != nil {
				return nil, verr
			}
			if len(vecs) > 0 && len(vecs[0]) > 0 {
				near, nerr := s.st.Nearest(ctx, userID, poolAgentID, vecs[0], forgetVectorTopK)
				if nerr != nil {
					return nil, errs.ErrInternal.WithDetail("查询相近记忆失败: " + nerr.Error())
				}
				if len(near) > 0 {
					cands := make([]recallCandidate, 0, len(near))
					for _, n := range near {
						cands = append(cands, recallCandidate{
							memory:    n.Memory,
							relevance: n.Similarity,
							pinned:    n.Pinned,
						})
					}
					if reranker, rerankModel, rerr := s.models.RerankerFor(ctx, userID); rerr == nil && reranker != nil {
						if err := s.applyRerank(ctx, reranker, rerankModel, query, cands); err != nil {
							s.logger.Debug().Msg("遗忘检索重排序失败，相关度退回向量相似度")
						}
					}
					return cands, nil
				}
			}
		}
	}

	// 降级路径：未配置向量渠道或目标池内尚无带向量的记忆，用文本匹配打分
	rows, err := s.st.ListActive(ctx, userID, agentPool(poolAgentID), 200)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("读取记忆列表失败: " + err.Error())
	}
	return textMatchCandidates(query, rows), nil
}

// textMatchCandidates 在无向量可用时计算 query 与记忆正文的文本相关度（0 到 1）。
func textMatchCandidates(query string, rows []Memory) []recallCandidate {
	nq := NormalizeForHash(query)
	if nq == "" {
		return nil
	}
	qRunes := []rune(nq)
	qBigrams := runeBigrams(qRunes)
	out := make([]recallCandidate, 0, len(rows))
	for _, m := range rows {
		nm := NormalizeForHash(m.Content)
		if nm == "" {
			continue
		}
		var rel float64
		switch {
		case nm == nq:
			rel = 1.0
		case strings.Contains(nm, nq) || strings.Contains(nq, nm):
			mLen := utf8.RuneCountInString(nm)
			qLen := len(qRunes)
			shorter, longer := qLen, mLen
			if shorter > longer {
				shorter, longer = longer, shorter
			}
			rel = 0.65 + 0.30*(float64(shorter)/float64(longer))
		default:
			mBigrams := runeBigrams([]rune(nm))
			rel = diceSimilarity(qBigrams, mBigrams)
		}
		if rel > 0 {
			out = append(out, recallCandidate{memory: m, relevance: rel, pinned: m.Pinned})
		}
	}
	return out
}

// runeBigrams 把字符切片切分成相邻双字集合（供无向量时的中文/英文文本匹配）。
func runeBigrams(r []rune) map[string]int {
	if len(r) < 2 {
		return nil
	}
	m := make(map[string]int, len(r)-1)
	for i := 0; i < len(r)-1; i++ {
		m[string(r[i:i+2])]++
	}
	return m
}

// diceSimilarity 计算两个多重集的 Dice 系数。
func diceSimilarity(a, b map[string]int) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter, totalA, totalB := 0, 0, 0
	for k, va := range a {
		totalA += va
		if vb, ok := b[k]; ok {
			if va < vb {
				inter += va
			} else {
				inter += vb
			}
		}
	}
	for _, vb := range b {
		totalB += vb
	}
	return float64(2*inter) / float64(totalA+totalB)
}
