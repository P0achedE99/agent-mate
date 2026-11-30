package tool

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// placeholderRe 匹配 {{参数名}}：花括号内允许首尾空白。
var placeholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}`)

// pathPlaceholderRe 匹配 path 里的占位符：{{参数名}} 与 {参数名} 两种写法都
// 认（OpenAPI 文档的路径模板是单括号，手写模板约定是双括号）。双括号优先：
// 同一次扫描里 {{city}} 整体匹配第一分支，不会被拆成单括号。
var pathPlaceholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}|\{([A-Za-z_][A-Za-z0-9_]{0,63})\}`)

// pathRefs 提取 path 里的占位符参数名（两种写法，去重保序）。
func pathRefs(path string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 4)
	for _, m := range pathPlaceholderRe.FindAllStringSubmatch(path, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// hasPathParam 判断 path 里是否出现某参数的占位符（任一写法）。
func hasPathParam(path, name string) bool {
	for _, n := range pathRefs(path) {
		if n == name {
			return true
		}
	}
	return false
}

// substitutePath 替换 path 占位符（两种写法），替换值做百分号编码（路径
// 上下文），防止参数值里的 / ? # 破坏路径结构。
func substitutePath(path string, args map[string]argValue) string {
	return pathPlaceholderRe.ReplaceAllStringFunc(path, func(m string) string {
		groups := pathPlaceholderRe.FindStringSubmatch(m)
		name := groups[1]
		if name == "" {
			name = groups[2]
		}
		if v, ok := args[name]; ok {
			return url.PathEscape(v.text)
		}
		return ""
	})
}

// errHeaderInjection 表示替换后的请求头值含换行（CRLF 注入）。
var errHeaderInjection = errors.New("请求头的值不能包含换行")

// argValue 是解析后的参数值：text 用于文本替换（URL、请求头、表单），
// json 用于 JSON 独占占位符的按类型编码（已是合法的 JSON 值类型）。
type argValue struct {
	text string
	json any
}

// refsIn 返回文本里引用的参数名（去重、保持出现顺序）。
func refsIn(text string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 4)
	for _, m := range placeholderRe.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// resolveArgs 把试调参数对齐到参数声明：未知参数、类型不符、缺失必填都返回
// 422 业务错误；可选参数缺失时取声明里的默认值，没有默认值则不进结果
// （渲染时按位置决定省略整个条目还是替换成空值）。
func resolveArgs(params []ToolParameter, args map[string]any) (map[string]argValue, error) {
	declared := make(map[string]ToolParameter, len(params))
	for _, p := range params {
		declared[p.Name] = p
	}
	// 未知参数直接拒绝：多传一个拼错的参数名通常意味着调用方理解有误
	for name := range args {
		if _, ok := declared[name]; !ok {
			return nil, errParamMismatch.WithUserMsg("参数 " + name + " 不在工具声明的参数清单里")
		}
	}
	out := make(map[string]argValue, len(args))
	for _, p := range params {
		raw, ok := args[p.Name]
		if !ok {
			if p.Required {
				return nil, errParamMismatch.WithUserMsg("缺少必填参数 " + p.Name)
			}
			if p.Default == nil {
				continue // 缺省：由渲染按上下文决定省略或空值
			}
			raw = p.Default
		}
		v, err := coerceArg(p, raw)
		if err != nil {
			return nil, err
		}
		out[p.Name] = v
	}
	return out, nil
}

// coerceArg 校验参数值类型并换算成文本/JSON 两种表示。
func coerceArg(p ToolParameter, raw any) (argValue, error) {
	switch p.Type {
	case ParamString:
		s, ok := raw.(string)
		if !ok {
			return argValue{}, errParamMismatch.WithUserMsg("参数 " + p.Name + " 必须是字符串")
		}
		return argValue{text: s, json: s}, nil
	case ParamNumber:
		f, ok := asNumber(raw)
		if !ok {
			return argValue{}, errParamMismatch.WithUserMsg("参数 " + p.Name + " 必须是数字")
		}
		return argValue{text: formatFloat(f), json: f}, nil
	case ParamInteger:
		f, ok := asNumber(raw)
		if !ok || f != float64(int64(f)) {
			return argValue{}, errParamMismatch.WithUserMsg("参数 " + p.Name + " 必须是整数")
		}
		return argValue{text: strconv.FormatInt(int64(f), 10), json: int64(f)}, nil
	case ParamBoolean:
		b, ok := raw.(bool)
		if !ok {
			return argValue{}, errParamMismatch.WithUserMsg("参数 " + p.Name + " 必须是布尔值")
		}
		return argValue{text: strconv.FormatBool(b), json: b}, nil
	}
	return argValue{}, errInvalidTool.WithDetail("参数 " + p.Name + " 的类型取值不合法")
}

// asNumber 把 JSON 解析出的数字（float64/json.Number）统一成 float64。
// 布尔值不是数字：JSON 里 true/false 不能当 1/0 用。
func asNumber(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

// formatFloat 把数字参数转成文本：整数值不带小数点（5 而不是 5.0）。
func formatFloat(f float64) string {
	if f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// checkRefs 校验模板文本里引用的参数都已声明，未声明返回 422 并指出位置。
// where 是给用户看的定位说明（如 "path"、"请求头 X-Api"、"body.template"）。
func checkRefs(where, text string, declared map[string]struct{}) error {
	for _, name := range refsIn(text) {
		if _, ok := declared[name]; !ok {
			return errInvalidTool.WithUserMsg(where + " 引用了未声明的参数 " + name)
		}
	}
	return nil
}

// substituteText 做文本替换：已提供的参数按文本替换；缺省的可选参数替换成
// 空串（调用方的模板知道哪些参数可选，空串是可预期的结果）。
func substituteText(text string, args map[string]argValue) string {
	return placeholderRe.ReplaceAllStringFunc(text, func(m string) string {
		name := placeholderRe.FindStringSubmatch(m)[1]
		if v, ok := args[name]; ok {
			return v.text
		}
		return ""
	})
}

// substituteTextStrict 与 substituteText 相同，但替换完成后检查请求头值的
// 结果里不允许出现 CR/LF（防 CRLF 注入；参数值本身带换行同样拦下）。
func substituteTextStrict(where, text string, args map[string]argValue) (string, error) {
	out := substituteText(text, args)
	if strings.ContainsAny(out, "\r\n") {
		return "", errParamMismatch.WithUserMsg(where + " 的值包含换行，请求头的值不允许换行")
	}
	return out, nil
}

// renderPath 渲染完整 URL：base_url + 替换后的 path。占位符（{{name}} 与
// {name} 两种写法）的替换值做百分号编码（路径上下文），防止参数值里的
// / ? # 破坏路径结构。这里直接拼字符串而不是经 url.URL 重组：已编码的
// path 经 URL 结构体会被二次转义。
func renderPath(baseURL, path string, args map[string]argValue) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errInvalidTool.WithUserMsg("工具的 base_url 不合法")
	}
	return strings.TrimRight(baseURL, "/") + substitutePath(path, args), nil
}

// renderQueryPairs 渲染查询参数：值为单个占位符且该可选参数缺省时整个条目
// 省略；替换只对占位符替换出来的部分做百分号编码，模板里写死的字面量保持
// 原样（写死的 & = 是模板作者的意图，不做二次转义）。
func renderQueryPairs(entries []KVPair, args map[string]argValue) ([][2]string, error) {
	out := make([][2]string, 0, len(entries))
	for _, e := range entries {
		whole := wholePlaceholder(e.Value)
		if whole != "" {
			v, ok := args[whole]
			if !ok {
				continue // 可选参数缺省：省略整个查询参数
			}
			out = append(out, [2]string{e.Name, url.QueryEscape(v.text)})
			continue
		}
		rendered := placeholderRe.ReplaceAllStringFunc(e.Value, func(m string) string {
			name := placeholderRe.FindStringSubmatch(m)[1]
			if v, ok := args[name]; ok {
				return url.QueryEscape(v.text)
			}
			return ""
		})
		out = append(out, [2]string{e.Name, rendered})
	}
	return out, nil
}

// renderHeaderPairs 渲染请求头：替换后拒绝换行（CRLF 注入防护）。
func renderHeaderPairs(entries []KVPair, args map[string]argValue) ([][2]string, error) {
	out := make([][2]string, 0, len(entries))
	for _, e := range entries {
		v, err := substituteTextStrict("请求头 "+e.Name, e.Value, args)
		if err != nil {
			return nil, err
		}
		out = append(out, [2]string{e.Name, v})
	}
	return out, nil
}

// wholePlaceholder 判断值是否「独占一个占位符」，是则返回参数名。
// 独占时 JSON 上下文按参数类型做真正的 JSON 编码（数字就是数字不是字符串）。
func wholePlaceholder(value string) string {
	m := placeholderRe.FindStringSubmatch(value)
	if m != nil && m[0] == value {
		return m[1]
	}
	return ""
}

// renderBody 渲染请求体，返回 Content-Type 与字节流。
//   - json：模板必须是合法 JSON（保存时已校验）；值恰好是一个占位符时按参数
//     类型替换成对应的 JSON 值（数字/布尔/字符串），字符串里夹占位符时做文本
//     替换；可选参数缺省时独占占位符替换成 null。整个过程在已解析的 JSON 树上
//     进行再重新序列化，参数值不可能破坏 JSON 结构。
//   - form：模板按 urlencoded 文本处理，占位符替换出来的值做百分号编码。
//   - none：返回空体。
func renderBody(def *ToolDefinition, args map[string]argValue) (string, []byte, error) {
	switch def.Body.Type {
	case BodyTypeNone:
		return "", nil, nil
	case BodyTypeForm:
		rendered := placeholderRe.ReplaceAllStringFunc(def.Body.Template, func(m string) string {
			name := placeholderRe.FindStringSubmatch(m)[1]
			if v, ok := args[name]; ok {
				return url.QueryEscape(v.text)
			}
			return ""
		})
		return "application/x-www-form-urlencoded", []byte(rendered), nil
	case BodyTypeJSON:
		var tree any
		if err := json.Unmarshal([]byte(def.Body.Template), &tree); err != nil {
			// 保存时校验过合法 JSON，这里是防御
			return "", nil, errInvalidTool.WithUserMsg("body.template 必须是合法的 JSON")
		}
		substituted, err := substituteJSON(tree, args)
		if err != nil {
			return "", nil, err
		}
		b, err := json.Marshal(substituted)
		if err != nil {
			return "", nil, errsInternalJSON(err)
		}
		return "application/json", b, nil
	}
	return "", nil, errInvalidTool.WithUserMsg("body.type 取值不合法")
}

// substituteJSON 递归替换 JSON 树里的占位符。
func substituteJSON(node any, args map[string]argValue) (any, error) {
	switch v := node.(type) {
	case string:
		if name := wholePlaceholder(v); name != "" {
			if arg, ok := args[name]; ok {
				return arg.json, nil
			}
			return nil, nil // 可选参数缺省：JSON null
		}
		return substituteText(v, args), nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			key := substituteText(k, args)
			val, err := substituteJSON(item, args)
			if err != nil {
				return nil, err
			}
			out[key] = val
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			val, err := substituteJSON(item, args)
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	}
	return node, nil
}

// errsInternalJSON 把序列化失败包装成内部错误（理论上到不了这里）。
func errsInternalJSON(err error) error {
	return errInvalidTool.WithDetail("请求体序列化失败: " + err.Error())
}

// buildQueryString 把渲染后的查询参数对拼成查询串（已各自编码）。
func buildQueryString(pairs [][2]string) string {
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, p[0]+"="+p[1])
	}
	return strings.Join(parts, "&")
}
