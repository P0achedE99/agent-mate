package errs

import (
	"errors"
	"net/http"
	"testing"
)

func TestErrorFormat(t *testing.T) {
	e := New(11001, http.StatusBadRequest, "参数不合法")
	if got := e.Error(); got != "[11001] 参数不合法" {
		t.Fatalf("得到 %q", got)
	}
	d := e.WithDetail("field page")
	if d.detail == "" || e.detail != "" {
		t.Fatal("WithDetail 应只影响副本")
	}
}

func TestFrom(t *testing.T) {
	if got := From(ErrNotFound); got != ErrNotFound {
		t.Fatal("业务错误应原样返回")
	}
	plain := errors.New("boom")
	got := From(plain)
	if got.Code != CodeInternal || got.HTTP != http.StatusInternalServerError {
		t.Fatalf("未知错误应归为内部错误，得到 %+v", got)
	}
	if got.detail != "boom" {
		t.Fatalf("内部细节应保留供日志: %q", got.detail)
	}
	if From(nil) != nil {
		t.Fatal("nil 应返回 nil")
	}
}

func TestHTTPStatus(t *testing.T) {
	if HTTPStatus(ErrUnauthorized) != http.StatusUnauthorized {
		t.Fatal("Unauthorized 应映射 401")
	}
	if HTTPStatus(errors.New("x")) != http.StatusInternalServerError {
		t.Fatal("未知错误应映射 500")
	}
	// nil 不是错误：HTTPStatus(nil) 返回 0 而不是解引用 From(nil) 的空指针
	if HTTPStatus(nil) != 0 {
		t.Fatal("nil 应映射 0")
	}
}

// NewConflict 构造的 409 冲突错误：状态固定、data 随 Payload 返回。
func TestNewConflict(t *testing.T) {
	type inUseData struct {
		Count int64 `json:"count"`
	}
	e := NewConflict(11408, "有 3 个会话正在使用", inUseData{Count: 3})
	if e.Code != 11408 || e.HTTP != http.StatusConflict {
		t.Fatalf("应 409/11408，得到 %d/%d", e.HTTP, e.Code)
	}
	d, ok := e.Payload().(inUseData)
	if !ok || d.Count != 3 {
		t.Fatalf("Payload 应返回携带的 data: %+v", e.Payload())
	}
}

// WithData 只影响副本：共享的哨兵错误不被污染；与 WithDetail 可链式叠加。
func TestWithDataCopies(t *testing.T) {
	type reasons struct {
		Items []string `json:"reasons"`
	}
	base := ErrConflict
	withData := base.WithData(reasons{Items: []string{"user_avatar"}})
	if base.Payload() != nil {
		t.Fatal("原错误不应被污染")
	}
	if _, ok := withData.Payload().(reasons); !ok {
		t.Fatalf("副本应携带 data: %+v", withData.Payload())
	}
	chained := base.WithData(1).WithDetail("内部细节")
	if chained.Payload() == nil || chained.detail == "" || base.detail != "" {
		t.Fatal("WithData 与 WithDetail 应可叠加且互不影响原值")
	}
	// 无 data 的错误 Payload 为 nil
	if From(ErrNotFound).Payload() != nil {
		t.Fatal("无 data 的错误 Payload 应为 nil")
	}
}
