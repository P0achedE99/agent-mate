package usagebill

// 服务层单测：对账流程用假仓储与假客户端（httptest 的假上游在集成测试里），
// 覆盖——探测只做一次、无活动渠道不打扰上游、正常匹配回填、重复拉取不
// 重复计费、token 对不上不错配、quota=0 记已计费 0 元、失败原因不含密钥。

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 测试用合法 UUID。
const (
	testUserID  = "01960000-0000-7000-8000-000000000001"
	testProvID  = "01960000-0000-7000-8000-000000000002"
	testOtherID = "01960000-0000-7000-8000-000000000003"
	testConvID  = "01960000-0000-7000-8000-000000000004"
)

func nopLogger() zerolog.Logger { return zerolog.Nop() }

// fakeStore 内存实现，只满足本模块声明的 store 窄接口。
type fakeStore struct {
	active   []string                  // UnknownProviders 的结果
	records  []usagex.BillableRecord   // UnknownInWindow 的候选池
	applied  map[string]string         // usageLogID → 回填的 cost
	details  map[string]map[string]any // usageLogID → 对账明细
	states   map[string]*usagex.BillingProviderState
	probes   []usagex.BillingProviderUpsert
	syncOKs  []*int64
	cleared  []string // ClearBillingCursor 记录的渠道
	syncErrs []string
	entries  map[string]usagex.BillingEntry // baseHash|remoteLogID → 已插入
	attached []string                       // entryID→usageLogID
	pending  map[string]int64               // PendingCounts 的固定结果
	session  usagex.SessionBillingSummary   // SessionBilling 的固定结果
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		applied: map[string]string{},
		details: map[string]map[string]any{},
		states:  map[string]*usagex.BillingProviderState{},
		entries: map[string]usagex.BillingEntry{},
		pending: map[string]int64{},
	}
}

func (f *fakeStore) UnknownProviders(_ context.Context, _ time.Time) ([]string, error) {
	return f.active, nil
}

// UnknownInWindow 按 providerID 过滤候选池，已回填的记录不再返回
// （真实 SQL 按 cost_source='unknown' 过滤，语义一致）。
func (f *fakeStore) UnknownInWindow(_ context.Context, providerIDs []string, from, to time.Time) ([]usagex.BillableRecord, error) {
	want := map[string]bool{}
	for _, id := range providerIDs {
		want[id] = true
	}
	var out []usagex.BillableRecord
	for _, r := range f.records {
		if !want[r.ProviderID] {
			continue
		}
		if _, done := f.applied[r.ID]; done {
			continue
		}
		if r.CreatedAt.Before(from) || !r.CreatedAt.Before(to) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeStore) ApplyBilledCost(_ context.Context, usageLogID, cost string, detail map[string]any) (bool, error) {
	if _, done := f.applied[usageLogID]; done {
		return false, nil
	}
	f.applied[usageLogID] = cost
	if detail != nil {
		cp := map[string]any{}
		for k, v := range detail {
			cp[k] = v
		}
		f.details[usageLogID] = cp
	}
	return true, nil
}

func (f *fakeStore) UpsertBillingProviderProbe(_ context.Context, u usagex.BillingProviderUpsert) error {
	f.probes = append(f.probes, u)
	now := time.Now().UTC()
	qpu := u.QuotaPerUnit
	rate := u.Rate
	var qp, rt *string
	if qpu != "" {
		qp = &qpu
	}
	if rate != "" {
		rt = &rate
	}
	f.states[u.ProviderID] = &usagex.BillingProviderState{
		ProviderID: u.ProviderID, BaseHash: u.BaseHash, Supported: u.Supported,
		QuotaPerUnit: qp, Currency: u.Currency, Rate: rt,
		LastSyncedAt: &now, LastProbedAt: &now, KeyHash: u.KeyHash,
	}
	return nil
}

func (f *fakeStore) BillingStates(_ context.Context, providerIDs []string) ([]usagex.BillingProviderState, error) {
	var out []usagex.BillingProviderState
	for _, id := range providerIDs {
		if st, ok := f.states[id]; ok {
			out = append(out, *st)
		}
	}
	return out, nil
}

func (f *fakeStore) SaveBillingSyncOK(_ context.Context, providerID string, cursor *int64) error {
	f.syncOKs = append(f.syncOKs, cursor)
	if st, ok := f.states[providerID]; ok {
		now := time.Now().UTC()
		if cursor != nil {
			st.Cursor = cursor
		}
		st.LastSyncedAt = &now
		st.LastError = nil
	}
	return nil
}

func (f *fakeStore) ClearBillingCursor(_ context.Context, providerID string) error {
	f.cleared = append(f.cleared, providerID)
	if st, ok := f.states[providerID]; ok {
		st.Cursor = nil
	}
	return nil
}

// BillingEntryByKey 按唯一键读已有账本行。
func (f *fakeStore) BillingEntryByKey(_ context.Context, baseHash, remoteLogID string) (*usagex.BillingEntry, error) {
	e, ok := f.entries[baseHash+"|"+remoteLogID]
	if !ok {
		return nil, nil
	}
	cp := e
	return &cp, nil
}

// UnmatchedBillingEntries 还没对上本地记录的账本行（usage_log_id 为空），
// billed_at 不早于 since，按时间升序。
func (f *fakeStore) UnmatchedBillingEntries(_ context.Context, baseHash, keyHash string, since time.Time) ([]usagex.BillingEntry, error) {
	var out []usagex.BillingEntry
	for _, e := range f.entries {
		if e.BaseHash != baseHash || e.KeyHash != keyHash || e.UsageLogID != nil {
			continue
		}
		if e.BilledAt.Before(since) {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BilledAt.Before(out[j].BilledAt) })
	return out, nil
}

func (f *fakeStore) SaveBillingSyncError(_ context.Context, providerID, msg string) error {
	f.syncErrs = append(f.syncErrs, msg)
	if st, ok := f.states[providerID]; ok {
		st.LastError = &msg
	}
	return nil
}

func (f *fakeStore) InsertBillingEntry(_ context.Context, e usagex.BillingEntry) (bool, error) {
	key := e.BaseHash + "|" + e.RemoteLogID
	if _, ok := f.entries[key]; ok {
		return false, nil
	}
	cp := e
	if cp.UsageLogID == nil {
		cp.UsageLogID = nil
	}
	f.entries[key] = cp
	return true, nil
}

func (f *fakeStore) AttachBillingEntry(_ context.Context, entryID, usageLogID string) error {
	f.attached = append(f.attached, entryID+"->"+usageLogID)
	return nil
}

func (f *fakeStore) PendingCounts(_ context.Context, providerIDs []string, _ time.Time) (map[string]int64, error) {
	out := map[string]int64{}
	for _, id := range providerIDs {
		out[id] = f.pending[id]
	}
	return out, nil
}

func (f *fakeStore) SessionBilling(_ context.Context, _, _ string) (usagex.SessionBillingSummary, error) {
	return f.session, nil
}

// fakeClient 假的消耗日志接口客户端。paged 为 true 时模拟上游「只回最近
// 100 条」的行为：按 end 参数过滤后最多返回 pullPageSize 条（不满页即停），
// 用来验证满页向前翻页。
type fakeClient struct {
	status      *usagequery.Status
	statusErr   error
	statusCalls int
	logs        []usagequery.Log
	logsErr     error
	logCalls    int
	lastKey     string
	lastSince   int64
	lastEnd     int64
	ends        []int64
	paged       bool
}

func (c *fakeClient) Status(_ context.Context, _ string) (*usagequery.Status, error) {
	c.statusCalls++
	if c.statusErr != nil {
		return nil, c.statusErr
	}
	return c.status, nil
}

func (c *fakeClient) LogsRange(_ context.Context, _ string, apiKey string, sinceSeconds, endSeconds int64) ([]usagequery.Log, error) {
	c.logCalls++
	c.lastKey = apiKey
	c.lastSince = sinceSeconds
	c.lastEnd = endSeconds
	c.ends = append(c.ends, endSeconds)
	if c.logsErr != nil {
		return nil, c.logsErr
	}
	if !c.paged {
		return c.logs, nil
	}
	var out []usagequery.Log
	for _, lg := range c.logs {
		if lg.CreatedAt < sinceSeconds {
			continue
		}
		if endSeconds > 0 && lg.CreatedAt > endSeconds {
			continue
		}
		out = append(out, lg)
	}
	if len(out) > pullPageSize {
		out = out[:pullPageSize]
	}
	return out, nil
}

// names/fakes：渠道来源、渠道名清单与会话网关的假实现。只返回 ID 列表里
// 的渠道（对齐「只解密活动渠道」的语义）。
type fakeChannels struct{ rows []Channel }

func (f fakeChannels) ListBillingChannels(_ context.Context, ids []string) ([]Channel, error) {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []Channel
	for _, r := range f.rows {
		if want[r.ID] {
			out = append(out, r)
		}
	}
	return out, nil
}

type fakeNames struct{ rows []ProviderRef }

func (f fakeNames) List(_ context.Context, _ string, _, _ int) ([]ProviderRef, int64, error) {
	return f.rows, int64(len(f.rows)), nil
}

type fakeConv struct{ found bool }

func (f fakeConv) Exists(context.Context, string, string) (bool, error) { return f.found, nil }

// newReconcileFixture 组装对账用例：渠道 p1 + 假上游（qpu=500000、rate=1）。
func newReconcileFixture(st *fakeStore, cli *fakeClient) *Service {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, fakeChannels{rows: []Channel{{
		ID: testProvID, BaseURL: "https://relay.example.com/v1", APIKey: "sk-unit-test-secret", Type: "openai_compatible",
	}}}, nil, nil, cli, nopLogger())
	svc.now = func() time.Time { return now }
	return svc
}

// chatRecord/imageRecord 构造本地候选记录。
func chatRecord(id string, at time.Time, in, out int64) usagex.BillableRecord {
	return usagex.BillableRecord{ID: id, UserID: testUserID, ProviderID: testProvID,
		BusinessType: "chat", Model: "GLM-5.4", InputTokens: in, OutputTokens: out, CreatedAt: at}
}

func imageRecord(id string, at time.Time) usagex.BillableRecord {
	return usagex.BillableRecord{ID: id, UserID: testUserID, ProviderID: testProvID,
		BusinessType: "image_generation", Model: "gpt-image-2.6-exact", CreatedAt: at}
}

func statusOK() *usagequery.Status {
	return &usagequery.Status{Supported: true, QuotaPerUnit: "500000", Currency: "CNY", Rate: "1"}
}

// TestReconcileNoActiveProviders 没有未计价记录时绝不请求上游。
func TestReconcileNoActiveProviders(t *testing.T) {
	st := newFakeStore()
	cli := &fakeClient{status: statusOK()}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if cli.statusCalls != 0 || cli.logCalls != 0 {
		t.Fatalf("不应打扰上游：status=%d logs=%d", cli.statusCalls, cli.logCalls)
	}
}

// TestReconcileFullFlow 全流程：探测 → 拉取 → 匹配 → 回填 → 推进游标。
// 生图走放宽窗（本地比远端晚 10 分钟也对上），聊天必须 token 逐项相等。
func TestReconcileFullFlow(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	chatAt := now.Add(-5 * time.Minute)
	imgAt := now.Add(-10 * time.Minute)
	st.records = []usagex.BillableRecord{
		chatRecord("chat-1", chatAt, 98, 1584),
		// 本地完成时间晚于远端扣费 4 分钟（长任务窗 [−2 分钟, +5 分钟]）
		imageRecord("img-1", imgAt.Add(4*time.Minute)),
	}
	cli := &fakeClient{
		status: statusOK(),
		logs: []usagequery.Log{
			{ID: "101", CreatedAt: chatAt.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
			{ID: "102", CreatedAt: imgAt.Unix(), ModelName: "gpt-image-2.6-exact", Quota: "22500"},
		},
	}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if st.applied["chat-1"] != "0.045000" {
		t.Fatalf("chat-1 应回填 0.045000，得到 %q", st.applied["chat-1"])
	}
	if st.applied["img-1"] != "0.045000" {
		t.Fatalf("img-1 应回填 0.045000（长任务窗），得到 %q", st.applied["img-1"])
	}
	// 探测结论已写：支持 + 汇率参数 + 币种
	if len(st.probes) != 1 || !st.probes[0].Supported || st.probes[0].Currency != "CNY" {
		t.Fatalf("探测结论不对：%+v", st.probes)
	}
	// 游标推进到见过的最大远端时间
	wantCursor := cli.logs[0].CreatedAt
	if len(st.syncOKs) != 1 || st.syncOKs[0] == nil || *st.syncOKs[0] != wantCursor {
		t.Fatalf("游标应为 %d，得到 %v", wantCursor, st.syncOKs)
	}
	// 首次拉取从「现在 − 24 小时」开始
	if cli.lastSince != now.Add(-24*time.Hour).Unix() {
		t.Fatalf("首次拉取窗应为 now-24h，得到 %d", cli.lastSince)
	}
	// 两条远端日志都挂到了本地记录
	if len(st.attached) != 2 {
		t.Fatalf("应登记 2 条匹配，得到 %v", st.attached)
	}
	// 明细带 quota / 币种 / 稳定键（remote_log_id）与远端原始行号
	//（remote_row_id，展示用；000052 起去重只认稳定键）
	wantKey := usagequery.Log{CreatedAt: chatAt.Unix(), ModelName: "glm-5.4", Quota: "22500",
		PromptTokens: 98, CompletionTokens: 1584}.StableKey()
	if d := st.details["chat-1"]; d["quota"] != int64(22500) || d["currency"] != "CNY" ||
		d["remote_log_id"] != wantKey || d["remote_row_id"] != "101" {
		t.Fatalf("对账明细不对（wantKey=%s）：%+v", wantKey, d)
	}
}

// TestReconcileSecondRoundNoDoubleBilling 第二轮拉到同一批远端日志：唯一键
// 冲突跳过，不重复计费；游标从旧值 − 60 秒开始（重叠窗）。
func TestReconcileSecondRoundNoDoubleBilling(t *testing.T) {
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := base.Add(-3 * time.Minute)
	st.records = []usagex.BillableRecord{chatRecord("chat-1", at, 98, 1584)}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "101", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第一轮失败: %v", err)
	}
	if _, ok := st.applied["chat-1"]; !ok {
		t.Fatal("第一轮应回填")
	}
	appliedCount := len(st.applied)
	// 第二轮：同一批远端日志原样再来一次
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}
	if len(st.applied) != appliedCount {
		t.Fatalf("第二轮不应新增回填，得到 %v", st.applied)
	}
	if len(st.attached) != 1 {
		t.Fatalf("第二轮不应新增匹配：%v", st.attached)
	}
	if cli.lastSince != cli.logs[0].CreatedAt-60 {
		t.Fatalf("第二轮应从游标−60 秒开始，得到 %d", cli.lastSince)
	}
}

// TestReconcileTokenMismatchNotMatched token 对不上的远端日志不回填本地
// 记录，但远端日志留在账本里。
func TestReconcileTokenMismatchNotMatched(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := now.Add(-2 * time.Minute)
	st.records = []usagex.BillableRecord{chatRecord("chat-1", at, 98, 1584)}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "201", CreatedAt: at.Unix(), ModelName: "glm-5.4", Quota: "900", PromptTokens: 100, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if _, ok := st.applied["chat-1"]; ok {
		t.Fatal("token 对不上不应回填")
	}
	if len(st.entries) != 1 {
		t.Fatalf("远端日志应留在账本里：%v", st.entries)
	}
	for _, e := range st.entries {
		if e.UsageLogID != nil {
			t.Fatal("未匹配的账本行 usage_log_id 应为空")
		}
	}
}

// TestReconcileUnsupportedProbeOnce 不支持的渠道只探测一次，之后跳过；
// 第二次运行不重复探测也不拉日志。
func TestReconcileUnsupportedProbeOnce(t *testing.T) {
	st := newFakeStore()
	st.active = []string{testProvID}
	cli := &fakeClient{statusErr: usagequery.ErrUnsupported}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if cli.statusCalls != 1 || len(st.probes) != 1 || st.probes[0].Supported {
		t.Fatalf("首轮应探测一次并记不支持：%d %+v", cli.statusCalls, st.probes)
	}
	if cli.logCalls != 0 {
		t.Fatal("不支持的渠道不应拉日志")
	}
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}
	if cli.statusCalls != 1 || cli.logCalls != 0 {
		t.Fatalf("第二轮不应再打扰上游：status=%d logs=%d", cli.statusCalls, cli.logCalls)
	}
}

// TestReconcileZeroQuotaStillBilled quota=0（免费分组）也回填 0 元并记已计费。
func TestReconcileZeroQuotaStillBilled(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	at := now.Add(-time.Minute)
	st.records = []usagex.BillableRecord{imageRecord("img-1", at)}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "301", CreatedAt: at.Unix(), ModelName: "gpt-image-2.6-exact", Quota: "0"},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if st.applied["img-1"] != "0.000000" {
		t.Fatalf("免费分组应回填 0.000000，得到 %q", st.applied["img-1"])
	}
}

// TestReconcileNearestCandidateWins 多条候选取时间最近的一条。
func TestReconcileNearestCandidateWins(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.active = []string{testProvID}
	remote := now.Add(-time.Minute)
	st.records = []usagex.BillableRecord{
		chatRecord("far", remote.Add(-25*time.Second), 98, 1584),
		chatRecord("near", remote.Add(5*time.Second), 98, 1584),
	}
	cli := &fakeClient{status: statusOK(), logs: []usagequery.Log{
		{ID: "401", CreatedAt: remote.Unix(), ModelName: "glm-5.4", Quota: "22500", PromptTokens: 98, CompletionTokens: 1584},
	}}
	svc := newReconcileFixture(st, cli)
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("任务失败: %v", err)
	}
	if _, ok := st.applied["near"]; !ok {
		t.Fatalf("应匹配时间最近的候选：%v", st.applied)
	}
	if _, ok := st.applied["far"]; ok {
		t.Fatal("一条本地记录只能被对一次")
	}
}

// TestReconcileAuthFailureNoKeyInError 拉日志鉴权失败：失败原因只进
// last_error 且不含密钥。
func TestReconcileAuthFailureNoKeyInError(t *testing.T) {
	st := newFakeStore()
	st.active = []string{testProvID}
	cli := &fakeClient{status: statusOK(), logsErr: usagequery.ErrAuth}
	svc := newReconcileFixture(st, cli)
	err := svc.RunBillingReconcile(context.Background())
	if err != nil {
		t.Fatalf("失败应只记日志不外抛: %v", err)
	}
	if len(st.syncErrs) != 1 {
		t.Fatalf("应记录失败原因：%v", st.syncErrs)
	}
	if strings.Contains(st.syncErrs[0], "sk-unit-test-secret") {
		t.Fatalf("失败原因泄漏密钥：%q", st.syncErrs[0])
	}
	// 密钥只在请求头里出现过
	if cli.lastKey != "sk-unit-test-secret" {
		t.Fatalf("密钥应随请求头发出:%q", cli.lastKey)
	}
}

// TestBillingStatus 状态接口：名称映射、未探测渠道为 null、待对账次数。
func TestBillingStatus(t *testing.T) {
	st := newFakeStore()
	probedAt := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	currency := "CNY"
	st.states[testProvID] = &usagex.BillingProviderState{
		ProviderID: testProvID, BaseHash: "h", Supported: true,
		Currency: currency, LastSyncedAt: &probedAt,
	}
	st.pending[testProvID] = 3
	names := fakeNames{rows: []ProviderRef{
		{ID: testProvID, Name: "中转站"},
		{ID: testOtherID, Name: "官方直连"},
	}}
	svc := NewService(st, nil, names, nil, nil, nopLogger())
	dto, err := svc.BillingStatus(context.Background(), testUserID)
	if err != nil {
		t.Fatalf("BillingStatus 失败: %v", err)
	}
	if len(dto.Providers) != 2 {
		t.Fatalf("应每个渠道一条：%+v", dto.Providers)
	}
	byID := map[string]ProviderBillingStatusDTO{}
	for _, p := range dto.Providers {
		byID[p.ProviderID] = p
	}
	got := byID[testProvID]
	if got.ProviderName != "中转站" || got.Supported == nil || !*got.Supported || got.Currency == nil || *got.Currency != "CNY" {
		t.Fatalf("已探测渠道状态不对：%+v", got)
	}
	if got.LastSyncedAt == nil || !got.LastSyncedAt.Equal(probedAt) {
		t.Fatalf("同步时间不对：%+v", got)
	}
	if got.PendingCalls != 3 {
		t.Fatalf("待对账次数应为 3：%+v", got)
	}
	other := byID[testOtherID]
	if other.Supported != nil || other.Currency != nil || other.LastSyncedAt != nil || other.PendingCalls != 0 {
		t.Fatalf("未探测渠道应为全 null：%+v", other)
	}
}

// TestConversationSummaryNullWhenAllUnknown 全部未计价时 cost 为 null。
func TestConversationSummaryNullWhenAllUnknown(t *testing.T) {
	st := newFakeStore()
	st.session = usagex.SessionBillingSummary{InputTokens: 120, OutputTokens: 30, Cost: "0.000000", UnbilledCalls: 2}
	svc := NewService(st, nil, nil, fakeConv{found: true}, nil, nopLogger())
	dto, err := svc.ConversationSummary(context.Background(), testUserID, testConvID)
	if err != nil {
		t.Fatalf("汇总失败: %v", err)
	}
	if dto.Cost != nil {
		t.Fatalf("全部未知时 cost 应为 null：%v", dto.Cost)
	}
	if dto.BilledCalls != 0 || dto.UnbilledCalls != 2 || dto.InputTokens != 120 || dto.OutputTokens != 30 {
		t.Fatalf("汇总字段不对：%+v", dto)
	}
}

// TestConversationSummaryPartialBilled 部分已计费：费用是已计费记录的合计
// （去尾零的十进制字符串）。
func TestConversationSummaryPartialBilled(t *testing.T) {
	st := newFakeStore()
	st.session = usagex.SessionBillingSummary{Cost: "0.215000", BilledCalls: 1, UnbilledCalls: 1}
	svc := NewService(st, nil, nil, fakeConv{found: true}, nil, nopLogger())
	dto, err := svc.ConversationSummary(context.Background(), testUserID, testConvID)
	if err != nil {
		t.Fatalf("汇总失败: %v", err)
	}
	if dto.Cost == nil || *dto.Cost != "0.215" {
		t.Fatalf("cost 应为 0.215：%v", dto.Cost)
	}
	if dto.BilledCalls != 1 || dto.UnbilledCalls != 1 {
		t.Fatalf("计费次数不对：%+v", dto)
	}
}

// TestConversationSummaryOwnership 别人的会话取不到摘要：网关不放行走
// 11700（404）。
func TestConversationSummaryOwnership(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, fakeConv{found: false}, nil, nopLogger())
	_, err := svc.ConversationSummary(context.Background(), testUserID, testConvID)
	if errs.From(err).Code != 11700 {
		t.Fatalf("应 11700，得到 %v", err)
	}
	// 网关缺失（nil）时仍按 user_id + session_id 双条件聚合：别人的会话
	// ID 查不到当前用户的任何记录，自然空汇总（不会串数据）。
	svc2 := NewService(st, nil, nil, nil, nil, nopLogger())
	dto, err := svc2.ConversationSummary(context.Background(), testUserID, testConvID)
	if err != nil || dto == nil {
		t.Fatalf("无网关时按同用户聚合，不应报错: %v", err)
	}
}

// TestConversationSummaryInvalidID 非法会话 ID 直接 404。
func TestConversationSummaryInvalidID(t *testing.T) {
	svc := NewService(newFakeStore(), nil, nil, nil, nil, nopLogger())
	_, err := svc.ConversationSummary(context.Background(), testUserID, "not-a-uuid")
	if errs.From(err).Code != 11700 {
		t.Fatalf("非法 ID 应 11700，得到 %v", err)
	}
}

// TestReconcileWithoutWiring 未装配渠道来源/客户端时空跑不报错。
func TestReconcileWithoutWiring(t *testing.T) {
	svc := NewService(newFakeStore(), nil, nil, nil, nil, nopLogger())
	if err := svc.RunBillingReconcile(context.Background()); err != nil {
		t.Fatalf("未装配应空跑: %v", err)
	}
}
