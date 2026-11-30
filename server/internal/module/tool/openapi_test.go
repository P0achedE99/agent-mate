package tool

import (
	"strconv"
	"strings"
	"testing"
)

// sampleOpenAPIJSON 是带 $ref 参数、requestBody 嵌套 schema 与鉴权声明的样例
// 文档（JSON 形态）。
const sampleOpenAPIJSON = `{
  "openapi": "3.0.3",
  "info": {"title": "天气", "version": "1.0"},
  "servers": [{"url": "https://api.weather.example/"}],
  "components": {
    "parameters": {
      "LimitParam": {
        "name": "limit", "in": "query", "required": false,
        "description": "返回条数",
        "schema": {"type": "integer"}
      }
    },
    "securitySchemes": {
      "bearerAuth": {"type": "http", "scheme": "bearer"},
      "keyHeader": {"type": "apiKey", "in": "header", "name": "X-Api-Key"},
      "keyQuery": {"type": "apiKey", "in": "query", "name": "key"},
      "basicAuth": {"type": "http", "scheme": "basic"},
      "oauth": {"type": "oauth2"}
    }
  },
  "paths": {
    "/weather/{city}": {
      "parameters": [
        {"$ref": "#/components/parameters/LimitParam"}
      ],
      "get": {
        "operationId": "get.weather",
        "summary": "查询天气",
        "description": "按城市查当前天气",
        "security": [{"bearerAuth": []}],
        "parameters": [
          {"name": "city", "in": "path", "required": true, "schema": {"type": "string"}}
        ],
        "responses": {"200": {"description": "ok"}}
      }
    },
    "/reports": {
      "post": {
        "operationId": "createReport",
        "summary": "创建报告",
        "security": [{"keyHeader": []}],
        "requestBody": {
          "required": true,
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "required": ["title"],
                "properties": {
                  "title": {"type": "string", "description": "标题"},
                  "count": {"type": "integer"},
                  "address": {
                    "type": "object",
                    "properties": {
                      "city": {"type": "string"},
                      "geo": {"type": "object", "properties": {"lat": {"type": "number"}}}
                    }
                  }
                }
              }
            }
          }
        },
        "responses": {"201": {"description": "created"}}
      }
    },
    "/search": {
      "get": {
        "operationId": "search",
        "summary": "搜索",
        "security": [{"keyQuery": []}],
        "parameters": [{"name": "q", "in": "query", "required": true, "schema": {"type": "string"}}],
        "responses": {"200": {"description": "ok"}}
      }
    },
    "/admin": {
      "get": {
        "operationId": "adminPing",
        "security": [{"basicAuth": []}],
        "responses": {"200": {"description": "ok"}}
      }
    },
    "/oauth": {
      "get": {
        "operationId": "oauthPing",
        "security": [{"oauth": []}],
        "responses": {"200": {"description": "ok"}}
      }
    },
    "/no-op": {
      "get": {
        "description": "没有 operationId 与 summary，不产生候选",
        "responses": {"200": {"description": "ok"}}
      }
    }
  }
}`

// TestImportOpenAPIJSON JSON 文档：候选、$ref 参数、鉴权映射、请求体拍平。
func TestImportOpenAPIJSON(t *testing.T) {
	cands, err := importOpenAPI(sampleOpenAPIJSON)
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}
	byName := map[string]ToolCandidate{}
	for _, c := range cands {
		byName[c.Name] = c
	}
	// 没有命名来源的 /no-op 不产生候选
	if len(cands) != 5 {
		t.Fatalf("应有 5 个候选: %d", len(cands))
	}

	// get.weather：$ref 参数 + path 参数 + bearer 鉴权 + servers 去尾斜杠
	c, ok := byName["get_weather"]
	if !ok {
		t.Fatalf("应有 get_weather: %v", namesOf(cands))
	}
	if c.DisplayName != "查询天气" || c.Definition.Method != MethodGet ||
		c.Definition.Path != "/weather/{city}" {
		t.Fatalf("候选字段不对: %+v", c)
	}
	if c.Definition.BaseURL != "https://api.weather.example" {
		t.Fatalf("base_url 应去尾斜杠: %s", c.Definition.BaseURL)
	}
	if c.Definition.Auth.Type != AuthBearer {
		t.Fatalf("bearer 鉴权应映射: %+v", c.Definition.Auth)
	}
	if c.Description != "按城市查当前天气" {
		t.Fatalf("描述不对: %s", c.Description)
	}
	hasCity, hasLimit := false, false
	for _, p := range c.Definition.Params {
		if p.Name == "city" && p.In == InPath && p.Required {
			hasCity = true
		}
		if p.Name == "limit" && p.In == InQuery && p.Type == ParamInteger {
			hasLimit = true
		}
	}
	if !hasCity || !hasLimit {
		t.Fatalf("参数应含 city(path) 与 limit($ref): %+v", c.Definition.Params)
	}

	// createReport：requestBody 拍平 + header apiKey
	r, ok := byName["createReport"]
	if !ok {
		t.Fatalf("应有 createReport: %v", namesOf(cands))
	}
	if r.Definition.Body.Type != BodyTypeJSON {
		t.Fatalf("应有 JSON 体: %+v", r.Definition.Body)
	}
	if !strings.Contains(r.Definition.Body.Template, `"title":"{{title}}"`) {
		t.Fatalf("模板应有 title 占位: %s", r.Definition.Body.Template)
	}
	if !strings.Contains(r.Definition.Body.Template, `"city":"{{address_city}}"`) {
		t.Fatalf("嵌套应拍平: %s", r.Definition.Body.Template)
	}
	if !strings.Contains(r.Definition.Body.Template, `"lat":"{{address_geo_lat}}"`) {
		t.Fatalf("多层嵌套应拍平: %s", r.Definition.Body.Template)
	}
	if r.Definition.Auth.Type != AuthHeader || r.Definition.Auth.HeaderName != "X-Api-Key" {
		t.Fatalf("apiKey in header 应映射到 scheme.name: %+v", r.Definition.Auth)
	}
	var addrDesc string
	for _, p := range r.Definition.Params {
		if p.Name == "address_city" {
			addrDesc = p.Description
		}
		if p.Name == "title" && !p.Required {
			t.Fatal("required 里的 title 应必填")
		}
	}
	if !strings.Contains(addrDesc, "address.city") {
		t.Fatalf("拍平参数的说明应写清原名: %q", addrDesc)
	}

	// search：query apiKey
	s, ok := byName["search"]
	if !ok {
		t.Fatalf("应有 search: %v", namesOf(cands))
	}
	if s.Definition.Auth.Type != AuthQuery || s.Definition.Auth.QueryName != "key" {
		t.Fatalf("apiKey in query 应映射: %+v", s.Definition.Auth)
	}

	// adminPing / oauthPing：不可映射 → none + 描述前缀说明
	a := byName["adminPing"]
	if a.Definition.Auth.Type != AuthNone || !strings.Contains(a.Description, "无法自动映射") {
		t.Fatalf("basic 应映射为 none 并注明: %+v | %s", a.Definition.Auth, a.Description)
	}
	o := byName["oauthPing"]
	if o.Definition.Auth.Type != AuthNone || !strings.Contains(o.Description, "oauth2") {
		t.Fatalf("oauth2 应映射为 none 并注明: %+v | %s", o.Definition.Auth, o.Description)
	}
}

// sampleOpenAPIYAML 同一份文档的 YAML 形态（键序不同，覆盖 YAML 解析）。
const sampleOpenAPIYAML = `
openapi: 3.1.0
info:
  title: 天气
  version: "1.0"
servers:
  - url: https://api.weather.example
paths:
  /weather/{city}:
    get:
      operationId: get_weather_yaml
      summary: 查询天气
      parameters:
        - name: city
          in: path
          required: true
          schema:
            type: string
      responses:
        "200":
          description: ok
`

// TestImportOpenAPIYAML YAML 文档解析。
func TestImportOpenAPIYAML(t *testing.T) {
	cands, err := importOpenAPI(sampleOpenAPIYAML)
	if err != nil {
		t.Fatalf("YAML 导入失败: %v", err)
	}
	if len(cands) != 1 || cands[0].Name != "get_weather_yaml" {
		t.Fatalf("候选不对: %+v", cands)
	}
	if cands[0].Definition.BaseURL != "https://api.weather.example" {
		t.Fatalf("base_url 不对: %s", cands[0].Definition.BaseURL)
	}
	if cands[0].Definition.Params[0].Name != "city" {
		t.Fatalf("参数不对: %+v", cands[0].Definition.Params)
	}
}

// TestImportOpenAPIInvalid 非法文档 422 并指出字段名。
func TestImportOpenAPIInvalid(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{"缺版本字段", `{"paths": {"/a": {"get": {"summary": "x"}}}}`, "openapi"},
		{"缺 paths", `{"openapi": "3.0.0"}`, "paths"},
		{"paths 不是对象", `{"openapi": "3.0.0", "paths": []}`, "paths"},
		{"不是 JSON/YAML", "{{{", "JSON 或 YAML"},
		{"顶层不是对象", `"[1,2,3]"`, "对象"},
	}
	for _, tc := range cases {
		_, err := importOpenAPI(tc.doc)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s 应报错并含 %q: %v", tc.name, tc.want, err)
		}
	}
}

// TestImportOpenAPIDocTooLarge 超过 1 MiB 的文档 422。
func TestImportOpenAPIDocTooLarge(t *testing.T) {
	doc := `{"openapi": "3.0.0", "paths": {"/a": {"get": {"summary": "x"}}}, "pad": "` +
		strings.Repeat("x", 1<<20) + `"}`
	if _, err := importOpenAPI(doc); err == nil || !strings.Contains(err.Error(), "1 MiB") {
		t.Fatalf("超大文档应报错: %v", err)
	}
}

// TestImportOpenAPITooManyCandidates 超过 50 个候选 422 并说明数量。
func TestImportOpenAPITooManyCandidates(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"openapi": "3.0.0", "paths": {`)
	for i := 0; i < 60; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		n := itoaOf(i)
		b.WriteString(`"/p` + n + `": {"get": {"operationId": "op` + n + `"}}`)
	}
	b.WriteString(`}}`)
	_, err := importOpenAPI(b.String())
	if err == nil || !strings.Contains(err.Error(), "50") {
		t.Fatalf("超过 50 个候选应报错并说明数量: %v", err)
	}
}

// TestImportOpenAPINameDedup 重名候选自动加序号。
func TestImportOpenAPINameDedup(t *testing.T) {
	doc := `{"openapi": "3.0.0", "paths": {
		"/a": {"get": {"operationId": "same.name", "responses": {}}},
		"/b": {"get": {"operationId": "same.name", "responses": {}}},
		"/c": {"get": {"operationId": "same.name", "responses": {}}}
	}}`
	cands, err := importOpenAPI(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 3 {
		t.Fatalf("应有 3 个候选: %d", len(cands))
	}
	if cands[0].Name != "same_name" || cands[1].Name != "same_name_2" || cands[2].Name != "same_name_3" {
		t.Fatalf("重名应加序号: %v", namesOf(cands))
	}
}

// TestSanitizeName 名称清洗规则。
func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"get.weather":   "get_weather",
		"Create Report": "Create_Report",
		"获取天气":          "tool",
		"1st":           "_1st",
		"p$&x":          "p__x",
		"":              "tool",
		"___":           "tool",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Fatalf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sanitizeName(strings.Repeat("a", 100)); len(got) != 64 {
		t.Fatalf("超长应截到 64: %d", len(got))
	}
}

// namesOf 候选名清单（测试断言用）。
func namesOf(cands []ToolCandidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.Name)
	}
	return out
}

// itoaOf 测试里的 int 转字符串。
func itoaOf(i int) string {
	return strconv.Itoa(i)
}
