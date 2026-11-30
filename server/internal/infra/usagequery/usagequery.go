// Package usagequery 是渠道消耗日志接口的基础设施客户端（纯出网，不连库）。
// new-api 一类中转站提供 /api/status（汇率参数）与 /api/log/token（某把
// Key 的逐次消耗日志），用量对账（usagebill 模块）据此把真实金额回填进
// usage_logs.cost。官方直连渠道没有这类接口，探测结果按「不支持」处理。
//
// 密钥纪律：API Key 只进 Authorization 请求头，绝不进日志、错误信息与
// 任何返回的结构体。出网走 netguard 受控拨号（与渠道模块现用的安全传输
// 同一实现），响应体有大小上限，防止异常上游把内存撑爆。
package usagequery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// 错误哨兵：调用方（对账模块）用 errors.Is 分类处置——
// 不支持记 supported=false 跳过本轮；鉴权失败与限流记 last_error 后退避；
// 数据不合法原样记进 last_error，下一轮重拉。
var (
	ErrUnsupported = errors.New("渠道不支持消耗日志接口")
	ErrAuth        = errors.New("渠道密钥被拒绝")
	ErrRateLimited = errors.New("渠道请求被限流")
	ErrBadData     = errors.New("渠道返回的数据不合法")
)

// 响应体上限：逐次日志一页最多 100 条，4 MiB 足够；超出按数据不合法处理。
const defaultMaxResponseBytes = 4 << 20

// Options 客户端可调参数，零值即可用。
type Options struct {
	HTTPClient       *http.Client  // 为 nil 时用 netguard 受控拨号的默认实现
	MaxResponseBytes int64         // 响应体上限；<=0 取默认 4 MiB
	Timeout          time.Duration // 默认客户端的整体超时；<=0 取 15 秒
}

// defaultTimeout 默认客户端的整体超时：一个「连上但不回」的上游不能拖住
// 整轮对账，整体 Timeout 覆盖从拨号到响应体读完的全过程（拨号与 TLS 握手
// 由 transport 层的超时先行兜住）。
const defaultTimeout = 15 * time.Second

// Client 消耗日志接口客户端，构造后可并发使用。
type Client struct {
	http     *http.Client
	maxBytes int64
}

// NewClient 构造客户端。
func NewClient(opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		t := opts.Timeout
		if t <= 0 {
			t = defaultTimeout
		}
		hc = &http.Client{Transport: netguard.Transport(t), Timeout: t}
	}
	max := opts.MaxResponseBytes
	if max <= 0 {
		max = defaultMaxResponseBytes
	}
	return &Client{http: hc, maxBytes: max}
}

// Status 是 /api/status 的探测结论。
type Status struct {
	Supported    bool   // 是否支持消耗日志对账（有 quota_per_unit 才算支持）
	QuotaPerUnit string // 每单位货币的 quota 数（十进制字符串，原样保留精度）
	Currency     string // 币种（远端 quota_display_type，如 CNY）；可空
	Rate         string // 金额换算系数：price 优先，缺省取 usd_exchange_rate，再缺省 1
}

// Status 探测根地址下的 /api/status，判断渠道是否支持消耗日志对账并取回
// 换算参数。404、缺 quota_per_unit 或其值不大于 0 都按不支持返回哨兵错误。
func (c *Client) Status(ctx context.Context, baseURL string) (*Status, error) {
	root := RootURL(baseURL)
	body, err := c.get(ctx, root+"/api/status", "")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := jsonUnmarshalLimited(body, &payload); err != nil {
		return nil, err
	}
	qpu, ok := numString(payload.Data["quota_per_unit"])
	if !ok || !positiveRat(qpu) {
		return nil, ErrUnsupported
	}
	rate := "1"
	if v, ok := numString(payload.Data["price"]); ok && positiveRat(v) {
		rate = v
	} else if v, ok := numString(payload.Data["usd_exchange_rate"]); ok && positiveRat(v) {
		rate = v
	}
	cur, _ := payload.Data["quota_display_type"].(string)
	return &Status{
		Supported:    true,
		QuotaPerUnit: qpu,
		Currency:     cur,
		Rate:         rate,
	}, nil
}

// Log 是一条远端逐次消耗日志（字段与 new-api 的 /api/log/token 对齐）。
// quota 是十进制字符串：金额换算走定点语义，不经 float64。
type Log struct {
	// ID 是远端返回的原始 id。实测它不是稳定标识，而是「按时间倒序的
	// 行号」：最新一条永远是 1，每来一条新日志所有行号整体平移——只作
	// 展示与排序，绝不参与去重（去重只认 Key）。
	ID               string // 远端日志 ID（原样存文本）
	CreatedAt        int64  // 远端扣费时间（秒级时间戳）
	TokenName        string // 令牌名称
	ModelName        string // 模型名
	Quota            string // 扣减的 quota 数（十进制字符串）
	PromptTokens     int64  // 输入 token；远端未给为 0
	CompletionTokens int64  // 输出 token；远端未给为 0
	UseTime          int64  // 上游耗时（秒）
	Group            string // 分组名（如「特价生图分组-4.5分/张」）
	RequestID        string // 上游请求 ID
	Other            string // 上游原始明细（JSON 字符串，含计费模式与单价等）
	// Type 是远端日志的业务类型（new-api 的 type 字段，数字编码，如
	// 2=consume）；只进稳定键与展示，不参与匹配。
	Type string
	// UpstreamRequestID 是上游侧每个请求唯一的标识（实测形如
	// 202611280054173897156368268d9d6HAE6NzKD）；稳定键的首选来源。
	UpstreamRequestID string
	// Key 是本条日志的稳定键（见 StableKey）：LogsRange 拉取时按批填好
	//（同批同键不同内容的拆条日志加序号区分），账本去重只认它。
	Key string
}

// Logs 拉取某把 Key 自 sinceSeconds（秒级时间戳，含）以来的消耗日志。
// 中转站的 page/page_size 等参数普遍不生效（始终返回最近的最多约 100 条），
// 只有 start_timestamp 可靠，所以翻页依赖游标推进而不是分页参数。
func (c *Client) Logs(ctx context.Context, baseURL, apiKey string, sinceSeconds int64) ([]Log, error) {
	return c.LogsRange(ctx, baseURL, apiKey, sinceSeconds, 0)
}

// LogsRange 在 [sinceSeconds, endSeconds]（秒级时间戳，含两端；endSeconds
// 为 0 表示不设上界）内拉取消耗日志。上游只回最近约 100 条，满页时调用方
// 用「本页最旧一条的时间 − 1 秒」作 endSeconds 继续向前翻，把超过一页的
// 积压取全。
func (c *Client) LogsRange(ctx context.Context, baseURL, apiKey string, sinceSeconds, endSeconds int64) ([]Log, error) {
	root := RootURL(baseURL)
	u := root + "/api/log/token?page=0&page_size=100&start_timestamp=" + strconv.FormatInt(sinceSeconds, 10)
	if endSeconds > 0 {
		u += "&end_timestamp=" + strconv.FormatInt(endSeconds, 10)
	}
	body, err := c.get(ctx, u, "Bearer "+apiKey)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Success *bool            `json:"success"`
		Message string           `json:"message"`
		Data    []map[string]any `json:"data"`
	}
	if err := jsonUnmarshalLimited(body, &payload); err != nil {
		return nil, err
	}
	if payload.Success != nil && !*payload.Success {
		// 远端 message 会进日志与 last_error：截断并抹掉形如 Bearer xxx /
		// sk-xxx 的凭证片段，其余文本保留便于排障
		return nil, fmt.Errorf("渠道日志接口返回失败: %s", sanitizeUpstreamMessage(payload.Message))
	}
	out := make([]Log, 0, len(payload.Data))
	for i, item := range payload.Data {
		log, err := parseLog(item)
		if err != nil {
			return nil, fmt.Errorf("%w: 第 %d 条日志: %v", ErrBadData, i+1, err)
		}
		out = append(out, log)
	}
	assignLogKeys(out)
	return out, nil
}

// StableKey 返回远端日志的稳定键。远端返回的 id 实测是「按时间倒序的
// 行号」（最新一条永远是 1，每来一条新日志所有行号平移），拿它做账本唯一
// 键会让新日志与旧日志撞键，把旧行的金额错配到新调用上。稳定键依次取：
//  1. upstream_request_id 非空 → "uri:" + 它（上游每个请求一个）；
//  2. 否则 request_id 非空 → "rid:" + 它；
//  3. 都没有 → "sha:" + SHA-256(内容指纹)。
//
// 前缀隔离三个命名空间，避免不同来源的巧合同名。同批 upstream_request_id
// 相同但内容不同的拆条日志由 assignLogKeys 加 "#序号" 区分，不在这里处理。
func (l Log) StableKey() string {
	if l.UpstreamRequestID != "" {
		return "uri:" + l.UpstreamRequestID
	}
	if l.RequestID != "" {
		return "rid:" + l.RequestID
	}
	sum := sha256.Sum256([]byte(l.fingerprint()))
	return "sha:" + hex.EncodeToString(sum[:])
}

// fingerprint 内容指纹：一条日志的计费要素拼接串。既是没有请求标识时
// 稳定键的哈希输入，也是判断「同键两条日志是否同一笔」的依据。
func (l Log) fingerprint() string {
	return strings.Join([]string{
		strconv.FormatInt(l.CreatedAt, 10),
		l.ModelName,
		l.Quota,
		strconv.FormatInt(l.PromptTokens, 10),
		strconv.FormatInt(l.CompletionTokens, 10),
		l.TokenName,
		l.Type,
	}, "|")
}

// assignLogKeys 给一批日志填稳定键。同一批里出现两条 upstream_request_id
// 相同但计费要素不同的日志（上游把一次请求拆成多条记账）时全部保留：
// 按内容指纹排序后，第一条保持裸键，其余在键尾加 "#2"、"#3" 区分——
// 排序只依赖日志内容，跨轮拉到同一批时编号保持稳定，不丢任何一条。
func assignLogKeys(logs []Log) {
	groups := make(map[string][]int, len(logs))
	for i := range logs {
		base := logs[i].StableKey()
		logs[i].Key = base
		groups[base] = append(groups[base], i)
	}
	for _, idxs := range groups {
		if len(idxs) < 2 {
			continue
		}
		sort.Slice(idxs, func(a, b int) bool {
			return logs[idxs[a]].fingerprint() < logs[idxs[b]].fingerprint()
		})
		distinct := 0
		prev := ""
		for n, i := range idxs {
			fp := logs[i].fingerprint()
			if n == 0 {
				prev, distinct = fp, 1
				continue // 第一个内容保持裸键
			}
			if fp != prev {
				distinct++
				prev = fp
			}
			if distinct > 1 {
				logs[i].Key = logs[i].StableKey() + "#" + strconv.Itoa(distinct)
			}
		}
	}
}

// get 发 GET 请求并读取有上限的响应体。apiKey 只进 Authorization 头；
// 错误信息只含 URL 与状态码，不含任何头内容。
func (c *Client) get(ctx context.Context, url, authorization string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
	}()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrUnsupported
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrAuth
	case http.StatusTooManyRequests:
		return nil, ErrRateLimited
	default:
		return nil, fmt.Errorf("渠道接口返回 HTTP %d", resp.StatusCode)
	}
	return c.readBody(resp.Body)
}

// readBody 读有大小上限的响应体。
func (c *Client) readBody(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, c.maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > c.maxBytes {
		return nil, fmt.Errorf("%w: 响应体超过 %d 字节上限", ErrBadData, c.maxBytes)
	}
	return b, nil
}

// jsonUnmarshalLimited 解析 JSON 并对顶层类型把关。
func jsonUnmarshalLimited(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrBadData, err)
	}
	return nil
}

// 上游返回的 message 文本会进错误、日志与 last_error：截断到 200 字并抹掉
// 形如 Bearer xxx / sk-xxx 的凭证片段（畸形响应可能把请求头原样回显）。
const maxUpstreamMessageRunes = 200

var (
	reBearerToken = regexp.MustCompile(`(?i)bearer\s+\S+`)
	reSKToken     = regexp.MustCompile(`\bsk-[A-Za-z0-9._-]+\b`)
)

// sanitizeUpstreamMessage 清洗远端返回的错误文本。
func sanitizeUpstreamMessage(s string) string {
	s = reBearerToken.ReplaceAllString(s, "Bearer ***")
	s = reSKToken.ReplaceAllString(s, "sk-***")
	rs := []rune(s)
	if len(rs) > maxUpstreamMessageRunes {
		return string(rs[:maxUpstreamMessageRunes])
	}
	return s
}

// parseLog 把一条远端日志对象规整成 Log。id（展示用）与 created_at（稳定
// 键与时间窗的输入）缺了按数据不合法处理；token 数、耗时等缺省 0。
func parseLog(item map[string]any) (Log, error) {
	var l Log
	id, ok := numString(item["id"])
	if !ok || id == "" {
		return Log{}, errors.New("缺少 id")
	}
	l.ID = id
	created, ok := numString(item["created_at"])
	if !ok {
		return Log{}, errors.New("缺少 created_at")
	}
	sec, err := strconv.ParseInt(created, 10, 64)
	if err != nil {
		return Log{}, errors.New("created_at 不是秒级时间戳")
	}
	l.CreatedAt = sec
	if v, ok := numString(item["quota"]); ok {
		l.Quota = v
	}
	l.PromptTokens, _ = intOf(item["prompt_tokens"])
	l.CompletionTokens, _ = intOf(item["completion_tokens"])
	l.UseTime, _ = intOf(item["use_time"])
	l.TokenName, _ = item["token_name"].(string)
	l.ModelName, _ = item["model_name"].(string)
	l.Group, _ = item["group"].(string)
	l.RequestID, _ = item["request_id"].(string)
	l.Other, _ = item["other"].(string)
	// upstream_request_id（稳定键首选）与 type（数字编码）原样收下；
	// type 实测是数字，字符串形态也兼容。
	l.UpstreamRequestID, _ = item["upstream_request_id"].(string)
	switch t := item["type"].(type) {
	case nil:
	case string:
		l.Type = t
	default:
		if s, ok := numString(t); ok {
			l.Type = s
		}
	}
	return l, nil
}

// numString 把 JSON 值规整成十进制字符串（数字原样保留精度，字符串须是
// 合法数字）；其余类型返回 false。
func numString(v any) (string, bool) {
	switch t := v.(type) {
	case json.Number:
		return t.String(), true
	case string:
		if _, ok := new(big.Rat).SetString(strings.TrimSpace(t)); ok {
			return strings.TrimSpace(t), true
		}
		return "", false
	default:
		return "", false
	}
}

// intOf 把 JSON 值规整成 int64；不合法返回 false（调用方按 0 兜底）。
func intOf(v any) (int64, bool) {
	s, ok := numString(v)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// positiveRat 判断十进制串是否是大于 0 的数。
func positiveRat(s string) bool {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	return ok && r.Sign() > 0
}

// RootURL 从渠道 base_url 推导中转站根地址：去掉结尾的 /v数字 路径段
// （/v1、/v4 等，只剥一段，保守处理深层前缀）与尾部斜杠。
// base_url 本身没有 /v数字 段时原样返回。
func RootURL(baseURL string) string {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if i := strings.LastIndex(u, "/"); i > 0 && isVersionSegment(u[i+1:]) {
		u = u[:i]
	}
	return u
}

// isVersionSegment 判断路径段是不是 v数字（如 v1、v4）。
func isVersionSegment(s string) bool {
	if len(s) < 2 || (s[0] != 'v' && s[0] != 'V') {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// CostOf 把远端 quota 换算成金额（元）：quota ÷ quota_per_unit × rate，
// 按 6 位小数四舍五入，返回十进制字符串。三个参数都是十进制字符串，
// 全程定点运算，不经 float64（22500/500000×1 = 0.045000 这类小数必须精确）。
func CostOf(quota, quotaPerUnit, rate string) (string, error) {
	q, ok := new(big.Rat).SetString(strings.TrimSpace(quota))
	if !ok {
		return "", fmt.Errorf("%w: quota 不是合法数字", ErrBadData)
	}
	p, ok := new(big.Rat).SetString(strings.TrimSpace(quotaPerUnit))
	if !ok || p.Sign() <= 0 {
		return "", fmt.Errorf("%w: quota_per_unit 不是大于 0 的数字", ErrBadData)
	}
	r, ok := new(big.Rat).SetString(strings.TrimSpace(rate))
	if !ok || r.Sign() < 0 {
		return "", fmt.Errorf("%w: 汇率不是合法数字", ErrBadData)
	}
	total := new(big.Rat).Mul(new(big.Rat).Quo(q, p), r)
	return roundRat6(total), nil
}

// roundRat6 定点数四舍五入到 6 位小数并格式化成十进制字符串。
// 金额恒非负（quota 与汇率都不小于 0），负数按零截断兜底。
func roundRat6(x *big.Rat) string {
	scaled := new(big.Rat).Mul(x, big.NewRat(1000000, 1))
	half := big.NewRat(1, 2)
	if scaled.Sign() < 0 {
		scaled.Sub(scaled, half)
	} else {
		scaled.Add(scaled, half)
	}
	n := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	return formatScaled6(n)
}

// formatScaled6 把按 1e6 放大的整数格式化成固定 6 位小数的十进制串。
func formatScaled6(n *big.Int) string {
	sign := ""
	if n.Sign() < 0 {
		sign = "-"
		n = new(big.Int).Neg(n)
	}
	s := n.String()
	if len(s) <= 6 {
		return sign + "0." + strings.Repeat("0", 6-len(s)) + s
	}
	return sign + s[:len(s)-6] + "." + s[len(s)-6:]
}
