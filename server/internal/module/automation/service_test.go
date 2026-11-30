package automation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// service_test.go：业务层用例（假仓储 + 假生产者 + 假智能体校验器）。
// 重点：校验与业务码、令牌与密钥脱敏、触发语义（手动互斥、入站限流、
// 404 归一）、入队消息形状。HTTP 层在 handler_test.go，真库在
// integration_test.go。

var (
	testUserA = "01960000-0000-7000-8000-00000000000a"
	testAgent = "01960000-0000-7000-8000-00000000a001"
	badAgent  = "01960000-0000-7000-8000-00000000a002"
	testNow   = time.Date(2026, 11, 27, 10, 15, 0, 0, time.UTC)
	testCodec = mustTestCodec()
)

// mustTestCodec 用固定假密钥构造真 Codec（密钥是明显的测试值）。
func mustTestCodec() *crypto.Codec {
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	c, err := crypto.NewCodec(key)
	if err != nil {
		panic(err)
	}
	return c
}

// ---- 假仓储 ----

type fakeStore struct {
	autos      map[string]*Automation
	runs       map[string]*AutomationRun
	tokenIndex map[string]string // 哈希 → 自动化 ID
	takenNames map[string]bool   // 预置重名（userID|name）
	// 故障注入（认领成功后的读取故障按失败收口的用例）
	getRunErr  error
	getAutoErr error
	// saveErr 注入写入路径的故障（服务层对仓储归一错误的透传用例）
	saveErr error
	// onAdvance 在 AdvanceWithRun 比较并交换之前回调（用例模拟用户在
	// 调度间隙删除/停用/改期）
	onAdvance func()
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		autos:      map[string]*Automation{},
		runs:       map[string]*AutomationRun{},
		tokenIndex: map[string]string{},
		takenNames: map[string]bool{},
	}
}

func (f *fakeStore) Create(_ context.Context, a *Automation) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	if f.takenNames[a.UserID+"|"+a.Name] {
		return errNameConflict
	}
	for _, other := range f.autos {
		if other.UserID == a.UserID && other.Name == a.Name {
			return errNameConflict
		}
	}
	cp := *a
	f.autos[a.ID] = &cp
	if a.WebhookTokenHash != nil {
		f.tokenIndex[*a.WebhookTokenHash] = a.ID
	}
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Automation, error) {
	if f.getAutoErr != nil {
		return nil, f.getAutoErr
	}
	a, ok := f.autos[id]
	if !ok || a.UserID != userID {
		return nil, nil
	}
	cp := *a
	return &cp, nil
}

func (f *fakeStore) GetByTokenHash(_ context.Context, hash string) (*Automation, error) {
	id, ok := f.tokenIndex[hash]
	if !ok {
		return nil, nil
	}
	cp := *f.autos[id]
	return &cp, nil
}

func (f *fakeStore) List(_ context.Context, userID string, offset, limit int) ([]Automation, int64, error) {
	var out []Automation
	for i := range f.autos {
		a := f.autos[i]
		if a.UserID == userID {
			out = append(out, *a)
		}
	}
	total := int64(len(out))
	if offset >= len(out) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(out) {
		end = len(out)
	}
	return out[offset:end], total, nil
}

// Save 与真仓储同口径：只写用户可改的列，调度列（next_run_at / run_at）
// 与令牌哈希不在其中——否则用例测不出「Save 不回写调度列」的修复。开关
// （enabled）与触发器（trigger）同样不在（见真仓储 Save 的注释）。
func (f *fakeStore) Save(_ context.Context, a *Automation) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	stored, ok := f.autos[a.ID]
	if !ok {
		return nil
	}
	f.copyUserColumns(stored, a)
	return nil
}

// copyUserColumns 是 Save / SaveWithTrigger 共用的用户可改列拷贝
// （与真仓储同口径：deliver_to_conversation 是用户可改列，next_run_at /
// run_at / conversation_id / enabled / trigger 不在 Save 的写回里）。
func (f *fakeStore) copyUserColumns(stored, a *Automation) {
	stored.Name = a.Name
	stored.Description = a.Description
	stored.AgentID = a.AgentID
	stored.Prompt = a.Prompt
	stored.Actions = a.Actions
	stored.DeliverToConversation = a.DeliverToConversation
	stored.UpdatedAt = a.UpdatedAt
}

// SaveWithTrigger 与真仓储同口径：用户可改列与触发器联动的列（enabled /
// trigger / run_at / next_run_at）一条写齐，tokenHashChanged 时连同令牌
// 哈希——模拟约束的必要性靠真库集成测试，这里保证字段口径一致。
func (f *fakeStore) SaveWithTrigger(_ context.Context, a *Automation, tokenHashChanged bool) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	stored, ok := f.autos[a.ID]
	if !ok {
		return nil
	}
	f.copyUserColumns(stored, a)
	stored.Enabled = a.Enabled
	stored.Trigger = a.Trigger
	stored.RunAt = a.RunAt
	stored.NextRunAt = a.NextRunAt
	if tokenHashChanged {
		f.setTokenHash(stored, a.WebhookTokenHash)
	}
	return nil
}

// SetEnabled 与真仓储同口径：只动 enabled，其余列一概不写。
func (f *fakeStore) SetEnabled(_ context.Context, userID, id string, enabled bool) error {
	a, ok := f.autos[id]
	if !ok || a.UserID != userID {
		return nil
	}
	a.Enabled = enabled
	return nil
}

func (f *fakeStore) DeleteCascade(_ context.Context, userID, id string) (bool, error) {
	a, ok := f.autos[id]
	if !ok || a.UserID != userID {
		return false, nil
	}
	delete(f.autos, id)
	if a.WebhookTokenHash != nil {
		delete(f.tokenIndex, *a.WebhookTokenHash)
	}
	for rid, r := range f.runs {
		if r.AutomationID == id {
			delete(f.runs, rid)
		}
	}
	return true, nil
}

func (f *fakeStore) ExistsName(_ context.Context, userID, name string) (bool, error) {
	if f.takenNames[userID+"|"+name] {
		return true, nil
	}
	for _, a := range f.autos {
		if a.UserID == userID && a.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) UpdateTokenHash(_ context.Context, userID, id string, tokenHash *string) error {
	a, ok := f.autos[id]
	if !ok || a.UserID != userID {
		return nil
	}
	f.setTokenHash(a, tokenHash)
	return nil
}

// setTokenHash 整体替换令牌哈希并维护哈希索引（先清掉旧条目再登记新的）。
func (f *fakeStore) setTokenHash(a *Automation, tokenHash *string) {
	for h, aid := range f.tokenIndex {
		if aid == a.ID {
			delete(f.tokenIndex, h)
		}
	}
	a.WebhookTokenHash = tokenHash
	if tokenHash != nil {
		f.tokenIndex[*tokenHash] = a.ID
	}
}

func (f *fakeStore) UpdateNextRunAt(_ context.Context, id string, next *time.Time) error {
	if a, ok := f.autos[id]; ok {
		a.NextRunAt = next
	}
	return nil
}

func (f *fakeStore) UpdateDeliverTarget(_ context.Context, userID, id string, conversationID *string, deliver bool) error {
	a, ok := f.autos[id]
	if !ok || a.UserID != userID {
		return nil
	}
	a.ConversationID = conversationID
	a.DeliverToConversation = deliver
	return nil
}

func (f *fakeStore) CountWebhookRuns(_ context.Context, automationID string, since time.Time) (int64, error) {
	var n int64
	for _, r := range f.runs {
		if r.AutomationID == automationID && r.TriggerType == RunTriggerWebhook && !r.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CountWebhookRunsByUser(_ context.Context, userID string, since time.Time) (int64, error) {
	var n int64
	for _, r := range f.runs {
		if r.UserID == userID && r.TriggerType == RunTriggerWebhook && !r.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CountManualRunsSince(_ context.Context, automationID string, since time.Time) (int64, error) {
	var n int64
	for _, r := range f.runs {
		if r.AutomationID == automationID && r.TriggerType == RunTriggerManual && !r.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CountByUser(_ context.Context, userID string) (int64, error) {
	var n int64
	for _, a := range f.autos {
		if a.UserID == userID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CreateRun(_ context.Context, r *AutomationRun) error {
	cp := *r
	f.runs[r.ID] = &cp
	return nil
}

// CreateRunIfIdle 与真仓储同口径：该自动化有在途运行时不插入。
func (f *fakeStore) CreateRunIfIdle(_ context.Context, r *AutomationRun) (bool, error) {
	for _, other := range f.runs {
		if other.AutomationID == r.AutomationID &&
			(other.Status == RunStatusQueued || other.Status == RunStatusRunning) {
			return false, nil
		}
	}
	cp := *r
	f.runs[r.ID] = &cp
	return true, nil
}

func (f *fakeStore) DeleteRun(_ context.Context, id string) (bool, error) {
	if _, ok := f.runs[id]; !ok {
		return false, nil
	}
	delete(f.runs, id)
	return true, nil
}

func (f *fakeStore) ListRuns(_ context.Context, userID, automationID string, offset, limit int) ([]AutomationRun, int64, error) {
	var out []AutomationRun
	for _, r := range f.runs {
		if r.AutomationID == automationID && r.UserID == userID {
			out = append(out, *r)
		}
	}
	sortRunsDesc(out)
	total := int64(len(out))
	if offset >= len(out) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(out) {
		end = len(out)
	}
	return out[offset:end], total, nil
}

// sortRunsDesc 按入队时间倒序（与真库 created_at DESC, id DESC 的排序
// 语义一致），假仓储不排序的话列表用例就是碰运气的 map 遍历序。
func sortRunsDesc(runs []AutomationRun) {
	sort.Slice(runs, func(i, j int) bool {
		if !runs[i].CreatedAt.Equal(runs[j].CreatedAt) {
			return runs[i].CreatedAt.After(runs[j].CreatedAt)
		}
		return runs[i].ID > runs[j].ID
	})
}

// 编译期断言：假仓储满足 store 接口。
var _ store = (*fakeStore)(nil)

// ---- 假生产者 ----

type fakePublisher struct {
	queues []string
	bodies [][]byte
	fail   bool
}

func (p *fakePublisher) Publish(_ context.Context, queue string, body []byte) error {
	if p.fail {
		return errors.New("队列不可用")
	}
	p.queues = append(p.queues, queue)
	cp := make([]byte, len(body))
	copy(cp, body)
	p.bodies = append(p.bodies, cp)
	return nil
}

// ---- 假智能体校验器 ----

type fakeAgents struct{ known map[string]bool }

func (f fakeAgents) ValidateAgent(_ context.Context, _ string, agentID string) error {
	if !f.known[agentID] {
		return errors.New("智能体不存在")
	}
	return nil
}

// ---- 构造辅助 ----

func newTestService(st *fakeStore, pub *fakePublisher) *Service {
	svc := NewService(st, testCodec, pub, zerolog.Nop())
	svc.SetAgentValidator(fakeAgents{known: map[string]bool{testAgent: true}})
	svc.setNow(func() time.Time { return testNow })
	return svc
}

func sampleCreate() AutomationCreateRequest {
	return AutomationCreateRequest{
		Name:    "每日简报",
		AgentID: testAgent,
		Prompt:  "写一份今日简报",
		Trigger: TriggerInput{Type: TriggerSchedule, Cron: "0 9 * * *"},
		Actions: []ActionInput{{Type: ActionNotify}},
	}
}

func mustBeCode(t *testing.T, err error, code int) {
	t.Helper()
	if err == nil {
		t.Fatalf("应返回业务错误 %d，实际 nil", code)
	}
	if got := errs.From(err).Code; got != code {
		t.Fatalf("业务码应 %d，实际 %d（%v）", code, got, err)
	}
}

// ---- 创建 ----

func TestServiceCreateSchedule(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})

	dto, err := svc.Create(context.Background(), testUserA, sampleCreate())
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto.ID == "" || !dto.Enabled || dto.WebhookTokenSet || dto.WebhookToken != nil {
		t.Fatalf("默认形状不对: enabled=%v token=%v", dto.Enabled, dto.WebhookToken)
	}
	// next_run_at 与纯函数一致（同一时钟），且只对 schedule 有值
	want, _ := NextRunAfter("0 9 * * *", testNow)
	if dto.NextRunAt == nil || !dto.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at 应为 %v，实际 %v", want, dto.NextRunAt)
	}
	if dto.Trigger.Cron == nil || *dto.Trigger.Cron != "0 9 * * *" || dto.Trigger.Type != TriggerSchedule {
		t.Fatalf("触发器回显不对: %+v", dto.Trigger)
	}
	if len(dto.Actions) != 1 || dto.Actions[0].Type != ActionNotify {
		t.Fatalf("动作回显不对: %+v", dto.Actions)
	}
}

func TestServiceCreateValidation(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	// 名称重复 → 13801
	st.takenNames[testUserA+"|每日简报"] = true
	_, err := svc.Create(ctx, testUserA, sampleCreate())
	mustBeCode(t, err, 13801)
	st.takenNames = map[string]bool{}

	// cron 语法非法 → 13802
	bad := sampleCreate()
	bad.Trigger.Cron = "61 * * * *"
	_, err = svc.Create(ctx, testUserA, bad)
	mustBeCode(t, err, 13802)

	// cron 永不触发（2 月 30 日）→ 13802
	never := sampleCreate()
	never.Trigger.Cron = "0 0 30 2 *"
	_, err = svc.Create(ctx, testUserA, never)
	mustBeCode(t, err, 13802)

	// webhook 触发器带 cron → 13800
	wh := sampleCreate()
	wh.Trigger = TriggerInput{Type: TriggerWebhook, Cron: "0 9 * * *"}
	_, err = svc.Create(ctx, testUserA, wh)
	mustBeCode(t, err, 13800)

	// 未知触发器 / 动作类型 → 13804
	unk := sampleCreate()
	unk.Trigger.Type = "event"
	_, err = svc.Create(ctx, testUserA, unk)
	mustBeCode(t, err, 13804)
	unk2 := sampleCreate()
	unk2.Actions = []ActionInput{{Type: "save_note"}}
	_, err = svc.Create(ctx, testUserA, unk2)
	mustBeCode(t, err, 13804)

	// 智能体不可用 → 13806
	ba := sampleCreate()
	ba.AgentID = badAgent
	_, err = svc.Create(ctx, testUserA, ba)
	mustBeCode(t, err, 13806)

	// prompt 超长 → 13800
	lp := sampleCreate()
	lp.Prompt = strings.Repeat("长", 8001)
	_, err = svc.Create(ctx, testUserA, lp)
	mustBeCode(t, err, 13800)

	// 动作超 5 个 → 13800
	many := sampleCreate()
	many.Actions = make([]ActionInput, 6)
	for i := range many.Actions {
		many.Actions[i] = ActionInput{Type: ActionNotify}
	}
	_, err = svc.Create(ctx, testUserA, many)
	mustBeCode(t, err, 13800)
}

func TestServiceCreateWebhookToken(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	token := mustToken(t, dto.WebhookToken)
	if token == "" || len(token) != 43 || strings.ContainsAny(token, "+/=") {
		t.Fatalf("令牌应为 43 字符 base64url 无填充: %q", token)
	}
	if !dto.WebhookTokenSet || dto.NextRunAt != nil {
		t.Fatalf("webhook 触发器应有令牌标记且无 next_run_at: %+v", dto)
	}
	// 库里只有哈希
	a := st.autos[dto.ID]
	if a.WebhookTokenHash == nil || *a.WebhookTokenHash != HashWebhookToken(token) {
		t.Fatalf("库里应只存令牌哈希: %v", a.WebhookTokenHash)
	}
	// 详情 / 列表走同一条 toAutomationDTO 路径：序列化后不得含明文与哈希
	//（创建响应的 webhook_token 字段允许出现这一次，不在断言范围）
	raw, _ := json.Marshal(dto.AutomationDTO)
	if strings.Contains(string(raw), token) || strings.Contains(string(raw), *a.WebhookTokenHash) {
		t.Fatal("详情 DTO 序列化结果里不得出现令牌明文或哈希")
	}
}

func TestServiceCreateActionsSecret(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	const secret = "unit-test-hook-secret"
	req := sampleCreate()
	req.Actions = []ActionInput{
		{Type: ActionNotify},
		{Type: ActionCreateTodo, TitleTemplate: strPtr("简报：{{output}}")},
		{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/x"), Secret: secret},
	}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	a := st.autos[dto.ID]
	act := a.Actions[2]
	if act.SecretEncrypted == nil || *act.SecretEncrypted == secret {
		t.Fatalf("密钥应加密入库: %v", act.SecretEncrypted)
	}
	// 密文可用 AAD=自动化 ID 解回原文
	plain, err := testCodec.DecryptWithAAD(*act.SecretEncrypted, a.ID)
	if err != nil || plain != secret {
		t.Fatalf("密文应可解回: %v %q", err, plain)
	}
	// 换一条记录的 AAD 解不开（防调换）
	if _, err := testCodec.DecryptWithAAD(*act.SecretEncrypted, "other-id"); err == nil {
		t.Fatal("密文换 AAD 应解不开")
	}
	// DTO 只有掩码
	got := dto.Actions[2]
	if !got.SecretSet || got.SecretMasked == nil || *got.SecretMasked == secret {
		t.Fatalf("DTO 应只带掩码: %+v", got)
	}
	if got.SecretMasked != nil && *got.SecretMasked != "un****et" {
		t.Fatalf("掩码形状不对: %q", *got.SecretMasked)
	}
	// 全量 JSON 里不出现明文与密文
	raw, _ := json.Marshal(dto)
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), *act.SecretEncrypted) {
		t.Fatal("响应 JSON 里不得出现密钥明文或密文")
	}
}

func TestServiceCreateSecretWithoutCodec(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, &fakePublisher{}, zerolog.Nop())
	svc.SetAgentValidator(fakeAgents{known: map[string]bool{testAgent: true}})
	svc.setNow(func() time.Time { return testNow })

	req := sampleCreate()
	req.Actions = []ActionInput{{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/x"), Secret: "s"}}
	_, err := svc.Create(context.Background(), testUserA, req)
	mustBeCode(t, err, 13807)
}

// ---- 更新 ----

func TestServiceUpdateFields(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserA, sampleCreate())
	if err != nil {
		t.Fatal(err)
	}
	newName := "周报"
	newPrompt := "写周报"
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Name:   &newName,
		Prompt: &newPrompt,
	})
	if err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if got.Name != newName || got.Prompt != newPrompt {
		t.Fatalf("更新应生效: %+v", got)
	}
	// 空更新 → 13800
	_, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{})
	mustBeCode(t, err, 13800)
	// 重名 → 13801
	dto2, _ := svc.Create(ctx, testUserA, sampleCreate())
	_, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Name: &dto2.Name})
	mustBeCode(t, err, 13801)
}

// TestServiceUpdatePassesThroughNormalizedTriggerError 仓储把触发器 CHECK
// 约束冲突归一成的 13800（带归一文案的副本）必须原样透传：旧实现只认
// errNameConflict，其余一律 errs.ErrInternal，把归一好的 422 重新包回 500。
// 错误经真仓储的归一路径构造（pgconn 的 CHECK 冲突 → errInvalidAutomation
// 副本），透传的前提是 errors.Is 能判回哨兵。
func TestServiceUpdatePassesThroughNormalizedTriggerError(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserA, sampleCreate())
	if err != nil {
		t.Fatal(err)
	}
	normalized := normalizeTriggerConstraint(&pgconn.PgError{
		Code:           "23514",
		Message:        "new row for relation \"automations\" violates check constraint",
		ConstraintName: "ck_automations_trigger_once_run_at",
	})
	if !errors.Is(normalized, errInvalidAutomation) {
		t.Fatal("归一错误应能被 errors.Is 判回 errInvalidAutomation（透传的前提）")
	}
	st.saveErr = normalized

	// 带 trigger 的更新（SaveWithTrigger 分支）→ 422/13800
	_, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Trigger: &TriggerInput{Type: TriggerWebhook},
	})
	mustBeCode(t, err, 13800)
	if be := errs.From(err); be.HTTP != http.StatusUnprocessableEntity ||
		!strings.Contains(be.UserMsg, "run_at 只能属于 once 触发器") {
		t.Fatalf("应透传归一文案的 422，得到 HTTP %d %q", be.HTTP, be.UserMsg)
	}

	// 不带 trigger 的更新（Save 分支）同样透传
	newPrompt := "透传用例的新提示词"
	_, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Prompt: &newPrompt})
	mustBeCode(t, err, 13800)

	// Create 路径（换个名字避开预查的重名，才能真正走到仓储写入）
	createReq := sampleCreate()
	createReq.Name = "透传创建用例"
	_, err = svc.Create(ctx, testUserA, createReq)
	mustBeCode(t, err, 13800)

	// 非归一错误不受影响，仍按内部错误处理
	st.saveErr = errors.New("数据库炸了")
	_, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Prompt: &newPrompt})
	if errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("非归一错误应按内部错误处理，得到 %d", errs.From(err).Code)
	}
}

func TestServiceUpdateTriggerTransitions(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	// schedule → webhook：生成新令牌（响应返回一次），next_run_at 清空
	dto, _ := svc.Create(ctx, testUserA, sampleCreate())
	upd := sampleCreate()
	upd.Trigger = TriggerInput{Type: TriggerWebhook}
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Trigger: &upd.Trigger})
	if err != nil {
		t.Fatalf("改为 webhook 失败: %v", err)
	}
	firstToken := mustToken(t, got.WebhookToken)
	if got.NextRunAt != nil || !got.WebhookTokenSet {
		t.Fatalf("改为 webhook 应生成令牌并清空 next_run_at: %+v", got)
	}
	if *st.autos[dto.ID].WebhookTokenHash != HashWebhookToken(firstToken) {
		t.Fatal("哈希应与新令牌对应")
	}

	// webhook → webhook：令牌不动，响应无新明文
	got, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Trigger: &TriggerInput{Type: TriggerWebhook}})
	if err != nil {
		t.Fatal(err)
	}
	if got.WebhookToken != nil {
		t.Fatal("webhook→webhook 不应重新生成令牌")
	}

	// webhook → schedule：令牌失效，next_run_at 重算
	got, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{Trigger: &TriggerInput{Type: TriggerSchedule, Cron: "*/10 * * * *"}})
	if err != nil {
		t.Fatal(err)
	}
	if st.autos[dto.ID].WebhookTokenHash != nil || got.WebhookTokenSet {
		t.Fatal("改回 schedule 后令牌应失效")
	}
	want, _ := NextRunAfter("*/10 * * * *", testNow)
	if got.NextRunAt == nil || !got.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at 应重算为 %v，实际 %v", want, got.NextRunAt)
	}
}

func TestServiceUpdateActionsCarryover(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	const secret = "unit-test-carry-secret"
	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	req.Actions = []ActionInput{
		{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/one"), Secret: secret},
		{Type: ActionNotify},
	}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	oldEnc := *st.autos[dto.ID].Actions[0].SecretEncrypted
	oldMasked := *st.autos[dto.ID].Actions[0].SecretMasked

	// 顺序调换（webhook 移到第 2 位）且留空 secret → 按类型继承原密钥；
	// 客户端读不到明文，断言只比较密文与掩码
	title := "记一条 {{output}}"
	url2 := "https://hooks.example.com/two"
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Actions: &[]ActionInput{
			{Type: ActionCreateTodo, TitleTemplate: &title},
			{Type: ActionWebhook, URL: &url2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if *st.autos[dto.ID].Actions[1].SecretEncrypted != oldEnc {
		t.Fatal("调序后留空 secret 应按类型继承原密文")
	}
	if !got.Actions[1].SecretSet || got.Actions[1].SecretMasked == nil || *got.Actions[1].SecretMasked != oldMasked {
		t.Fatalf("继承后应保持已设置与原掩码: %+v", got.Actions[1])
	}

	// webhook 全部换成 notify → 原密钥无可继承对象，随整体替换清除
	got, err = svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Actions: &[]ActionInput{{Type: ActionNotify}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Actions[0].SecretSet || got.Actions[0].SecretMasked != nil {
		t.Fatal("非 webhook 动作不应有密钥字段")
	}
}

// 新 webhook 数量多于原 webhook：只有第一个留空动作继承到，多出的视为没设密钥。
func TestServiceUpdateActionsCarryoverSurplus(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Actions = []ActionInput{
		{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/one"), Secret: "unit-test-carry-secret"},
	}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	oldEnc := *st.autos[dto.ID].Actions[0].SecretEncrypted

	urlA := "https://hooks.example.com/a"
	urlB := "https://hooks.example.com/b"
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Actions: &[]ActionInput{
			{Type: ActionWebhook, URL: &urlA},
			{Type: ActionWebhook, URL: &urlB},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if *st.autos[dto.ID].Actions[0].SecretEncrypted != oldEnc {
		t.Fatal("第一个留空动作应继承原密文")
	}
	if got.Actions[1].SecretSet || got.Actions[1].SecretMasked != nil {
		t.Fatalf("原密钥名额用尽后多余 webhook 应视为没设密钥: %+v", got.Actions[1])
	}
}

// 带 secret 的新动作加密覆盖、不占继承名额：它后面的留空动作仍继承到原密钥。
func TestServiceUpdateActionsCarryoverExplicitSecret(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Actions = []ActionInput{
		{Type: ActionWebhook, URL: strPtr("https://hooks.example.com/one"), Secret: "unit-test-carry-secret"},
	}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	oldEnc := *st.autos[dto.ID].Actions[0].SecretEncrypted

	const newSecret = "unit-test-replace-secret"
	urlA := "https://hooks.example.com/a"
	urlB := "https://hooks.example.com/b"
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Actions: &[]ActionInput{
			{Type: ActionWebhook, URL: &urlA, Secret: newSecret},
			{Type: ActionWebhook, URL: &urlB},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	newEnc := *st.autos[dto.ID].Actions[0].SecretEncrypted
	if newEnc == oldEnc {
		t.Fatal("带新 secret 的动作应重新加密覆盖")
	}
	plain, err := testCodec.DecryptWithAAD(newEnc, dto.ID)
	if err != nil || plain != newSecret {
		t.Fatal("覆盖后的密文应解出新 secret")
	}
	if *st.autos[dto.ID].Actions[1].SecretEncrypted != oldEnc {
		t.Fatal("后面的留空动作应仍继承到原密文（新 secret 不占名额）")
	}
	if !got.Actions[1].SecretSet {
		t.Fatal("继承到的密钥应显示已设置")
	}
}

// 原来没有 webhook 动作：留空 secret 就是没设密钥（无可继承对象）。
func TestServiceUpdateActionsCarryoverNoPrevWebhook(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Actions = []ActionInput{{Type: ActionNotify}}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}

	url := "https://hooks.example.com/new"
	got, err := svc.Update(ctx, testUserA, dto.ID, AutomationUpdateRequest{
		Actions: &[]ActionInput{{Type: ActionWebhook, URL: &url}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Actions[0].SecretSet || got.Actions[0].SecretMasked != nil {
		t.Fatalf("原 actions 无 webhook 时留空 secret 不应有密钥: %+v", got.Actions[0])
	}
}

// ---- 开关 ----

func TestServiceToggleStaleNextRun(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, _ := svc.Create(ctx, testUserA, sampleCreate())
	// 模拟停用期间 next_run_at 过期：拨到一周前
	a := st.autos[dto.ID]
	stale := testNow.Add(-7 * 24 * time.Hour)
	a.NextRunAt = &stale
	a.Enabled = false

	got, err := svc.Toggle(ctx, testUserA, dto.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.NextRunAt == nil || !got.NextRunAt.After(stale) {
		t.Fatalf("重新启用应重算过期的 next_run_at: %+v", got)
	}
	want, _ := NextRunAfter("0 9 * * *", testNow)
	if !got.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at 应为 %v，实际 %v", want, got.NextRunAt)
	}

	// 未过期时不重算
	future := testNow.Add(time.Hour)
	st.autos[dto.ID].NextRunAt = &future
	got, _ = svc.Toggle(ctx, testUserA, dto.ID, false)
	if got.Enabled {
		t.Fatal("应已停用")
	}
	if st.autos[dto.ID].NextRunAt == nil || !st.autos[dto.ID].NextRunAt.Equal(future) {
		t.Fatal("停用不应改动未过期的 next_run_at")
	}
}

// ---- 手动运行 ----

func TestServiceRunNow(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()

	dto, _ := svc.Create(ctx, testUserA, sampleCreate())

	// 停用的自动化也能手动跑（显式动作）
	if _, err := svc.Toggle(ctx, testUserA, dto.ID, false); err != nil {
		t.Fatal(err)
	}
	run, err := svc.RunNow(ctx, testUserA, dto.ID)
	if err != nil {
		t.Fatalf("手动运行失败: %v", err)
	}
	if run.Status != RunStatusQueued || run.TriggerType != RunTriggerManual || run.StartedAt != nil {
		t.Fatalf("运行记录应为 queued/manual: %+v", run)
	}
	if len(pub.queues) != 1 || pub.queues[0] != RunQueue {
		t.Fatalf("应发到 %s: %v", RunQueue, pub.queues)
	}
	var msg RunMessage
	if err := json.Unmarshal(pub.bodies[0], &msg); err != nil {
		t.Fatal(err)
	}
	if msg.RunID != run.ID || msg.AutomationID != dto.ID || msg.UserID != testUserA ||
		msg.TriggerType != RunTriggerManual || msg.Payload != nil {
		t.Fatalf("消息形状不对: %+v", msg)
	}
	if st.runs[run.ID] == nil || st.runs[run.ID].Status != RunStatusQueued {
		t.Fatal("运行记录应已落库（queued）")
	}

	// 在途（queued）时再跑 → 409/13805
	_, err = svc.RunNow(ctx, testUserA, dto.ID)
	mustBeCode(t, err, 13805)
	if errs.From(err).HTTP != 409 {
		t.Fatalf("在途互斥应 409: %d", errs.From(err).HTTP)
	}
}

func TestServiceRunNowPublishFail(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{fail: true}
	svc := newTestService(st, pub)
	ctx := context.Background()

	dto, _ := svc.Create(ctx, testUserA, sampleCreate())
	_, err := svc.RunNow(ctx, testUserA, dto.ID)
	if err == nil {
		t.Fatal("入队失败应报错")
	}
	// 运行记录已回滚，不留孤儿 queued 记录
	if len(st.runs) != 0 {
		t.Fatalf("入队失败应回滚运行记录: %v", st.runs)
	}
}

// ---- 入站触发 ----

func TestServiceTriggerWebhook(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	token := mustToken(t, dto.WebhookToken)

	// 正常触发：payload 透传
	run, err := svc.TriggerWebhook(ctx, token, json.RawMessage(`{"event":"ci-done"}`))
	if err != nil {
		t.Fatalf("入站触发失败: %v", err)
	}
	if run.Status != RunStatusQueued || run.TriggerType != RunTriggerWebhook {
		t.Fatalf("应为 queued/webhook: %+v", run)
	}
	var msg RunMessage
	if err := json.Unmarshal(pub.bodies[0], &msg); err != nil {
		t.Fatal(err)
	}
	if msg.TriggerType != RunTriggerWebhook || string(msg.Payload) != `{"event":"ci-done"}` {
		t.Fatalf("消息应携带透传 payload: %+v", msg)
	}

	// 错误令牌 → 404（与停用、不存在同一处置）
	_, err = svc.TriggerWebhook(ctx, "wrong-token", nil)
	if errs.From(err).Code != errs.CodeNotFound || errs.From(err).HTTP != 404 {
		t.Fatalf("错误令牌应 404: %v", err)
	}
	// 停用 → 404
	if _, err := svc.Toggle(ctx, testUserA, dto.ID, false); err != nil {
		t.Fatal(err)
	}
	_, err = svc.TriggerWebhook(ctx, token, nil)
	if errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("停用的应 404: %v", err)
	}
}

func TestServiceTriggerWebhookRateLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, _ := svc.Create(ctx, testUserA, req)
	token := mustToken(t, dto.WebhookToken)

	// 一小时内已触发 30 次 → 第 31 次 429/13803
	for i := 0; i < webhookHourlyLimit; i++ {
		st.runs[testID(i)] = &AutomationRun{
			ID: testID(i), AutomationID: dto.ID, UserID: testUserA,
			Status: RunStatusSuccess, TriggerType: RunTriggerWebhook,
			CreatedAt: testNow.Add(-time.Minute),
		}
	}
	_, err := svc.TriggerWebhook(ctx, token, nil)
	mustBeCode(t, err, 13803)
	if errs.From(err).HTTP != 429 {
		t.Fatalf("限流应 429: %d", errs.From(err).HTTP)
	}

	// 一小时前的触发不计入窗口
	old := st.runs[testID(0)]
	old.CreatedAt = testNow.Add(-2 * webhookLimitWindow)
	if _, err := svc.TriggerWebhook(ctx, token, nil); err != nil {
		t.Fatalf("窗口外不应限流: %v", err)
	}
}

// testID 造测试用的合法 UUID（格式固定，只用于假仓储的键）。
func testID(i int) string { return fmt.Sprintf("01960000-0000-7000-8000-%012x", i) }

// strPtr 取字符串指针。
func strPtr(s string) *string { return &s }

// mustToken 断言响应里带了新令牌并返回明文。
func mustToken(t *testing.T, tok *string) string {
	t.Helper()
	if tok == nil || *tok == "" {
		t.Fatal("响应应带触发令牌明文")
	}
	return *tok
}

// ---- 轮换 ----

func TestServiceRotateToken(t *testing.T) {
	st := newFakeStore()
	pub := &fakePublisher{}
	svc := newTestService(st, pub)
	ctx := context.Background()

	req := sampleCreate()
	req.Trigger = TriggerInput{Type: TriggerWebhook}
	dto, _ := svc.Create(ctx, testUserA, req)
	oldToken := mustToken(t, dto.WebhookToken)

	rot, err := svc.RotateToken(ctx, testUserA, dto.ID)
	if err != nil {
		t.Fatalf("轮换失败: %v", err)
	}
	if rot.WebhookToken == "" || rot.WebhookToken == oldToken {
		t.Fatalf("应返回新令牌: %q", rot.WebhookToken)
	}
	if *st.autos[dto.ID].WebhookTokenHash != HashWebhookToken(rot.WebhookToken) {
		t.Fatal("哈希应已更新")
	}
	// 旧令牌立即失效
	if _, err := svc.TriggerWebhook(ctx, oldToken, nil); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("旧令牌应失效: %v", err)
	}
	// 新令牌可用
	if _, err := svc.TriggerWebhook(ctx, rot.WebhookToken, nil); err != nil {
		t.Fatalf("新令牌应可用: %v", err)
	}
	// schedule 自动化没有令牌可轮换 → 13800
	sched := sampleCreate()
	sched.Name = "定时简报"
	dto2, err := svc.Create(ctx, testUserA, sched)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.RotateToken(ctx, testUserA, dto2.ID)
	mustBeCode(t, err, 13800)
}

// ---- 删除与列表 ----

func TestServiceDeleteCascade(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, _ := svc.Create(ctx, testUserA, sampleCreate())
	for i := 0; i < 3; i++ {
		_ = st.CreateRun(ctx, &AutomationRun{ID: testID(i + 1), AutomationID: dto.ID, UserID: testUserA, Status: RunStatusQueued, TriggerType: RunTriggerManual, CreatedAt: testNow})
	}
	if err := svc.Delete(ctx, testUserA, dto.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if len(st.autos) != 0 || len(st.runs) != 0 {
		t.Fatalf("自动化与运行记录应级联删除: autos=%d runs=%d", len(st.autos), len(st.runs))
	}
	// 再删一次 → 404
	if err := svc.Delete(ctx, testUserA, dto.ID); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("重复删除应 404: %v", err)
	}
	// 非法 UUID 路径参数 → 404 且不打仓储
	if err := svc.Delete(ctx, testUserA, "not-a-uuid"); errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("非法 UUID 应 404: %v", err)
	}
}

func TestServiceListRunsTruncatesOutput(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, _ := svc.Create(ctx, testUserA, sampleCreate())
	big := strings.Repeat("输出内容", maxOutputBytes/6+100) // 约 70 KiB
	_ = st.CreateRun(ctx, &AutomationRun{
		ID: testID(9), AutomationID: dto.ID, UserID: testUserA,
		Status: RunStatusSuccess, TriggerType: RunTriggerManual,
		Output: &big, CreatedAt: testNow,
	})
	list, total, err := svc.ListRuns(ctx, testUserA, dto.ID, 1, 20)
	if err != nil || total != 1 {
		t.Fatalf("列表失败: %v %d", err, total)
	}
	got := *list[0].Output
	if len(got) > maxOutputBytes {
		t.Fatalf("output 应截到 64 KiB: %d", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatal("截断应保持 UTF-8 合法")
	}
}

func TestServiceListOrdersRuns(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakePublisher{})
	ctx := context.Background()

	dto, _ := svc.Create(ctx, testUserA, sampleCreate())
	// 三条记录，创建时间不同 → 倒序返回
	for i, d := range []time.Duration{3 * time.Hour, time.Hour, 2 * time.Hour} {
		_ = st.CreateRun(ctx, &AutomationRun{ID: testID(i + 1), AutomationID: dto.ID, UserID: testUserA, Status: RunStatusQueued, TriggerType: RunTriggerManual, CreatedAt: testNow.Add(-d)})
	}
	list, total, err := svc.ListRuns(ctx, testUserA, dto.ID, 1, 20)
	if err != nil || total != 3 {
		t.Fatalf("列表失败: %v %d", err, total)
	}
	// 假仓储保序，倒序断言只验最近创建的在前（真库语义在集成测试）
	if list[0].CreatedAt.Before(list[2].CreatedAt) {
		t.Fatalf("应按创建时间倒序: %v", list)
	}
}

func TestMaskSecret(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "******"},
		{"abc", "******"},
		{"1234567", "******"},
		{"12345678", "12****78"},
		{"unit-test-hook-secret", "un****et"},
	}
	for _, tc := range cases {
		if got := MaskSecret(tc.in); got != tc.want {
			t.Errorf("MaskSecret(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}
