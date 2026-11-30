package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// tool_automation_test.go：对话里的自动化工具（主对话第二棒）的装配与执行
// 用例，全部走假网关（不连数据库、不连模型、不连自动化模块）。

// fakeAutomationOps 是自动化网关的内存实现：记录每次调用的入参（含
// userID），按预置输出返回。
type fakeAutomationOps struct {
	mu          sync.Mutex
	createUsers []string
	creates     []AutomationCreateInput
	listUsers   []string
	listLimits  []int
	listOut     []AutomationView
	cancelUsers []string
	cancelIDs   []string
	cancelErr   error
	createErr   error
	listErr     error
}

func (f *fakeAutomationOps) CreateFromConversation(_ context.Context, userID string, in AutomationCreateInput) (AutomationView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return AutomationView{}, f.createErr
	}
	f.createUsers = append(f.createUsers, userID)
	f.creates = append(f.creates, in)
	v := AutomationView{
		ID:      testID(7601),
		Name:    in.Name,
		Enabled: true,
	}
	if in.RunAt != nil {
		v.Trigger = AutomationTriggerView{Type: "once", RunAt: in.RunAt}
		v.NextRunAt = in.RunAt
	} else {
		v.Trigger = AutomationTriggerView{Type: "schedule", Cron: "0 8 * * *"}
		next := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
		v.NextRunAt = &next
	}
	v.DeliverToConv = in.ConversationID != ""
	v.ConversationID = in.ConversationID
	return v, nil
}

func (f *fakeAutomationOps) List(_ context.Context, userID string, limit int) ([]AutomationView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.listUsers = append(f.listUsers, userID)
	f.listLimits = append(f.listLimits, limit)
	return f.listOut, nil
}

func (f *fakeAutomationOps) Cancel(_ context.Context, userID, automationID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelErr != nil {
		return f.cancelErr
	}
	f.cancelUsers = append(f.cancelUsers, userID)
	f.cancelIDs = append(f.cancelIDs, automationID)
	return nil
}

// TestAutomationManageCreateRunAt run_at 路径：入参换算、来源会话带当前
// 会话、结果给出「名称 + 时间的中文描述 + 下次运行时间」。
func TestAutomationManageCreateRunAt(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeAutomationOps{}
	svc.automationOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.automationManageTool(p, &callCounter{limit: automationToolMaxCalls})

	// run_at 必须是将来的时间：按运行时刻往后推三天生成，写死日期过了那一刻用例就会失效
	runAt := time.Now().In(time.FixedZone("CST", 8*3600)).Add(72 * time.Hour).Truncate(time.Minute)
	out, err := tool.Execute(context.Background(), json.RawMessage(
		fmt.Sprintf(`{"action":"create","name":"取快递","prompt":"提醒用户去取快递","run_at":"%s"}`, runAt.Format(time.RFC3339))))
	if err != nil {
		t.Fatal(err)
	}
	if gw.createUsers[0] != testUserID {
		t.Fatalf("创建应带会话的 userID: %q", gw.createUsers[0])
	}
	in := gw.creates[0]
	if in.Name != "取快递" || in.Prompt != "提醒用户去取快递" {
		t.Fatalf("入参不对: %+v", in)
	}
	if in.RunAt == nil || !in.RunAt.Equal(runAt) {
		t.Fatalf("run_at 应换算成时间: %+v", in.RunAt)
	}
	if in.ConversationID != testID(301) {
		t.Fatalf("应带发起会话: %q", in.ConversationID)
	}
	for _, want := range []string{"已创建自动化「取快递」", "一次性：" + runAt.Format("2006-01-02 15:04") + "（只运行一次）", "下次运行：", "结果会回到当前对话"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("结果缺 %q: %q", want, out.Content)
		}
	}
}

// TestAutomationManageCreateScheduleText schedule_text 路径：原样交给网关
// （解析在自动化模块），结果用 cron 的中文描述。
func TestAutomationManageCreateScheduleText(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeAutomationOps{}
	svc.automationOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.automationManageTool(p, &callCounter{limit: automationToolMaxCalls})

	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","name":"晨报","prompt":"写一份晨报","schedule_text":"每天早上 8 点"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.creates[0].ScheduleText != "每天早上 8 点" || gw.creates[0].RunAt != nil {
		t.Fatalf("schedule_text 应原样透传: %+v", gw.creates[0])
	}
	if !strings.Contains(out.Content, "每天 08:00（北京时间）") {
		t.Fatalf("cron 应转中文描述: %q", out.Content)
	}

	// 参数校验：缺 name / 缺 prompt / 缺时间 / 时间二选一 / 过去的 run_at
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"create","name":"x","prompt":"p"}`)); err == nil ||
		!strings.Contains(err.Error(), "schedule_text") {
		t.Fatalf("缺时间应说明: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"create","name":"x","schedule_text":"每天"}`)); err == nil ||
		!strings.Contains(err.Error(), "prompt") {
		t.Fatalf("缺 prompt 应说明: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","name":"x","prompt":"p","run_at":"2020-01-01T00:00:00Z"}`)); err == nil ||
		!strings.Contains(err.Error(), "将来") {
		t.Fatalf("过去的 run_at 应拒绝: %v", err)
	}
	// 非法 JSON 的时间字段：解码失败给出字段名
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","name":"x","prompt":"p","run_at":"明天晚上"}`)); err == nil {
		t.Fatal("时间不是 ISO-8601 应失败")
	}
	if len(gw.creates) != 1 {
		t.Fatalf("参数不合法不应触达网关: %d", len(gw.creates))
	}
}

// TestAutomationManageParseFailureHint 解析失败（13808）时把「换个说法」的
// 建议一并回给模型，让它重试或向用户确认时间。
func TestAutomationManageParseFailureHint(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeAutomationOps{createErr: errs.New(13808, 503, "暂时无法解析，请换个说法或手动填写")}
	svc.automationOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.automationManageTool(p, &callCounter{limit: automationToolMaxCalls})

	_, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","name":"x","prompt":"p","schedule_text":"有空的时候"}`))
	if err == nil || !strings.Contains(err.Error(), "换个说法") || !strings.Contains(err.Error(), "暂时无法解析") {
		t.Fatalf("解析失败应给出换说法建议: %v", err)
	}
}

// TestAutomationManageListAndCancel list 返回名称、时间描述、状态与下次
// 运行；cancel 只能取消本人的（404 同口径），缺 ID / 非 UUID 有说明。
func TestAutomationManageListAndCancel(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeAutomationOps{}
	svc.automationOps = gw
	runAt := time.Date(2026, 11, 30, 7, 0, 0, 0, time.UTC)
	gw.listOut = []AutomationView{
		{ID: testID(7601), Name: "取快递", Enabled: true,
			Trigger: AutomationTriggerView{Type: "once", RunAt: &runAt}, NextRunAt: &runAt},
		{ID: testID(7602), Name: "晨报", Enabled: false,
			Trigger: AutomationTriggerView{Type: "schedule", Cron: "0 8 * * *"}},
	}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.automationManageTool(p, &callCounter{limit: automationToolMaxCalls})

	out, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.listLimits[0] != 5 {
		t.Fatalf("默认应取 5 条: %d", gw.listLimits[0])
	}
	for _, want := range []string{"取快递", "一次性：2026-11-30 15:00（只运行一次）", "已启用", "下次运行：2026-11-30T15:00:00+08:00",
		"晨报", "每天 08:00（北京时间）", "已停用"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("列表结果缺 %q: %q", want, out.Content)
		}
	}

	// cancel：UUID 校验 + 404 同口径 + 成功文案
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"cancel"}`)); err == nil ||
		!strings.Contains(err.Error(), "automation_id") {
		t.Fatalf("缺 ID 应说明: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"cancel","automation_id":"abc"}`)); err == nil ||
		!strings.Contains(err.Error(), "UUID") {
		t.Fatalf("非 UUID 应说明: %v", err)
	}
	gw.cancelErr = errs.ErrNotFound
	_, errMissing := tool.Execute(context.Background(), json.RawMessage(`{"action":"cancel","automation_id":"`+testID(7601)+`"}`))
	pOther := &genParams{userID: testOtherID, conversationID: testID(301), assistantMsgID: testID(302)}
	toolOther := svc.automationManageTool(pOther, &callCounter{limit: automationToolMaxCalls})
	_, errOther := toolOther.Execute(context.Background(), json.RawMessage(`{"action":"cancel","automation_id":"`+testID(7601)+`"}`))
	if errMissing == nil || errOther == nil || errMissing.Error() != errOther.Error() {
		t.Fatalf("不存在与他人的自动化应同一口径: %v vs %v", errMissing, errOther)
	}
	if !strings.Contains(errMissing.Error(), "不属于当前用户") {
		t.Fatalf("404 口径的中文说明: %v", errMissing)
	}

	gw.cancelErr = nil
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"cancel","automation_id":"`+testID(7601)+`"}`))
	if err != nil || !strings.Contains(out.Content, "已停用") || !strings.Contains(out.Content, "重新启用") {
		t.Fatalf("取消应说明停用与恢复方式: %v %q", err, out.Content)
	}
	if gw.cancelIDs[0] != testID(7601) || gw.cancelUsers[0] != testUserID {
		t.Fatalf("取消应带本人身份: %q %q", gw.cancelUsers[0], gw.cancelIDs[0])
	}

	// 空列表（换一个新计数器，前一个已用满 5 次额度）
	gw.listOut = nil
	fresh := svc.automationManageTool(p, &callCounter{limit: automationToolMaxCalls})
	out, err = fresh.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(out.Content, "还没有任何自动化") {
		t.Fatalf("空列表应有说明: %v %q", err, out.Content)
	}
}

// TestCronChinese 常见 cron 形态的中文描述与复杂表达式的回退。
func TestCronChinese(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{"0 8 * * *", "每天 08:00"},
		{"30 8 * * 1", "每周一 08:30"},
		{"0 9 1 * *", "每月 1 日 09:00"},
		{"5 7 * * 0", "每周日 07:05"},
		{"*/5 * * * *", ""}, // 复杂形态回退原样
		{"0 8", ""},         // 段数不对
	}
	for _, c := range cases {
		if got := cronChinese(c.expr); got != c.want {
			t.Fatalf("cronChinese(%q) = %q, want %q", c.expr, got, c.want)
		}
	}
	v := AutomationView{Trigger: AutomationTriggerView{Type: "schedule", Cron: "*/5 * * * *"}}
	if got := automationScheduleText(v); !strings.Contains(got, "*/5 * * * *") {
		t.Fatalf("复杂表达式应原样回退: %q", got)
	}
}

// TestAutomationManageAssembly 隐式装配与每轮上限（装配口径已在速记工具
// 用例覆盖，这里补网关未接线与第 6 次超限）。
func TestAutomationManageAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.automationOps = &fakeAutomationOps{}
	profile := ag.profile
	profile.EnabledTools = nil
	main := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile, isMain: true}
	if tools := svc.buildTools(context.Background(), main); !hasToolNamed(tools, agentToolAutomationManage) {
		t.Fatal("主对话应默认装配自动化工具")
	}
	tool := svc.automationManageTool(main, &callCounter{limit: automationToolMaxCalls})
	for i := 0; i < automationToolMaxCalls; i++ {
		if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`)); err != nil {
			t.Fatalf("前 5 次应成功: %v", err)
		}
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`)); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("第 6 次应超限: %v", err)
	}
}
