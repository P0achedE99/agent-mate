// Package validatex 提供 go-playground/validator 的共享实例，
// 把校验错误与 Gin 绑定错误翻译成指明字段的中文业务错误（422 对外说明），
// 供 handler 与配置类 DTO 复用。
package validatex

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"

	"github.com/go-playground/validator/v10"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// V 是共享的校验器实例。gin 的绑定校验也基于同一库；标签名用 binding
// 与模块 DTO 的 tag 保持一致（此前误用默认的 validate，规则全部落空）。
var V = newValidator()

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	// 标签名用 binding，与模块 DTO 的 tag 一致（gin 绑定同名规则）
	v.SetTagName("binding")
	return v
}

// jsonNameCache 缓存「结构体字段 → JSON 字段名」映射（按类型），
// 反射每个类型只做一次；sync.Map 并发安全。
var jsonNameCache sync.Map // reflect.Type -> map[string]string

// jsonNamesOf 取该结构体「字段名 → JSON 字段名」的映射。
// JSON 字段名是用户与前端实际提交时用的名字，对外说明用它。
func jsonNamesOf(s any) map[string]string {
	if s == nil {
		return map[string]string{}
	}
	t := reflect.TypeOf(s)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return map[string]string{}
	}
	if cached, ok := jsonNameCache.Load(t); ok {
		return cached.(map[string]string)
	}
	m := map[string]string{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := f.Name
		if tag := f.Tag.Get("json"); tag != "" {
			if first := strings.Split(tag, ",")[0]; first != "" && first != "-" {
				name = first
			}
		}
		m[f.Name] = name
	}
	jsonNameCache.Store(t, m)
	return m
}

// violationText 按校验标签给出中文说明（字段名用 JSON 字段名，
// 不含用户提交的值）。
func violationText(name, tag string) string {
	switch tag {
	case "required":
		return "缺少必填字段「" + name + "」"
	case "email", "url", "uuid", "ipv4", "ipv6", "e164":
		return "字段「" + name + "」的格式不正确"
	case "min", "max", "len":
		return "字段「" + name + "」的长度不符合要求"
	case "gte", "gt", "lte", "lt":
		return "字段「" + name + "」的取值超出允许范围"
	case "oneof":
		return "字段「" + name + "」的取值不合法"
	case "maxItems", "minItems":
		return "字段「" + name + "」的数量不符合要求"
	default:
		return "字段「" + name + "」未通过校验"
	}
}

// userMessage 把全部校验违规翻成对外说明，多条用「；」连接。
func userMessage(ves validator.ValidationErrors, names map[string]string) string {
	parts := make([]string, 0, len(ves))
	for _, f := range ves {
		name := f.Field()
		if n, ok := names[f.Field()]; ok && n != "" {
			name = n
		}
		parts = append(parts, violationText(name, f.Tag()))
	}
	return strings.Join(parts, "；")
}

// logDetail 汇总原始校验细节（英文、结构体字段名）——只进日志不外发。
func logDetail(ves validator.ValidationErrors) string {
	parts := make([]string, 0, len(ves))
	for _, f := range ves {
		parts = append(parts, "字段 "+f.Field()+" 未通过 "+f.Tag()+" 校验")
	}
	return strings.Join(parts, "；")
}

// Struct 校验结构体，失败返回 422 业务错误：对外说明指明字段
// （JSON 字段名、中文、不含用户提交的值），原始校验细节只进日志。
func Struct(s any) error {
	if err := V.Struct(s); err != nil {
		var ves validator.ValidationErrors
		if errors.As(err, &ves) && len(ves) > 0 {
			msg := userMessage(ves, jsonNamesOf(s))
			return errs.NewInvalidParams(msg).WithDetail(logDetail(ves))
		}
		return errs.ErrInvalidParams.WithDetail(err.Error())
	}
	return nil
}

// BindMessage 把 ShouldBindJSON 一类绑定错误翻译成对用户可见的中文说明
// （JSON 字段名、不含提交值），供各模块用自有业务码包装：
//
//	resp.AbortErr(c, errValidation.WithUserMsg(validatex.BindMessage(dst, err)))
//
// dst 是本次绑定的目标结构体（用于查 JSON 字段名）。无法识别的细节归一为
// 固定中文说明，不外发 Gin 英文原文。
func BindMessage(dst any, err error) string {
	if err == nil {
		return ""
	}
	var ves validator.ValidationErrors
	if errors.As(err, &ves) && len(ves) > 0 {
		names := map[string]string{}
		if dst != nil {
			names = jsonNamesOf(dst)
		}
		return userMessage(ves, names)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return "字段「" + typeErr.Field + "」的类型不正确"
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return "请求体不是合法的 JSON"
	}
	if errors.Is(err, io.EOF) {
		return "缺少请求体"
	}
	return "请求体解析失败"
}
