package validatex

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin/binding"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

type demo struct {
	Email string `json:"email" binding:"required,email"`
	Age   int    `json:"age" binding:"gte=0,lte=150"`
}

// bindLikeGin 用 gin 的 JSON 绑定构造与 ShouldBindJSON 同源的绑定错误。
func bindLikeGin(body string, dst any) error {
	req, _ := http.NewRequest(http.MethodPost, "/probe", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return binding.JSON.Bind(req, dst)
}

func TestStructValid(t *testing.T) {
	if err := Struct(demo{Email: "a@example.com", Age: 20}); err != nil {
		t.Fatalf("合法数据不应报错: %v", err)
	}
}

// 非法数据：对外说明指明 JSON 字段名与原因；内部细节（结构体字段名与
// 英文标签）只进日志，不出现在 Error() 里。
func TestStructInvalid(t *testing.T) {
	err := Struct(demo{Email: "not-an-email", Age: -1})
	if err == nil {
		t.Fatal("非法数据应报错")
	}
	be := errs.From(err)
	if be.Code != errs.CodeInvalidParams || be.HTTP != http.StatusBadRequest {
		t.Fatalf("应 400/10001，得到 %d/%d", be.HTTP, be.Code)
	}
	for _, want := range []string{"字段「email」的格式不正确", "字段「age」的取值超出允许范围"} {
		if !strings.Contains(be.UserMsg, want) {
			t.Fatalf("对外说明应包含 %q，得到 %q", want, be.UserMsg)
		}
	}
	// 不含用户提交的值
	if strings.Contains(be.UserMsg, "not-an-email") {
		t.Fatalf("对外说明不得包含提交的值: %q", be.UserMsg)
	}
	// Error() 只含业务码与对外说明，不含内部细节
	if strings.Contains(err.Error(), "未通过") || strings.Contains(err.Error(), "Email") {
		t.Fatalf("Error() 不得携带内部细节: %v", err)
	}
	// 内部细节只进日志
	if !strings.Contains(be.Detail(), "Email") && !strings.Contains(be.Detail(), "Age") {
		t.Fatalf("内部细节应保留供日志: %q", be.Detail())
	}
}

// 缺必填字段：说明为「缺少必填字段」。
func TestStructMissingRequired(t *testing.T) {
	err := Struct(demo{Email: "", Age: 20})
	if err == nil {
		t.Fatal("缺必填应报错")
	}
	if !strings.Contains(errs.From(err).UserMsg, "缺少必填字段「email」") {
		t.Fatalf("对外说明应指明缺少的字段: %q", errs.From(err).UserMsg)
	}
}

// 结构体指针同样生效；JSON 字段名映射（min 长度类）。
func TestStructPointerAndJSONNames(t *testing.T) {
	type nick struct {
		Nickname string `json:"nickname" binding:"required,min=2,max=32"`
	}
	err := Struct(&nick{Nickname: "n"})
	if err == nil {
		t.Fatal("过短昵称应报错")
	}
	if !strings.Contains(errs.From(err).UserMsg, "字段「nickname」的长度不符合要求") {
		t.Fatalf("说明应按 JSON 字段名给出长度原因: %q", errs.From(err).UserMsg)
	}
}

// oneof 取值不合法。
func TestStructOneof(t *testing.T) {
	type roleReq struct {
		Role string `json:"role" binding:"omitempty,oneof=user admin"`
	}
	err := Struct(roleReq{Role: "root"})
	if err == nil {
		t.Fatal("非法取值应报错")
	}
	if !strings.Contains(errs.From(err).UserMsg, "字段「role」的取值不合法") {
		t.Fatalf("oneof 说明不对: %q", errs.From(err).UserMsg)
	}
}

// 哨兵不被污染：连续两次构造互不影响，ErrInvalidParams 保持原说明。
func TestSentinelNotPolluted(t *testing.T) {
	before := errs.ErrInvalidParams.UserMsg
	_ = Struct(demo{Email: "x", Age: -1})
	_ = Struct(demo{Email: "", Age: -1})
	if errs.ErrInvalidParams.UserMsg != before {
		t.Fatalf("哨兵对外说明被污染: %q", errs.ErrInvalidParams.UserMsg)
	}
}

// BindMessage：绑定标签错误 → 字段级中文；JSON 语法错 → 固定说明；
// 类型错 → 指明字段；空请求体；未知错误归一。全程不含提交值与英文原文。
func TestBindMessage(t *testing.T) {
	if msg := BindMessage(&demo{}, nil); msg != "" {
		t.Fatalf("nil 错误应返回空串: %q", msg)
	}
	var d demo

	msg := BindMessage(&d, bindLikeGin(`{}`, &d))
	if !strings.Contains(msg, "缺少必填字段「email」") {
		t.Fatalf("缺必填说明不对: %q", msg)
	}

	msg = BindMessage(&d, bindLikeGin(`{bad json`, &d))
	if msg != "请求体不是合法的 JSON" {
		t.Fatalf("语法错误说明不对: %q", msg)
	}

	msg = BindMessage(&d, bindLikeGin(`{"age":"not-a-number"}`, &d))
	if !strings.Contains(msg, "age") {
		t.Fatalf("类型错误应指明字段: %q", msg)
	}

	msg = BindMessage(&d, bindLikeGin(``, &d))
	if msg != "缺少请求体" {
		t.Fatalf("空请求体说明不对: %q", msg)
	}

	msg = BindMessage(&d, bindLikeGin(`{"email":"evil<script>"}`, &d))
	if strings.Contains(msg, "evil") {
		t.Fatalf("说明不得包含提交的值: %q", msg)
	}

	// 未知错误：固定归一，不外发英文原文
	if msg := BindMessage(&d, customBindError{msg: "some unknown failure"}); msg != "请求体解析失败" {
		t.Fatalf("未知错误应归一: %q", msg)
	}
}

// WithUserMsg/NewInvalidParams：副本语义，哨兵不被污染；
// Error() 与 UserMsg 一致；内部细节仍走 Detail。
func TestErrsUserMsgConstructors(t *testing.T) {
	before := errs.ErrInvalidParams.UserMsg
	e := errs.NewInvalidParams("字段「email」的格式不正确").WithDetail("validator: email")
	if e.UserMsg != "字段「email」的格式不正确" {
		t.Fatalf("UserMsg 不对: %q", e.UserMsg)
	}
	if e.HTTP != http.StatusBadRequest || e.Code != errs.CodeInvalidParams {
		t.Fatalf("状态码/业务码不对: %d/%d", e.HTTP, e.Code)
	}
	if errs.ErrInvalidParams.UserMsg != before {
		t.Fatal("哨兵不应被污染")
	}
	if strings.Contains(e.Error(), "validator: email") {
		t.Fatal("内部细节不得进 Error()")
	}
	if e.Detail() != "validator: email" {
		t.Fatalf("内部细节应保留供日志: %q", e.Detail())
	}

	// 与 zerolog 的组合只输出日志字段（内部细节经 Detail 手动取），
	// 这里验证 Detail 不进 Error 的同时日志器可正常工作
	var buf bytes.Buffer
	logger := zerolog.New(&buf)
	logger.Warn().Str("detail", e.Detail()).Msg("校验失败")
	if !strings.Contains(buf.String(), "validator: email") {
		t.Fatalf("日志应含内部细节: %s", buf.String())
	}
}

// customBindError 是非标准绑定错误：验证 BindMessage 的未知错误归一。
type customBindError struct{ msg string }

func (e customBindError) Error() string { return e.msg }
