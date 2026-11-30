package usagebill

// 000052 稳定键与竞争排序的回归用例（假仓储 + 假客户端，不需要数据库）：
//   1) 远端 /api/log/token 的 id 实测是「按时间倒序的行号」（最新一条永远
//      是 1，每来一条新日志所有行号平移）。账本唯一键、重试匹配与「已对上 /
//      还没对上」的判断全部改用稳定键后，行号平移既不误导重复入账、也不
//      错配到别的本地记录，新日志正确入账。
//   2) 同一轮多条远端日志争同一条本地记录的处理排序：token 完全相等优先，
//      其次 quota > 0 优先，再次时间最近（就近匹配），稳定键兜底可复现。

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// TestReconcileStableKeySurvivesRowNumberShift 行号平移不误导：第 1 轮上游
// 返回 3 条日志（行号 3/2/1），对上 1 条视频费用；第 2 轮上游新增 1 条，
// 同样的旧日志换成了行号 4/3/2/1——旧日志不得重复入账或错配，新的生图
// 日志按自己的 0.045 入账（修复前行号 1 与账本里旧行号 1 撞键，新日志被
// 当成已处理，永远入不了账）。
func TestReconcileStableKeySurvivesRowNumberShift(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	vaAt := now.Add(-20 * time.Minute)
	cbAt := now.Add(-10 * time.Minute)
	ccAt := now.Add(-9 * time.Minute)
	imgAt := now.Add(-5 * time.Minute)

	// 第 1 轮：上游 3 条（最新一条行号是 1），本地只有一条生视频记录
	st.records = []usagex.BillableRecord{videoRecord("vid-1", vaAt.Add(time.Minute))}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "3", CreatedAt: vaAt.Unix(), ModelName: "seedance-2.5", Quota: "1312500"}, // ¥2.625
		{ID: "2", CreatedAt: cbAt.Unix(), ModelName: "glm-5.4", Quota: "60000",
			PromptTokens: 100, CompletionTokens: 200},
		{ID: "1", CreatedAt: ccAt.Unix(), ModelName: "glm-5.4", Quota: "900",
			PromptTokens: 999, CompletionTokens: 999},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第一轮失败: %v", err)
	}
	if st.applied["vid-1"] != "2.625000" {
		t.Fatalf("视频记录应对上 2.625000，得到 %q", st.applied["vid-1"])
	}
	if len(st.entries) != 3 {
		t.Fatalf("第一轮应落 3 条账本行，得到 %d", len(st.entries))
	}

	// 第 2 轮：新增一条生图日志与一条本地生图记录；旧行号整体平移
	//（同样的三条旧日志换成 4/3/2/1，内容不变）
	imgKey := usagequery.Log{CreatedAt: imgAt.Unix(), ModelName: "gpt-image-2.6-exact",
		Quota: "22500", PromptTokens: 98, CompletionTokens: 1584}.StableKey()
	vaKey := usagequery.Log{CreatedAt: vaAt.Unix(), ModelName: "seedance-2.5", Quota: "1312500"}.StableKey()
	cli.logs = []usagequery.Log{
		{ID: "1", CreatedAt: imgAt.Unix(), ModelName: "gpt-image-2.6-exact", Quota: "22500",
			PromptTokens: 98, CompletionTokens: 1584},
		{ID: "2", CreatedAt: ccAt.Unix(), ModelName: "glm-5.4", Quota: "900",
			PromptTokens: 999, CompletionTokens: 999},
		{ID: "3", CreatedAt: cbAt.Unix(), ModelName: "glm-5.4", Quota: "60000",
			PromptTokens: 100, CompletionTokens: 200},
		{ID: "4", CreatedAt: vaAt.Unix(), ModelName: "seedance-2.5", Quota: "1312500"},
	}
	st.records = append(st.records, imageRecord("img-1", imgAt))
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}

	// 新日志按自己的金额对上；旧视频没有被重复入账或错配到生图记录上
	if st.applied["img-1"] != "0.045000" {
		t.Fatalf("生图记录应正确对上 0.045000，得到 %q", st.applied["img-1"])
	}
	if st.applied["vid-1"] != "2.625000" {
		t.Fatalf("旧视频费用不得被改动，得到 %q", st.applied["vid-1"])
	}
	if len(st.applied) != 2 {
		t.Fatalf("应恰好两条本地记录入账，得到 %v", st.applied)
	}
	if len(st.entries) != 4 {
		t.Fatalf("账本应恰 4 行（旧行号平移不得新增重复行），得到 %d：%v", len(st.entries), st.entries)
	}
	// 账本里存的是稳定键，不是行号
	for _, e := range st.entries {
		if e.RemoteLogID == "1" || e.RemoteLogID == "2" || e.RemoteLogID == "3" || e.RemoteLogID == "4" {
			t.Fatalf("账本不得以会平移的行号作键：%q", e.RemoteLogID)
		}
	}
	if _, ok := st.entries[usagex.BaseHash("https://relay.example.com")+"|"+imgKey]; !ok {
		t.Fatalf("生图日志应以稳定键 %s 落账本：%v", imgKey, st.entries)
	}
	if _, ok := st.entries[usagex.BaseHash("https://relay.example.com")+"|"+vaKey]; !ok {
		t.Fatalf("视频日志应以稳定键 %s 落账本（行号 3→4 不换键）：%v", vaKey, st.entries)
	}
}

// TestReconcilePrefersTokenExactOverTokenless 多条远端日志争同一条本地记录：
// token 完全相等的日志优先于时间更近但不带 token 的日志——后者只能靠时间
// 窗兜底，不该抢先占掉本该实扣的本地记录。
func TestReconcilePrefersTokenExactOverTokenless(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := now.Add(-5 * time.Minute)
	st.records = []usagex.BillableRecord{chatRecord("chat-1", at, 98, 1584)}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "701", CreatedAt: at.Add(time.Second).Unix(), ModelName: "glm-5.4", Quota: "500"},
		{ID: "702", CreatedAt: at.Add(5 * time.Second).Unix(), ModelName: "glm-5.4",
			Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if st.applied["chat-1"] != "0.045000" {
		t.Fatalf("token 完全相等的实扣日志应优先认领，得到 %q", st.applied["chat-1"])
	}
	if len(st.applied) != 1 {
		t.Fatalf("一条本地记录只能对一次：%v", st.applied)
	}
	if len(st.entries) != 2 {
		t.Fatalf("不带 token 的日志应留在账本里等下一轮：%v", st.entries)
	}
}

// videoRecord 构造本地生视频候选记录。
func videoRecord(id string, at time.Time) usagex.BillableRecord {
	return usagex.BillableRecord{ID: id, UserID: testUserID, ProviderID: testProvID,
		BusinessType: "video_generation", Model: "seedance-2.5", CreatedAt: at}
}
