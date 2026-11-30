package deepseek

import (
	"context"
)

// FetchRequest 网页抓取入参。URL 必填：不超过 8192 字符、带主机名的
// http/https 地址、不能带用户名密码。
type FetchRequest struct {
	URL string
}

// FetchResult 网页抓取结果，Content 是页面的 Markdown 正文。
type FetchResult struct {
	RequestID string
	Title     string
	Content   string
}

// fetchWire 是上游响应的传输形态。
type fetchWire struct {
	RequestID string `json:"request_id"`
	Title     string `json:"title"`
	Content   string `json:"content"`
}

// fetchQuery 是发往上游的请求体。
type fetchQuery struct {
	URL string `json:"url"`
}

// Fetch 抓取网页正文。接口每账号限 25 次每秒，客户端已在本地按此限流。
func (c *Client) Fetch(ctx context.Context, req FetchRequest) (*FetchResult, error) {
	if err := c.validateFetchURL(req.URL); err != nil {
		return nil, err
	}
	if err := c.limits.fetch.Wait(ctx); err != nil {
		return nil, classifyCtx(c.set, err)
	}
	var wire fetchWire
	if err := c.postJSON(ctx, "/v1/tools/fetch", fetchQuery{URL: req.URL}, &wire); err != nil {
		return nil, err
	}
	c.report(ctx, UsageRecord{
		BusinessType: BizFetch,
		Quantity:     1,
		Unit:         UnitCalls,
		RequestID:    wire.RequestID,
	})
	return &FetchResult{
		RequestID: wire.RequestID,
		Title:     wire.Title,
		Content:   wire.Content,
	}, nil
}
