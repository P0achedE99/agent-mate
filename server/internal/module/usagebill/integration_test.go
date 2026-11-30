package usagebill

// 模块级集成用例：假中转站（httptest）+ 一次性 PostgreSQL。设置环境变量
// 才执行：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:55437/agentmate?sslmode=disable' \
//	    go test ./internal/module/usagebill -run TestIntegration
//
// 走通「写入本地用量 → 假中转站给出逐次消耗日志 → 一轮对账回填真实金额」
// 的闭环：并发同模型的两条聊天按 token 数各配各的、生图与生视频走放宽窗、
// quota=0 记已计费 0 元、token 对不上的不回填但留在账本、第二轮不重复计费、
// 没有可对账的活动渠道时不再请求上游、不支持的渠道只探测一次、鉴权失败
// 原因不含密钥；再验证两个显示接口与归属隔离、统计的计费拆分字段。
// 数据带专属标记，前后各清一次，不依赖库的既有状态。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 测试加密主密钥（明显的假密钥，与渠道模块单测同一把）。
const integCodecKey = "dW5pdC10ZXN0LXNlY3JldC0wMTIzNDU2Nzg5YWJjZGU="

// 假中转站的密钥（只出现在测试进程内，断言 last_error 不含它）。
const integRelayKey = "sk-relay-unit-test-secret"

func init() {
	// httptest 的环回地址会被 netguard 拒绝，测试统一放行
	netguard.DisableForTests()
}

// 固定测试身份（合法 UUID）。
const (
	integUser  = "01970000-0000-7000-8000-000000000001"
	integUserB = "01970000-0000-7000-8000-000000000002"
	integProv  = "01970000-0000-7000-8000-000000000010"
	integProv2 = "01970000-0000-7000-8000-000000000011"
	integConv  = "01970000-0000-7000-8000-000000000020"
)

// relayLog 是假中转站的一条消耗日志（与 new-api 的字段对齐）。
type relayLog struct {
	ID               int64  `json:"id"`
	CreatedAt        int64  `json:"created_at"`
	TokenName        string `json:"token_name,omitempty"`
	ModelName        string `json:"model_name"`
	Quota            int64  `json:"quota"`
	PromptTokens     int64  `json:"prompt_tokens,omitempty"`
	CompletionTokens int64  `json:"completion_tokens,omitempty"`
	Group            string `json:"group,omitempty"`
	RequestID        string `json:"request_id,omitempty"`
	Other            string `json:"other,omitempty"`
}

// fakeRelay 假中转站：/api/status 与 /api/log/token。auth 非空时日志接口
// 校验 Authorization；unsupported 时两个接口都 404。
type fakeRelay struct {
	srv          *httptest.Server
	statusHits   atomic.Int64
	logHits      atomic.Int64
	logs         []relayLog
	auth         string
	unsupported  bool
	lastAuthBody string
}

func newFakeRelay(t *testing.T, r *fakeRelay) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, _ *http.Request) {
		r.statusHits.Add(1)
		if r.unsupported {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"message":"","data":{"quota_per_unit":500000,` +
			`"quota_display_type":"CNY","display_in_currency":true,"price":1,"usd_exchange_rate":7.3}}`))
	})
	mux.HandleFunc("/api/log/token", func(w http.ResponseWriter, req *http.Request) {
		r.logHits.Add(1)
		r.lastAuthBody = req.Header.Get("Authorization")
		if r.unsupported {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
			return
		}
		if r.auth != "" && r.lastAuthBody != "Bearer "+r.auth {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"message":"无权进行此操作"}`))
			return
		}
		body, _ := json.Marshal(map[string]any{"success": true, "message": "", "data": r.logs})
		_, _ = w.Write(body)
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
}

// integDB 连接一次性 PostgreSQL 并迁移到最新。
func integDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过对账模块集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取底层连接失败: %v", err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// integCodec 构造测试加密器。
func integCodec(t *testing.T) *crypto.Codec {
	t.Helper()
	c, err := crypto.NewCodec(integCodecKey)
	if err != nil {
		t.Fatalf("构造测试 Codec 失败: %v", err)
	}
	return c
}

// integFixture 清场并写入：一个启用的 openai_compatible 渠道（指向假中转
// 站，密文用真 Codec 加密）+ 若干本地用量（cost_source 默认 unknown）。
func integFixture(t *testing.T, db *gorm.DB, baseURL string, rows []usagex.BillableRecord) {
	t.Helper()
	clean := func() {
		_ = db.Exec(`DELETE FROM usage_billing_entries WHERE provider_id IN (?, ?)`, integProv, integProv2).Error
		_ = db.Exec(`DELETE FROM usage_billing_providers WHERE provider_id IN (?, ?)`, integProv, integProv2).Error
		_ = db.Exec(`DELETE FROM usage_logs WHERE request_id LIKE 'integ-usagebill-%'`).Error
		_ = db.Exec(`DELETE FROM providers WHERE id IN (?, ?)`, integProv, integProv2).Error
	}
	clean()
	t.Cleanup(clean)

	codec := integCodec(t)
	enc, err := codec.EncryptWithAAD(integRelayKey, integProv)
	if err != nil {
		t.Fatalf("加密测试密钥失败: %v", err)
	}
	if err := db.Exec(`INSERT INTO providers
		(id, user_id, name, type, base_url, api_key_encrypted, api_key_masked, capabilities, models, status)
		VALUES (?, ?, '假中转站', 'openai_compatible', ?, ?, 'sk-****key', '["chat"]'::jsonb,
		        '[{"id":"glm-5.4","label":"GLM","capabilities":["chat"]},
		          {"id":"gpt-image-2.6-exact","label":"生图","capabilities":["image_generation"]},
		          {"id":"seedance-2.5","label":"生视频","capabilities":["video_generation"]}]'::jsonb,
		        'enabled')`, integProv, integUser, baseURL, enc).Error; err != nil {
		t.Fatalf("插入测试渠道失败: %v", err)
	}
	for _, r := range rows {
		var prov, sess any
		if r.ProviderID != "" {
			prov = r.ProviderID
		}
		if r.SessionID != "" {
			sess = r.SessionID
		}
		if err := db.Exec(`INSERT INTO usage_logs
			(id, user_id, provider_id, business_type, model, quantity, unit, input_tokens, output_tokens,
			 cost, cost_source, request_id, session_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, 'tokens', ?, ?, 0, 'unknown', 'integ-usagebill-seed', ?, ?)`,
			r.ID, r.UserID, prov, r.BusinessType, r.Model, float64(r.InputTokens+r.OutputTokens),
			r.InputTokens, r.OutputTokens, sess, r.CreatedAt).Error; err != nil {
			t.Fatalf("插入本地用量失败: %v", err)
		}
	}
}

// integRow 构造本地用量的插入参数（渠道固定 integProv）。
func integRow(id string, bizType, model string, in, out int64, at time.Time) usagex.BillableRecord {
	return usagex.BillableRecord{ID: id, UserID: integUser, ProviderID: integProv,
		BusinessType: bizType, Model: model, InputTokens: in, OutputTokens: out, CreatedAt: at}
}

// integProviders 把真 providers 服务适配成本模块的 ChannelSource 与
// ProviderLister（与注册文件的适配器同一写法，顺带覆盖渠道窄方法在真库
// 上的行为）。
type integProviders struct{ inner *providers.Service }

func (g integProviders) ListBillingChannels(ctx context.Context, ids []string) ([]Channel, error) {
	rows, err := g.inner.ListBillingChannels(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Channel, len(rows))
	for i, r := range rows {
		out[i] = Channel{ID: r.ID, BaseURL: r.BaseURL, APIKey: r.APIKey, Type: r.Type}
	}
	return out, nil
}

func (g integProviders) List(ctx context.Context, userID string, page, pageSize int) ([]ProviderRef, int64, error) {
	dtos, total, err := g.inner.List(ctx, userID, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	refs := make([]ProviderRef, len(dtos))
	for i, d := range dtos {
		refs[i] = ProviderRef{ID: d.ID, Name: d.Name}
	}
	return refs, total, nil
}

// fakeConvGateway 会话网关的假实现：allow 里登记的用户才放行。
type fakeConvGateway struct{ allow map[string]bool }

func (f fakeConvGateway) Exists(_ context.Context, userID, _ string) (bool, error) {
	return f.allow[userID], nil
}

// newIntegService 组装被测服务：仓储连真库，渠道来源走真 providers 服务
// （解密走真 Codec），消耗日志客户端指向假中转站。
func newIntegService(t *testing.T, db *gorm.DB, now time.Time) (*Service, *fakeConvGateway) {
	t.Helper()
	provSvc := providers.NewService(providers.NewRepo(db), integCodec(t), nil, nopLogger())
	gw := integProviders{inner: provSvc}
	conv := &fakeConvGateway{allow: map[string]bool{integUser: true, integUserB: true}}
	svc := NewService(
		NewRepo(usagex.NewBillingStore(db)),
		gw,
		gw,
		conv,
		usagequery.NewClient(usagequery.Options{}),
		nopLogger(),
	)
	svc.now = func() time.Time { return now }
	return svc, conv
}

// TestIntegrationReconcileEndToEnd 主链路闭环。
func TestIntegrationReconcileEndToEnd(t *testing.T) {
	db := integDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	chatAt := now.Add(-5 * time.Minute)
	chatAt2 := now.Add(-4 * time.Minute)
	sessAt := now.Add(-3 * time.Minute)
	imgAt := now.Add(-30 * time.Minute)
	vidAt := now.Add(-20 * time.Minute)

	// 本地 6 条：并发同模型的两条聊天、一条会话聊天、两张生图、一段生视频。
	// 第二张生图与第一张同模型、时间错开 1 分钟，用于验证「就近匹配」。
	// 会话聊天带 session_id（对话侧费用汇总的数据来源）。
	rows := []usagex.BillableRecord{
		integRow(idgen.NewID(), "chat", "glm-5.4", 98, 1584, chatAt),
		integRow(idgen.NewID(), "chat", "glm-5.4", 100, 200, chatAt2),
		func() usagex.BillableRecord {
			r := integRow(idgen.NewID(), "chat", "glm-5.4", 70, 30, sessAt)
			r.SessionID = integConv
			r.UserID = integUser
			return r
		}(),
		integRow(idgen.NewID(), "image_generation", "gpt-image-2.6-exact", 0, 0, imgAt),
		integRow(idgen.NewID(), "image_generation", "gpt-image-2.6-exact", 0, 0, imgAt.Add(-2*time.Minute)),
		integRow(idgen.NewID(), "video_generation", "seedance-2.5", 0, 0, vidAt),
	}

	// 远端 7 条：两条聊天各配各的（token 逐项相等）、一条 token 对不上的
	// 伪装聊天（不许错配）、两张生图（远端在提交时刻记账，本地完成时间更
	// 晚，走放宽窗）、一段生视频、一条会话聊天。
	relay := &fakeRelay{auth: integRelayKey, logs: []relayLog{
		{ID: 11, CreatedAt: chatAt.Add(2 * time.Second).Unix(), ModelName: "glm-5.4",
			Quota: 22500, PromptTokens: 98, CompletionTokens: 1584,
			Other: `{"billing_mode":"on_usage","group_ratio":0.15}`},
		{ID: 12, CreatedAt: chatAt2.Add(2 * time.Second).Unix(), ModelName: "glm-5.4",
			Quota: 60000, PromptTokens: 100, CompletionTokens: 200},
		{ID: 13, CreatedAt: chatAt2.Add(3 * time.Second).Unix(), ModelName: "glm-5.4",
			Quota: 900, PromptTokens: 999, CompletionTokens: 999},
		{ID: 17, CreatedAt: sessAt.Add(-2 * time.Second).Unix(), ModelName: "glm-5.4",
			Quota: 35000, PromptTokens: 70, CompletionTokens: 30},
		{ID: 14, CreatedAt: imgAt.Add(-time.Minute).Unix(), ModelName: "gpt-image-2.6-exact",
			Quota: 85000, Group: "特价生图分组-4.5分/张",
			Other: `{"billing_mode":"fixed_price","model_price":0.3}`},
		{ID: 16, CreatedAt: imgAt.Add(-2 * time.Minute).Unix(), ModelName: "gpt-image-2.6-exact",
			Quota: 0},
		{ID: 15, CreatedAt: vidAt.Add(-2 * time.Minute).Unix(), ModelName: "seedance-2.5",
			Quota: 1500000},
	}}
	newFakeRelay(t, relay)
	integFixture(t, db, relay.srv.URL+"/v1", rows)
	svc, conv := newIntegService(t, db, now)
	conv.allow[integUserB] = false // 别人的会话取不到摘要

	checkUsage := func(id, wantCost, wantSource string) {
		t.Helper()
		var costText, source string
		if err := db.Raw(`SELECT cost::text, cost_source FROM usage_logs WHERE id = ?`, id).
			Row().Scan(&costText, &source); err != nil {
			t.Fatalf("查询 %s 失败: %v", id, err)
		}
		if costText != wantCost || source != wantSource {
			t.Fatalf("%s 应为 %s/%s，得到 %s/%s", id, wantCost, wantSource, costText, source)
		}
	}
	countBilled := func() int64 {
		t.Helper()
		var n int64
		if err := db.Raw(`SELECT COUNT(*) FROM usage_logs
			WHERE request_id LIKE 'integ-usagebill-%' AND cost_source = 'billed'`).Scan(&n).Error; err != nil {
			t.Fatalf("统计已计费条数失败: %v", err)
		}
		return n
	}
	countEntries := func() (total, attached int64) {
		t.Helper()
		if err := db.Raw(`SELECT COUNT(*), COUNT(usage_log_id) FROM usage_billing_entries WHERE provider_id = ?`, integProv).
			Row().Scan(&total, &attached); err != nil {
			t.Fatalf("统计账本失败: %v", err)
		}
		return total, attached
	}

	// ---- 第一轮对账 ----
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第一轮对账失败: %v", err)
	}
	if relay.statusHits.Load() != 1 {
		t.Fatalf("应探测一次，得到 %d", relay.statusHits.Load())
	}
	// 密钥只进请求头
	if relay.lastAuthBody != "Bearer "+integRelayKey {
		t.Fatalf("鉴权头不对：%q", relay.lastAuthBody)
	}
	// 六条本地记录的金额与来源（quota ÷ 500000 × 1）
	checkUsage(rows[0].ID, "0.045000", "billed")
	checkUsage(rows[1].ID, "0.120000", "billed")
	checkUsage(rows[2].ID, "0.070000", "billed")
	checkUsage(rows[3].ID, "0.170000", "billed") // 85000/500000，就近匹配较近的那张生图
	checkUsage(rows[4].ID, "0.000000", "billed") // 免费分组：已计费 0 元
	checkUsage(rows[5].ID, "3.000000", "billed") // 1500000/500000
	if n := countBilled(); n != 6 {
		t.Fatalf("应恰好 6 条已计费，得到 %d", n)
	}
	// 账本 7 行（含 token 对不上、没匹配的第 13 条），6 行挂到本地记录
	total, attached := countEntries()
	if total != 7 || attached != 6 {
		t.Fatalf("账本应 7 行 6 个匹配，得到 %d/%d", total, attached)
	}
	// 第 13 条留在账本里，usage_log_id 为空（000052 起账本键是稳定键，
	// 不再是远端返回的原始行号）
	orphanKey := usagequery.Log{CreatedAt: chatAt2.Add(3 * time.Second).Unix(), ModelName: "glm-5.4",
		Quota: "900", PromptTokens: 999, CompletionTokens: 999}.StableKey()
	var orphan int64
	if err := db.Raw(`SELECT COUNT(*) FROM usage_billing_entries
		WHERE remote_log_id = ? AND usage_log_id IS NULL`, orphanKey).Scan(&orphan).Error; err != nil || orphan != 1 {
		t.Fatalf("token 对不上的远端日志应以稳定键留在账本（usage_log_id 为空）：%d %v", orphan, err)
	}
	// 探测结论与游标
	var supported bool
	var currency string
	if err := db.Raw(`SELECT supported, currency FROM usage_billing_providers WHERE provider_id = ?`, integProv).
		Row().Scan(&supported, &currency); err != nil {
		t.Fatalf("查询游标失败: %v", err)
	}
	if !supported || currency != "CNY" {
		t.Fatalf("探测结论不对：supported=%v currency=%s", supported, currency)
	}
	var cursor int64
	if err := db.Raw(`SELECT cursor FROM usage_billing_providers WHERE provider_id = ?`, integProv).
		Row().Scan(&cursor); err != nil {
		t.Fatalf("查询游标失败: %v", err)
	}
	// 明细里带 quota、币种、计费模式与远端日志稳定键（jsonb 键序不保证，
	// 解析后断言；remote_row_id 留原始行号仅作展示）
	var detailText string
	if err := db.Raw(`SELECT billing_detail::text FROM usage_logs WHERE id = ?`, rows[0].ID).
		Row().Scan(&detailText); err != nil {
		t.Fatalf("查询明细失败: %v", err)
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(detailText), &detail); err != nil {
		t.Fatalf("明细不是 JSON：%v", err)
	}
	wantKey11 := usagequery.Log{CreatedAt: chatAt.Add(2 * time.Second).Unix(), ModelName: "glm-5.4",
		Quota: "22500", PromptTokens: 98, CompletionTokens: 1584}.StableKey()
	if detail["currency"] != "CNY" || detail["billing_mode"] != "on_usage" ||
		detail["remote_log_id"] != wantKey11 || detail["remote_row_id"] != "11" {
		t.Fatalf("对账明细不对（wantKey11=%s）：%s", wantKey11, detailText)
	}

	// ---- 第二轮：再补一条未知记录，远端同一批日志原样返回 ----
	// 账本唯一键冲突让 7 条远端日志全部跳过，既不重复计费也不错配新记录。
	extra := integRow(idgen.NewID(), "chat", "glm-5.4", 55, 45, chatAt.Add(-40*time.Second))
	if err := db.Exec(`INSERT INTO usage_logs
		(id, user_id, provider_id, business_type, model, quantity, unit, input_tokens, output_tokens,
		 cost, cost_source, request_id, created_at)
		VALUES (?, ?, ?, 'chat', 'glm-5.4', 100, 'tokens', 55, 45, 0, 'unknown', 'integ-usagebill-extra', ?)`,
		extra.ID, integUser, integProv, extra.CreatedAt).Error; err != nil {
		t.Fatalf("插入补测记录失败: %v", err)
	}
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮对账失败: %v", err)
	}
	if n := countBilled(); n != 6 {
		t.Fatalf("第二轮后仍应恰好 6 条已计费，得到 %d", n)
	}
	total, attached = countEntries()
	if total != 7 || attached != 6 {
		t.Fatalf("第二轮不应新增账本行：%d/%d", total, attached)
	}
	var extraSource string
	if err := db.Raw(`SELECT cost_source FROM usage_logs WHERE id = ?`, extra.ID).
		Row().Scan(&extraSource); err != nil {
		t.Fatalf("查询补测记录失败: %v", err)
	}
	if extraSource != "unknown" {
		t.Fatalf("已被消费的远端日志不该给新记录计费，得到 %s", extraSource)
	}
	// 第二轮不再探测（结论 24 小时内新鲜），只拉日志
	if relay.statusHits.Load() != 1 {
		t.Fatalf("第二轮不应重复探测，得到 %d", relay.statusHits.Load())
	}
	// 清掉补测记录，恢复「无未计价」状态：第三轮不再请求上游
	if err := db.Exec(`DELETE FROM usage_logs WHERE id = ?`, extra.ID).Error; err != nil {
		t.Fatalf("清理补测记录失败: %v", err)
	}
	logsAfter, statusAfter := relay.logHits.Load(), relay.statusHits.Load()
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第三轮对账失败: %v", err)
	}
	if relay.logHits.Load() != logsAfter || relay.statusHits.Load() != statusAfter {
		t.Fatalf("没有未计价记录时不应请求上游：logs %d→%d status %d→%d",
			logsAfter, relay.logHits.Load(), statusAfter, relay.statusHits.Load())
	}

	// ---- 官方直连渠道（无渠道行、不在可对账清单）：有未计价记录也不打扰上游 ----
	if err := db.Exec(`INSERT INTO usage_logs
		(id, user_id, provider_id, business_type, model, quantity, unit, cost, cost_source, request_id, created_at)
		VALUES (?, ?, ?, 'chat', 'zhipu-official', 10, 'tokens', 0, 'unknown', 'integ-usagebill-official', ?)`,
		idgen.NewID(), integUser, integProv2, now).Error; err != nil {
		t.Fatalf("插入官方渠道用量失败: %v", err)
	}
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第四轮对账失败: %v", err)
	}
	if relay.logHits.Load() != logsAfter || relay.statusHits.Load() != statusAfter {
		t.Fatalf("只差不可对账渠道时不应请求上游")
	}
	var source string
	if err := db.Raw(`SELECT cost_source FROM usage_logs WHERE request_id = 'integ-usagebill-official'`).
		Row().Scan(&source); err != nil {
		t.Fatalf("查询官方渠道记录失败: %v", err)
	}
	if source != "unknown" {
		t.Fatalf("官方直连渠道应保持未知，得到 %s", source)
	}

	// ---- 游标推进到见过的最大远端时间 ----
	var maxRemote int64 = relay.logs[0].CreatedAt
	for _, lg := range relay.logs {
		if lg.CreatedAt > maxRemote {
			maxRemote = lg.CreatedAt
		}
	}
	if err := db.Raw(`SELECT cursor FROM usage_billing_providers WHERE provider_id = ?`, integProv).
		Row().Scan(&cursor); err != nil {
		t.Fatalf("查询游标失败: %v", err)
	}
	if cursor != maxRemote {
		t.Fatalf("游标应推进到最大远端时间 %d，得到 %d", maxRemote, cursor)
	}

	// ---- 显示接口 ----
	status, err := svc.BillingStatus(context.Background(), integUser)
	if err != nil {
		t.Fatalf("BillingStatus 失败: %v", err)
	}
	if len(status.Providers) != 1 {
		t.Fatalf("应只有假中转站一条渠道：%+v", status.Providers)
	}
	p := status.Providers[0]
	if p.Supported == nil || !*p.Supported || p.Currency == nil || *p.Currency != "CNY" {
		t.Fatalf("状态不对：%+v", p)
	}
	if p.LastSyncedAt == nil {
		t.Fatal("应有同步时间")
	}
	if p.PendingCalls != 0 {
		t.Fatalf("待对账次数应为 0：%+v", p)
	}

	// 会话费用汇总：会话里那条聊天已计费
	sum, err := svc.ConversationSummary(context.Background(), integUser, integConv)
	if err != nil {
		t.Fatalf("ConversationSummary 失败: %v", err)
	}
	if sum.BilledCalls != 1 || sum.UnbilledCalls != 0 {
		t.Fatalf("会话计费次数不对：%+v", sum)
	}
	if sum.Cost == nil || *sum.Cost != "0.07" {
		t.Fatalf("会话费用应为 0.07，得到 %v", sum.Cost)
	}
	if sum.InputTokens != 70 || sum.OutputTokens != 30 {
		t.Fatalf("会话 token 合计不对：%+v", sum)
	}

	// 别人的会话取不到摘要：404/11700
	_, err = svc.ConversationSummary(context.Background(), integUserB, integConv)
	if errs.From(err).Code != 11700 {
		t.Fatalf("别人的会话应 11700，得到 %v", err)
	}

	// 统计汇总的新字段：当前用户 6 已计费 + 1 未计价（官方渠道那条）
	readerTotals, err := usagex.NewReader(db).Totals(context.Background(),
		usagex.UsageRange{UserID: integUser, Start: now.Add(-24 * time.Hour), End: now.Add(time.Minute)})
	if err != nil {
		t.Fatalf("Totals 失败: %v", err)
	}
	if readerTotals.BilledCalls != 6 || readerTotals.UnbilledCalls != 1 {
		t.Fatalf("统计计费拆分不对：%+v", readerTotals)
	}
}

// TestIntegrationUnsupportedProbedOnce 不支持的渠道只探测一次（24 小时内
// 不复探），金额保持未知，状态接口报 pending。
func TestIntegrationUnsupportedProbedOnce(t *testing.T) {
	db := integDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	rows := []usagex.BillableRecord{integRow(idgen.NewID(), "chat", "glm-5.4", 10, 5, now.Add(-time.Minute))}
	relay := &fakeRelay{unsupported: true}
	newFakeRelay(t, relay)
	integFixture(t, db, relay.srv.URL+"/v1", rows)
	svc, _ := newIntegService(t, db, now)

	for i := 0; i < 3; i++ {
		if err := svc.RunBillingReconcile(context.Background()); err != nil {
			t.Fatalf("第 %d 轮失败: %v", i+1, err)
		}
	}
	if relay.statusHits.Load() != 1 {
		t.Fatalf("应只探测一次，得到 %d", relay.statusHits.Load())
	}
	if relay.logHits.Load() != 0 {
		t.Fatalf("不支持的渠道不应拉日志，得到 %d", relay.logHits.Load())
	}
	var costText, source string
	if err := db.Raw(`SELECT cost::text, cost_source FROM usage_logs WHERE id = ?`, rows[0].ID).
		Row().Scan(&costText, &source); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if source != "unknown" {
		t.Fatalf("金额应保持未知，得到 %s/%s", costText, source)
	}
	status, err := svc.BillingStatus(context.Background(), integUser)
	if err != nil {
		t.Fatalf("BillingStatus 失败: %v", err)
	}
	if len(status.Providers) != 1 || status.Providers[0].Supported == nil || *status.Providers[0].Supported {
		t.Fatalf("应 supported=false：%+v", status.Providers)
	}
	if status.Providers[0].PendingCalls != 1 {
		t.Fatalf("待对账次数应为 1：%+v", status.Providers[0])
	}
}

// TestIntegrationAuthFailureNoKey 拉日志鉴权失败：last_error 只记中文原因，
// 不含密钥，游标不动。
func TestIntegrationAuthFailureNoKey(t *testing.T) {
	db := integDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	rows := []usagex.BillableRecord{integRow(idgen.NewID(), "chat", "glm-5.4", 10, 5, now.Add(-time.Minute))}
	relay := &fakeRelay{auth: "another-key-entirely"}
	newFakeRelay(t, relay)
	integFixture(t, db, relay.srv.URL+"/v1", rows)
	svc, _ := newIntegService(t, db, now)

	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务不应外抛失败: %v", err)
	}
	var lastErr *string
	if err := db.Raw(`SELECT last_error FROM usage_billing_providers WHERE provider_id = ?`, integProv).
		Row().Scan(&lastErr); err != nil {
		t.Fatalf("查询 last_error 失败: %v", err)
	}
	if lastErr == nil {
		t.Fatal("应记录失败原因")
	}
	if strings.Contains(*lastErr, integRelayKey) {
		t.Fatalf("失败原因泄漏密钥：%q", *lastErr)
	}
	var cursor *int64
	if err := db.Raw(`SELECT cursor FROM usage_billing_providers WHERE provider_id = ?`, integProv).
		Row().Scan(&cursor); err != nil {
		t.Fatalf("查询游标失败: %v", err)
	}
	if cursor != nil {
		t.Fatalf("失败后游标不应推进：%v", *cursor)
	}
}

// TestIntegrationSummaryNotFound 无归属会话的 HTTP 形状：404 + 11700。
func TestIntegrationSummaryNotFound(t *testing.T) {
	db := integDB(t)
	svc, conv := newIntegService(t, db, time.Now().UTC())
	conv.allow = map[string]bool{} // 全部拒绝
	gin.SetMode(gin.TestMode)
	h := NewHandler(svc, okVerifier{userID: integUser}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/conversations/"+integConv+"/summary", nil)
	req.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("应 404，得到 %d：%s", w.Code, w.Body.String())
	}
	var env struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	if env.Code != 11700 || !strings.Contains(env.Message, "会话") {
		t.Fatalf("应 11700 且说明会话不存在：%+v", env)
	}
}
