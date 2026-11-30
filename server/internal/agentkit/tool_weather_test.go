package agentkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// newWeatherTestTool 起一对假上游（同一台 mux，按路径区分地理编码与天气），
// 返回接假上游的工具与请求记录器。工具带全新空缓存与真实时钟（缓存测试
// 见 newWeatherTestToolWithCaches）；各阶段超时先用统一值，测试可单独覆盖。
func newWeatherTestTool(t *testing.T, timeout time.Duration) (*weatherTool, *weatherUpstreams) {
	t.Helper()
	tool, up := newWeatherTestToolWithCaches(t,
		newWeatherCache[weatherGeoResult](weatherGeoCacheTTL, weatherCacheMaxEntries),
		newWeatherCache[weatherToolResult](weatherCacheTTL, weatherCacheMaxEntries))
	tool.geoTimeout = timeout
	tool.fcTimeout = timeout
	tool.totalTimeout = 20 * timeout
	return tool, up
}

// newWeatherTestToolWithCaches 同上，但缓存由调用方提供（可注入假时钟）。
// 阶段超时默认 2 秒、整体 6 秒，超时类测试直接覆盖 tool 的字段。
func newWeatherTestToolWithCaches(t *testing.T,
	geoCache *weatherCache[weatherGeoResult], weatherCache *weatherCache[weatherToolResult],
) (*weatherTool, *weatherUpstreams) {
	t.Helper()
	// 工具的 WARN 默认走 zerolog 全局 logger（stderr），测试里换成本地
	// 静音 logger 免得输出刷屏；要断言日志的用例再用 captureWeatherLog 覆盖
	prev := log.Logger
	log.Logger = zerolog.Nop()
	t.Cleanup(func() { log.Logger = prev })
	up := &weatherUpstreams{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/search", up.serveGeo)
	mux.HandleFunc("/v1/forecast", up.serveForecast)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	tool := &weatherTool{
		geoURL:       srv.URL + "/v1/search",
		forecastURL:  srv.URL + "/v1/forecast",
		geoTimeout:   2 * time.Second,
		fcTimeout:    2 * time.Second,
		totalTimeout: 6 * time.Second,
		client:       &http.Client{},
		geoCache:     geoCache,
		weatherCache: weatherCache,
	}
	return tool, up
}

// weatherUpstreams 记录收到的请求，并按测试需要返回响应与延迟。
type weatherUpstreams struct {
	mu         sync.Mutex
	geoQueries []string
	fcQueries  []string
	geoStatus  int
	fcStatus   int
	geoBody    string
	fcBody     string
	geoDelay   time.Duration
	fcDelay    time.Duration
}

func (u *weatherUpstreams) serveGeo(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	status, body, delay := u.geoStatus, u.geoBody, u.geoDelay
	u.geoQueries = append(u.geoQueries, r.URL.RawQuery)
	u.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if status != 0 {
		w.WriteHeader(status)
	}
	_, _ = w.Write([]byte(body))
}

func (u *weatherUpstreams) serveForecast(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	status, body, delay := u.fcStatus, u.fcBody, u.fcDelay
	u.fcQueries = append(u.fcQueries, r.URL.RawQuery)
	u.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if status != 0 {
		w.WriteHeader(status)
	}
	_, _ = w.Write([]byte(body))
}

func (u *weatherUpstreams) setGeo(status int, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.geoStatus, u.geoBody = status, body
}

func (u *weatherUpstreams) setForecast(status int, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.fcStatus, u.fcBody = status, body
}

func (u *weatherUpstreams) setDelays(geo, fc time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.geoDelay, u.fcDelay = geo, fc
}

// geoCounts / fcCounts 读取上游被请求的次数。
func (u *weatherUpstreams) geoCounts() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.geoQueries)
}

func (u *weatherUpstreams) fcCounts() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.fcQueries)
}

// 假上游的固定响应：上海命中，当前 18.2°C、体感 17.4°C、少云到多云、
// 湿度 62%、风速 3.2；今天无降水概率，明天小雨概率 70%。
const (
	geoShanghai = `{"results":[{"name":"上海","latitude":31.22222,"longitude":121.45806}]}`
	fcShanghai  = `{"current":{"temperature_2m":18.2,"relative_humidity_2m":62,"apparent_temperature":17.4,"weather_code":2,"wind_speed_10m":3.2},` +
		`"daily":{"time":["2026-11-26","2026-11-27"],"temperature_2m_max":[21.3,19.1],"temperature_2m_min":[12.0,11.2],` +
		`"precipitation_probability_max":[null,70],"weather_code":[3,61]}}`
)

func TestWeatherToolSuccess(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)

	res, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err != nil {
		t.Fatalf("执行不应出错: %v", err)
	}
	want := "上海：当前 18°C（体感 17°C），少云到多云，湿度 62%，风速 3.2 m/s；" +
		"今天 12~21°C，明天 11~19°C 雨（降水概率 70%）"
	if res.Content != want {
		t.Fatalf("内容不符。\n得到: %s\n期望: %s", res.Content, want)
	}
	if !strings.HasPrefix(res.Summary, "上海：当前 18°C") {
		t.Fatalf("摘要不符: %s", res.Summary)
	}

	up.mu.Lock()
	defer up.mu.Unlock()
	// 地理编码请求参数（url.Values.Encode 按键名排序）
	if len(up.geoQueries) != 1 {
		t.Fatalf("地理编码应被调用一次，得到 %d 次", len(up.geoQueries))
	}
	if up.geoQueries[0] != "count=1&format=json&language=zh&name=%E4%B8%8A%E6%B5%B7" {
		t.Fatalf("地理编码查询参数不符: %s", up.geoQueries[0])
	}
	// 天气请求参数
	if len(up.fcQueries) != 1 {
		t.Fatalf("天气应被调用一次，得到 %d 次", len(up.fcQueries))
	}
	for _, part := range []string{
		"latitude=31.222220", "longitude=121.458060",
		"current=temperature_2m%2Crelative_humidity_2m%2Capparent_temperature%2Cweather_code%2Cwind_speed_10m",
		"daily=temperature_2m_max%2Ctemperature_2m_min%2Cprecipitation_probability_max%2Cweather_code",
		"timezone=auto", "forecast_days=2",
	} {
		if !strings.Contains(up.fcQueries[0], part) {
			t.Fatalf("天气查询参数缺少 %s: %s", part, up.fcQueries[0])
		}
	}
}

func TestWeatherToolLocationNotFound(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	up.setGeo(http.StatusOK, `{"results":[]}`) // 也覆盖缺 results 键的形状（空切片等价）

	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"不存在的城"}`))
	if err == nil {
		t.Fatal("查不到地名应返回失败结果")
	}
	if !strings.Contains(err.Error(), "没能查到「不存在的城」的天气") || !strings.Contains(err.Error(), "联网搜索") {
		t.Fatalf("错误说明不符: %v", err)
	}
}

func TestWeatherToolUpstreamError(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	up.setGeo(http.StatusInternalServerError, `{}`)

	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil {
		t.Fatal("上游 500 应返回失败结果")
	}
	if !strings.Contains(err.Error(), "上海") || !strings.Contains(err.Error(), "天气服务暂时不可用") {
		t.Fatalf("错误说明不符: %v", err)
	}

	// 天气接口出错同理
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusBadGateway, `{}`)
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil || !strings.Contains(err.Error(), "天气服务暂时不可用") {
		t.Fatalf("天气上游出错的说明不符: %v", err)
	}
}

func TestWeatherToolUpstreamTimeout(t *testing.T) {
	tool, up := newWeatherTestTool(t, 5*time.Second)
	up.setGeo(http.StatusOK, geoShanghai)

	// 地名解析阶段拖过它的时限：报超时，且未进入天气阶段
	tool.geoTimeout = 80 * time.Millisecond
	up.setDelays(300*time.Millisecond, 0)
	start := time.Now()
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil {
		t.Fatal("地名解析超时应返回失败结果")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("阶段超时应约 80ms 生效，实际 %v", elapsed)
	}
	if !strings.Contains(err.Error(), "超时") {
		t.Fatalf("超时说明不符: %v", err)
	}
	if got := up.fcCounts(); got != 0 {
		t.Fatalf("地名解析失败不应进入天气阶段，天气被请求 %d 次", got)
	}

	// 取天气阶段拖过它的时限同理（此时地理编码快速成功）
	tool.geoTimeout = 5 * time.Second
	tool.fcTimeout = 80 * time.Millisecond
	up.setDelays(0, 300*time.Millisecond)
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("天气阶段超时的说明不符: %v", err)
	}
}

func TestWeatherToolMissingLocation(t *testing.T) {
	tool, _ := newWeatherTestTool(t, time.Second)
	for _, args := range []string{`{}`, `{"location":""}`, `{"location":"   "}`} {
		_, err := tool.Execute(context.Background(), json.RawMessage(args))
		if err == nil || !strings.Contains(err.Error(), "缺少城市名") {
			t.Fatalf("args=%s 应报缺少城市名，得到 %v", args, err)
		}
	}
	_, err := tool.Execute(context.Background(), json.RawMessage(`["上海"]`))
	if err == nil || !strings.Contains(err.Error(), "参数解析失败") {
		t.Fatalf("非对象参数应报参数解析失败，得到 %v", err)
	}
}

func TestWeatherToolDegradedFields(t *testing.T) {
	tool, up := newWeatherTestTool(t, time.Second)
	up.setGeo(http.StatusOK, geoShanghai)
	// 字段缺失或为 null：只渲染有的部分，不因缺字段失败
	up.setForecast(http.StatusOK, `{"current":{"temperature_2m":null},"daily":{"time":["2026-11-26"]}}`)

	res, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err != nil {
		t.Fatalf("缺字段不应失败: %v", err)
	}
	if res.Content != "上海：当前 暂无观测" {
		t.Fatalf("降级内容不符: %s", res.Content)
	}
}

func TestWeatherCodeText(t *testing.T) {
	cases := map[int]string{
		0: "晴",
		1: "少云到多云", 2: "少云到多云",
		3:  "阴",
		45: "雾", 48: "雾",
		51: "毛毛雨", 55: "毛毛雨", 57: "毛毛雨",
		61: "雨", 65: "雨", 67: "雨",
		71: "雪", 75: "雪", 77: "雪",
		80: "阵雨", 82: "阵雨",
		85: "阵雪", 86: "阵雪",
		95: "雷雨", 99: "雷雨",
		4: "未知", 49: "未知", 58: "未知", 68: "未知", 78: "未知",
		83: "未知", 87: "未知", 94: "未知", 100: "未知", -1: "未知",
	}
	for code, want := range cases {
		if got := weatherCodeText(code); got != want {
			t.Fatalf("weatherCodeText(%d) = %s，期望 %s", code, got, want)
		}
	}
}

func TestWeatherToolMeta(t *testing.T) {
	tool := NewWeatherTool()
	if tool.Name() != "get_weather" {
		t.Fatalf("工具名应为 get_weather，得到 %s", tool.Name())
	}
	if tool.Sensitive() {
		t.Fatal("天气工具不应是敏感工具")
	}
	if !strings.Contains(tool.Description(), "查询某个城市当前的天气和今明两天的预报") {
		t.Fatalf("描述缺少用途说明: %s", tool.Description())
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("参数应是合法 JSON Schema: %v", err)
	}
	if schema["type"] != "object" {
		t.Fatalf("参数根类型应是 object: %v", schema["type"])
	}
}

// ---- 连接复用与共享缓存 ----

// TestNewWeatherToolSharesClientAndCaches 工具实例随每次生成重新构造，
// 客户端与缓存必须是包级共享单例，否则连接复用与缓存都不生效。
func TestNewWeatherToolSharesClientAndCaches(t *testing.T) {
	a := NewWeatherTool().(*weatherTool)
	b := NewWeatherTool().(*weatherTool)
	if a.client != b.client {
		t.Fatal("两次构造应共享同一个 http.Client（连接复用）")
	}
	if a.client.Transport == nil {
		t.Fatal("共享客户端应配置带连接复用参数的 Transport")
	}
	if a.geoCache != b.geoCache || a.weatherCache != b.weatherCache {
		t.Fatal("两次构造应共享进程内缓存")
	}
}

// ---- 缓存：命中、过期与失败不缓存 ----

func TestWeatherCacheHitSkipsUpstream(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)

	r1, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := tool.Execute(context.Background(), json.RawMessage(`{"location":" 上海 "}`))
	if err != nil {
		t.Fatal(err)
	}
	// 规范化后的键相同：第二次命中缓存，不再请求上游
	if got := up.geoCounts(); got != 1 {
		t.Fatalf("缓存命中时地理编码应只请求 1 次，得到 %d 次", got)
	}
	if got := up.fcCounts(); got != 1 {
		t.Fatalf("缓存命中时天气应只请求 1 次，得到 %d 次", got)
	}
	if r1.Content != r2.Content || r1.Summary != r2.Summary {
		t.Fatalf("命中缓存的结果应一致: %q vs %q", r1.Content, r2.Content)
	}
}

func TestWeatherCacheExpiryRefetches(t *testing.T) {
	// 天气缓存 10 分钟过期：过期后重新取天气，而地名解析 7 天内仍命中
	base := time.Now()
	geoCache := newWeatherCache[weatherGeoResult](weatherGeoCacheTTL, weatherCacheMaxEntries)
	weatherCache := newWeatherCache[weatherToolResult](weatherCacheTTL, weatherCacheMaxEntries)
	geoCache.now = func() time.Time { return base }
	weatherCache.now = func() time.Time { return base }
	tool, up := newWeatherTestToolWithCaches(t, geoCache, weatherCache)
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)
	loc := json.RawMessage(`{"location":"上海"}`)

	if _, err := tool.Execute(context.Background(), loc); err != nil {
		t.Fatal(err)
	}
	base = base.Add(11 * time.Minute) // 推进假时钟越过天气 TTL、未到地名 TTL
	if _, err := tool.Execute(context.Background(), loc); err != nil {
		t.Fatal(err)
	}
	if got := up.fcCounts(); got != 2 {
		t.Fatalf("天气缓存过期后应重新请求，得到 %d 次", got)
	}
	if got := up.geoCounts(); got != 1 {
		t.Fatalf("地名解析未过期应继续命中缓存，得到 %d 次请求", got)
	}
}

func TestWeatherGeocodeCacheExpiry(t *testing.T) {
	// 地名解析缓存（用短 TTL 模拟）过期后应重新解析
	base := time.Now()
	geoCache := newWeatherCache[weatherGeoResult](time.Hour, weatherCacheMaxEntries)
	geoCache.now = func() time.Time { return base }
	weatherCache := newWeatherCache[weatherToolResult](10*time.Minute, weatherCacheMaxEntries)
	weatherCache.now = func() time.Time { return base }
	tool, up := newWeatherTestToolWithCaches(t, geoCache, weatherCache)
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)
	loc := json.RawMessage(`{"location":"上海"}`)

	if _, err := tool.Execute(context.Background(), loc); err != nil {
		t.Fatal(err)
	}
	// 6 分钟：两级缓存都未过期（天气 TTL 10 分钟），全部命中
	base = base.Add(6 * time.Minute)
	if _, err := tool.Execute(context.Background(), loc); err != nil {
		t.Fatal(err)
	}
	base = base.Add(56 * time.Minute) // 1 小时后：地名与天气缓存均已过期
	if _, err := tool.Execute(context.Background(), loc); err != nil {
		t.Fatal(err)
	}
	if got := up.geoCounts(); got != 2 {
		t.Fatalf("地名解析缓存过期后应重新解析，得到 %d 次", got)
	}
	if got := up.fcCounts(); got != 2 {
		t.Fatalf("天气缓存过期后应重新请求，得到 %d 次", got)
	}
}

func TestWeatherCacheFailureNotCached(t *testing.T) {
	// 1) 地理编码失败（上游出错）不被缓存：修复后重试应回源并成功
	tool, up := newWeatherTestTool(t, 2*time.Second)
	up.setGeo(http.StatusInternalServerError, `{}`)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`)); err == nil {
		t.Fatal("上游 500 应失败")
	}
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`)); err != nil {
		t.Fatalf("失败结果不应被缓存，重试应成功: %v", err)
	}
	if got := up.geoCounts(); got != 2 {
		t.Fatalf("地理编码失败不应缓存（应回源），得到 %d 次请求", got)
	}

	// 2) 查不到地名不被缓存：随后同名的有效数据应能命中
	tool2, up2 := newWeatherTestTool(t, 2*time.Second)
	up2.setGeo(http.StatusOK, `{"results":[]}`)
	if _, err := tool2.Execute(context.Background(), json.RawMessage(`{"location":"杭州"}`)); err == nil {
		t.Fatal("查不到地名应失败")
	}
	up2.setGeo(http.StatusOK, geoShanghai)
	up2.setForecast(http.StatusOK, fcShanghai)
	if _, err := tool2.Execute(context.Background(), json.RawMessage(`{"location":"杭州"}`)); err != nil {
		t.Fatalf("查不到的结果不应被缓存，重试应成功: %v", err)
	}
	if got := up2.geoCounts(); got != 2 {
		t.Fatalf("查不到地名不应缓存（应回源），得到 %d 次请求", got)
	}

	// 3) 天气失败不被缓存：回源后成功
	tool3, up3 := newWeatherTestTool(t, 2*time.Second)
	up3.setGeo(http.StatusOK, geoShanghai)
	up3.setForecast(http.StatusBadGateway, `{}`)
	if _, err := tool3.Execute(context.Background(), json.RawMessage(`{"location":"北京"}`)); err == nil {
		t.Fatal("天气上游 502 应失败")
	}
	up3.setForecast(http.StatusOK, fcShanghai)
	if _, err := tool3.Execute(context.Background(), json.RawMessage(`{"location":"北京"}`)); err != nil {
		t.Fatalf("天气失败不应被缓存，重试应成功: %v", err)
	}
	if got := up3.fcCounts(); got != 2 {
		t.Fatalf("天气失败不应缓存（应回源），得到 %d 次请求", got)
	}
}

// ---- 缓存容量上限（直接对缓存做单元断言） ----

func TestWeatherCacheCapacityReset(t *testing.T) {
	// 无过期项可清时：超限整体重置，最旧的键丢失
	c := newWeatherCache[string](time.Minute, 2)
	c.put("a", "1")
	c.put("b", "2")
	c.put("c", "3")
	if _, ok := c.get("a"); ok {
		t.Fatal("超限重置后最旧的 a 应丢失")
	}
	if _, ok := c.get("b"); ok {
		t.Fatal("超限重置后 b 应丢失")
	}
	if v, ok := c.get("c"); !ok || v != "3" {
		t.Fatalf("最后写入的 c 应保留: %v %v", v, ok)
	}
}

func TestWeatherCacheCapacityEvictsExpiredFirst(t *testing.T) {
	// 有过期项可清时：先清过期项，未过期的保留
	base := time.Now()
	c := newWeatherCache[string](time.Minute, 2)
	c.now = func() time.Time { return base }
	c.put("a", "1") // a 将在 1 分钟后过期
	base = base.Add(2 * time.Minute)
	c.put("b", "2")
	c.put("c", "3") // 触发容量兜底：过期项 a 被清，b/c 保留
	if _, ok := c.get("a"); ok {
		t.Fatal("过期的 a 应被清理")
	}
	if v, ok := c.get("b"); !ok || v != "2" {
		t.Fatalf("未过期的 b 应保留: %v %v", v, ok)
	}
	if v, ok := c.get("c"); !ok || v != "3" {
		t.Fatalf("未过期的 c 应保留: %v %v", v, ok)
	}
}

func TestWeatherCacheNilIsNoop(t *testing.T) {
	var c *weatherCache[string]
	c.put("a", "1") // nil 缓存写入不 panic
	if _, ok := c.get("a"); ok {
		t.Fatal("nil 缓存读取应未命中")
	}
}

// ---- 瞬时网络错误重试与失败日志 ----

// captureWeatherLog 把 zerolog 全局 logger 临时换成写进缓冲的（工具在包内
// 直接用全局 logger 输出，没有注入点），返回缓冲指针，测试结束自动恢复。
func captureWeatherLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := log.Logger
	log.Logger = zerolog.New(buf)
	t.Cleanup(func() { log.Logger = prev })
	return buf
}

// flakyRoundTripper 前 failTimes 次请求返回连接类瞬时错误，之后转发给 next：
// 用它在不碰真实网络的前提下模拟「DNS 抖动 / 连接被重置」后恢复。
// 注意连接层失败到不了 httptest 服务器，尝试次数要看 calls 而不是 geoCounts。
type flakyRoundTripper struct {
	mu        sync.Mutex
	failTimes int
	calls     int
	next      http.RoundTripper
}

func (f *flakyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls++
	if f.failTimes > 0 {
		f.failTimes--
		f.mu.Unlock()
		// 形状仿照真实拨号失败：*net.OpError 会再被 http.Client 包进 *url.Error
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection reset by peer")}
	}
	f.mu.Unlock()
	return f.next.RoundTrip(req)
}

func (f *flakyRoundTripper) remaining() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failTimes
}

func (f *flakyRoundTripper) attempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// warnLines 数缓冲里 WARN 级别的日志行数。
func warnLines(buf *bytes.Buffer) int {
	n := 0
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, `"level":"warn"`) {
			n++
		}
	}
	return n
}

// TestWeatherToolRetriesTransientNetErrorOnce 第一次请求连接类错误、
// 第二次成功：工具应成功，且总共只尝试了 2 次（重试一次）。
func TestWeatherToolRetriesTransientNetErrorOnce(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	buf := captureWeatherLog(t)
	rt := &flakyRoundTripper{failTimes: 1, next: http.DefaultTransport}
	tool.client = &http.Client{Transport: rt}
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)

	res, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err != nil {
		t.Fatalf("瞬时错误重试后应成功: %v", err)
	}
	if !strings.Contains(res.Content, "上海：当前 18°C") {
		t.Fatalf("重试成功的内容不符: %s", res.Content)
	}
	if got := rt.attempts(); got != 3 {
		t.Fatalf("传输器应共 3 次尝试（地名失败 1 + 重试 1 + 天气 1），得到 %d 次", got)
	}
	if left := rt.remaining(); left != 0 {
		t.Fatalf("连接错误应只注入 1 次，还剩 %d 次", left)
	}
	// 第 1 次死在连接层（上游看不到），只有重试的那次到达了假上游
	if got := up.geoCounts(); got != 1 {
		t.Fatalf("到达上游的地理编码应 1 次，得到 %d 次", got)
	}
	if got := up.fcCounts(); got != 1 {
		t.Fatalf("取天气不应被地名阶段的重试波及，得到 %d 次", got)
	}

	// 失败的尝试要记一条 WARN：带阶段、地名、尝试序号、耗时与底层错误
	if got := warnLines(buf); got != 1 {
		t.Fatalf("应恰好 1 条 WARN，得到 %d 条\n日志: %s", got, buf.String())
	}
	for _, part := range []string{
		`"stage":"地名解析"`, `"location":"上海"`, `"attempt":1`,
		`"elapsed"`, "connection reset by peer",
	} {
		if !strings.Contains(buf.String(), part) {
			t.Fatalf("WARN 缺少 %s\n日志: %s", part, buf.String())
		}
	}
}

// TestWeatherToolNoRetryOnHTTPStatus 上游 HTTP 500 不是瞬时网络错误：不重试，
// 直接失败并记下状态码。
func TestWeatherToolNoRetryOnHTTPStatus(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	buf := captureWeatherLog(t)
	up.setGeo(http.StatusInternalServerError, `{}`)

	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil || !strings.Contains(err.Error(), "天气服务暂时不可用") {
		t.Fatalf("上游 500 的说明不符: %v", err)
	}
	if got := up.geoCounts(); got != 1 {
		t.Fatalf("HTTP 500 不应重试，得到 %d 次请求", got)
	}
	if got := warnLines(buf); got != 1 {
		t.Fatalf("应恰好 1 条 WARN，得到 %d 条\n日志: %s", got, buf.String())
	}
	if !strings.Contains(buf.String(), "上游返回状态码 500") || !strings.Contains(buf.String(), `"stage":"地名解析"`) {
		t.Fatalf("WARN 应带阶段与状态码\n日志: %s", buf.String())
	}
}

// TestWeatherToolNoRetryOnBadJSON 响应不是合法 JSON 不是瞬时网络错误：不重试。
func TestWeatherToolNoRetryOnBadJSON(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	buf := captureWeatherLog(t)
	up.setGeo(http.StatusOK, `<html>not json</html>`)

	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil || !strings.Contains(err.Error(), "天气服务暂时不可用") {
		t.Fatalf("响应解析失败的说明不符: %v", err)
	}
	if got := up.geoCounts(); got != 1 {
		t.Fatalf("解析失败不应重试，得到 %d 次请求", got)
	}
	if got := warnLines(buf); got != 1 {
		t.Fatalf("应恰好 1 条 WARN，得到 %d 条\n日志: %s", got, buf.String())
	}
	if !strings.Contains(buf.String(), "响应解析失败") {
		t.Fatalf("WARN 应带底层解析错误\n日志: %s", buf.String())
	}
}

// TestWeatherToolRetryStillFailsKeepsMessage 两次尝试都失败：尝试恰好 2 次
// （都死在连接层，没到上游），回给模型的文案与现在保持一致（不暴露底层细节）。
func TestWeatherToolRetryStillFailsKeepsMessage(t *testing.T) {
	tool, up := newWeatherTestTool(t, 2*time.Second)
	buf := captureWeatherLog(t)
	rt := &flakyRoundTripper{failTimes: 2, next: http.DefaultTransport}
	tool.client = &http.Client{Transport: rt}
	up.setGeo(http.StatusOK, geoShanghai)
	up.setForecast(http.StatusOK, fcShanghai)

	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	want := "查询「上海」的天气失败（天气服务暂时不可用），可以稍后重试或改用联网搜索"
	if err == nil || err.Error() != want {
		t.Fatalf("重试后仍失败的文案应与现状一致。\n得到: %v\n期望: %s", err, want)
	}
	if got := rt.attempts(); got != 2 {
		t.Fatalf("应恰好尝试 2 次（重试一次），得到 %d 次", got)
	}
	if got := up.geoCounts(); got != 0 {
		t.Fatalf("两次都死在连接层，不应到达上游，得到 %d 次", got)
	}
	if got := warnLines(buf); got != 2 {
		t.Fatalf("两次失败应各 1 条 WARN 共 2 条，得到 %d 条\n日志: %s", got, buf.String())
	}
}

// TestWeatherToolStageTimeoutNoRetry 阶段超时是预算耗尽，不是瞬时错误：
// 不重试（若误重试，请求次数会超过 1）。
func TestWeatherToolStageTimeoutNoRetry(t *testing.T) {
	tool, up := newWeatherTestTool(t, 5*time.Second)
	up.setGeo(http.StatusOK, geoShanghai)
	up.setDelays(300*time.Millisecond, 0)
	tool.geoTimeout = 80 * time.Millisecond

	_, err := tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`))
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("阶段超时的说明不符: %v", err)
	}
	if got := up.geoCounts(); got != 1 {
		t.Fatalf("阶段超时不应重试，得到 %d 次请求", got)
	}

	// 取天气阶段同理（此时地名解析快速成功）
	tool.geoTimeout = 5 * time.Second
	tool.fcTimeout = 80 * time.Millisecond
	up.setDelays(0, 300*time.Millisecond)
	if _, err = tool.Execute(context.Background(), json.RawMessage(`{"location":"上海"}`)); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("天气阶段超时的说明不符: %v", err)
	}
	if got := up.fcCounts(); got != 1 {
		t.Fatalf("天气阶段超时不应重试，得到 %d 次请求", got)
	}
}

// TestIsTransientNetErr 瞬时网络错误的判别：net.Error 与 EOF 重试，
// context 截止、状态码、解析失败、查不到地名不重试。
func TestIsTransientNetErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"拨号超时", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		{"DNS 临时失败", &net.DNSError{Err: "i/o timeout", Name: "geocoding-api.open-meteo.com", IsTemporary: true}, true},
		{"连接被重置", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}, true},
		{"EOF", io.EOF, true},
		{"客户端包装的 EOF", &url.Error{Op: "Get", URL: "https://example.com", Err: io.EOF}, true},
		{"context 截止", context.DeadlineExceeded, false},
		{"客户端包装的截止", &url.Error{Op: "Get", URL: "https://example.com", Err: context.DeadlineExceeded}, false},
		{"上游状态码", errors.New("上游返回状态码 500"), false},
		{"解析失败", fmt.Errorf("响应解析失败: %w", errors.New("invalid character '<'")), false},
		{"查不到地名", errWeatherNotFound, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := isTransientNetErr(c.err); got != c.want {
			t.Fatalf("%s: isTransientNetErr = %v，期望 %v", c.name, got, c.want)
		}
	}
}
