package app

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

// 中间件单测：请求 ID 清洗、请求体上限；全局限流需真实 Redis（环境变量）。

func newTestEngine(mw gin.HandlerFunc, hit func(*gin.Context)) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(mw)
	r.POST("/hit", func(c *gin.Context) {
		hit(c)
	})
	return r
}

func doReq(r *gin.Engine, method, path string, body []byte, header map[string]string) (int, http.Header, string) {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Header(), w.Body.String()
}

// 合法的请求 ID 原样透传；非法的（含特殊字符 / 超长）被替换为新生成的。
func TestRequestIDSanitized(t *testing.T) {
	r := newTestEngine(requestIDMiddleware(), func(c *gin.Context) {})
	pattern := regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

	// 合法（字母、数字、连字符，≤64）：原样返回
	code, header, _ := doReq(r, http.MethodPost, "/hit", nil,
		map[string]string{"X-Request-Id": "abc-123-DEF"})
	if code != http.StatusOK {
		t.Fatalf("应 200，得到 %d", code)
	}
	if got := header.Get("X-Request-Id"); got != "abc-123-DEF" {
		t.Fatalf("合法请求 ID 应原样透传，得到 %q", got)
	}

	// 非法字符：替换
	_, header, _ = doReq(r, http.MethodPost, "/hit", nil,
		map[string]string{"X-Request-Id": "bad id\ninjection"})
	got := header.Get("X-Request-Id")
	if !pattern.MatchString(got) || got == "bad id\ninjection" {
		t.Fatalf("非法请求 ID 应替换为新 ID，得到 %q", got)
	}

	// 超长（65 字符）：替换
	_, header, _ = doReq(r, http.MethodPost, "/hit", nil,
		map[string]string{"X-Request-Id": strings.Repeat("a", 65)})
	if got = header.Get("X-Request-Id"); len(got) > 64 || got == strings.Repeat("a", 65) {
		t.Fatalf("超长请求 ID 应替换，得到 %q", got)
	}

	// 缺失：生成新 ID
	_, header, _ = doReq(r, http.MethodPost, "/hit", nil, nil)
	if !pattern.MatchString(header.Get("X-Request-Id")) {
		t.Fatalf("缺失时应生成新请求 ID，得到 %q", header.Get("X-Request-Id"))
	}
}

// JSON 请求体超过 1 MB 返回 413 与中文说明；小请求正常到达处理器。
func TestBodyLimitJSON(t *testing.T) {
	r := newTestEngine(bodyLimitMiddleware(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	big := make([]byte, maxJSONBodyBytes+100)
	for i := range big {
		big[i] = 'a'
	}
	code, _, body := doReq(r, http.MethodPost, "/hit", big,
		map[string]string{"Content-Type": "application/json"})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限请求体应 413，得到 %d", code)
	}
	var env struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("响应不是统一壳: %s", body)
	}
	if env.Code != 10008 || !strings.Contains(env.Message, "请求体过大") {
		t.Fatalf("413 的业务码与说明不对: %+v", env)
	}

	// 小请求正常通过
	code, _, _ = doReq(r, http.MethodPost, "/hit", []byte(`{"k":"v"}`),
		map[string]string{"Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("限额内的请求应 200，得到 %d", code)
	}
}

// 契约的 multipart 上传路由（按路由模板豁免）不受 1 MB 上限约束。
func TestBodyLimitSkipsMultipartRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(bodyLimitMiddleware())
	r.POST("/api/v1/files", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "big.bin")
	if _, err := fw.Write(make([]byte, maxJSONBodyBytes+100)); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	code, _, _ := doReq(r, http.MethodPost, "/api/v1/files", buf.Bytes(),
		map[string]string{"Content-Type": mw.FormDataContentType()})
	if code != http.StatusOK {
		t.Fatalf("multipart 上传路由不应被 1 MB 上限拦截，得到 %d", code)
	}
}

// multipart Content-Type 豁免按路由判断：同样的头部打到普通 JSON 路由
// （如未登录可达的 /auth/login）时照样 413——Content-Type 是客户端自报的，
// 按头部豁免等于给所有人留了绕过上限的后门。
func TestBodyLimitMultipartHeaderDoesNotExemptJSONRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(bodyLimitMiddleware())
	r.POST("/api/v1/auth/login", func(c *gin.Context) {
		// 模拟 Gin 绑定：不管 Content-Type，json.Decoder 整体缓冲解码
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"err": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	big := make([]byte, maxJSONBodyBytes+100)
	for i := range big {
		big[i] = 'a'
	}
	payload := append([]byte(`{"q":"`), big...)
	payload = append(payload, []byte(`"}`)...)

	code, _, body := doReq(r, http.MethodPost, "/api/v1/auth/login", payload,
		map[string]string{"Content-Type": "multipart/form-data; boundary=unit-test"})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("multipart 头的大 JSON 体应被 413 拒绝，得到 %d（%s）", code, body)
	}

	// 同一路由、限额内的 JSON（哪怕带 multipart 头）正常到达处理器，
	// 证明拒绝来自上限而不是路由本身
	code, _, body = doReq(r, http.MethodPost, "/api/v1/auth/login", []byte(`{"q":"v"}`),
		map[string]string{"Content-Type": "multipart/form-data; boundary=unit-test"})
	if code != http.StatusOK {
		t.Fatalf("限额内请求应 200，得到 %d（%s）", code, body)
	}
}

// 路由模板不匹配豁免清单时照常套上限：改路径（如 /api/v1/files/other）不算豁免路由。
func TestBodyLimitExemptMatchesRouteTemplateOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(bodyLimitMiddleware())
	r.POST("/api/v1/files/other", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	big := make([]byte, maxJSONBodyBytes+100)
	code, _, _ := doReq(r, http.MethodPost, "/api/v1/files/other", big,
		map[string]string{"Content-Type": "application/json"})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("非豁免路由应 413，得到 %d", code)
	}
}

// 访问日志对带敏感路径参数的路由记路由模板：公开分享的 token 不进日志
// （share 模块约定日志只记分享 ID 不记 token）；普通资源 ID 路由照记原文。
func TestAccessLogMasksTokenPath(t *testing.T) {
	var buf bytes.Buffer
	logger := zerolog.New(&buf)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(accessLogMiddleware(logger))
	r.GET("/api/v1/shares/:token", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/v1/providers/:providerId", func(c *gin.Context) { c.Status(http.StatusOK) })

	doReq(r, http.MethodGet, "/api/v1/shares/super-secret-token-abc123", nil, nil)
	doReq(r, http.MethodGet, "/api/v1/providers/01960000-0000-7000-8000-000000000001", nil, nil)

	logged := buf.String()
	if strings.Contains(logged, "super-secret-token-abc123") {
		t.Fatalf("访问日志不得记录分享 token: %s", logged)
	}
	if !strings.Contains(logged, "/api/v1/shares/:token") {
		t.Fatalf("分享路由应记路由模板: %s", logged)
	}
	if !strings.Contains(logged, "01960000-0000-7000-8000-000000000001") {
		t.Fatalf("普通资源 ID 路由应照记原文便于排查: %s", logged)
	}
}

// 404 与尾斜杠等不命中路由模板的请求：普通路径照记原文（404 观测需要），
// 路径里含 /shares/ 段的一律脱敏——token 是读取凭证，404（尾斜杠、多级
// 路径、方法不符）不该把原文带进日志；命中的 301 重定向不经过中间件、
// 本就不落日志。
func TestAccessLogNotFoundAndSharesTrailingSlash(t *testing.T) {
	var buf bytes.Buffer
	logger := zerolog.New(&buf)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(accessLogMiddleware(logger))
	r.GET("/api/v1/shares/:token", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/v1/providers/:providerId", func(c *gin.Context) { c.Status(http.StatusOK) })

	// 尾斜杠 → gin 走 301 重定向（不经过中间件，无日志行）
	code, _, _ := doReq(r, http.MethodGet, "/api/v1/shares/secret-token-trailing/", nil, nil)
	if code != http.StatusMovedPermanently {
		t.Fatalf("带尾斜杠的分享路径应 301，得到 %d", code)
	}
	// 404 且路径带 /shares/ 段 → 记脱敏标记，不记原文
	code, _, _ = doReq(r, http.MethodPost, "/api/v1/shares/secret-token-abc123", nil, nil)
	if code != http.StatusNotFound {
		t.Fatalf("未注册的 POST 分享路径应 404，得到 %d", code)
	}
	// 404 且路径带 /shares/ 段（多级路径）→ 同样脱敏
	doReq(r, http.MethodGet, "/api/v1/shares/secret-token-abc123/extra", nil, nil)
	// 普通 404 → 记原文（观测需要）
	doReq(r, http.MethodGet, "/api/v1/definitely-not-a-route", nil, nil)

	logged := buf.String()
	if strings.Contains(logged, "secret-token-trailing") || strings.Contains(logged, "secret-token-abc123") {
		t.Fatalf("含 /shares/ 段的请求不得把 token 原文记进日志: %s", logged)
	}
	if !strings.Contains(logged, "/api/v1/shares/*") {
		t.Fatalf("含 /shares/ 段的 404 应记脱敏标记: %s", logged)
	}
	if !strings.Contains(logged, "/api/v1/definitely-not-a-route") {
		t.Fatalf("普通 404 应记原文路径便于排查: %s", logged)
	}
}

// 守卫：契约里 requestBody 为 multipart/form-data 的路由必须全部出现在
// multipartExemptRoutes 豁免清单里——将来新增 multipart 接口忘了登记时，
// 该路由会被 1 MB 上限悄悄拦下，这里在测试阶段就红。
func TestMultipartExemptRoutesMatchContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("读 openapi.yaml 失败: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			RequestBody *struct {
				Content map[string]any `yaml:"content"`
			} `yaml:"requestBody"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 openapi.yaml 失败: %v", err)
	}
	var contract []string
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if op.RequestBody == nil {
				continue
			}
			if _, ok := op.RequestBody.Content["multipart/form-data"]; ok {
				contract = append(contract, strings.ToUpper(method)+" "+path)
			}
		}
	}
	if len(contract) == 0 {
		t.Fatal("契约里没解析到任何 multipart 路由，守卫失效（请检查解析方式）")
	}
	for _, key := range contract {
		if _, ok := multipartExemptRoutes[key]; !ok {
			t.Errorf("契约里的 multipart 路由 %q 不在豁免清单：会被 1 MB 上限拦下", key)
		}
	}
	if len(contract) != len(multipartExemptRoutes) {
		t.Errorf("契约 multipart 路由 %d 条（%v），豁免清单 %d 条：两边应一一对应",
			len(contract), contract, len(multipartExemptRoutes))
	}
}

// 全局限流：同一 IP 超过桶容量后 429，另一 IP 不受影响（真实 Redis）。
func TestGlobalRateLimitRedis(t *testing.T) {
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过全局限流集成测试")
	}
	host, port, _ := strings.Cut(addr, ":")
	portNum := 0
	for _, ch := range port {
		if ch >= '0' && ch <= '9' {
			portNum = portNum*10 + int(ch-'0')
		}
	}
	rdb, err := redisx.New(config.RedisConfig{
		Host: host, Port: portNum,
		Password: os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"),
		DB:       3,
	})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	// 每次运行用随机 IP，避免上一轮残留的桶状态互相影响
	randOctet := func() string { return strconv.Itoa(rand.Intn(200) + 10) }
	ip := "203.0." + randOctet() + "." + randOctet()
	otherIP := "203.0." + randOctet() + "." + randOctet()

	handler := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) }
	// 显式配小阈值：容量 5、每秒回填 1，测试不必打两三百个请求
	cfg := &config.Config{Security: config.SecurityConfig{GlobalRateCapacity: 5, GlobalRatePerSecond: 1}}
	capacity, _ := effectiveGlobalRate(cfg)
	mw := rateLimiterMiddleware(cfg, zerolog.Nop(), rdb)

	hit := func(clientIP string) int {
		req := httptest.NewRequest(http.MethodGet, "/hit", nil)
		req.RemoteAddr = clientIP + ":12345"
		w := httptest.NewRecorder()
		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.Use(mw)
		r.GET("/hit", handler)
		r.ServeHTTP(w, req)
		return w.Code
	}

	allowed := 0
	for i := 0; i < capacity; i++ {
		if c := hit(ip); c == http.StatusOK {
			allowed++
		}
	}
	if allowed != capacity {
		t.Fatalf("容量内应全部放行 %d 次，实际 %d", capacity, allowed)
	}
	if c := hit(ip); c != http.StatusTooManyRequests {
		t.Fatalf("超过容量应 429，得到 %d", c)
	}
	if c := hit(otherIP); c != http.StatusOK {
		t.Fatalf("另一 IP 不应被限流，得到 %d", c)
	}
}

// 全局限流配置化：security 节未设置（0 值，老配置文件没有这两个字段）时
// 用默认值；显式配置原样生效。
func TestEffectiveGlobalRateDefaults(t *testing.T) {
	empty := &config.Config{}
	capacity, perSecond := effectiveGlobalRate(empty)
	if capacity != defaultGlobalRateCapacity || perSecond != defaultGlobalRatePerSecond {
		t.Fatalf("未配置应取默认值，得到 %d/%d", capacity, perSecond)
	}
	cfg := &config.Config{Security: config.SecurityConfig{GlobalRateCapacity: 500, GlobalRatePerSecond: 20}}
	capacity, perSecond = effectiveGlobalRate(cfg)
	if capacity != 500 || perSecond != 20 {
		t.Fatalf("显式配置应原样生效，得到 %d/%d", capacity, perSecond)
	}
}
