package deepseek

import (
	"context"
	"time"
)

// SearchRequest 联网搜索入参。Query 必填（1 到 128 个字符），支持 site:、
// -site:、after:、before:、lang: 语法，客户端原样透传不做解析；
// Count 取 1 到 50，0 表示用上游默认值 10。
type SearchRequest struct {
	Query        string
	Count        int
	OriQuestion  string // 可选，帮助理解意图的原始问题
	Localization string // 可选，用于本地化结果的 IP
	NeedContent  bool   // 可选，是否返回网页正文；上游默认 false
}

// SearchResult 单条搜索结果。RerankScore 0 到 3，不低于 1.5 视为优质结果；
// Authority 0 到 4，-1 表示未知来源权威度；Date 是 RFC 3339 时间，上游为 null 时是 nil。
type SearchResult struct {
	RerankScore float64
	Title       string
	URL         string
	Snippet     string
	Summary     string
	Content     string // 仅 NeedContent 为 true 时有值
	SiteName    string
	SiteIcon    string
	Date        *time.Time
	Authority   int
}

// SearchResponse 搜索响应。上游无结果时 Results 是非 nil 的空切片。
type SearchResponse struct {
	RequestID string
	Results   []SearchResult
}

// searchQuery 是发往上游的请求体；可空字段 omitempty 省略，让上游取默认值。
type searchQuery struct {
	Query        string `json:"query"`
	Count        int    `json:"count,omitempty"`
	OriQuestion  string `json:"ori_question,omitempty"`
	Localization string `json:"localization,omitempty"`
	NeedContent  bool   `json:"need_content,omitempty"`
}

// searchWire / searchResultWire 是上游响应的传输形态，字段可空；
// Date 个别记录可能异常，解析失败按未知处理，不让单条脏数据毁掉整个响应。
type searchWire struct {
	RequestID string             `json:"request_id"`
	Results   []searchResultWire `json:"results"`
}

type searchResultWire struct {
	RerankScore *float64 `json:"rerank_score"`
	Title       string   `json:"title"`
	URL         string   `json:"url"`
	Snippet     string   `json:"snippet"`
	Summary     string   `json:"summary"`
	Content     string   `json:"content"`
	SiteName    string   `json:"site_name"`
	SiteIcon    string   `json:"site_icon"`
	Date        *string  `json:"date"`
	Authority   *int     `json:"authority"`
}

// Search 执行联网搜索。上游不支持图片搜索；接口每账号限 100 次每秒，
// 客户端已在本地按此限流。
func (c *Client) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	if err := c.validateStringLen("query", req.Query, 1, 128); err != nil {
		return nil, err
	}
	if req.Count < 0 || req.Count > 50 {
		return nil, c.set.invalidParams.WithDetail("count 须在 1 到 50 之间")
	}
	if err := c.limits.search.Wait(ctx); err != nil {
		return nil, classifyCtx(c.set, err)
	}
	var wire searchWire
	if err := c.postJSON(ctx, "/v1/tools/search", searchQuery{
		Query:        req.Query,
		Count:        req.Count,
		OriQuestion:  req.OriQuestion,
		Localization: req.Localization,
		NeedContent:  req.NeedContent,
	}, &wire); err != nil {
		return nil, err
	}
	resp := &SearchResponse{
		RequestID: wire.RequestID,
		Results:   make([]SearchResult, 0, len(wire.Results)),
	}
	for _, w := range wire.Results {
		item := SearchResult{
			RerankScore: derefFloat(w.RerankScore),
			Title:       w.Title,
			URL:         w.URL,
			Snippet:     w.Snippet,
			Summary:     w.Summary,
			Content:     w.Content,
			SiteName:    w.SiteName,
			SiteIcon:    w.SiteIcon,
			Authority:   -1, // 上游缺省该字段时按「未知」处理，不误报成权威度 0
		}
		if w.Authority != nil {
			item.Authority = *w.Authority
		}
		if w.Date != nil {
			if t, err := time.Parse(time.RFC3339, *w.Date); err == nil {
				item.Date = &t
			}
		}
		resp.Results = append(resp.Results, item)
	}
	c.report(ctx, UsageRecord{
		BusinessType: BizSearch,
		Quantity:     1,
		Unit:         UnitCalls,
		RequestID:    resp.RequestID,
	})
	return resp, nil
}

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}
