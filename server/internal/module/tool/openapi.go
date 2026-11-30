package tool

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxDocumentBytes 导入文档的体积上限（1 MiB，与网关的请求体上限一致）。
const maxDocumentBytes = 1 << 20

// maxCandidates 一个文档最多产出的候选数；超出直接报错而不是截断——
// 用户要的是「挑着导入」，静默丢掉后面的操作会让他以为导完了。
const maxCandidates = 50

// importMethods 是会生成候选的 HTTP 方法。
var importMethods = []string{MethodGet, MethodPost, MethodPut, MethodPatch, MethodDelete}

// nameCharsRe 清洗工具/参数名用：合法字符以外的全部换成下划线。
var nameCharsRe = regexp.MustCompile(`[^A-Za-z0-9_]`)

// importOpenAPI 解析 OpenAPI 3.x（兼容 Swagger 2.x）文档文本，产出工具候选。
// 只解析不落库：用户挑选后逐个走创建接口。
func importOpenAPI(document string) ([]ToolCandidate, error) {
	if len(document) > maxDocumentBytes {
		return nil, errImportInvalid.WithUserMsg("文档超过 1 MiB，无法导入")
	}
	root, err := parseDocument(document)
	if err != nil {
		return nil, err
	}
	// 版本字段与 paths 是 OpenAPI 文档的最低要求，缺了就明确指出字段名
	version, hasVersion := root["openapi"].(string)
	if !hasVersion || !strings.HasPrefix(strings.TrimSpace(version), "3") {
		if _, isSwagger := root["swagger"]; !isSwagger {
			return nil, errImportInvalid.WithUserMsg("缺少 openapi（或 swagger）版本字段，不是合法的 OpenAPI 文档")
		}
	}
	paths, ok := root["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		return nil, errImportInvalid.WithUserMsg("缺少 paths 字段或 paths 不是对象，不是合法的 OpenAPI 文档")
	}

	cands := make([]ToolCandidate, 0, 16)
	nameSeen := map[string]struct{}{}
	for pathTemplate, itemAny := range paths {
		item := asMap(derefNode(root, itemAny, 0))
		for _, method := range importMethods {
			opAny, ok := item[strings.ToLower(method)]
			if !ok {
				continue
			}
			op := asMap(derefNode(root, opAny, 0))
			opID, _ := op["operationId"].(string)
			summary, _ := op["summary"].(string)
			// 没有 operationId 也没有 summary 的操作没有可用的命名来源，跳过
			if strings.TrimSpace(opID) == "" && strings.TrimSpace(summary) == "" {
				continue
			}
			if len(cands) >= maxCandidates {
				return nil, errTooManyCands.WithUserMsg("文档包含超过 " + strconv.Itoa(maxCandidates) + " 个可导入的操作（当前已解析 " + strconv.Itoa(len(cands)+1) + " 个），请拆分后再导入")
			}
			cand := buildCandidate(root, item, op, method, pathTemplate, opID, summary, nameSeen)
			cands = append(cands, cand)
		}
	}
	return cands, nil
}

// buildCandidate 把单个操作换算成工具候选。
func buildCandidate(root, pathItem, op map[string]any, method, pathTemplate, opID, summary string, nameSeen map[string]struct{}) ToolCandidate {
	baseName := opID
	if strings.TrimSpace(baseName) == "" {
		baseName = summary
	}
	name := uniqueName(sanitizeName(baseName), nameSeen)

	displayName := summary
	if strings.TrimSpace(displayName) == "" {
		displayName = opID
	}
	displayName = truncate(displayName, 128)

	description := truncate(strOr(op["description"], ""), 1024)

	def := ToolDefinition{
		BaseURL:   firstServer(root, pathItem, op),
		Method:    strings.ToUpper(method),
		Path:      pathTemplate,
		Body:      BodySpec{Type: BodyTypeNone},
		Auth:      AuthSpec{Type: AuthNone},
		TimeoutMS: defaultTimeoutMS,
	}

	// 参数：操作级覆盖路径级（OpenAPI 语义），$ref 在 deref 时已展开
	seen := map[string]struct{}{}
	params := make([]ToolParameter, 0, 8)
	for _, src := range []any{pathItem["parameters"], op["parameters"]} {
		list, ok := src.([]any)
		if !ok {
			continue
		}
		for _, pAny := range list {
			p := asMap(derefNode(root, pAny, 0))
			param, ok := paramOfDoc(root, p)
			if !ok {
				continue
			}
			key := param.In + "|" + param.Name
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			params = append(params, param)
		}
	}

	// 请求体：OpenAPI 3 的 requestBody；Swagger 2 的 in:body 参数
	bodyNote := ""
	if rb := asMap(derefNode(root, op["requestBody"], 0)); rb != nil {
		params, def.Body, bodyNote = bodyFromContent(root, asMap(rb["content"]), params, nameSeen)
	} else {
		// Swagger 2：in:body 参数承载请求体 schema
		if opParams, ok := op["parameters"].([]any); ok {
			for _, pAny := range opParams {
				p := asMap(derefNode(root, pAny, 0))
				if strOr(p["in"], "") != "body" {
					continue
				}
				mt := map[string]any{"application/json": map[string]any{"schema": p["schema"]}}
				params, def.Body, bodyNote = bodyFromContent(root, mt, params, nameSeen)
				break
			}
		}
	}

	def.Params = params
	auth, note := authOfDoc(root, op)
	def.Auth = auth
	if note != "" {
		description = strings.TrimSpace(note + " " + description)
	}
	if bodyNote != "" {
		description = strings.TrimSpace(description + " " + bodyNote)
	}

	return ToolCandidate{
		Name:        name,
		DisplayName: displayName,
		Description: description,
		Definition:  def,
	}
}

// paramOfDoc 把文档参数对象换算成工具参数声明。
func paramOfDoc(root map[string]any, p map[string]any) (ToolParameter, bool) {
	name := strOr(p["name"], "")
	in := strOr(p["in"], "")
	if name == "" || in == "" {
		return ToolParameter{}, false
	}
	schema := asMap(derefNode(root, p["schema"], 0))
	if schema == nil {
		schema = p // Swagger 2 的类型直接写在参数对象上
	}
	required, _ := p["required"].(bool)
	return ToolParameter{
		Name:        sanitizeName(name),
		Type:        paramTypeOf(schema),
		Required:    required || in == InPath,
		Description: truncate(strOr(p["description"], ""), 500),
		In:          in,
	}, true
}

// bodyFromContent 从 requestBody 的 content 里取 JSON 或表单 schema，拍平成
// 参数并生成请求体模板。返回追加后的参数清单、请求体定义与给描述的附注。
func bodyFromContent(root map[string]any, content map[string]any, params []ToolParameter, nameSeen map[string]struct{}) ([]ToolParameter, BodySpec, string) {
	if len(content) == 0 {
		return params, BodySpec{Type: BodyTypeNone}, ""
	}
	var schemaAny any
	isForm := false
	if mt := asMap(content["application/json"]); mt != nil {
		schemaAny = mt["schema"]
	} else if mt := asMap(content["application/x-www-form-urlencoded"]); mt != nil {
		schemaAny = mt["schema"]
		isForm = true
	} else {
		return params, BodySpec{Type: BodyTypeNone},
			"注意：请求体的媒体类型不是 JSON 或表单，未自动生成请求体模板。"
	}
	schema := asMap(derefNode(root, schemaAny, 0))
	if schema == nil {
		return params, BodySpec{Type: BodyTypeNone}, ""
	}
	existing := map[string]struct{}{}
	for _, p := range params {
		existing[p.Name] = struct{}{}
	}
	requiredNames := requiredSet(schema)
	tree := map[string]any{}
	flatten(root, schema, "", requiredNames, existing, &params, tree, isForm)
	b, err := json.Marshal(tree)
	if err != nil {
		return params, BodySpec{Type: BodyTypeNone}, ""
	}
	if isForm {
		// 表单体是平文本：只把顶层叶子拼成键值对（嵌套结构拍平的参数
		// 已在清单里声明，模板里塞不下嵌套，留给用户手动调整）
		parts := make([]string, 0, len(params))
		for _, p := range params {
			if p.In != InBody {
				continue
			}
			parts = append(parts, p.Name+"={{"+p.Name+"}}")
		}
		return params, BodySpec{Type: BodyTypeForm, Template: strings.Join(parts, "&")}, ""
	}
	if len(tree) == 0 {
		return params, BodySpec{Type: BodyTypeNone}, ""
	}
	return params, BodySpec{Type: BodyTypeJSON, Template: string(b)}, ""
}

// flatten 递归拍平 schema 的属性：嵌套对象展开成 a.b 形式（参数名清洗成
// a_b，描述里保留原名），叶子按类型映射，模板树同步挂占位符。tree 是当前
// 层级的模板子树，嵌套对象会建新的子树并传下去。
func flatten(root, schema map[string]any, prefix string, requiredNames map[string]bool,
	existing map[string]struct{}, params *[]ToolParameter, tree map[string]any, isForm bool) {
	props, _ := schema["properties"].(map[string]any)
	for propName, propAny := range props {
		prop := asMap(derefNode(root, propAny, 0))
		if prop == nil {
			continue
		}
		fullName := propName
		if prefix != "" {
			fullName = prefix + "." + propName
		}
		// 嵌套对象继续拍平（多层对象同样处理），数组与非对象叶子是终点
		if strOr(prop["type"], "") == "object" && len(asMap(prop["properties"])) > 0 && !isForm {
			sub := map[string]any{}
			tree[sanitizeName(propName)] = sub
			flatten(root, prop, fullName, requiredNames, existing, params, sub, isForm)
			continue
		}
		safe := uniqueName(sanitizeName(fullName), existing)
		existing[safe] = struct{}{}
		desc := truncate(strOr(prop["description"], ""), 400)
		if fullName != safe {
			note := "原名 " + fullName
			if t := strOr(prop["type"], ""); t != "" && t != "string" {
				note += "，类型 " + t + "（按字符串处理）"
			}
			desc = truncate(strings.TrimSpace(desc+"（"+note+"）"), 500)
		}
		*params = append(*params, ToolParameter{
			Name:        safe,
			Type:        paramTypeOf(prop),
			Required:    requiredNames[propName],
			Description: desc,
			In:          InBody,
		})
		tree[sanitizeName(propName)] = "{{" + safe + "}}"
	}
}

// paramTypeOf 把 schema 的 type 映射成参数类型：非基本类型的都按字符串。
func paramTypeOf(schema map[string]any) string {
	switch strOr(schema["type"], "") {
	case "integer":
		return ParamInteger
	case "number":
		return ParamNumber
	case "boolean":
		return ParamBoolean
	}
	return ParamString
}

// requiredSet 取 schema.required 里的属性名集合。
func requiredSet(schema map[string]any) map[string]bool {
	out := map[string]bool{}
	if list, ok := schema["required"].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				out[s] = true
			}
		}
	}
	return out
}

// authOfDoc 把文档的 security 声明映射到工具鉴权；无法映射的方案返回说明
// 文案（拼到描述开头）。文档没有 security 时按无鉴权。
func authOfDoc(root map[string]any, op map[string]any) (AuthSpec, string) {
	secAny, ok := op["security"]
	if !ok {
		secAny = root["security"]
	}
	list, ok := secAny.([]any)
	if !ok {
		return AuthSpec{Type: AuthNone}, ""
	}
	if len(list) == 0 {
		return AuthSpec{Type: AuthNone}, "" // 空数组 = 该操作不需要鉴权
	}
	schemes := docSecuritySchemes(root)
	for _, reqAny := range list {
		req, ok := reqAny.(map[string]any)
		if !ok || len(req) == 0 {
			continue
		}
		for schemeName := range req {
			scheme := asMap(derefNode(root, schemes[schemeName], 0))
			if scheme == nil {
				continue
			}
			t := strOr(scheme["type"], "")
			switch t {
			case "http":
				if strOr(scheme["scheme"], "") == "bearer" {
					return AuthSpec{Type: AuthBearer}, ""
				}
				return AuthSpec{Type: AuthNone},
					"注意：文档声明的鉴权方式（http " + strOr(scheme["scheme"], "?") + "）无法自动映射，请手动补充。"
			case "apiKey":
				// 实际的请求头/查询参数名取 scheme.name，缺省退回方案名
				actual := strOr(scheme["name"], schemeName)
				switch strOr(scheme["in"], "") {
				case "header":
					return AuthSpec{Type: AuthHeader, HeaderName: actual}, ""
				case "query":
					return AuthSpec{Type: AuthQuery, QueryName: actual}, ""
				}
				return AuthSpec{Type: AuthNone},
					"注意：文档声明的鉴权方式（apiKey 放在 " + strOr(scheme["in"], "?") + " 里）无法自动映射，请手动补充。"
			default:
				return AuthSpec{Type: AuthNone},
					"注意：文档声明的鉴权方式（" + t + "）无法自动映射，请手动补充。"
			}
		}
	}
	return AuthSpec{Type: AuthNone}, ""
}

// docSecuritySchemes 取文档的鉴权方案表（OpenAPI 3 与 Swagger 2 两个位置）。
func docSecuritySchemes(root map[string]any) map[string]any {
	if comps := asMap(root["components"]); comps != nil {
		if s := asMap(comps["securitySchemes"]); s != nil {
			return s
		}
	}
	if s := asMap(root["securityDefinitions"]); s != nil {
		return s
	}
	return map[string]any{}
}

// firstServer 取操作/路径/文档三层里第一个 servers[].url，去掉末尾斜杠。
// 带服务变量的模板地址原样保留，导入是草稿语义，用户可改。
func firstServer(root, pathItem, op map[string]any) string {
	for _, src := range []any{op["servers"], pathItem["servers"], root["servers"]} {
		list, ok := src.([]any)
		if !ok || len(list) == 0 {
			continue
		}
		if s := asMap(derefNode(root, list[0], 0)); s != nil {
			u := strOr(s["url"], "")
			return strings.TrimRight(strings.TrimSpace(u), "/")
		}
	}
	return ""
}

// parseDocument 解析 JSON 或 YAML 文本并归一成 JSON 风格的通用结构
// （map/slice/string/float64/bool）。
func parseDocument(document string) (map[string]any, error) {
	var root map[string]any
	if err := json.Unmarshal([]byte(document), &root); err != nil {
		var y any
		if yerr := yaml.Unmarshal([]byte(document), &y); yerr != nil {
			return nil, errImportInvalid.WithUserMsg("文档不是合法的 JSON 或 YAML 文本")
		}
		normalized := normalizeValue(y)
		var ok bool
		if root, ok = normalized.(map[string]any); !ok {
			return nil, errImportInvalid.WithUserMsg("文档顶层必须是对象")
		}
	}
	if root == nil {
		return nil, errImportInvalid.WithUserMsg("文档顶层必须是对象")
	}
	return root, nil
}

// normalizeValue 把 YAML 解析出来的结构归一成 JSON 风格：键统一成字符串、
// 整数统一成 float64（与 encoding/json 的行为一致，后续处理只写一套）。
func normalizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = normalizeValue(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[fmt.Sprint(k)] = normalizeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = normalizeValue(item)
		}
		return out
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case float32:
		return float64(t)
	}
	return v
}

// derefNode 解析文档内的 $ref（仅支持 "#/..." 形式的文档内引用，带深度
// 上限防循环引用）。非引用或解析不到时原样返回。
func derefNode(root map[string]any, node any, depth int) any {
	if depth > 10 {
		return node
	}
	m, ok := node.(map[string]any)
	if !ok {
		return node
	}
	ref, ok := m["$ref"].(string)
	if !ok || !strings.HasPrefix(ref, "#/") {
		return node
	}
	cur := any(root)
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(part, "~1", "/")
		part = strings.ReplaceAll(part, "~0", "~")
		cm, ok := cur.(map[string]any)
		if !ok {
			return node
		}
		cur = cm[part]
		if cur == nil {
			return node
		}
	}
	return derefNode(root, cur, depth+1)
}

// asMap nil 安全的 map 断言。
func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// strOr 断言字符串，失败给默认值。
func strOr(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

// sanitizeName 清洗成合法工具/参数名：非法字符换下划线、去首尾下划线、
// 数字开头补下划线、截到 64 字符；清洗完为空给占位名。
func sanitizeName(s string) string {
	s = strings.Trim(nameCharsRe.ReplaceAllString(strings.TrimSpace(s), "_"), "_")
	if len(s) > 0 && s[0] >= '0' && s[0] <= '9' {
		s = "_" + s
	}
	s = truncate(s, 64)
	if s == "" {
		s = "tool"
	}
	return s
}

// uniqueName 在 seen 集合内取不重名：重名自动加序号（name_2、name_3…），
// 并把结果登记进 seen。
func uniqueName(base string, seen map[string]struct{}) string {
	name := base
	for i := 2; ; i++ {
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			return name
		}
		suffix := "_" + strconv.Itoa(i)
		name = truncate(base, 64-len(suffix)) + suffix
	}
}

// truncate 按 UTF-8 字符边界截断到 n 个字符。
func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}
