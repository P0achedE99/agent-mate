package usagequery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

func init() {
	// httptest 假上游是环回地址，真实公网校验必拒；单测统一放行
	netguard.DisableForTests()
}

// newFakeRelay 起一个假中转站，返回服务与根地址（httptest 的 URL 无路径）。
func newFakeRelay(t *testing.T, handler http.HandlerFunc) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, srv.URL
}

// testClient 构造客户端；srv 为 nil 时用默认实现（TestMain 已放行环回地址）。
func testClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	if srv == nil {
		return NewClient(Options{})
	}
	return NewClient(Options{HTTPClient: srv.Client()})
}

// TestStatusOK 正常探测：取 quota_per_unit、币种与汇率（price 优先）。
func TestStatusOK(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			t.Errorf("应请求 /api/status，得到 %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"success":true,"message":"","data":{"quota_per_unit":500000,` +
			`"quota_display_type":"CNY","display_in_currency":true,"price":1,"usd_exchange_rate":7.3}}`))
	})
	c := testClient(t, nil)
	st, err := c.Status(context.Background(), root+"/v1")
	if err != nil {
		t.Fatalf("探测失败: %v", err)
	}
	if !st.Supported {
		t.Fatal("应判定为支持")
	}
	if st.QuotaPerUnit != "500000" || st.Currency != "CNY" {
		t.Fatalf("探测结果不对：%+v", st)
	}
	if st.Rate != "1" {
		t.Fatalf("汇率应取 price=1，得到 %q", st.Rate)
	}
}

// TestStatusRateFallbacks 汇率的三种取值：没有 price 时取 usd_exchange_rate，
// 两个都没有按 1；price 为 0 或负数视为没给。
func TestStatusRateFallbacks(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{"只给 usd_exchange_rate", `{"quota_per_unit":500000,"usd_exchange_rate":7.25}`, "7.25"},
		{"两个都没有", `{"quota_per_unit":500000}`, "1"},
		{"price 为 0 时取 usd", `{"quota_per_unit":500000,"price":0,"usd_exchange_rate":7.3}`, "7.3"},
		{"price 为负时取 usd", `{"quota_per_unit":500000,"price":-1,"usd_exchange_rate":7.3}`, "7.3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"success":true,"data":` + tc.data + `}`))
			})
			c := testClient(t, nil)
			st, err := c.Status(context.Background(), root)
			if err != nil {
				t.Fatalf("探测失败: %v", err)
			}
			if st.Rate != tc.want {
				t.Fatalf("汇率应为 %s，得到 %s", tc.want, st.Rate)
			}
		})
	}
}

// TestStatusUnsupported 不支持的渠道：404、缺 quota_per_unit、值不大于 0。
func TestStatusUnsupported(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"404", http.StatusNotFound, "404 page not found"},
		{"缺 quota_per_unit", http.StatusOK, `{"success":true,"data":{"version":"v1"}}`},
		{"quota_per_unit 为 0", http.StatusOK, `{"success":true,"data":{"quota_per_unit":0}}`},
		{"data 缺失", http.StatusOK, `{"success":true,"message":"ok"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			c := testClient(t, nil)
			_, err := c.Status(context.Background(), root)
			if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("应 ErrUnsupported，得到 %v", err)
			}
		})
	}
}

// TestLogsNormal 正常拉日志：请求带 Bearer 头与 start_timestamp，字段规整正确。
func TestLogsNormal(t *testing.T) {
	var gotAuth, gotQuery string
	_, root := newFakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"success":true,"message":"","data":[` +
			`{"id":1,"created_at":1795827285,"type":2,"token_name":"生图","model_name":"gpt-image-2.6-exact",` +
			`"quota":22500,"prompt_tokens":98,"completion_tokens":1584,"use_time":28,` +
			`"group":"特价生图分组-4.5分/张","request_id":"task_x","other":"{\"billing_mode\":\"fixed_price\"}"}]}`))
	})
	c := testClient(t, nil)
	logs, err := c.Logs(context.Background(), root, "sk-unit-test-secret", 1795827000)
	if err != nil {
		t.Fatalf("拉日志失败: %v", err)
	}
	if gotAuth != "Bearer sk-unit-test-secret" {
		t.Fatalf("鉴权头不对：%q", gotAuth)
	}
	if !strings.Contains(gotQuery, "start_timestamp=1795827000") {
		t.Fatalf("start_timestamp 应进查询串：%q", gotQuery)
	}
	if len(logs) != 1 {
		t.Fatalf("应 1 条日志，得到 %d", len(logs))
	}
	l := logs[0]
	if l.ID != "1" || l.CreatedAt != 1795827285 || l.ModelName != "gpt-image-2.6-exact" {
		t.Fatalf("日志字段不对：%+v", l)
	}
	if l.Quota != "22500" || l.PromptTokens != 98 || l.CompletionTokens != 1584 {
		t.Fatalf("计费字段不对：%+v", l)
	}
	if l.Group != "特价生图分组-4.5分/张" || l.Other == "" {
		t.Fatalf("明细字段不对：%+v", l)
	}
}

// TestLogsAuthDenied 鉴权失败：哨兵 ErrAuth，错误文本不含密钥。
func TestLogsAuthDenied(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"message":"无权进行此操作"}`))
	})
	c := testClient(t, nil)
	key := "sk-very-secret-value-12345"
	_, err := c.Logs(context.Background(), root, key, 1)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("应 ErrAuth，得到 %v", err)
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("错误文本泄漏了密钥：%q", err.Error())
	}
}

// TestLogsRateLimited 限流走独立哨兵。
func TestLogsRateLimited(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	c := testClient(t, nil)
	_, err := c.Logs(context.Background(), root, "k", 1)
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("应 ErrRateLimited，得到 %v", err)
	}
}

// TestLogsUnsupported 404 按不支持处理（有的网关对未知路径统一 404）。
func TestLogsUnsupported(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	c := testClient(t, nil)
	_, err := c.Logs(context.Background(), root, "k", 1)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("应 ErrUnsupported，得到 %v", err)
	}
}

// TestLogsMalformed 畸形数据：坏 JSON、data 不是数组、单条缺 id/created_at。
func TestLogsMalformed(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"坏 JSON", `{"success":true,"data":[`},
		{"data 是对象", `{"success":true,"data":{"id":1}}`},
		{"缺 id", `{"success":true,"data":[{"created_at":1}]}`},
		{"缺 created_at", `{"success":true,"data":[{"id":1}]}`},
		{"created_at 不是数字", `{"success":true,"data":[{"id":1,"created_at":"yesterday"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			c := testClient(t, nil)
			_, err := c.Logs(context.Background(), root, "k", 1)
			if !errors.Is(err, ErrBadData) {
				t.Fatalf("应 ErrBadData，得到 %v", err)
			}
		})
	}
}

// TestStatusMalformed 状态接口的坏 JSON。
func TestStatusMalformed(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{not-json`))
	})
	c := testClient(t, nil)
	_, err := c.Status(context.Background(), root)
	if !errors.Is(err, ErrBadData) {
		t.Fatalf("应 ErrBadData，得到 %v", err)
	}
}

// TestOversizedResponse 超大响应被拒（上限读满后按数据不合法处理）。
func TestOversizedResponse(t *testing.T) {
	srv, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 64<<10)) // 64 KiB，超过测试用的 1 KiB 上限
	})
	c := NewClient(Options{HTTPClient: srv.Client(), MaxResponseBytes: 1024})
	_, err := c.Status(context.Background(), root)
	if !errors.Is(err, ErrBadData) {
		t.Fatalf("应 ErrBadData，得到 %v", err)
	}
}

// TestSlowUpstreamTimeout 上游不响应时按请求超时失败，不无限等待。
func TestSlowUpstreamTimeout(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"success":true,"data":{"quota_per_unit":1}}`))
	})
	c := NewClient(Options{HTTPClient: &http.Client{Timeout: 50 * time.Millisecond}})
	_, err := c.Status(context.Background(), root)
	if err == nil {
		t.Fatal("应超时失败")
	}
}

// TestRootURL 根地址推导：剥结尾的 /v数字 段与尾部斜杠，深层路径不动。
func TestRootURL(t *testing.T) {
	cases := map[string]string{
		"https://api.foo.com/v1":        "https://api.foo.com",
		"https://api.foo.com/v4/":       "https://api.foo.com",
		"https://api.foo.com":           "https://api.foo.com",
		"https://api.foo.com/openai/v1": "https://api.foo.com/openai",
		"https://api.foo.com/v1/chat":   "https://api.foo.com/v1/chat",
		"https://api.foo.com/version":   "https://api.foo.com/version",
		"https://api.foo.com/V1":        "https://api.foo.com",
	}
	for in, want := range cases {
		if got := RootURL(in); got != want {
			t.Errorf("RootURL(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// TestCostOf 金额换算：三种汇率来源 + 免费分组 + 四舍五入到 6 位。
func TestCostOf(t *testing.T) {
	cases := []struct {
		name  string
		quota string
		unit  string
		rate  string
		want  string
	}{
		{"生图（编排者实测）", "22500", "500000", "1", "0.045000"},
		{"gemini 生图", "30000", "500000", "1", "0.060000"},
		{"gpt-image-2", "85000", "500000", "1", "0.170000"},
		{"Seedance 一段", "1500000", "500000", "1", "3.000000"},
		{"免费分组", "0", "500000", "1", "0.000000"},
		{"美元汇率", "500000", "500000", "7.25", "7.250000"},
		{"小数 quota", "12.5", "500000", "2", "0.000050"},
		{"四舍五入进位", "1", "2000000", "1", "0.000001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CostOf(tc.quota, tc.unit, tc.rate)
			if err != nil {
				t.Fatalf("换算失败: %v", err)
			}
			if got != tc.want {
				t.Fatalf("应为 %s，得到 %s", tc.want, got)
			}
		})
	}
}

// TestCostOfBadInput 换算入参把关：分母为 0、非法数字。
func TestCostOfBadInput(t *testing.T) {
	if _, err := CostOf("1", "0", "1"); !errors.Is(err, ErrBadData) {
		t.Fatalf("分母为 0 应 ErrBadData，得到 %v", err)
	}
	if _, err := CostOf("abc", "1", "1"); !errors.Is(err, ErrBadData) {
		t.Fatalf("非法 quota 应 ErrBadData，得到 %v", err)
	}
	if _, err := CostOf("1", "abc", "1"); !errors.Is(err, ErrBadData) {
		t.Fatalf("非法分母应 ErrBadData，得到 %v", err)
	}
}

// TestDefaultClientOverallTimeout 默认客户端必须有整体超时：旧实现只把
// Timeout 放进拨号与 TLS 握手，「连上但不回」的地址能把整轮拖住（实证：
// Timeout=200ms 时挂起 1.5 秒仍成功）。
func TestDefaultClientOverallTimeout(t *testing.T) {
	c := NewClient(Options{})
	if c.http.Timeout != defaultTimeout {
		t.Fatalf("默认客户端应设整体 Timeout=%v，得到 %v", defaultTimeout, c.http.Timeout)
	}
	// 功能口径：默认构建路径（HTTPClient 为 nil）下，整体超时生效
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
	})
	start := time.Now()
	cc := NewClient(Options{Timeout: 200 * time.Millisecond})
	_, err := cc.Logs(context.Background(), root, "sk-unit-test-secret", 0)
	if err == nil {
		t.Fatal("挂起的上游应按整体超时失败")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("超时应在 200ms 生效，实际耗时 %v", time.Since(start))
	}
}

// TestLogsRangeEndTimestamp LogsRange 支持 end_timestamp：范围上界进入
// 查询串；Logs（不带 end）保持旧请求形状。
func TestLogsRangeEndTimestamp(t *testing.T) {
	var gotEnd, gotStart string
	_, root := newFakeRelay(t, func(w http.ResponseWriter, r *http.Request) {
		gotStart = r.URL.Query().Get("start_timestamp")
		gotEnd = r.URL.Query().Get("end_timestamp")
		_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
	})
	c := testClient(t, nil)
	if _, err := c.LogsRange(context.Background(), root, "sk-unit-test-secret", 1795827000, 1795827500); err != nil {
		t.Fatalf("LogsRange 失败: %v", err)
	}
	if gotStart != "1795827000" || gotEnd != "1795827500" {
		t.Fatalf("范围参数应原样透传: start=%s end=%s", gotStart, gotEnd)
	}
	if _, err := c.Logs(context.Background(), root, "sk-unit-test-secret", 1795827000); err != nil {
		t.Fatalf("Logs 失败: %v", err)
	}
	if gotEnd != "" {
		t.Fatalf("不带 end 时不应有 end_timestamp 参数: %q", gotEnd)
	}
}

// TestLogsErrorMessageSanitized 远端 message 原样回显请求头时会带上凭证：
// 错误文本要去掉形如 Bearer xxx / sk-xxx 的片段并截断到 200 字。
func TestLogsErrorMessageSanitized(t *testing.T) {
	long := strings.Repeat("密", 300)
	msg := "鉴权失败 Authorization Bearer sk-unit-test-secret-abc123 " + long
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		payload, _ := json.Marshal(map[string]any{"success": false, "message": msg})
		_, _ = w.Write(payload)
	})
	c := testClient(t, nil)
	_, err := c.Logs(context.Background(), root, "sk-real-unit-test-key", 0)
	if err == nil {
		t.Fatal("上游报失败应返回错误")
	}
	text := err.Error()
	if strings.Contains(text, "sk-unit-test-secret-abc123") || strings.Contains(text, "sk-real-unit-test-key") {
		t.Fatalf("错误文本泄漏密钥片段: %q", text)
	}
	if !strings.Contains(text, "Bearer ***") {
		t.Fatalf("Bearer 凭证应被抹除: %q", text)
	}
	if utf8.RuneCountInString(text) > 200+20 { // 容错前缀（错误说明）之外的远端文本截到 200
		t.Fatalf("错误文本应被截断: %d 字", utf8.RuneCountInString(text))
	}
	if !strings.Contains(text, "密") {
		t.Fatalf("普通文本应保留便于排障: %q", text)
	}
}
