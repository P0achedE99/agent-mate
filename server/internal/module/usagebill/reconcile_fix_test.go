package usagebill

// 代码审查修复的回归用例（对账）：本地记录迟到时的账本重试、共享 Key 的
// 第二个渠道、游标不动语义、满页翻页、换站强制复探、长任务窗收紧与
// quota>0 优先。假仓储与假客户端在 service_test.go。

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// sharedProvB 与 testProvID 同站同 Key 的第二个渠道（共享 Key 用例）。
const sharedProvB = "01960000-0000-7000-8000-000000000005"

// chatRecordFor 构造指定渠道的本地聊天记录。
func chatRecordFor(id, provID string, at time.Time, in, out int64) usagex.BillableRecord {
	return usagex.BillableRecord{ID: id, UserID: testUserID, ProviderID: provID,
		BusinessType: "chat", Model: "GLM-5.4", InputTokens: in, OutputTokens: out, CreatedAt: at}
}

func strPtrOf(s string) *string { return &s }

// TestReconcileRetriesUnmatchedLedgerEntries 审查实证一：本地用量异步批量
// 落库，远端日志常常先到——第 1 轮账本落了 1 行（entries=1）但 applied=0；
// 第 2 轮本地记录已就位，必须对上（重跑未匹配账本行），而不是永远停在
// 未计价。
func TestReconcileRetriesUnmatchedLedgerEntries(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := now.Add(-5 * time.Minute)
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "501", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	// 第 1 轮：本地记录还没落库（异步批量写，尚未出现）
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第一轮失败: %v", err)
	}
	if len(st.entries) != 1 {
		t.Fatalf("第一轮应落 1 条账本行：%v", st.entries)
	}
	for _, e := range st.entries {
		if e.UsageLogID != nil {
			t.Fatal("第一轮不应有匹配")
		}
	}
	if len(st.applied) != 0 || len(st.attached) != 0 {
		t.Fatalf("第一轮 entries=1 applied=0，得到 %v %v", st.applied, st.attached)
	}
	// 第 2 轮：本地记录已落库；同一批远端日志重拉（唯一键冲突）
	st.records = []usagex.BillableRecord{chatRecord("chat-1", at, 98, 1584)}
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}
	if st.applied["chat-1"] != "0.045000" {
		t.Fatalf("第二轮必须对上，得到 %v", st.applied)
	}
	if len(st.attached) != 1 {
		t.Fatalf("账本行应挂到本地记录：%v", st.attached)
	}
}

// TestReconcileSharedKeySecondChannelMatches 审查实证三：两个渠道共用一把
// Key 时，远端日志按 Key 返回、两个渠道都能拉到；两条本地记录（各在各自
// 渠道名下）都必须对上，第二个渠道的记录不再永远对不上。
func TestReconcileSharedKeySecondChannelMatches(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID, sharedProvB}
	at := now.Add(-5 * time.Minute)
	st.records = []usagex.BillableRecord{
		chatRecordFor("chat-a", testProvID, at, 98, 1584),
		chatRecordFor("chat-b", sharedProvB, at.Add(time.Minute), 98, 1584),
	}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "601", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
		{ID: "602", CreatedAt: at.Add(time.Minute).Unix(), ModelName: "glm-5.4", Quota: "33800", PromptTokens: 98, CompletionTokens: 1584},
	}}
	chans := fakeChannels{rows: []Channel{
		{ID: testProvID, BaseURL: "https://relay.example.com/v1", APIKey: "sk-unit-test-secret", Type: "openai_compatible"},
		{ID: sharedProvB, BaseURL: "https://relay.example.com/v1", APIKey: "sk-unit-test-secret", Type: "openai_compatible"},
	}}
	svc := NewService(st, chans, nil, nil, cli, nopLogger())
	svc.now = func() time.Time { return now }
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if _, ok := st.applied["chat-a"]; !ok {
		t.Fatalf("第一个渠道的记录应对上：%v", st.applied)
	}
	if _, ok := st.applied["chat-b"]; !ok {
		t.Fatalf("共用 Key 的第二个渠道的记录也应对上：%v", st.applied)
	}
}

// TestReconcileCursorHoldsWhenNoLogs 游标细节一：没拉到日志时游标不动
// （旧实现每轮后退 60 秒）。
func TestReconcileCursorHoldsWhenNoLogs(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := now.Add(-5 * time.Minute)
	st.records = []usagex.BillableRecord{chatRecord("chat-1", at, 98, 1584)}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "701", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第一轮失败: %v", err)
	}
	first := *st.syncOKs[0]
	// 第二轮：上游不再有日志
	cli.logs = nil
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}
	if len(st.syncOKs) != 2 || st.syncOKs[1] != nil {
		t.Fatalf("没拉到日志时游标应原地不动，得到 %v", st.syncOKs[1])
	}
	if st.states[testProvID].Cursor == nil || *st.states[testProvID].Cursor != first {
		t.Fatalf("游标应保持 %d，得到 %v", first, st.states[testProvID].Cursor)
	}
}

// TestReconcileBadCostHoldsCursor 游标细节二：金额换算失败（远端缺 quota
// 或给的不是数字）时整轮按失败收口、游标不动——推进它会越过这条日志，
// 让它永远对不上。
func TestReconcileBadCostHoldsCursor(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := now.Add(-5 * time.Minute)
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "801", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "not-a-number"},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("失败应记 last_error 不外抛: %v", err)
	}
	if len(st.syncOKs) != 0 {
		t.Fatalf("换算失败时游标不应推进：%v", st.syncOKs)
	}
	if len(st.syncErrs) != 1 || !strings.Contains(st.syncErrs[0], "换算失败") {
		t.Fatalf("应记录换算失败原因：%v", st.syncErrs)
	}
	if len(st.entries) != 0 {
		t.Fatalf("换算失败的日志不落账本：%v", st.entries)
	}
}

// TestReconcilePaginatesFullPages 上游只回最近约 100 条：满页时用
// end_timestamp = 本页最旧一条 − 1 秒向前翻，250 条日志分 3 页全部处理。
func TestReconcilePaginatesFullPages(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	var logs []usagequery.Log
	for i := 0; i < 250; i++ {
		logs = append(logs, usagequery.Log{
			ID: strconv.Itoa(900 + i), CreatedAt: now.Add(-time.Duration(i+1) * time.Minute).Unix(),
			ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584,
		})
	}
	cli := &fakeClient{status: statusOK(), logs: logs, paged: true}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if cli.logCalls != 3 {
		t.Fatalf("250 条应分 3 页拉取，得到 %d 次调用", cli.logCalls)
	}
	if len(st.entries) != 250 {
		t.Fatalf("满页翻页后应全部落账本，得到 %d", len(st.entries))
	}
	newest := logs[0].CreatedAt
	if st.syncOKs[0] == nil || *st.syncOKs[0] != newest {
		t.Fatalf("游标应推进到最新的远端时间 %d，得到 %v", newest, st.syncOKs[0])
	}
	if cli.ends[0] != 0 || cli.ends[1] != logs[pullPageSize-1].CreatedAt-1 {
		t.Fatalf("第二页应用本页最旧一条 − 1 秒作 end_timestamp：ends=%v", cli.ends)
	}
}

// TestReconcileReprobeOnBaseChange 渠道换了站点（根地址哈希变化）：即使
// 探测结论还没过期也强制复探，并把旧站游标清空（从首拉窗重来）——
// 不再用旧站的换算参数与游标算新站的钱。
func TestReconcileReprobeOnBaseChange(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	oldCur := int64(1795827000)
	oldSync := now.Add(-23 * time.Hour)
	oldProbe := now.Add(-time.Hour)
	st.states[testProvID] = &usagex.BillingProviderState{
		ProviderID: testProvID, BaseHash: "old-site-hash", Supported: true,
		QuotaPerUnit: strPtrOf("1"), Rate: strPtrOf("7"), Currency: "USD",
		Cursor: &oldCur, LastSyncedAt: &oldSync, LastProbedAt: &oldProbe,
	}
	cli := &fakeClient{status: statusOK()}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if cli.statusCalls != 1 {
		t.Fatalf("换站后应强制复探，statusCalls=%d", cli.statusCalls)
	}
	if len(st.cleared) != 1 || st.cleared[0] != testProvID {
		t.Fatalf("旧站游标应被清空：%v", st.cleared)
	}
	if cli.lastSince != now.Add(-24*time.Hour).Unix() {
		t.Fatalf("清游标后应从首拉窗开始，得到 %d", cli.lastSince)
	}
}

// TestReconcileProbeReuseFollowsLastProbedAt 复探只看 last_probed_at：活跃
// 渠道每轮拉取成功都会刷新 last_synced_at，但探测结论 24 小时内就不再
// 重复探测。
func TestReconcileProbeReuseFollowsLastProbedAt(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	base := usagex.BaseHash("https://relay.example.com")
	oldSync := now.Add(-23 * time.Hour)
	oldProbe := now.Add(-2 * time.Hour)
	st.states[testProvID] = &usagex.BillingProviderState{
		ProviderID: testProvID, BaseHash: base, Supported: true,
		QuotaPerUnit: strPtrOf("500000"), Rate: strPtrOf("1"), Currency: "CNY",
		LastSyncedAt: &oldSync, LastProbedAt: &oldProbe,
	}
	at := now.Add(-5 * time.Minute)
	st.records = []usagex.BillableRecord{chatRecord("chat-1", at, 98, 1584)}
	cli := &fakeClient{logs: []usagequery.Log{
		{ID: "901", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if cli.statusCalls != 0 {
		t.Fatalf("探测结论未过期不应复探，statusCalls=%d", cli.statusCalls)
	}
	if st.applied["chat-1"] != "0.045000" {
		t.Fatalf("复用结论应能正常对账：%v", st.applied)
	}
}

// TestReconcileLongJobWindowTightened 生图/生视频的匹配窗收紧到
// [远端−2 分钟, 远端+5 分钟]：旧口径 +15 分钟会把同模型的两次相邻调用错配。
func TestReconcileLongJobWindowTightened(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	remote := now.Add(-10 * time.Minute)
	st.records = []usagex.BillableRecord{
		imageRecord("too-late", remote.Add(10*time.Minute)),  // 超出 +5 分钟：不对
		imageRecord("still-ok", remote.Add(-90*time.Second)), // 在 −2 分钟内：对
	}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "911", CreatedAt: remote.Unix(), ModelName: "gpt-image-2.6-exact", Quota: "22500"},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if _, ok := st.applied["too-late"]; ok {
		t.Fatal("远端 +10 分钟的记录不应再被对上（旧放宽窗已收紧）")
	}
	if st.applied["still-ok"] != "0.045000" {
		t.Fatalf("远端 −90 秒的记录应对上：%v", st.applied)
	}
}

// TestReconcilePrefersPositiveQuota 同一轮里多条远端日志能对上同一条本地
// 记录时，优先取 quota > 0 的那条：上游把一次请求拆成「0 额度 + 实扣」
// 两条时，0 额度那条不该先把本地记录占掉。一条本地记录只能对一次。
func TestReconcilePrefersPositiveQuota(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	remote := now.Add(-5 * time.Minute)
	st.records = []usagex.BillableRecord{imageRecord("img-1", remote.Add(time.Minute))}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "921", CreatedAt: remote.Unix(), ModelName: "gpt-image-2.6-exact", Quota: "0"},
		{ID: "922", CreatedAt: remote.Unix(), ModelName: "gpt-image-2.6-exact", Quota: "22500"},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if st.applied["img-1"] != "0.045000" {
		t.Fatalf("应回填实扣那条的金额，得到 %q", st.applied["img-1"])
	}
	if len(st.attached) != 1 {
		t.Fatalf("一条本地记录只能对一次：%v", st.attached)
	}
}
