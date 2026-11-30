package tool

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// toolNameRe 工具/参数名规则：字母或下划线开头，只含字母数字下划线，1–64。
var toolNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// allowedMethods / allowedBodyTypes / allowedAuthTypes / allowedParamTypes /
// allowedIn 取值集合（与契约一致）。
var (
	allowedMethods = map[string]struct{}{
		MethodGet: {}, MethodPost: {}, MethodPut: {}, MethodPatch: {}, MethodDelete: {},
	}
	allowedBodyTypes = map[string]struct{}{
		BodyTypeNone: {}, BodyTypeJSON: {}, BodyTypeForm: {},
	}
	allowedAuthTypes = map[string]struct{}{
		AuthNone: {}, AuthBearer: {}, AuthHeader: {}, AuthQuery: {},
	}
	allowedParamTypes = map[string]struct{}{
		ParamString: {}, ParamNumber: {}, ParamInteger: {}, ParamBoolean: {},
	}
	allowedIn = map[string]struct{}{
		InPath: {}, InQuery: {}, InHeader: {}, InBody: {},
	}
)

// forbiddenHeaders 是用户不得设置的请求头（大小写不敏感）：Host 由地址决定，
// Content-Length 与 Transfer-Encoding 由 HTTP 栈决定，用户设置会被忽略或
// 造成请求走私。
var forbiddenHeaders = map[string]struct{}{
	"host":              {},
	"content-length":    {},
	"transfer-encoding": {},
}

// normalizeBaseURL 去掉尾部斜杠，保证与 path 拼接正确（与渠道模块一致）。
func normalizeBaseURL(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}

// validateName 校验工具名：格式与不与内置工具重名。
func validateName(name string) error {
	if !toolNameRe.MatchString(name) {
		return errInvalidTool.WithUserMsg("name 必须以字母或下划线开头，只含字母数字下划线，长度 1-64")
	}
	if _, builtin := builtinToolNames[name]; builtin {
		return errBuiltinName
	}
	return nil
}

// validateDefinition 校验工具定义：字段取值、模板引用、参数声明。
// 校验通过后会把 base_url 规范化（去尾部斜杠）、timeout_ms 缺省为 10000。
func validateDefinition(def *ToolDefinition) error {
	// base_url：http/https 且有主机名。这里不做内网校验——试调与对话执行
	// 时拨号层会逐 IP 校验（防重绑定），保存时拦了 httptest 之类本地上游
	// 反而没法先配好再调。
	base := normalizeBaseURL(def.BaseURL)
	u, perr := url.Parse(base)
	if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errInvalidTool.WithUserMsg("base_url 必须是带主机名的 http(s) 地址")
	}
	def.BaseURL = base

	if _, ok := allowedMethods[def.Method]; !ok {
		return errInvalidTool.WithUserMsg("method 只允许 GET、POST、PUT、PATCH、DELETE")
	}

	// 参数声明：先校验，模板引用检查要用
	declared := make(map[string]struct{}, len(def.Params))
	seen := make(map[string]struct{}, len(def.Params))
	for i := range def.Params {
		p := &def.Params[i]
		if !toolNameRe.MatchString(p.Name) {
			return errInvalidTool.WithUserMsg("parameters[" + strconv.Itoa(i) + "].name 必须以字母或下划线开头，只含字母数字下划线，长度 1-64")
		}
		if _, dup := seen[p.Name]; dup {
			return errInvalidTool.WithUserMsg("parameters 里有重复的参数名 " + p.Name)
		}
		seen[p.Name] = struct{}{}
		if _, ok := allowedParamTypes[p.Type]; !ok {
			return errInvalidTool.WithUserMsg("parameters[" + p.Name + "].type 只允许 string、number、integer、boolean")
		}
		if _, ok := allowedIn[p.In]; !ok {
			return errInvalidTool.WithUserMsg("parameters[" + p.Name + "].in 只允许 path、query、header、body")
		}
		if len(p.Description) > 500 {
			return errInvalidTool.WithUserMsg("parameters[" + p.Name + "].description 不能超过 500 字符")
		}
		if p.In == InPath && !p.Required {
			// path 里的占位符必然要填，声明与模板不一致就是配置错误
			return errInvalidTool.WithUserMsg("参数 " + p.Name + " 声明在 path 里，必须是必填")
		}
		if p.Default != nil {
			if err := checkDefaultType(p); err != nil {
				return err
			}
		}
		declared[p.Name] = struct{}{}
	}

	// path：占位符（{{name}} 或 {name}）必须对应声明过的必填 path 参数
	if def.Path != "" {
		if !strings.HasPrefix(def.Path, "/") {
			return errInvalidTool.WithUserMsg("path 必须以 / 开头")
		}
		if strings.ContainsAny(def.Path, " \r\n\t") {
			return errInvalidTool.WithUserMsg("path 不能包含空格或换行")
		}
		for _, name := range pathRefs(def.Path) {
			if _, ok := declared[name]; !ok {
				return errInvalidTool.WithUserMsg("path 引用了未声明的参数 " + name)
			}
		}
		// 每个 in:path 参数都必须出现在 path 里（反之不必：path 占位符
		// 之外的 path 参数没有落点）
		for _, p := range def.Params {
			if p.In != InPath {
				continue
			}
			if !hasPathParam(def.Path, p.Name) {
				return errInvalidTool.WithUserMsg("参数 " + p.Name + " 声明在 path 里，但 path 中没有 {" + p.Name + "} 占位符")
			}
		}
	} else {
		for _, p := range def.Params {
			if p.In == InPath {
				return errInvalidTool.WithUserMsg("参数 " + p.Name + " 声明在 path 里，但 path 为空")
			}
		}
	}

	// 请求头：名字是合法头名、值不允许换行、禁用头、引用已声明
	for _, h := range def.Headers {
		if err := checkHeaderName(h.Name); err != nil {
			return err
		}
		if strings.ContainsAny(h.Value, "\r\n") {
			return errInvalidTool.WithUserMsg("请求头 " + h.Name + " 的值不允许包含换行")
		}
		if err := checkRefs("请求头 "+h.Name, h.Value, declared); err != nil {
			return err
		}
	}

	// 查询参数
	for _, q := range def.Query {
		if q.Name == "" {
			return errInvalidTool.WithUserMsg("query 里有不合法的参数名（不能为空）")
		}
		if strings.ContainsAny(q.Name, " \r\n\t") {
			return errInvalidTool.WithUserMsg("query 参数名 " + q.Name + " 不能包含空格或换行")
		}
		if err := checkRefs("query 参数 "+q.Name, q.Value, declared); err != nil {
			return err
		}
	}

	// 请求体
	if _, ok := allowedBodyTypes[def.Body.Type]; !ok {
		return errInvalidTool.WithUserMsg("body.type 只允许 none、json、form")
	}
	switch def.Body.Type {
	case BodyTypeNone:
		if strings.TrimSpace(def.Body.Template) != "" {
			return errInvalidTool.WithUserMsg("body.type 为 none 时 body.template 必须为空")
		}
	case BodyTypeJSON:
		if strings.TrimSpace(def.Body.Template) == "" {
			return errInvalidTool.WithUserMsg("body.type 为 json 时 body.template 不能为空")
		}
		if !json.Valid([]byte(def.Body.Template)) {
			return errInvalidTool.WithUserMsg("body.template 必须是合法的 JSON（占位符请写在字符串值里，如 \"{{参数名}}\"）")
		}
		if err := checkRefs("body.template", def.Body.Template, declared); err != nil {
			return err
		}
	case BodyTypeForm:
		if err := checkRefs("body.template", def.Body.Template, declared); err != nil {
			return err
		}
	}

	// 鉴权
	if _, ok := allowedAuthTypes[def.Auth.Type]; !ok {
		return errInvalidTool.WithUserMsg("auth.type 只允许 none、bearer、header、query")
	}
	switch def.Auth.Type {
	case AuthHeader:
		if err := checkHeaderName(def.Auth.HeaderName); err != nil {
			return errInvalidTool.WithUserMsg("auth.header_name 不合法：" + err.Error())
		}
	case AuthQuery:
		if def.Auth.QueryName == "" || strings.ContainsAny(def.Auth.QueryName, " \r\n\t=&#") {
			return errInvalidTool.WithUserMsg("auth.query_name 必须是不含空格、换行、& = # 的非空名称")
		}
	}

	// 超时
	if def.TimeoutMS == 0 {
		def.TimeoutMS = defaultTimeoutMS
	}
	if def.TimeoutMS < 1000 || def.TimeoutMS > 30000 {
		return errInvalidTool.WithUserMsg("timeout_ms 必须在 1000 到 30000 之间")
	}
	return nil
}

// checkHeaderName 校验请求头名：非空、不含空格冒号换行等非法字符、不在
// 禁用清单里。
func checkHeaderName(name string) error {
	if name == "" {
		return errInvalidTool.WithUserMsg("请求头名不能为空")
	}
	if strings.ContainsAny(name, " \r\n\t:") {
		return errInvalidTool.WithUserMsg("请求头名 " + name + " 不能包含空格、冒号或换行")
	}
	if _, bad := forbiddenHeaders[strings.ToLower(name)]; bad {
		return errInvalidTool.WithUserMsg("请求头 " + name + " 不允许由用户设置")
	}
	return nil
}

// checkDefaultType 校验声明里的默认值类型与参数类型吻合。
func checkDefaultType(p *ToolParameter) error {
	switch p.Type {
	case ParamString:
		if _, ok := p.Default.(string); !ok {
			return errInvalidTool.WithUserMsg("参数 " + p.Name + " 的 default 必须是字符串")
		}
	case ParamNumber:
		if _, ok := asNumber(p.Default); !ok {
			return errInvalidTool.WithUserMsg("参数 " + p.Name + " 的 default 必须是数字")
		}
	case ParamInteger:
		f, ok := asNumber(p.Default)
		if !ok || f != float64(int64(f)) {
			return errInvalidTool.WithUserMsg("参数 " + p.Name + " 的 default 必须是整数")
		}
	case ParamBoolean:
		if _, ok := p.Default.(bool); !ok {
			return errInvalidTool.WithUserMsg("参数 " + p.Name + " 的 default 必须是布尔值")
		}
	}
	return nil
}
