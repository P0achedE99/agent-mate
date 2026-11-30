package stats

// 模块级集成用例：需要真实 PostgreSQL（开发依赖栈），设置环境变量才执行：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:5433/agentmate?sslmode=disable' \
//	    go test ./internal/module/stats -run TestIntegration
//
// 真实库上验证：Repo→Service→Handler 全链路返回契约形状、各分组数值正确、
// 渠道名称经跨模块适配映射、用户之间互相隔离、非法参数 422。
// 测试数据带专属 request_id 标记，前后各清一次，不依赖库的既有状态。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// integProvA/B 是种子数据里的渠道 ID（合法 UUID）。
var (
	integProvA = "01950000-0000-7000-8000-0000000000aa"
	integProvB = "01950000-0000-7000-8000-0000000000bb"
)

// integDB 连接并迁移到最新。指向空库也能跑。
func integDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过用量统计集成测试")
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

// integRow 插一条用量记录；providerID 为空串表示无渠道（NULL），model
// 为空串表示无模型（语音、搜索类）。
func integRow(t *testing.T, db *gorm.DB, marker, userID, providerID, bizType, model, unit string, in, out int64, cost float64, at time.Time) {
	t.Helper()
	var prov any
	if providerID != "" {
		prov = providerID
	}
	if err := db.Exec(`INSERT INTO usage_logs
		(id, user_id, provider_id, business_type, model, quantity, unit, input_tokens, output_tokens, cost, request_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), userID, prov, bizType, model, float64(in+out), unit, in, out, cost, marker, at).Error; err != nil {
		t.Fatalf("插入测试用量失败: %v", err)
	}
}

func integCST(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, cst)
}

// integFixture 建已知数据：用户 A 三个业务类型两条渠道，用户 B 一条。
func integFixture(t *testing.T, db *gorm.DB) (marker string) {
	t.Helper()
	marker = fmt.Sprintf("stats-mod-%d", time.Now().UnixNano())
	clean := func() {
		if err := db.Exec(`DELETE FROM usage_logs WHERE request_id = ?`, marker).Error; err != nil {
			t.Fatalf("清理测试数据失败: %v", err)
		}
	}
	clean()
	t.Cleanup(clean)

	userA := "01950000-0000-7000-8000-000000000001"
	userB := "01950000-0000-7000-8000-000000000004"
	// A：chat×2（两个渠道，同模型）+ asr（无渠道无模型）+ 区间外一条
	integRow(t, db, marker, userA, integProvA, "chat", "deepseek-chat", "tokens", 100, 20, 0.012, integCST(2026, 1, 1, 0, 30))
	integRow(t, db, marker, userA, integProvB, "chat", "deepseek-chat", "tokens", 200, 50, 0.03, integCST(2026, 1, 31, 23, 50))
	integRow(t, db, marker, userA, "", "asr", "", "seconds", 0, 0, 0.06, integCST(2026, 1, 5, 12, 0))
	integRow(t, db, marker, userA, integProvA, "chat", "deepseek-chat", "tokens", 999, 0, 0.999, integCST(2025, 12, 31, 23, 50)) // 区间外
	// B：区间内一条，A 查询时绝不能看到
	integRow(t, db, marker, userB, integProvA, "chat", "glm-4.7", "tokens", 42, 0, 0.042, integCST(2026, 1, 10, 10, 0))
	return marker
}

// TestIntegrationSummaryEndToEnd 全链路：库 → Repo → Service → 响应。
func TestIntegrationSummaryEndToEnd(t *testing.T) {
	db := integDB(t)
	integFixture(t, db)

	lister := &fakeLister{pages: map[int][]ProviderRef{1: {
		{ID: integProvA, Name: "硅基流动"},
		{ID: integProvB, Name: "DeepSeek"},
	}}, total: 2}
	svc := NewService(NewRepo(usagex.NewReader(db)), lister, nopLogger())
	svc.now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, cst) }

	gin.SetMode(gin.TestMode)
	h := NewHandler(svc, okVerifier{userID: "01950000-0000-7000-8000-000000000001"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/summary?start_date=2026-01-01&end_date=2026-01-31", nil)
	req.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("应 200，得到 %d：%s", w.Code, w.Body.String())
	}
	var env struct {
		Code int              `json:"code"`
		Data UsageSummaryData `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	if env.Code != errs.CodeOK {
		t.Fatalf("业务码应为 0：%+v", env)
	}
	data := env.Data
	if data.StartDate != "2026-01-01" || data.EndDate != "2026-01-31" {
		t.Fatalf("回显日期不对：%+v", data)
	}
	// A 用户区间内：input=300、output=70、cost=0.102
	if data.TotalInputTokens != 300 || data.TotalOutputTokens != 70 {
		t.Fatalf("token 合计应为 300/70，得到 %d/%d", data.TotalInputTokens, data.TotalOutputTokens)
	}
	if data.TotalCost != "0.102" {
		t.Fatalf("费用合计应为 0.102，得到 %q", data.TotalCost)
	}
	// 按业务类型：asr tokens 为 null，chat tokens=370
	var asr, chat *UsageByBusinessType
	for i := range data.ByBusinessType {
		switch data.ByBusinessType[i].BusinessType {
		case "asr":
			asr = &data.ByBusinessType[i]
		case "chat":
			chat = &data.ByBusinessType[i]
		}
	}
	if asr == nil || asr.Tokens != nil || asr.Calls != 1 || asr.Cost != "0.06" {
		t.Fatalf("asr 分组应为 calls=1 tokens=null cost=0.06，得到 %+v", asr)
	}
	if chat == nil || chat.Tokens == nil || *chat.Tokens != 370 || chat.Calls != 2 || chat.Cost != "0.042" {
		t.Fatalf("chat 分组应为 calls=2 tokens=370 cost=0.042，得到 %+v", chat)
	}
	// 按渠道：名称来自 providers 适配器；asr 那条落进「无渠道」
	byID := map[string]UsageByProvider{}
	for _, p := range data.ByProvider {
		byID[p.ProviderID] = p
	}
	if p := byID[integProvA]; p.ProviderName != "硅基流动" || p.Calls != 1 || p.Tokens == nil || *p.Tokens != 120 || p.Cost != "0.012" {
		t.Fatalf("渠道 A 分组不对：%+v", p)
	}
	if p := byID[integProvB]; p.ProviderName != "DeepSeek" || p.Tokens == nil || *p.Tokens != 250 || p.Cost != "0.03" {
		t.Fatalf("渠道 B 分组不对：%+v", p)
	}
	if p := byID[""]; p.ProviderName != nameNoChannel || p.Tokens != nil || p.Cost != "0.06" {
		t.Fatalf("无渠道分组应为 tokens=null：%+v", p)
	}
	// 按日：区间 31 天全覆盖；只有 1/1、1/5、1/31 有用量，其余补零。
	// 1/1 那条压在 UTC+8 零点后 30 分钟（UTC 下是上一年 12 月 31 日），
	// 计入 1/1 即证明分桶与现有实现的 UTC+8 口径一致。
	if len(data.ByDay) != 31 {
		t.Fatalf("by_day 应覆盖 31 天，得到 %d", len(data.ByDay))
	}
	if data.ByDay[0].Date != "2026-01-01" || data.ByDay[30].Date != "2026-01-31" {
		t.Fatalf("by_day 首尾日期不对：%s ~ %s", data.ByDay[0].Date, data.ByDay[30].Date)
	}
	if d := data.ByDay[0]; d.Calls != 1 || d.Tokens == nil || *d.Tokens != 120 || d.Cost != "0.012" {
		t.Fatalf("1 月 1 日分组不对：%+v", d)
	}
	if d := data.ByDay[4]; d.Date != "2026-01-05" || d.Calls != 1 || d.Tokens != nil || d.Cost != "0.06" {
		t.Fatalf("1 月 5 日（仅语音）应为 tokens=null：%+v", d)
	}
	if d := data.ByDay[30]; d.Calls != 1 || d.Tokens == nil || *d.Tokens != 250 || d.Cost != "0.03" {
		t.Fatalf("1 月 31 日分组不对：%+v", d)
	}
	for i, d := range data.ByDay {
		switch i {
		case 0, 4, 30:
		default:
			if d.Calls != 0 || d.Tokens != nil || d.Cost != "0" {
				t.Fatalf("%s 应补零，得到 %+v", d.Date, d)
			}
		}
	}
	// 按模型：费用降序（asr 0.06 > chat 0.042）；model 为空串原样归组
	if len(data.ByModel) != 2 {
		t.Fatalf("by_model 应有 2 组：%+v", data.ByModel)
	}
	if m := data.ByModel[0]; m.Model != "" || m.BusinessType != "asr" || m.Calls != 1 || m.Tokens != nil || m.Cost != "0.06" {
		t.Fatalf("by_model 第 1 组（空模型）不对：%+v", m)
	}
	if m := data.ByModel[1]; m.Model != "deepseek-chat" || m.BusinessType != "chat" || m.Calls != 2 || m.Tokens == nil || *m.Tokens != 370 || m.Cost != "0.042" {
		t.Fatalf("by_model 第 2 组不对：%+v", m)
	}
}

// TestIntegrationIsolationByUser 越权防护：身份是 B 就只能看到 B 的行，
// 请求里没有任何可指定用户的参数。
func TestIntegrationIsolationByUser(t *testing.T) {
	db := integDB(t)
	integFixture(t, db)

	svc := NewService(NewRepo(usagex.NewReader(db)), nil, nopLogger())
	svc.now = func() time.Time { return time.Date(2026, 3, 15, 9, 0, 0, 0, cst) }
	data, err := svc.Summary(context.Background(), "01950000-0000-7000-8000-000000000004", "2026-01-01", "2026-01-31")
	if err != nil {
		t.Fatalf("Summary 失败: %v", err)
	}
	if data.TotalInputTokens != 42 || data.TotalOutputTokens != 0 || data.TotalCost != "0.042" {
		t.Fatalf("B 用户应只看到自己的用量（42/0/0.042），得到 %+v", data)
	}
	if len(data.ByBusinessType) != 1 || data.ByBusinessType[0].BusinessType != "chat" {
		t.Fatalf("B 用户业务分组应只有 chat：%+v", data.ByBusinessType)
	}
}

// TestIntegrationInvalidParams422 非法参数走 HTTP 层返回 422 并点名参数。
func TestIntegrationInvalidParams422(t *testing.T) {
	db := integDB(t)
	svc := NewService(NewRepo(usagex.NewReader(db)), nil, nopLogger())
	gin.SetMode(gin.TestMode)
	h := NewHandler(svc, okVerifier{userID: "01950000-0000-7000-8000-000000000001"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/summary?start_date=not-a-date", nil)
	req.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("应 422，得到 %d：%s", w.Code, w.Body.String())
	}
	var env map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if int(env["code"].(float64)) != 11900 {
		t.Fatalf("业务码应为 11900：%v", env)
	}
	if msg, _ := env["message"].(string); !strings.Contains(msg, "start_date") {
		t.Fatalf("错误信息应指出 start_date：%v", env)
	}
}
