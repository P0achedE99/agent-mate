package search

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
)

// Searcher 是来源模块向本模块声明的搜索能力（窄接口）：各业务模块在
// registry 里适配成本接口后注入 Service。归属过滤（只搜当前用户可访问的
// 资源）由来源模块自己完成，本模块不做二次校验。
type Searcher interface {
	// Type 返回本搜索器覆盖的资源类型（model.go 的 Type* 常量）。
	Type() string
	// Search 按关键词搜当前用户的该类资源，最多返回 limit 条。q 已由本模块
	// 去首尾空白并校验 1–200 字；实现方应尊重 ctx（超时由本模块统一控制）。
	Search(ctx context.Context, userID, q string, limit int) ([]Hit, error)
}

// Service 是全局搜索的业务逻辑：并发调用各搜索器、单类失败不影响其它类、
// 聚合成按 updated_at 降序的混合扁平列表。
type Service struct {
	searchers []Searcher
	log       zerolog.Logger
	timeout   time.Duration // 单搜索器超时（NewService 取 searchTimeout，测试可调小）
}

// NewService 构造服务。searchers 的顺序不影响结果（最终按 updated_at 排序）；
// 某个类型没有对应搜索器（如会话）时该类型自然返回空，不报错。
func NewService(searchers []Searcher, logger zerolog.Logger) *Service {
	return &Service{
		searchers: append([]Searcher(nil), searchers...),
		log:       logger.With().Str("module", "search").Logger(),
		timeout:   searchTimeout,
	}
}

// Search 全局搜索：q 去首尾空白后须为 1–200 字；types 为空搜全部类型，
// 否则只搜指定类型（含 conversation 这类暂无搜索器的合法值，按空结果处理）；
// limit 是每一类的条数上限。参数不合法返回 422/14201。
func (s *Service) Search(ctx context.Context, userID, q string, types []string, limit int) (*Result, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, ErrInvalidParams.WithUserMsg("搜索关键词不能为空白")
	}
	if utf8.RuneCountInString(q) > maxQueryRunes {
		return nil, ErrInvalidParams.WithUserMsg("搜索关键词不能超过 200 个字")
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		return nil, ErrInvalidParams.WithUserMsg("limit 不能超过 50")
	}
	for _, t := range types {
		if !validType(t) {
			return nil, ErrInvalidParams.WithUserMsg("types 含不支持的资源类型：" + t)
		}
	}

	selected := s.selectSearchers(types)
	items := s.runSearchers(ctx, userID, q, limit, selected)
	sortItems(items)
	return &Result{Query: q, Results: items}, nil
}

// selectSearchers 按 types 过滤要调用的搜索器；types 为空（或去重后为空）
// 取全部。conversation 这类暂无搜索器的类型在这里自然落空。
func (s *Service) selectSearchers(types []string) []Searcher {
	if len(types) == 0 {
		return s.searchers
	}
	want := make(map[string]struct{}, len(types))
	for _, t := range types {
		want[t] = struct{}{}
	}
	out := make([]Searcher, 0, len(s.searchers))
	for _, se := range s.searchers {
		if _, ok := want[se.Type()]; ok {
			out = append(out, se)
		}
	}
	return out
}

// runSearchers 并发调用各搜索器，返回聚合成 Item 的全部命中。单个搜索器
// 失败或超时只记 Warn 不影响其它类（部分结果好过没有结果）；3 秒超时是
// 单类的兜底，慢来源拖垮整个搜索框是不可接受的。
func (s *Service) runSearchers(ctx context.Context, userID, q string, limit int, selected []Searcher) []Item {
	results := make([][]Hit, len(selected))
	var wg sync.WaitGroup
	for i, se := range selected {
		wg.Add(1)
		go func(i int, se Searcher) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, s.timeout)
			defer cancel()
			hits, err := se.Search(cctx, userID, q, limit)
			if err != nil {
				// 超时与业务错误同一处理：该类缺失，其余类照常返回
				s.log.Warn().Err(err).Str("type", se.Type()).
					Msg("全局搜索单一类型失败，跳过该类型继续返回其余结果")
				return
			}
			results[i] = hits
		}(i, se)
	}
	wg.Wait()

	out := make([]Item, 0, len(selected)*limit)
	for i, hits := range results {
		for _, h := range hits {
			out = append(out, toItem(selected[i].Type(), h))
		}
	}
	return out
}

// toItem 把统一命中换算成契约形状：内部空串换算成 null。
func toItem(typ string, h Hit) Item {
	out := Item{
		Type:      typ,
		ID:        h.ID,
		Title:     h.Title,
		UpdatedAt: h.UpdatedAt,
	}
	if h.Snippet != "" {
		snippet := h.Snippet
		out.Snippet = &snippet
	}
	if h.KnowledgeBaseID != "" {
		kbID := h.KnowledgeBaseID
		out.KnowledgeBaseID = &kbID
	}
	if h.MessageID != "" {
		msgID := h.MessageID
		out.MessageID = &msgID
	}
	if !h.CreatedAt.IsZero() {
		createdAt := h.CreatedAt
		out.CreatedAt = &createdAt
	}
	return out
}

// sortItems 混合扁平列表按 updated_at 降序；同刻按类型名与 ID 稳定排序，
// 保证同样数据两次请求顺序一致（分页与客户端快照对比都依赖稳定顺序）。
func sortItems(items []Item) {
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		if items[i].Type != items[j].Type {
			return items[i].Type < items[j].Type
		}
		return items[i].ID < items[j].ID
	})
}
