package agentkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Open-Meteo 免费接口（不需要密钥）与超时、缓存的取值集中在这里。
// 上游在国内时好时坏（实测新建连接有时全部成功、有时连续 DNS 解析失败
// 与拨号超时，2026-11），瞬时网络错误会自动重试一次；每次尝试各自分配
// 超时，最坏情况两阶段各试两次：4.5s×4 + 间隔 200ms×2 = 18.4s，仍落在
// 整体 20s 兜底之内。单次超时必须大于连接超时（3s），否则连接级失败会
// 先被阶段截止截住、变成不可重试的 context 截止错误。
const (
	weatherGeocodingURL = "https://geocoding-api.open-meteo.com/v1/search"
	weatherForecastURL  = "https://api.open-meteo.com/v1/forecast"

	weatherGeocodeTimeout  = 4500 * time.Millisecond // 地名解析单次尝试
	weatherForecastTimeout = 4500 * time.Millisecond // 取天气单次尝试
	weatherRetryDelay      = 200 * time.Millisecond  // 重试前的短暂间隔
	weatherTotalTimeout    = 20 * time.Second        // 两阶段（含重试）的整体上限

	weatherGeoCacheTTL = 7 * 24 * time.Hour // 地名解析结果基本不变，缓存 7 天
	weatherCacheTTL    = 10 * time.Minute   // 天气有时效，缓存 10 分钟
	// 缓存容量上限：地名是开放集合，兜底防止内存无限增长
	weatherCacheMaxEntries = 512
)

// errWeatherNotFound 是内部哨兵：地理编码没有命中任何地名（用户给的城市查不到）。
var errWeatherNotFound = errors.New("weather: geocoding result is empty")

// 阶段名只进日志字段 stage，方便运维区分失败发生在哪一步。
const (
	weatherStageGeocode  = "地名解析"
	weatherStageForecast = "取天气"
)

// sharedWeatherHTTPClient 是带连接复用的共享客户端。工具实例随每次生成重新
// 构造，客户端必须挂在包级单例上，否则每次调用都重新做 TCP/TLS 握手，
// 对慢链路是双重浪费。连接与 TLS 握手超时（3s）要小于单次尝试超时
// （4.5s），让连接级失败先暴露成可重试的 net.Error，见常量处的说明。
//
// 与网关「出站一律不用环境代理」的口径不同，这里保留 ProxyFromEnvironment：
// 两个上游地址是包内常量、用户输入只进查询串，不构成 SSRF 面（netguard 的
// 逐 IP 校验是为「用户可配置目标地址」的出站设计的）；Open-Meteo 在国内
// 访问不稳，经环境变量配代理是现实可用的补救。但重定向不跟随
// （ErrUseLastResponse：3xx 当响应原样返回，getJSON 按「非 200」归为上游
// 故障）：上游若被劫持或跳转，不能借 30x 把请求引到别处——这是纵深加固。
var sharedWeatherHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   3 * time.Second,
		ExpectContinueTimeout: time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// 共享缓存：工具实例随每次生成重新构造（chat 模块 buildTools 每次生成调用
// 一次 NewWeatherTool），缓存必须挂在包级单例上才能跨生成命中；
// 单元测试直接构造 weatherTool 字面量，各用例用自己的空缓存互相隔离。
var (
	sharedGeoCache     = newWeatherCache[weatherGeoResult](weatherGeoCacheTTL, weatherCacheMaxEntries)
	sharedWeatherCache = newWeatherCache[weatherToolResult](weatherCacheTTL, weatherCacheMaxEntries)
)

// weatherCache 是带过期时间与容量上限的进程内缓存。M1 是单实例部署，
// 进程内缓存即可；多实例部署时应换成 Redis 集中缓存——各实例各自回源
// 行为仍正确，只是浪费上游请求。超过容量时先清过期项，仍满则整体重置：
// 这里只要「不无限增长」这条底线，不追求精确的 LRU 淘汰。
type weatherCache[T any] struct {
	mu      sync.Mutex
	entries map[string]weatherCacheEntry[T]
	ttl     time.Duration
	max     int
	now     func() time.Time // 测试可注入假时钟推进过期
}

type weatherCacheEntry[T any] struct {
	value   T
	expires time.Time
}

func newWeatherCache[T any](ttl time.Duration, max int) *weatherCache[T] {
	return &weatherCache[T]{
		entries: make(map[string]weatherCacheEntry[T]),
		ttl:     ttl,
		max:     max,
		now:     time.Now,
	}
}

// get 取缓存项；过期视为未命中并顺手清掉。nil 缓存（部分测试构造）按未命中处理。
func (c *weatherCache[T]) get(key string) (T, bool) {
	if c == nil {
		var zero T
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		var zero T
		return zero, false
	}
	if c.now().After(e.expires) {
		delete(c.entries, key)
		var zero T
		return zero, false
	}
	return e.value, true
}

// put 写缓存项。nil 缓存按丢弃处理。
func (c *weatherCache[T]) put(key string, value T) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.max {
		c.evictLocked()
	}
	c.entries[key] = weatherCacheEntry[T]{value: value, expires: c.now().Add(c.ttl)}
}

// evictLocked 容量兜底（调用方已持锁）：先清过期项，仍满则整体重置。
func (c *weatherCache[T]) evictLocked() {
	now := c.now()
	for k, e := range c.entries {
		if now.After(e.expires) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= c.max {
		c.entries = make(map[string]weatherCacheEntry[T])
	}
}

type weatherTool struct {
	geoURL      string
	forecastURL string
	// 超时按阶段设置：geoTimeout / fcTimeout 是各阶段「单次尝试」的超时，
	// 重试时重新分配；totalTimeout 是覆盖两阶段（含重试）的整体兜底。
	geoTimeout   time.Duration
	fcTimeout    time.Duration
	totalTimeout time.Duration
	client       *http.Client
	geoCache     *weatherCache[weatherGeoResult]
	weatherCache *weatherCache[weatherToolResult]
}

// NewWeatherTool 构造内置的 get_weather 工具，直连 Open-Meteo 免费接口。
// 天气是公开数据，不挂用户的渠道配置；客户端与缓存用包级共享单例。
func NewWeatherTool() Tool {
	return &weatherTool{
		geoURL:       weatherGeocodingURL,
		forecastURL:  weatherForecastURL,
		geoTimeout:   weatherGeocodeTimeout,
		fcTimeout:    weatherForecastTimeout,
		totalTimeout: weatherTotalTimeout,
		client:       sharedWeatherHTTPClient,
		geoCache:     sharedGeoCache,
		weatherCache: sharedWeatherCache,
	}
}

func (t *weatherTool) Name() string { return "get_weather" }

func (t *weatherTool) Description() string {
	return "查询某个城市当前的天气和今明两天的预报。当用户询问天气、气温、会不会下雨、穿什么合适等与天气有关的问题时使用。" +
		"参数 location 是城市名（中文或英文，例如 上海、北京、Tokyo）；只支持城市粒度，查不到的地名会明确说明。"
}

func (t *weatherTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"location":{"type":"string","description":"城市名，中文或英文，例如 上海、Tokyo"}},"required":["location"]}`)
}

func (t *weatherTool) Sensitive() bool { return false }

// weatherGeoResult 是地理编码命中的第一条结果（只需要名称与经纬度）。
type weatherGeoResult struct {
	Name      string  `json:"name"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// weatherToolResult 是缓存里的天气结果（渲染好的模型文本与用户摘要）。
type weatherToolResult struct {
	Content string
	Summary string
}

// weatherCurrent 是 forecast 接口的 current 块。字段全部用指针：
// 上游对个别字段可能返回 null 或缺省，指针让「没有数据」与「是 0」可区分。
type weatherCurrent struct {
	Temperature         *float64 `json:"temperature_2m"`
	ApparentTemperature *float64 `json:"apparent_temperature"`
	RelativeHumidity    *float64 `json:"relative_humidity_2m"`
	WeatherCode         *float64 `json:"weather_code"`
	WindSpeed           *float64 `json:"wind_speed_10m"`
}

// weatherDaily 是 forecast 接口的 daily 块，forecast_days=2 时各数组至多两项。
type weatherDaily struct {
	Time              []string   `json:"time"`
	TempMax           []*float64 `json:"temperature_2m_max"`
	TempMin           []*float64 `json:"temperature_2m_min"`
	PrecipProbability []*float64 `json:"precipitation_probability_max"`
	WeatherCode       []*float64 `json:"weather_code"`
}

func (t *weatherTool) Execute(ctx context.Context, args json.RawMessage) (ToolResult, error) {
	var a struct {
		Location string `json:"location"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败：location 是必填的字符串")
	}
	// 规范化（去首尾空白）后的地名同时是两级缓存的键
	loc := strings.TrimSpace(a.Location)
	if loc == "" {
		return ToolResult{}, fmt.Errorf("缺少城市名 location")
	}

	// 整体兜底上限：各阶段超时在它之内各自生效
	ctx, cancel := context.WithTimeout(ctx, t.totalTimeout)
	defer cancel()

	// 天气缓存命中：直接回结果，不请求上游
	if hit, ok := t.weatherCache.get(loc); ok {
		return ToolResult{Content: hit.Content, Summary: hit.Summary}, nil
	}

	// 地名解析：结果基本不变，缓存 7 天；解析失败（查不到）不缓存，
	// 改个地名重试应回源
	geo, cached := t.geoCache.get(loc)
	if !cached {
		var res weatherGeoResult
		err := t.withRetry(ctx, t.geoTimeout, weatherStageGeocode, loc, func(actx context.Context) error {
			var e error
			res, e = t.geocode(actx, loc)
			return e
		})
		if err != nil {
			if errors.Is(err, errWeatherNotFound) {
				return ToolResult{}, fmt.Errorf("没能查到「%s」的天气，可以确认地名后重试，或改用联网搜索", loc)
			}
			return ToolResult{}, t.wrapUpstreamErr(ctx, loc, err)
		}
		geo = res
		t.geoCache.put(loc, geo)
	}

	// 取天气：失败不缓存，重试应回源
	var cur *weatherCurrent
	var daily *weatherDaily
	err := t.withRetry(ctx, t.fcTimeout, weatherStageForecast, loc, func(actx context.Context) error {
		var e error
		cur, daily, e = t.forecast(actx, geo.Latitude, geo.Longitude)
		return e
	})
	if err != nil {
		return ToolResult{}, t.wrapUpstreamErr(ctx, loc, err)
	}

	content := renderWeather(geo.Name, cur, daily)
	summary := fmt.Sprintf("%s：当前 %s，%s", geo.Name, weatherTempText(cur.Temperature, "暂无观测"),
		weatherCodeText(floatCode(cur.WeatherCode)))
	t.weatherCache.put(loc, weatherToolResult{Content: content, Summary: summary})
	return ToolResult{Content: content, Summary: summary}, nil
}

// geocode 把城市名解析成经纬度与名称，取结果里的第一条。
func (t *weatherTool) geocode(ctx context.Context, loc string) (weatherGeoResult, error) {
	q := url.Values{"name": {loc}, "count": {"1"}, "language": {"zh"}, "format": {"json"}}
	var res struct {
		Results []weatherGeoResult `json:"results"`
	}
	if err := t.getJSON(ctx, t.geoURL+"?"+q.Encode(), &res); err != nil {
		return weatherGeoResult{}, err
	}
	if len(res.Results) == 0 {
		return weatherGeoResult{}, errWeatherNotFound
	}
	return res.Results[0], nil
}

// forecast 查当前天气与今明两天的预报，字段缺失时容忍为空（渲染时降级）。
func (t *weatherTool) forecast(ctx context.Context, lat, lng float64) (*weatherCurrent, *weatherDaily, error) {
	q := url.Values{
		"latitude":      {fmt.Sprintf("%f", lat)},
		"longitude":     {fmt.Sprintf("%f", lng)},
		"current":       {"temperature_2m,relative_humidity_2m,apparent_temperature,weather_code,wind_speed_10m"},
		"daily":         {"temperature_2m_max,temperature_2m_min,precipitation_probability_max,weather_code"},
		"timezone":      {"auto"},
		"forecast_days": {"2"},
	}
	var res struct {
		Current weatherCurrent `json:"current"`
		Daily   weatherDaily   `json:"daily"`
	}
	if err := t.getJSON(ctx, t.forecastURL+"?"+q.Encode(), &res); err != nil {
		return nil, nil, err
	}
	return &res.Current, &res.Daily, nil
}

// getJSON GET 一个 JSON 接口并解码进 out；非 200、读失败、解码失败都返回错误。
func (t *weatherTool) getJSON(ctx context.Context, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("上游返回状态码 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("响应解析失败: %w", err)
	}
	return nil
}

// isTransientNetErr 判断是否是值得重试的瞬时网络错误：DNS 临时失败、连接
// 超时、连接被重置、EOF 等 net.Error（HTTP 客户端会把它们包在 *url.Error
// 里，所以用 errors.As 穿透取）。context 截止（阶段或整体超时）说明预算
// 已经耗尽，不再重试——注意它本身也实现了 net.Error，必须先排除；
// HTTP 4xx/5xx、响应解析失败、查不到地名都不是瞬时网络错误。
func isTransientNetErr(err error) bool {
	if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// withRetry 执行一次上游调用，瞬时网络错误自动重试一次。每次尝试独立分配
// attemptTimeout 超时（派生自整体 ctx），两次尝试之间只隔 weatherRetryDelay；
// 其余错误（HTTP 4xx/5xx、解析失败、查不到地名、阶段或整体超时）原样返回。
// 每个失败的尝试都记一条 WARN，带上阶段、地名、尝试序号、耗时与底层错误：
// 回给模型的只有笼统文案，排查瞬时网络抖动全靠这条日志。
func (t *weatherTool) withRetry(parent context.Context, attemptTimeout time.Duration, stage, loc string, attempt func(context.Context) error) error {
	for n := 1; ; n++ {
		start := time.Now()
		ctx, cancel := context.WithTimeout(parent, attemptTimeout)
		err := attempt(ctx)
		cancel()
		if err == nil || errors.Is(err, errWeatherNotFound) {
			// 查不到地名是正常的空结果，不是上游故障：不记日志也不重试
			return err
		}
		log.Warn().Err(err).Str("stage", stage).Str("location", loc).
			Int("attempt", n).Dur("elapsed", time.Since(start)).
			Msg("天气工具上游请求失败")
		if n > 1 || !isTransientNetErr(err) || parent.Err() != nil {
			return err
		}
		// 重试前只等一个很短的间隔；等待中整体预算耗尽就放弃重试
		select {
		case <-time.After(weatherRetryDelay):
		case <-parent.Done():
			return err
		}
	}
}

// wrapUpstreamErr 把阶段超时与其他上游错误整理成一句中文说明。
// 工具失败不中断对话：说明会作为工具结果回填给模型，让它自己决定下一步；
// 底层原因已由 withRetry 记入日志，不暴露技术细节给模型或用户。
func (t *weatherTool) wrapUpstreamErr(ctx context.Context, loc string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("查询「%s」的天气超时了，可以稍后重试或改用联网搜索", loc)
	}
	return fmt.Errorf("查询「%s」的天气失败（天气服务暂时不可用），可以稍后重试或改用联网搜索", loc)
}

// renderWeather 把当前天气与两天预报拼成紧凑的中文文本。
// 各字段都可能缺失，缺哪段就跳过哪段，不因个别字段为 null 输出失败。
func renderWeather(name string, cur *weatherCurrent, daily *weatherDaily) string {
	var b strings.Builder
	b.WriteString(name)
	b.WriteString("：当前 ")
	if cur == nil || cur.Temperature == nil {
		b.WriteString("暂无观测")
	} else {
		fmt.Fprintf(&b, "%.0f°C", *cur.Temperature)
	}
	if cur != nil && cur.ApparentTemperature != nil {
		fmt.Fprintf(&b, "（体感 %.0f°C）", *cur.ApparentTemperature)
	}
	if cur != nil && cur.WeatherCode != nil {
		fmt.Fprintf(&b, "，%s", weatherCodeText(int(*cur.WeatherCode)))
	}
	if cur != nil && cur.RelativeHumidity != nil {
		fmt.Fprintf(&b, "，湿度 %.0f%%", *cur.RelativeHumidity)
	}
	if cur != nil && cur.WindSpeed != nil {
		fmt.Fprintf(&b, "，风速 %.1f m/s", *cur.WindSpeed)
	}
	if daily != nil {
		var days []string
		// 今天只报温度区间（当前天气现象已在前面）；明天补天气现象与降水概率
		if d0 := dailyTemps(*daily, 0); d0 != "" {
			days = append(days, "今天 "+d0)
		}
		if len(daily.Time) > 1 {
			if d1 := dailyPart(*daily, 1); d1 != "" {
				days = append(days, "明天 "+d1)
			}
		}
		if len(days) > 0 {
			b.WriteString("；" + strings.Join(days, "，"))
		}
	}
	return b.String()
}

// dailyTemps 渲染第 i 天的最低~最高温度，缺失时返回空串。
func dailyTemps(d weatherDaily, i int) string {
	if i < len(d.TempMin) && i < len(d.TempMax) && d.TempMin[i] != nil && d.TempMax[i] != nil {
		return fmt.Sprintf("%.0f~%.0f°C", *d.TempMin[i], *d.TempMax[i])
	}
	return ""
}

// dailyPart 渲染第 i 天：温度区间、天气现象与降水概率（缺失的省略）。
func dailyPart(d weatherDaily, i int) string {
	var b strings.Builder
	b.WriteString(dailyTemps(d, i))
	if i < len(d.WeatherCode) && d.WeatherCode[i] != nil {
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(weatherCodeText(int(*d.WeatherCode[i])))
	}
	if i < len(d.PrecipProbability) && d.PrecipProbability[i] != nil {
		fmt.Fprintf(&b, "（降水概率 %.0f%%）", *d.PrecipProbability[i])
	}
	return b.String()
}

// weatherTempText 温度的展示文本，缺失时给替代文案。
func weatherTempText(v *float64, fallback string) string {
	if v == nil {
		return fallback
	}
	return fmt.Sprintf("%.0f°C", *v)
}

// floatCode 容忍 null 的天气码读取。
func floatCode(v *float64) int {
	if v == nil {
		return -1 // 落到「未知」
	}
	return int(*v)
}

// weatherCodeText 把 Open-Meteo 的 weather_code 映射成中文天气现象，
// 区间外（含无数据）一律归为「未知」。
func weatherCodeText(code int) string {
	switch {
	case code == 0:
		return "晴"
	case code >= 1 && code <= 2:
		return "少云到多云"
	case code == 3:
		return "阴"
	case code == 45 || code == 48:
		return "雾"
	case code >= 51 && code <= 57:
		return "毛毛雨"
	case code >= 61 && code <= 67:
		return "雨"
	case code >= 71 && code <= 77:
		return "雪"
	case code >= 80 && code <= 82:
		return "阵雨"
	case code == 85 || code == 86:
		return "阵雪"
	case code >= 95 && code <= 99:
		return "雷雨"
	default:
		return "未知"
	}
}
