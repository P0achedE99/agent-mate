package agentkit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// WebSearchItem 是一次网页搜索的单条结果，由注入的搜索函数返回。
type WebSearchItem struct {
	Title       string
	URL         string
	Snippet     string
	Summary     string
	Score       float64
	SiteName    string
	PublishedAt *time.Time // 可空
}

type webSearchFunc func(ctx context.Context, query string, count int) ([]WebSearchItem, error)

type webSearchTool struct {
	fn webSearchFunc
}

// NewWebSearchTool 用注入的搜索函数构造 web_search 工具。
// 搜索依赖外部服务，运行时自己不发起网络请求。
func NewWebSearchTool(fn func(ctx context.Context, query string, count int) ([]WebSearchItem, error)) Tool {
	return &webSearchTool{fn: fn}
}

func (t *webSearchTool) Name() string { return "web_search" }

func (t *webSearchTool) Description() string {
	return "联网搜索。当问题涉及最新信息、时事动态、需要查证的网络资料时使用。" +
		"参数 query 是搜索关键词；count 是返回条数（1 到 10，默认 5）。"
}

func (t *webSearchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"搜索关键词"},"count":{"type":"integer","description":"返回条数，1 到 10，默认 5"}},"required":["query"]}`)
}

func (t *webSearchTool) Sensitive() bool { return false }

func (t *webSearchTool) Execute(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var a struct {
		Query string `json:"query"`
		Count *int   `json:"count"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败：query 是必填字符串，count 是可选整数")
	}
	query := strings.TrimSpace(a.Query)
	if query == "" {
		return ToolResult{}, fmt.Errorf("缺少搜索关键词 query")
	}
	count := 5
	if a.Count != nil {
		if *a.Count < 1 || *a.Count > 10 {
			return ToolResult{}, fmt.Errorf("count 需在 1 到 10 之间")
		}
		count = *a.Count
	}
	items, err := t.fn(ctx, query, count)
	if err != nil {
		return ToolResult{}, err
	}
	if len(items) == 0 {
		return ToolResult{
			Content: fmt.Sprintf("没有找到与「%s」相关的结果。", query),
			Summary: "搜索无结果",
		}, nil
	}
	var b strings.Builder
	var citations []Citation
	for i, it := range items {
		fmt.Fprintf(&b, "%d. %s\n", i+1, it.Title)
		if it.URL != "" {
			fmt.Fprintf(&b, "   链接：%s\n", it.URL)
		}
		snippet := firstNonEmpty(it.Snippet, it.Summary)
		if snippet != "" {
			fmt.Fprintf(&b, "   摘要：%s\n", snippet)
		}
		title := firstNonEmpty(it.Title, it.SiteName, it.URL)
		c := Citation{Title: title}
		if it.URL != "" {
			u := it.URL
			c.URL = &u
		}
		if snippet != "" {
			s := snippet
			c.Snippet = &s
		}
		citations = append(citations, c)
	}
	return ToolResult{
		Content:   strings.TrimRight(b.String(), "\n"),
		Summary:   fmt.Sprintf("搜索「%s」返回 %d 条结果", query, len(items)),
		Citations: citations,
	}, nil
}

const maxFetchRunes = 20000

type fetchFunc func(ctx context.Context, url string) (title, content string, err error)

type fetchTool struct {
	fn fetchFunc
}

// NewFetchTool 用注入的抓取函数构造 fetch_url 工具。
// 抓取依赖外部服务，运行时自己不发起网络请求。
func NewFetchTool(fn func(ctx context.Context, url string) (title, content string, err error)) Tool {
	return &fetchTool{fn: fn}
}

func (t *fetchTool) Name() string { return "fetch_url" }

func (t *fetchTool) Description() string {
	return "抓取网页正文。当需要阅读某个具体网页的完整内容（例如搜索结果里的链接）时使用。参数 url 是网页地址。"
}

func (t *fetchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"url":{"type":"string","description":"要抓取的网页地址"}},"required":["url"]}`)
}

func (t *fetchTool) Sensitive() bool { return false }

func (t *fetchTool) Execute(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var a struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败：url 是必填字符串")
	}
	u := strings.TrimSpace(a.URL)
	if u == "" {
		return ToolResult{}, fmt.Errorf("缺少网页地址 url")
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return ToolResult{}, fmt.Errorf("url 必须是 http:// 或 https:// 开头的地址")
	}
	title, content, err := t.fn(ctx, u)
	if err != nil {
		return ToolResult{}, err
	}
	body := content
	total := utf8.RuneCountInString(content)
	var note string
	if total > maxFetchRunes {
		// 回填给模型的正文有长度上限，超长部分截掉并注明，避免撑爆上下文
		body = string([]rune(content)[:maxFetchRunes])
		note = fmt.Sprintf("\n\n[内容过长已截断：以下保留前 %d 字符，原文共 %d 字符]", maxFetchRunes, total)
	}
	var b strings.Builder
	if title != "" {
		b.WriteString("标题：" + title + "\n\n")
	}
	b.WriteString(body)
	b.WriteString(note)
	c := Citation{Title: firstNonEmpty(title, u)}
	c.URL = &u
	summary := fmt.Sprintf("已抓取网页（%d 字符）", total)
	if title != "" {
		summary = "已抓取网页「" + title + "」"
	}
	return ToolResult{
		Content:   b.String(),
		Summary:   summary,
		Citations: []Citation{c},
	}, nil
}
