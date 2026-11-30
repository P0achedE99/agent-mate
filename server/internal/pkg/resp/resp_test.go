package resp

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func jsonBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是合法 JSON: %v, body=%s", err, w.Body.String())
	}
	return m
}

func newCtx(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/test", nil)
	return c, w
}

func TestOK(t *testing.T) {
	c, w := newCtx(t)
	OK(c, gin.H{"hello": "world"})
	if w.Code != http.StatusOK {
		t.Fatalf("状态码 %d", w.Code)
	}
	m := jsonBody(t, w)
	if m["code"] != float64(errs.CodeOK) || m["message"] != "ok" {
		t.Fatalf("成功响应结构不对: %v", m)
	}
	data, ok := m["data"].(map[string]any)
	if !ok || data["hello"] != "world" {
		t.Fatalf("data 不对: %v", m["data"])
	}
}

// 契约规定统一响应恒有 data 字段：无数据时必须是 "data": null，
// 不能因为 omitempty 把字段整个省掉。
func TestOKNilDataKeepsNullField(t *testing.T) {
	c, w := newCtx(t)
	OK(c, nil)
	m := jsonBody(t, w)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"data":null`) {
		t.Fatalf("无数据时 data 应为 null: %s", raw)
	}
	data, has := m["data"]
	if !has || data != nil {
		t.Fatalf("data 字段应存在且为 null: %v", m)
	}
}

// 空结构体与空数组也不是"无数据"，应原样输出。
func TestOKEmptyPayloads(t *testing.T) {
	c, w := newCtx(t)
	OK(c, Page{List: []int{}, Total: 0, Page: 1, PageSize: 20})
	m := jsonBody(t, w)
	data, ok := m["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 应是对象: %v", m)
	}
	if list, ok := data["list"].([]any); !ok || len(list) != 0 {
		t.Fatalf("空数组应原样输出: %v", data["list"])
	}
}

// 错误响应同样恒带 data（契约：通常为 null，422 时可能带字段级说明）。
func TestFailKeepsDataField(t *testing.T) {
	c, w := newCtx(t)
	Fail(c, errs.ErrUnauthorized)
	raw, err := json.Marshal(jsonBody(t, w))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"data":null`) {
		t.Fatalf("错误响应的 data 应为 null 且字段存在: %s", raw)
	}
}

func TestFailBusinessError(t *testing.T) {
	c, w := newCtx(t)
	Fail(c, errs.ErrUnauthorized)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 %d", w.Code)
	}
	m := jsonBody(t, w)
	if m["code"] != float64(errs.CodeUnauthorized) || m["message"] != errs.ErrUnauthorized.UserMsg {
		t.Fatalf("错误响应不对: %v", m)
	}
}

func TestFailUnknownError(t *testing.T) {
	c, w := newCtx(t)
	Fail(c, errors.New("数据库连接断开: secret=abc"))
	m := jsonBody(t, w)
	if m["code"] != float64(errs.CodeInternal) {
		t.Fatalf("未知错误应归为内部错误: %v", m)
	}
	// 内部细节不得外泄
	if strings.Contains(w.Body.String(), "secret=abc") {
		t.Fatalf("内部细节泄漏给用户: %s", w.Body.String())
	}
}

func TestPageJSONTags(t *testing.T) {
	c, w := newCtx(t)
	OKPage(c, Page{List: []int{1, 2}, Total: 2, Page: 1, PageSize: 20})
	m := jsonBody(t, w)
	data, ok := m["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 结构不对: %v", m)
	}
	for _, key := range []string{"list", "total", "page", "page_size"} {
		if _, has := data[key]; !has {
			t.Fatalf("分页缺字段 %s: %v", key, data)
		}
	}
}

// 错误响应携带附加数据：经 errs.NewConflict/WithData 附上的 data 按统一
// 包结构原样输出（409 引用计数等场景）；无 data 的错误 data 为 null。
func TestFailWithPayload(t *testing.T) {
	c, w := newCtx(t)
	AbortErr(c, errs.NewConflict(11206, "有 2 个智能体正在使用这个渠道", gin.H{"agent_count": 2}))
	if w.Code != http.StatusConflict {
		t.Fatalf("应 409，得到 %d", w.Code)
	}
	m := jsonBody(t, w)
	if m["code"] != float64(11206) || m["message"] != "有 2 个智能体正在使用这个渠道" {
		t.Fatalf("错误包不对: %v", m)
	}
	data, ok := m["data"].(map[string]any)
	if !ok || data["agent_count"] != float64(2) {
		t.Fatalf("data 应携带引用计数: %v", m["data"])
	}
}

// 无 data 的错误响应保持 "data": null（与既有行为一致）。
func TestFailWithoutPayloadKeepsNullData(t *testing.T) {
	c, w := newCtx(t)
	AbortErr(c, errs.ErrNotFound)
	m := jsonBody(t, w)
	raw, _ := json.Marshal(m)
	if !strings.Contains(string(raw), `"data":null`) {
		t.Fatalf("无 data 的错误响应应为 null: %s", raw)
	}
}

// 内部错误的根因只进日志（detail 字段），不随响应体外发；无根因时
// 日志里不出现空 detail 字段。
func TestFailInternalDetailOnlyToLog(t *testing.T) {
	buf := &bytes.Buffer{}
	prev := log
	log = zerolog.New(buf)
	t.Cleanup(func() { log = prev })

	c, w := newCtx(t)
	Fail(c, errs.ErrInternal.WithDetail("底层 SQL 连接失败"))
	m := jsonBody(t, w)
	if m["message"] != errs.ErrInternal.UserMsg {
		t.Fatalf("对外信息应为中文说明: %v", m["message"])
	}
	if strings.Contains(w.Body.String(), "底层 SQL 连接失败") {
		t.Fatal("内部细节不得随响应体外发")
	}
	var logged map[string]any
	if err := json.Unmarshal(buf.Bytes(), &logged); err != nil {
		t.Fatalf("日志不是合法 JSON: %v", err)
	}
	if logged["detail"] != "底层 SQL 连接失败" {
		t.Fatalf("根因应写入日志 detail 字段: %s", buf.String())
	}

	// 无 detail 的内部错误：不输出 detail 字段（未知错误的文本会经
	// errs.From 归一后进 detail，所以这里用不带 detail 的哨兵内部错误）
	buf.Reset()
	Fail(c, errs.ErrInternal)
	if strings.Contains(buf.String(), `"detail"`) {
		t.Fatalf("无根因时不应输出 detail 字段: %s", buf.String())
	}
}
