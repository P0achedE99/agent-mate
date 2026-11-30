package tool

import (
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// TestValidateName 工具名规则与内置名保护。
func TestValidateName(t *testing.T) {
	good := []string{"weather", "_private", "get_stock_2", "a", strings.Repeat("x", 64)}
	for _, n := range good {
		if err := validateName(n); err != nil {
			t.Fatalf("%q 应合法: %v", n, err)
		}
	}
	bad := []string{"", "1abc", "has space", "has-dash", "has.dot", strings.Repeat("x", 65), "中文工具"}
	for _, n := range bad {
		if err := validateName(n); err == nil {
			t.Fatalf("%q 应不合法", n)
		}
	}
	for _, n := range []string{"web_search", "fetch_url", "get_current_time", "calculator", "get_weather"} {
		if err := validateName(n); errs.From(err).Code != 13102 {
			t.Fatalf("内置工具名 %q 应返回 13102: %v", n, err)
		}
	}
}

// TestValidateDefinitionPathRules path 占位符与参数声明的对应关系。
func TestValidateDefinitionPathRules(t *testing.T) {
	base := validDef()

	// path 引用未声明参数 → 422 指出参数名
	d := base
	d.Path = "/w/{city}"
	if err := validateDefinition(&d); err == nil || !strings.Contains(err.Error(), "city") {
		t.Fatalf("path 引用未声明参数应报错: %v", err)
	}

	// in:path 参数必须 required
	d = base
	d.Path = "/w/{city}"
	d.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InPath}}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("in:path 且非必填应报错")
	}

	// 合法：path 占位符对应必填 path 参数
	d = base
	d.Path = "/w/{city}"
	d.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InPath, Required: true}}
	if err := validateDefinition(&d); err != nil {
		t.Fatalf("合法定义不应报错: %v", err)
	}

	// 声明了 path 参数但 path 里没有占位符
	d = base
	d.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InPath, Required: true}}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("path 参数无占位符应报错")
	}

	// path 不以 / 开头
	d = base
	d.Path = "weather/{city}"
	d.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InPath, Required: true}}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("path 不以 / 开头应报错")
	}
}

// TestValidateDefinitionHeadersHeadersForbid 请求头规则：禁用头、注入、引用。
func TestValidateDefinitionHeadersForbid(t *testing.T) {
	cases := []struct {
		name    string
		headers []KVPair
	}{
		{"Host 禁用", []KVPair{{Name: "Host", Value: "evil.com"}}},
		{"小写 content-length 禁用", []KVPair{{Name: "content-length", Value: "0"}}},
		{"Transfer-Encoding 禁用", []KVPair{{Name: "Transfer-Encoding", Value: "chunked"}}},
		{"头值带换行", []KVPair{{Name: "X-A", Value: "v\r\nX-B: 1"}}},
		{"头名带冒号", []KVPair{{Name: "X:Bad", Value: "v"}}},
	}
	for _, tc := range cases {
		d := validDef()
		d.Headers = tc.headers
		if err := validateDefinition(&d); err == nil {
			t.Fatalf("%s 应报错", tc.name)
		}
	}
	// 头模板引用未声明参数 → 422 指出位置与参数名
	d := validDef()
	d.Headers = []KVPair{{Name: "X-Trace", Value: "{{trace}}"}}
	if err := validateDefinition(&d); err == nil || !strings.Contains(err.Error(), "trace") {
		t.Fatalf("头引用未声明参数应报错: %v", err)
	}
}

// TestValidateDefinitionBodyRules 请求体规则。
func TestValidateDefinitionBodyRules(t *testing.T) {
	d := validDef()
	d.Body = BodySpec{Type: BodyTypeJSON, Template: `{"a": {{a}}}`}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("裸占位符的 JSON 模板应报错（不是合法 JSON）")
	}

	d = validDef()
	d.Body = BodySpec{Type: BodyTypeJSON, Template: `{"a": "{{a}}"}`}
	if err := validateDefinition(&d); err == nil || !strings.Contains(err.Error(), "a") {
		t.Fatalf("JSON 模板引用未声明参数应报错: %v", err)
	}

	d = validDef()
	d.Body = BodySpec{Type: BodyTypeJSON, Template: "not-json"}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("非法 JSON 应报错")
	}

	d = validDef()
	d.Body = BodySpec{Type: BodyTypeNone, Template: "x"}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("type=none 时模板必须为空")
	}

	// 合法 JSON 模板（占位符在字符串里）
	d = validDef()
	d.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InBody}}
	d.Body = BodySpec{Type: BodyTypeJSON, Template: `{"city": "{{city}}"}`}
	if err := validateDefinition(&d); err != nil {
		t.Fatalf("合法 JSON 模板应通过: %v", err)
	}
}

// TestValidateDefinitionMisc 其余字段规则与缺省值。
func TestValidateDefinitionMisc(t *testing.T) {
	// 非法 method
	d := validDef()
	d.Method = "TRACE"
	if err := validateDefinition(&d); err == nil {
		t.Fatal("非法 method 应报错")
	}

	// 非法 base_url
	d = validDef()
	d.BaseURL = "ftp://x.example.com"
	if err := validateDefinition(&d); err == nil {
		t.Fatal("非 http(s) base_url 应报错")
	}
	d = validDef()
	d.BaseURL = "not a url"
	if err := validateDefinition(&d); err == nil {
		t.Fatal("无主机名 base_url 应报错")
	}

	// auth 规则
	d = validDef()
	d.Auth = AuthSpec{Type: AuthHeader}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("auth=header 缺 header_name 应报错")
	}
	d = validDef()
	d.Auth = AuthSpec{Type: AuthQuery, QueryName: "a b"}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("query_name 带空格应报错")
	}
	d = validDef()
	d.Auth = AuthSpec{Type: AuthQuery, QueryName: "api-key"}
	if err := validateDefinition(&d); err != nil {
		t.Fatalf("合法 query 鉴权应通过: %v", err)
	}

	// timeout 越界与缺省
	d = validDef()
	d.TimeoutMS = 500
	if err := validateDefinition(&d); err == nil {
		t.Fatal("timeout 低于 1000 应报错")
	}
	d = validDef()
	d.TimeoutMS = 40000
	if err := validateDefinition(&d); err == nil {
		t.Fatal("timeout 高于 30000 应报错")
	}
	d = validDef()
	d.TimeoutMS = 0
	if err := validateDefinition(&d); err != nil || d.TimeoutMS != defaultTimeoutMS {
		t.Fatalf("timeout 缺省应为 %d: %v %d", defaultTimeoutMS, err, d.TimeoutMS)
	}

	// base_url 尾部斜杠被规范化
	d = validDef()
	d.BaseURL = "https://api.example.com/v1/"
	if err := validateDefinition(&d); err != nil || d.BaseURL != "https://api.example.com/v1" {
		t.Fatalf("尾部斜杠应被去掉: %v %s", err, d.BaseURL)
	}

	// 参数默认值类型不吻合
	d = validDef()
	d.Params = []ToolParameter{{Name: "n", Type: ParamInteger, In: InQuery, Default: "x"}}
	if err := validateDefinition(&d); err == nil || !strings.Contains(err.Error(), "n") {
		t.Fatalf("default 类型不符应报错: %v", err)
	}
	d = validDef()
	d.Params = []ToolParameter{{Name: "s", Type: ParamString, In: InQuery, Default: "ok"}}
	if err := validateDefinition(&d); err != nil {
		t.Fatalf("default 类型吻合应通过: %v", err)
	}

	// 重复参数名
	d = validDef()
	d.Params = []ToolParameter{
		{Name: "a", Type: ParamString, In: InQuery},
		{Name: "a", Type: ParamString, In: InQuery},
	}
	if err := validateDefinition(&d); err == nil {
		t.Fatal("重复参数名应报错")
	}
}
