package usagebill

// 000052 稳定键的集成用例：假中转站（httptest，绝不连真实上游）+ 一次性
// PostgreSQL（环境变量 AGENTMATE_TEST_PG_DSN，装置同 integration_test.go）。
// 复现联调缺陷：远端返回的 id 是「按时间倒序的行号」，每来一条新日志所有
// 行号平移——旧行号语义下新日志与账本里旧日志撞键，新费用永远入不了账；
// 改用稳定键后行号平移不误导。再验证 000052 对旧错配数据的纠正：旧式
// remote_log_id='1' 的账本行被清空、billed 的本地记录回到 unknown，对账用
// 稳定键重新对出正确金额。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// shiftLog 是假中转站的一条消耗日志：不带 id——id 在每次响应时按
// 「时间倒序的行号」现编（最新一条永远是 1），精确模拟实测到的上游行为。
type shiftLog struct {
	CreatedAt         int64  `json:"created_at"`
	TokenName         string `json:"token_name,omitempty"`
	ModelName         string `json:"model_name"`
	Quota             int64  `json:"quota"`
	PromptTokens      int64  `json:"prompt_tokens,omitempty"`
	CompletionTokens  int64  `json:"completion_tokens,omitempty"`
	RequestID         string `json:"request_id,omitempty"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`
}

// shiftRelay 假中转站：/api/status 固定 CNY 500000；/api/log/token 每次把
// r.logs 按时间倒序排一遍并编上行号（1 = 最新），行号随新增日志平移。
type shiftRelay struct {
	srv     *httptest.Server
	status  atomic.Int64
	logHits atomic.Int64
	logs    []shiftLog
}

func newShiftRelay(t *testing.T, r *shiftRelay) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, _ *http.Request) {
		r.status.Add(1)
		_, _ = w.Write([]byte(`{"success":true,"message":"","data":{"quota_per_unit":500000,` +
			`"quota_display_type":"CNY","price":1}}`))
	})
	mux.HandleFunc("/api/log/token", func(w http.ResponseWriter, _ *http.Request) {
		r.logHits.Add(1)
		ordered := make([]shiftLog, len(r.logs))
		copy(ordered, r.logs)
		for i := 0; i < len(ordered); i++ { // 按时间倒序：稳定的选择排序
			max := i
			for j := i + 1; j < len(ordered); j++ {
				if ordered[j].CreatedAt > ordered[max].CreatedAt {
					max = j
				}
			}
			ordered[i], ordered[max] = ordered[max], ordered[i]
		}
		type withID map[string]any
		data := make([]withID, 0, len(ordered))
		for i, lg := range ordered {
			data = append(data, withID{
				"id":         int64(len(ordered) - i), // 最新一条行号是 1
				"created_at": lg.CreatedAt, "token_name": lg.TokenName,
				"model_name": lg.ModelName, "quota": lg.Quota,
				"prompt_tokens": lg.PromptTokens, "completion_tokens": lg.CompletionTokens,
				"request_id": lg.RequestID, "upstream_request_id": lg.UpstreamRequestID,
			})
		}
		body, _ := json.Marshal(map[string]any{"success": true, "message": "", "data": data})
		_, _ = w.Write(body)
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
}

// TestIntegrationRowNumberShiftOnRealDB 行号平移不误导（真库 + 假上游）：
// 第 1 轮上游返回 3 条日志（行号 3/2/1），对上 1 条视频费用 ¥2.625；第 2 轮
// 新增 1 条生图日志，旧行号整体平移成 4/3/2/1——旧日志不重复入账、不错配，
// 新生图按 ¥0.045 正确入账（旧行号语义下新生图会与账本里旧「1 号」撞键，
// 永远入不了账）。
func TestIntegrationRowNumberShiftOnRealDB(t *testing.T) {
	db := integDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	vaRemote := now.Add(-20 * time.Minute)
	cbAt := now.Add(-10 * time.Minute)
	ccAt := now.Add(-9 * time.Minute)
	imgRemote := now.Add(-5 * time.Minute)

	relay := &shiftRelay{logs: []shiftLog{
		{CreatedAt: vaRemote.Unix(), ModelName: "seedance-2.5", Quota: 1312500,
			RequestID: "task_seedance_sample", UpstreamRequestID: "202611280054173897156368268d9d6HAE6NzKD"},
		{CreatedAt: cbAt.Unix(), ModelName: "glm-5.4", Quota: 60000, PromptTokens: 100, CompletionTokens: 200,
			RequestID: "task_chat_a_sample", UpstreamRequestID: "2026112809501000000000000000000aTesTAAA1"},
		{CreatedAt: ccAt.Unix(), ModelName: "glm-5.4", Quota: 900, PromptTokens: 999, CompletionTokens: 999,
			RequestID: "task_chat_b_sample", UpstreamRequestID: "2026112809501090000000000000000bTesTAAA2"},
	}}
	newShiftRelay(t, relay)

	// 本地第 1 轮只有一条生视频记录
	vid := integRow(idgen.NewID(), "video_generation", "seedance-2.5", 0, 0, vaRemote.Add(time.Minute))
	integFixture(t, db, relay.srv.URL+"/v1", []usagex.BillableRecord{vid})
	svc, _ := newIntegService(t, db, now)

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

	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第一轮对账失败: %v", err)
	}
	checkUsage(vid.ID, "2.625000", "billed")

	// 第 2 轮：新增本地生图记录与远端生图日志，行号整体平移
	img := usagex.BillableRecord{ID: idgen.NewID(), UserID: integUser, ProviderID: integProv,
		BusinessType: "image_generation", Model: "gpt-image-2.6-exact",
		CreatedAt: imgRemote.Add(30 * time.Second)}
	if err := db.Exec(`INSERT INTO usage_logs
		(id, user_id, provider_id, business_type, model, quantity, unit, input_tokens, output_tokens,
		 cost, cost_source, request_id, created_at)
		VALUES (?, ?, ?, 'image_generation', 'gpt-image-2.6-exact', 1, 'images', 0, 0, 0, 'unknown',
		        'integ-usagebill-seed', ?)`,
		img.ID, integUser, integProv, img.CreatedAt).Error; err != nil {
		t.Fatalf("插入生图记录失败: %v", err)
	}
	relay.logs = append(relay.logs, shiftLog{
		CreatedAt: imgRemote.Unix(), ModelName: "gpt-image-2.6-exact", Quota: 22500,
		PromptTokens: 98, CompletionTokens: 1584,
		RequestID:         "task_image_sample",
		UpstreamRequestID: "2026112801083076d7a2d43f4a4e8fXyZ0QmKwTpR",
	})
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮对账失败: %v", err)
	}

	// 新生图按自己的金额入账；旧视频不被重复入账、不被错配
	checkUsage(img.ID, "0.045000", "billed")
	checkUsage(vid.ID, "2.625000", "billed")
	var billed int64
	if err := db.Raw(`SELECT COUNT(*) FROM usage_logs
		WHERE request_id LIKE 'integ-usagebill-%' AND cost_source = 'billed'`).Scan(&billed).Error; err != nil {
		t.Fatal(err)
	}
	if billed != 2 {
		t.Fatalf("应恰好 2 条已计费，得到 %d", billed)
	}
	// 账本 4 行（行号平移不得新增重复行），2 行挂上本地记录；键全是稳定键
	var total, attached, rowNumbers int64
	if err := db.Raw(`SELECT COUNT(*), COUNT(usage_log_id),
			COUNT(*) FILTER (WHERE remote_log_id IN ('1','2','3','4'))
		FROM usage_billing_entries WHERE provider_id = ?`, integProv).
		Row().Scan(&total, &attached, &rowNumbers); err != nil {
		t.Fatal(err)
	}
	if total != 4 || attached != 2 {
		t.Fatalf("账本应 4 行 2 个匹配，得到 %d/%d", total, attached)
	}
	if rowNumbers != 0 {
		t.Fatalf("账本不得以会平移的行号作键，发现 %d 行", rowNumbers)
	}
	// 假上游的生图日志带 upstream_request_id，稳定键取 uri: 命名空间
	imgKey := "uri:2026112801083076d7a2d43f4a4e8fXyZ0QmKwTpR"
	var imgCost string
	if err := db.Raw(`SELECT cost::text FROM usage_billing_entries WHERE remote_log_id = ?`, imgKey).
		Row().Scan(&imgCost); err != nil {
		t.Fatalf("生图日志应以稳定键 %s 落账本: %v", imgKey, err)
	}
	if imgCost != "0.045000" {
		t.Fatalf("生图账本行金额应为 0.045000，得到 %s", imgCost)
	}
}

// TestIntegration000052ResetsLegacyMismatchData 旧账本的错配数据被迁移纠正：
// 手工插入一条 remote_log_id='1' 的旧式账本行并挂到 billed 的本地记录上，
// 跑完 000052 后账本清空、本地记录回到 unknown；再对账，稳定键把正确的
// 0.045 对回来。
func TestIntegration000052ResetsLegacyMismatchData(t *testing.T) {
	db := integDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	chatAt := now.Add(-5 * time.Minute)
	row := integRow(idgen.NewID(), "chat", "glm-5.4", 98, 1584, chatAt)

	relay := &fakeRelay{auth: integRelayKey, logs: []relayLog{
		{ID: 1, CreatedAt: chatAt.Add(2 * time.Second).Unix(), ModelName: "glm-5.4",
			Quota: 22500, PromptTokens: 98, CompletionTokens: 1584,
			RequestID: "task_image_sample",
		}},
	}
	newFakeRelay(t, relay)
	integFixture(t, db, relay.srv.URL+"/v1", []usagex.BillableRecord{row})
	svc, _ := newIntegService(t, db, now)

	// 旧错配世界：行号 1 的账本行挂着一段视频的金额，本地生图记录被
	// 记成 billed 2.625
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("铺底对账失败: %v", err)
	}
	// 铺底这轮已把远端日志对上了；现在把它改写成旧错配形态：
	// 账本行号换成 '1'、金额换成视频的钱，本地记录也照错账改写
	var legacyEntry int64
	if err := db.Raw(`SELECT COUNT(*) FROM usage_billing_entries WHERE provider_id = ?`, integProv).
		Scan(&legacyEntry).Error; err != nil {
		t.Fatal(err)
	}
	if legacyEntry != 1 {
		t.Fatalf("铺底应恰 1 条账本行，得到 %d", legacyEntry)
	}
	if err := db.Exec(`UPDATE usage_billing_entries SET remote_log_id = '1',
		model = 'seedance-2.5', quota = 1312500, cost = 2.625 WHERE provider_id = ?`, integProv).Error; err != nil {
		t.Fatalf("改写旧式账本行失败: %v", err)
	}
	if err := db.Exec(`UPDATE usage_logs SET cost = 2.625, cost_source = 'billed',
		billing_detail = '{"remote_log_id":"1","quota":1312500}'::jsonb WHERE id = ?`, row.ID).Error; err != nil {
		t.Fatalf("改写本地记录失败: %v", err)
	}
	if err := db.Exec(`UPDATE usage_billing_providers SET cursor = 1795800000
		WHERE provider_id = ?`, integProv).Error; err != nil {
		t.Fatalf("写入旧游标失败: %v", err)
	}

	// 执行 000052 up（迁移已在 integDB 跑过一遍，语句幂等，这里重放效果）
	upSQL, err := os.ReadFile("../../../migrations/000052_usage_billing_stable_key.up.sql")
	if err != nil {
		t.Fatalf("读取 000052 up SQL 失败: %v", err)
	}
	if err := db.Exec(string(upSQL)).Error; err != nil {
		t.Fatalf("执行 000052 up SQL 失败: %v", err)
	}

	// 账本与游标 / 探测数据清空；本地记录回到 unknown、金额归零、明细置空
	var entries, providers int64
	if err := db.Raw(`SELECT COUNT(*) FROM usage_billing_entries`).Scan(&entries).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT COUNT(*) FROM usage_billing_providers WHERE provider_id = ?`, integProv).
		Scan(&providers).Error; err != nil {
		t.Fatal(err)
	}
	if entries != 0 || providers != 0 {
		t.Fatalf("000052 后账本与渠道状态应清空，得到 %d/%d", entries, providers)
	}
	var costText, source string
	var detailNull bool
	if err := db.Raw(`SELECT cost::text, cost_source, billing_detail IS NULL FROM usage_logs WHERE id = ?`, row.ID).
		Row().Scan(&costText, &source, &detailNull); err != nil {
		t.Fatal(err)
	}
	if costText != "0.000000" || source != "unknown" || !detailNull {
		t.Fatalf("000052 后本地记录应回到 unknown/0/NULL，得到 %s/%s/%v", costText, source, detailNull)
	}

	// 再对账：稳定键（这条日志带 request_id，键取 rid: 前缀）把正确的
	// 0.045 对回来
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("重跑对账失败: %v", err)
	}
	if err := db.Raw(`SELECT cost::text, cost_source FROM usage_logs WHERE id = ?`, row.ID).
		Row().Scan(&costText, &source); err != nil {
		t.Fatal(err)
	}
	if costText != "0.045000" || source != "billed" {
		t.Fatalf("重对后应为 0.045000/billed，得到 %s/%s", costText, source)
	}
	// relayLog 夹具带 request_id（无 upstream_request_id），稳定键取 rid: 命名空间
	wantKey := "rid:task_image_sample"
	var entryKey string
	if err := db.Raw(`SELECT remote_log_id FROM usage_billing_entries WHERE usage_log_id = ?`, row.ID).
		Row().Scan(&entryKey); err != nil {
		t.Fatal(err)
	}
	if entryKey != wantKey {
		t.Fatalf("重对后的账本键应为稳定键 %s，得到 %s", wantKey, entryKey)
	}
}
