package tool

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// execEnv 是执行器测试的假上游 + 可注入执行器。
//   - upstream 是 httptest 服务（环回地址，真实公网校验必拒）；
//   - exec 注入了 allowIP（一律放行）与 resolver（把公网样式域名 api.example.test
//     指到假上游的环回地址），其余流程（解析→校验→拨校验过的 IP）原样走，
//     Host 头保持原主机名可供上游断言。
type execEnv struct {
	upstream *httptest.Server
	exec     *Executor
}

// newExecEnv 建假上游与注入版执行器。
func newExecEnv(t *testing.T, handler http.HandlerFunc) *execEnv {
	t.Helper()
	up := httptest.NewServer(handler)
	t.Cleanup(up.Close)
	host := up.Listener.Addr().String() // 127.0.0.1:port
	pipeHost, pipePort, _ := net.SplitHostPort(host)
	e := NewExecutor(newNopLogger(t))
	e.allowIP = func(net.IP) bool { return true } // 测试放宽公网判定：假上游在环回
	e.resolve = func(context.Context, string) ([]net.IP, error) {
		ip := net.ParseIP(pipeHost)
		return []net.IP{ip}, nil
	}
	_ = pipePort
	return &execEnv{upstream: up, exec: e}
}

// baseWithHost 返回以 api.example.test:port 为 host 的上游地址（公网样式
// 域名，端口取假上游真实端口）。
func (env *execEnv) baseWithHost() string {
	_, port, _ := net.SplitHostPort(env.upstream.Listener.Addr().String())
	return "http://api.example.test:" + port
}

// denyEnv 返回生产形态的执行器（真实公网校验、真实解析）。
func denyEnv(t *testing.T) *Executor {
	return NewExecutor(newNopLogger(t))
}

// TestExecuteDeniedLoopback 直接写内网地址（环回）必须被拒绝：生产形态执行器
// 连 httptest 的 127.0.0.1 地址，结果 success=false、说明为固定文案，
// 且请求根本不会到达上游。
func TestExecuteDeniedLoopback(t *testing.T) {
	hit := false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	e := denyEnv(t)
	def := validDef()
	def.BaseURL = up.URL // httptest 地址就是 http://127.0.0.1:port
	def.Method = MethodGet
	res, err := e.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatalf("拒绝应是结果不是错误: %v", err)
	}
	if res.Success {
		t.Fatalf("内网地址应拒绝: %+v", res)
	}
	if res.ErrorMessage == nil || *res.ErrorMessage != errFixedDenied {
		t.Fatalf("拒绝说明应为固定文案: %v", res.ErrorMessage)
	}
	if hit {
		t.Fatal("请求不应到达内网上游")
	}
}

// TestExecuteDeniedPrivateAndLinkLocal 内网段与链路本地段（含云元数据
// 169.254.169.254）一律拒绝。
func TestExecuteDeniedPrivateAndLinkLocal(t *testing.T) {
	for _, host := range []string{
		"10.1.2.3", "192.168.1.1", "172.16.0.9",
		"169.254.169.254", "100.100.100.200", "[fd00::1]", "0.0.0.0",
	} {
		e := denyEnv(t)
		def := validDef()
		def.BaseURL = "http://" + host + "/x"
		res, err := e.Execute(context.Background(), &def, "", nil)
		if err != nil {
			t.Fatalf("%s 拒绝应是结果不是错误: %v", host, err)
		}
		if res.Success || res.ErrorMessage == nil || *res.ErrorMessage != errFixedDenied {
			t.Fatalf("%s 应被拒绝且文案固定: %+v", host, res)
		}
	}
}

// TestExecuteDeniedMetadataHost 云元数据主机名按主机名拦下。
func TestExecuteDeniedMetadataHost(t *testing.T) {
	e := denyEnv(t)
	def := validDef()
	def.BaseURL = "http://metadata.google.internal/computeMetadata/v1/"
	res, err := e.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Success || res.ErrorMessage == nil || *res.ErrorMessage != errFixedDenied {
		t.Fatalf("元数据主机应被拒绝: %+v", res)
	}
}

// TestExecuteDeniedUnresolvableHost 域名解析失败与拒绝同一文案。
func TestExecuteDeniedUnresolvableHost(t *testing.T) {
	e := denyEnv(t)
	def := validDef()
	def.BaseURL = "http://this-host-does-not-exist.invalid/x"
	res, err := e.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Success || res.ErrorMessage == nil || *res.ErrorMessage != errFixedDenied {
		t.Fatalf("解析失败应同一文案: %+v", res)
	}
}

// TestExecuteDeniedPartialPrivateResolution 域名解析结果里只要有一个内网
// 地址就整体拒绝（不能只校验第一个）。
func TestExecuteDeniedPartialPrivateResolution(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	loopIP, _, _ := net.SplitHostPort(up.Listener.Addr().String())

	e := denyEnv(t)
	e.resolve = func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP(loopIP), net.ParseIP("203.0.113.9")}, nil
	}
	// 注意：resolve 注入了（环回+公网），但 allowIP 用真实公网判定 → 环回被拒
	def := validDef()
	def.BaseURL = "http://mixed.example.test/x"
	res, err := e.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Success || res.ErrorMessage == nil || *res.ErrorMessage != errFixedDenied {
		t.Fatalf("解析结果含内网地址应整体拒绝: %+v", res)
	}
}

// TestExecuteAllowedPathViaInjectedResolver 允许路径：注入的解析器把公网
// 样式域名指到 httptest 服务，请求按校验过的 IP 建连、Host 头保持原主机名、
// 结果 success=true。
func TestExecuteAllowedPathViaInjectedResolver(t *testing.T) {
	var gotHost, gotPath, gotRawPath, gotQuery string
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotPath = r.URL.Path
		gotRawPath = r.URL.EscapedPath() // 发出去的线上形态（编码后）
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"temp": 26}`))
	})

	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Method = MethodGet
	def.Path = "/weather/{{city}}"
	def.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InPath, Required: true}}
	def.Query = []KVPair{{Name: "unit", Value: "{{unit}}"}}
	def.Params = append(def.Params, ToolParameter{Name: "unit", Type: ParamString, In: InQuery})

	res, err := env.exec.Execute(context.Background(), &def, "",
		map[string]any{"city": "北京", "unit": "celsius"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Success || res.StatusCode == nil || *res.StatusCode != http.StatusOK {
		t.Fatalf("允许路径应成功: %+v", res)
	}
	if gotHost == "" || !strings.HasPrefix(gotHost, "api.example.test:") {
		t.Fatalf("Host 头应保持原主机名: %q", gotHost)
	}
	if gotPath != "/weather/北京" {
		t.Fatalf("path 应替换: %q", gotPath)
	}
	if gotRawPath == "" || !strings.Contains(gotRawPath, "%E5%8C%97") {
		t.Fatalf("中文应按百分号编码发送: %q", gotRawPath)
	}
	if gotQuery != "unit=celsius" {
		t.Fatalf("query 不对: %q", gotQuery)
	}
	if res.BodyPreview != `{"temp": 26}` {
		t.Fatalf("正文预览不对: %q", res.BodyPreview)
	}
	if res.ContentType == nil || !strings.Contains(*res.ContentType, "application/json") {
		t.Fatalf("Content-Type 不对: %v", res.ContentType)
	}
}

// TestExecuteRedirectNotFollowed 重定向不跟随；Location 过防护才展示且
// 不带查询串；指向内网的 Location 不展示。
func TestExecuteRedirectNotFollowed(t *testing.T) {
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			w.Header().Set("Location", "/next?token=secret-token-1")
			w.WriteHeader(http.StatusFound)
			return
		}
		t.Errorf("不应跟随重定向到 %s", r.URL.Path)
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Method = MethodGet
	def.Path = "/old"
	res, err := env.exec.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Success || res.StatusCode == nil || *res.StatusCode != http.StatusFound {
		t.Fatalf("重定向应作为结果返回: %+v", res)
	}
	msg := ""
	if res.ErrorMessage != nil {
		msg = *res.ErrorMessage
	}
	if !strings.Contains(msg, "重定向") {
		t.Fatalf("说明应提到重定向: %q", msg)
	}
	if strings.Contains(msg, "token=secret-token-1") {
		t.Fatalf("Location 不得带查询串展示: %q", msg)
	}
	if !strings.Contains(msg, "/next") {
		t.Fatalf("净化后的 Location 应展示路径: %q", msg)
	}
}

// TestExecuteRedirectToIntranetHidden 指向内网的 Location 不展示。
func TestExecuteRedirectToIntranetHidden(t *testing.T) {
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
		w.WriteHeader(http.StatusFound)
	})
	e := env.exec
	// Location 校验用真实公网判定：新建一个只放宽上游链路的执行器不行，
	// 这里直接用注入了 allow 的执行器会让内网 Location 也放行——
	// 所以单独构造：上游走注入解析，Location 校验走真实判定。
	e.allowIP = func(ip net.IP) bool {
		// 仅放行环回（上游链路），链路本地仍拒绝
		return ip.IsLoopback()
	}
	def := validDef()
	def.BaseURL = env.baseWithHost()
	res, err := e.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ErrorMessage == nil {
		t.Fatal("应有说明")
	}
	if strings.Contains(*res.ErrorMessage, "169.254") || strings.Contains(*res.ErrorMessage, "meta-data") {
		t.Fatalf("内网 Location 不得展示: %q", *res.ErrorMessage)
	}
}

// TestExecuteQueryAuthKeyNeverLeaks auth=query 时密钥只进查询串；传输失败
// 的错误说明绝不包含密钥与完整 URL。
func TestExecuteQueryAuthKeyNeverLeaks(t *testing.T) {
	const secret = "unit-test-secret-key-abc123"
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") != secret {
			t.Errorf("密钥应进查询串: %v", r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusOK)
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Method = MethodGet
	def.Auth = AuthSpec{Type: AuthQuery, QueryName: "api_key"}
	res, err := env.exec.Execute(context.Background(), &def, secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Success {
		t.Fatalf("应成功: %+v", res)
	}
	// 密钥不进任何结果字段
	if res.BodyPreview != "" && strings.Contains(res.BodyPreview, secret) {
		t.Fatal("结果不得回显密钥")
	}
	// 传输失败路径：解析拒绝后说明里也不应有密钥
	e2 := denyEnv(t)
	def2 := def
	def2.BaseURL = "http://10.9.8.7/x"
	res2, err := e2.Execute(context.Background(), &def2, secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res2.ErrorMessage == nil || strings.Contains(*res2.ErrorMessage, secret) {
		t.Fatalf("失败说明不得包含密钥: %v", res2.ErrorMessage)
	}
}

// TestExecuteCredentialEchoMasked 上游把请求头/查询串回显进响应正文（常见
// 调试接口的形状）时，body_preview 里的凭证必须打码：bearer 的整头值与裸
// 密钥、query 的转义形式都不得原样进入预览。
func TestExecuteCredentialEchoMasked(t *testing.T) {
	const secret = "unit-test-secret-key-xyz789"
	echo := func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("auth=" + r.Header.Get("Authorization") + " key=" + r.Header.Get("X-Api-Key") + " q=" + r.URL.RawQuery))
	}
	ctx := context.Background()

	// bearer：正文回显整头值与裸密钥都要打码
	env := newExecEnv(t, echo)
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Auth = AuthSpec{Type: AuthBearer}
	res, err := env.exec.Execute(ctx, &def, secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.BodyPreview, secret) || strings.Contains(res.BodyPreview, "Bearer "+secret) {
		t.Fatalf("预览不得回显 bearer 凭证: %q", res.BodyPreview)
	}
	if !strings.Contains(res.BodyPreview, "******") {
		t.Fatalf("回显的凭证应被打码: %q", res.BodyPreview)
	}

	// query：回显的查询串里是转义后的密钥，同样打码
	def2 := validDef()
	def2.BaseURL = env.baseWithHost()
	def2.Auth = AuthSpec{Type: AuthQuery, QueryName: "api_key"}
	res2, err := env.exec.Execute(ctx, &def2, secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res2.BodyPreview, url.QueryEscape(secret)) || strings.Contains(res2.BodyPreview, secret) {
		t.Fatalf("预览不得回显查询串密钥: %q", res2.BodyPreview)
	}
}

// TestExecuteCanceledWrapsContextCanceled 用户取消（对话停止生成）要以错误
// 上抛并包装 context.Canceled：对话运行时据此回填「工具执行已取消」，不再
// 出现「试调」字样的失败说明。
func TestExecuteCanceledWrapsContextCanceled(t *testing.T) {
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.TimeoutMS = 30000
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel() // 上游未回包前取消请求
	}()
	_, err := env.exec.Execute(ctx, &def, "", nil)
	if err == nil {
		t.Fatal("取消应以错误返回")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("错误应包装 context.Canceled: %v", err)
	}
}

// TestExecuteBearerAndHeaderAuth bearer 与自定义头鉴权正确设置请求头。
func TestExecuteBearerAndHeaderAuth(t *testing.T) {
	const secret = "unit-test-secret-key-xyz789"
	var gotAuth, gotCustom string
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Api-Key")
		_, _ = w.Write([]byte("ok"))
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Method = MethodGet
	def.Headers = []KVPair{{Name: "X-Api-Key", Value: "{{k}}"}}
	def.Params = []ToolParameter{{Name: "k", Type: ParamString, In: InHeader}}
	def.Auth = AuthSpec{Type: AuthBearer}
	_, err := env.exec.Execute(context.Background(), &def, secret, map[string]any{"k": "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+secret || gotCustom != "plain" {
		t.Fatalf("鉴权头不对: %q %q", gotAuth, gotCustom)
	}
}

// TestExecuteTimeout 超时按 timeout_ms 收敛成中文说明。
func TestExecuteTimeout(t *testing.T) {
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		_, _ = w.Write([]byte("late"))
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Method = MethodGet
	def.TimeoutMS = 1000 // 下限值；上游 2s 才回，必超时
	start := time.Now()
	res, err := env.exec.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Success || res.ErrorMessage == nil || !strings.Contains(*res.ErrorMessage, "超时") {
		t.Fatalf("超时应失败并说明: %+v", res)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("超时应生效，实际耗时 %v", elapsed)
	}
}

// TestExecuteBodyLimit 响应体超过 256 KiB 被截断，预览注明截断。
func TestExecuteBodyLimit(t *testing.T) {
	big := strings.Repeat("a", 300<<10)
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(big))
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	res, err := env.exec.Execute(context.Background(), &def, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Success {
		t.Fatalf("截断不是失败: %+v", res)
	}
	if strings.Contains(res.BodyPreview, "已截断") == false {
		t.Fatalf("预览应注明截断: %q", res.BodyPreview[:min(len(res.BodyPreview), 40)])
	}
}

// TestExecuteJSONBodyAndHeaderReject JSON 体与头注入在执行层的落点。
func TestExecuteJSONBodyAndHeaderReject(t *testing.T) {
	var gotBody string
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	})
	def := validDef()
	def.BaseURL = env.baseWithHost()
	def.Method = MethodPost
	def.Body = BodySpec{Type: BodyTypeJSON, Template: `{"city": "{{city}}", "n": "{{n}}"}`}
	def.Params = []ToolParameter{
		{Name: "city", Type: ParamString, In: InBody},
		{Name: "n", Type: ParamInteger, In: InBody},
	}
	res, err := env.exec.Execute(context.Background(), &def, "",
		map[string]any{"city": `say "hi"`, "n": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Success {
		t.Fatalf("应成功: %+v", res)
	}
	if !strings.Contains(gotBody, `"n":3`) {
		t.Fatalf("数字参数应编码成 JSON 数字: %s", gotBody)
	}
	if !strings.Contains(gotBody, `say \"hi\"`) {
		t.Fatalf("字符串参数应被正确转义: %s", gotBody)
	}

	// 参数值带换行 → 请求头渲染拒绝（业务错误 422）
	def2 := def
	def2.Headers = []KVPair{{Name: "X-Note", Value: "{{city}}"}}
	_, err = env.exec.Execute(context.Background(), &def2, "",
		map[string]any{"city": "line1\r\nX-Evil: 1", "n": float64(1)})
	if errsCode(err) != 13107 {
		t.Fatalf("头注入应 422/13107: %v", err)
	}
}

// TestExecuteParamValidation422 试调参数缺失/类型不符返回业务错误。
func TestExecuteParamValidation422(t *testing.T) {
	env := newExecEnv(t, func(w http.ResponseWriter, r *http.Request) {})
	def := validDef()
	def.Params = []ToolParameter{{Name: "city", Type: ParamString, In: InQuery, Required: true}}

	if _, err := env.exec.Execute(context.Background(), &def, "", nil); errsCode(err) != 13107 {
		t.Fatalf("缺必填应 13107: %v", err)
	}
	if _, err := env.exec.Execute(context.Background(), &def, "", map[string]any{"city": 1.0}); errsCode(err) != 13107 {
		t.Fatalf("类型不符应 13107: %v", err)
	}
}

// errsCode 取业务错误码（非业务错误返回 0）。
func errsCode(err error) int {
	return errs.From(err).Code
}

// min 整数较小值（测试里截断输出用）。
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
