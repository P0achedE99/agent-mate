package deepseek

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder 收集用量记录供断言，并发安全。
type recorder struct {
	mu   sync.Mutex
	recs []UsageRecord
}

func (r *recorder) OnUsage(_ context.Context, rec UsageRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
}

func (r *recorder) all() []UsageRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]UsageRecord(nil), r.recs...)
}

// readBody 读取并关闭请求体，返回字符串便于断言契约。
func readBody(t *testing.T, r io.Reader) string {
	t.Helper()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("读取请求体失败: %v", err)
	}
	return string(data)
}

func TestSearchContract(t *testing.T) {
	var (
		gotPath string
		gotAuth string
		gotBody string
	)
	respJSON := `{
		"request_id": "req-1",
		"results": [
			{
				"rerank_score": 2.3,
				"title": "第一条",
				"url": "https://a.example.com/1",
				"snippet": "短摘要",
				"summary": "长摘要",
				"content": "正文",
				"site_name": "示例站",
				"site_icon": "https://a.example.com/favicon.ico",
				"date": "2026-01-02T03:04:05Z",
				"authority": 3
			},
			{
				"rerank_score": 0.8,
				"title": "第二条",
				"url": "https://b.example.com/2",
				"snippet": "无日期无权威度",
				"date": null
			}
		]
	}`
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody = readBody(t, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(respJSON))
	}))
	defer h.Close()

	rec := &recorder{}
	c := newTestClient(h)
	c.observer = rec

	resp, err := c.Search(context.Background(), SearchRequest{
		Query:       "site:example.com Go 语言 after:2025-01-01",
		Count:       2,
		OriQuestion: "Go 泛型怎么用",
		NeedContent: true,
	})
	if err != nil {
		t.Fatalf("搜索应成功: %v", err)
	}
	if gotPath != "/v1/tools/search" {
		t.Fatalf("路径 = %s", gotPath)
	}
	if gotAuth != "Bearer unit-test-secret" {
		t.Fatalf("鉴权头 = %s", gotAuth)
	}
	// 请求体契约：query/count/ori_question/need_content 均透传
	for _, want := range []string{`"query":"site:example.com Go 语言 after:2025-01-01"`, `"count":2`, `"ori_question":"Go 泛型怎么用"`, `"need_content":true`} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("请求体缺少 %s: %s", want, gotBody)
		}
	}
	// 结果映射
	if resp.RequestID != "req-1" {
		t.Fatalf("request_id = %s", resp.RequestID)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("结果数 = %d", len(resp.Results))
	}
	first := resp.Results[0]
	if first.RerankScore != 2.3 || first.Authority != 3 || first.SiteName != "示例站" || first.Content != "正文" {
		t.Fatalf("第一条映射错误: %+v", first)
	}
	if first.Date == nil || first.Date.Year() != 2026 {
		t.Fatalf("日期解析失败: %v", first.Date)
	}
	second := resp.Results[1]
	if second.Authority != -1 || second.Date != nil {
		t.Fatalf("缺省字段应按未知处理: %+v", second)
	}
	// 用量：按次数
	recs := rec.all()
	if len(recs) != 1 || recs[0].BusinessType != BizSearch || recs[0].Quantity != 1 || recs[0].Unit != UnitCalls {
		t.Fatalf("用量上报错误: %+v", recs)
	}
}

func TestSearchDefaultCountOmitted(t *testing.T) {
	var gotBody string
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody = readBody(t, r.Body)
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	resp, err := c.Search(context.Background(), SearchRequest{Query: "hello"})
	if err != nil {
		t.Fatalf("搜索应成功: %v", err)
	}
	if strings.Contains(gotBody, `"count"`) {
		t.Fatalf("count 为 0 时应省略交给上游默认: %s", gotBody)
	}
	if resp.Results == nil || len(resp.Results) != 0 {
		t.Fatalf("空结果应为非 nil 空切片: %#v", resp.Results)
	}
}

func TestSearchInvalidParamsNoServerCall(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("参数不合法不应发出请求")
	}))
	defer h.Close()

	c := newTestClient(h)
	for _, req := range []SearchRequest{
		{Query: ""},
		{Query: strings.Repeat("汉", 129)}, // 129 个字符超上限
		{Query: "ok", Count: 51},
		{Query: "ok", Count: -1},
	} {
		_, err := c.Search(context.Background(), req)
		if categoryOf(err) != CategoryInvalidParams {
			t.Fatalf("query=%q count=%d 应归类参数不合法: %v", req.Query, req.Count, err)
		}
	}
}

func TestSearchErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		cat    Category
	}{
		{"400参数", http.StatusBadRequest, `{"error":{"message":"bad"}}`, CategoryInvalidParams},
		{"400审核", http.StatusBadRequest, `{"error":{"code":"content_filter"}}`, CategoryModerated},
		{"401鉴权", http.StatusUnauthorized, ``, CategoryAuth},
		{"402余额", http.StatusPaymentRequired, ``, CategoryNoBalance},
		{"429限流", http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`, CategoryRateLimited},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer h.Close()
			c := newTestClient(h)
			c.maxRetries = 0 // 只验证分类，不触发重试
			_, err := c.Search(context.Background(), SearchRequest{Query: "hello"})
			if categoryOf(err) != tc.cat {
				t.Fatalf("应归类 %v: %v", tc.cat, err)
			}
		})
	}
}

func TestSearchRetryOn503(t *testing.T) {
	var calls int
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	if _, err := c.Search(context.Background(), SearchRequest{Query: "hello"}); err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	if calls != 3 {
		t.Fatalf("请求次数 = %d, 期望 3", calls)
	}
}

func TestSearchCtxTimeout(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer h.Close()

	c := newTestClient(h)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.Search(ctx, SearchRequest{Query: "hello"})
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("超时应归类 timeout: %v", err)
	}
}

func TestFetchContract(t *testing.T) {
	var (
		gotPath string
		gotBody string
	)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody = readBody(t, r.Body)
		_, _ = w.Write([]byte(`{"request_id":"req-f","title":"页面标题","content":"# 正文\nMarkdown 内容"}`))
	}))
	defer h.Close()

	rec := &recorder{}
	c := newTestClient(h)
	c.observer = rec

	resp, err := c.Fetch(context.Background(), FetchRequest{URL: "https://example.com/page?a=1"})
	if err != nil {
		t.Fatalf("抓取应成功: %v", err)
	}
	if gotPath != "/v1/tools/fetch" {
		t.Fatalf("路径 = %s", gotPath)
	}
	var q fetchQuery
	if err := json.Unmarshal([]byte(gotBody), &q); err != nil {
		t.Fatalf("请求体应为 JSON: %s", gotBody)
	}
	if q.URL != "https://example.com/page?a=1" {
		t.Fatalf("url 未按契约透传: %s", q.URL)
	}
	if resp.Title != "页面标题" || resp.Content != "# 正文\nMarkdown 内容" || resp.RequestID != "req-f" {
		t.Fatalf("结果映射错误: %+v", resp)
	}
	recs := rec.all()
	if len(recs) != 1 || recs[0].BusinessType != BizFetch || recs[0].Unit != UnitCalls {
		t.Fatalf("用量上报错误: %+v", recs)
	}
}

func TestFetchInvalidURL(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("URL 不合法不应发出请求")
	}))
	defer h.Close()

	c := newTestClient(h)
	for _, raw := range []string{
		"",
		"ftp://example.com/x",
		"http://user:pass@example.com/x",
		"not a url",
		"https://example.com/" + strings.Repeat("a", 8192),
	} {
		_, err := c.Fetch(context.Background(), FetchRequest{URL: raw})
		if categoryOf(err) != CategoryInvalidParams {
			t.Fatalf("%q 应归类参数不合法: %v", raw, err)
		}
	}
}

func TestFetchServerError(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer h.Close()

	c := newTestClient(h)
	c.maxRetries = 0
	_, err := c.Fetch(context.Background(), FetchRequest{URL: "https://example.com"})
	if categoryOf(err) != CategoryUpstream {
		t.Fatalf("应归类上游故障: %v", err)
	}
}
