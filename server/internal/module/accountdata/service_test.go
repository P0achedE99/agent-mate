package accountdata

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ---- 假实现 ----

// fakeVerifier 是 PasswordVerifier 的假实现：按表校验密码、记录注销标记。
type fakeVerifier struct {
	deleted   bool
	marked    int
	lastAdmin bool
	userGone  bool              // DeletionState 的 exists 取反：用户行已硬删（清理完成）
	failMark  bool              // MarkDeleted 时失败
	passwords map[string]string // userID -> 正确密码
}

func (f *fakeVerifier) VerifyPassword(_ context.Context, userID, password string) (bool, error) {
	if f.deleted {
		return false, nil
	}
	want, ok := f.passwords[userID]
	return ok && want == password, nil
}

func (f *fakeVerifier) MarkDeleted(_ context.Context, _ string) error {
	if f.failMark {
		return errors.New("mark db down")
	}
	f.deleted = true
	f.marked++
	return nil
}

func (f *fakeVerifier) IsDeleted(context.Context, string) (bool, error) { return f.deleted, nil }

// DeletionState：deleted 同 IsDeleted；exists 可显式置假模拟
// 「用户行已硬删（清理完成）」，默认真。
func (f *fakeVerifier) DeletionState(_ context.Context, _ string) (bool, bool, error) {
	return f.deleted, !f.userGone, nil
}

func (f *fakeVerifier) IsLastActiveAdmin(context.Context, string) (bool, error) {
	return f.lastAdmin, nil
}

// fakeExporter / failExporter 覆盖导出器的成功与失败路径。
type fakeExporter struct{ payload any }

func (f fakeExporter) ExportUserData(context.Context, string) (any, error) { return f.payload, nil }

type failExporter struct{}

func (failExporter) ExportUserData(context.Context, string) (any, error) {
	return nil, errors.New("boom")
}

// fakePurger 记录调用次序；failAt 非空时该模块前 failTimes 次失败；
// lateWrites>0 时第一遍执行后模拟一条迟到写入（第二遍清掉）。
type fakePurger struct {
	name       string
	calls      *[]string
	failAt     string
	failTimes  int
	lateWrites int
	residue    int
	passCount  int
}

func (f *fakePurger) PurgeUserData(_ context.Context, _ string) error {
	if f.name == f.failAt && f.failTimes > 0 {
		f.failTimes--
		return errors.New("db down")
	}
	f.passCount++
	*f.calls = append(*f.calls, f.name)
	if f.lateWrites > 0 && f.passCount == 1 {
		f.residue += f.lateWrites // 第一遍之后迟到的写入
		return nil
	}
	f.residue = 0 // 第二遍清掉迟到写入
	return nil
}

// fakeMQ 记录发布出去的消息。
type fakeMQ struct{ published [][]byte }

func (f *fakeMQ) Publish(_ context.Context, _ string, body []byte) error {
	f.published = append(f.published, body)
	return nil
}

// countingCanceller / countingStopper / countingRevoker 记录「停在工作」
// 与吊销分享被调用的次数。
type countingCanceller struct{ calls *int }

func (c countingCanceller) CancelRunningForUser(context.Context, string) (int, error) {
	*c.calls++
	return 1, nil
}

type countingStopper struct {
	calls   *int
	cleared *int // ClearStopMarkers 被调用的次数
}

func (c countingStopper) StopUserGenerations(context.Context, string) error {
	*c.calls++
	return nil
}

func (c countingStopper) ClearStopMarkers(context.Context, string) error {
	if c.cleared != nil {
		*c.cleared++
	}
	return nil
}

type countingRevoker struct{ calls *int }

func (c countingRevoker) RevokeAllForUser(context.Context, string) error {
	*c.calls++
	return nil
}

// errLimiter 是永远报错的限流器（模拟 Redis 故障）。
type errLimiter struct{}

func (errLimiter) Attempt(context.Context, string, int) (bool, error) {
	return false, errors.New("redis down")
}

// fakeCleaner 是 ConversationCleaner 的空实现。
type fakeCleaner struct{}

func (fakeCleaner) ClearAllConversations(context.Context, string) (int64, error) {
	return 0, nil
}

// memRepo 是 purgeRepo 的内存实现（单测不连数据库）。
type memRepo struct {
	rows map[string]*accountPurge
}

func (r *memRepo) Enqueue(_ context.Context, userID string, now time.Time) error {
	if r.rows == nil {
		r.rows = map[string]*accountPurge{}
	}
	if row, ok := r.rows[userID]; ok {
		row.State = purgeStateQueued
		row.UpdatedAt = now
		return nil
	}
	r.rows[userID] = &accountPurge{UserID: userID, State: purgeStateQueued, UpdatedAt: now}
	return nil
}

func (r *memRepo) Get(_ context.Context, userID string) (*accountPurge, error) {
	return r.rows[userID], nil
}

func (r *memRepo) MarkRunning(_ context.Context, userID string, now time.Time) error {
	r.rows[userID].State = purgeStateRunning
	r.rows[userID].Attempts++
	r.rows[userID].UpdatedAt = now
	if r.rows[userID].RunStartedAt == nil {
		t := now
		r.rows[userID].RunStartedAt = &t
	}
	return nil
}

func (r *memRepo) MarkSettling(_ context.Context, userID string, now time.Time) error {
	r.rows[userID].State = purgeStateSettling
	r.rows[userID].UpdatedAt = now
	return nil
}

func (r *memRepo) MarkDone(_ context.Context, userID string, now time.Time) error {
	r.rows[userID].State = purgeStateDone
	r.rows[userID].LastError = nil
	r.rows[userID].UpdatedAt = now
	return nil
}

func (r *memRepo) MarkFailed(_ context.Context, userID, msg string, now time.Time) error {
	r.rows[userID].State = purgeStateFailed
	text := msg
	if len(text) > lastErrorMaxLen {
		text = text[:lastErrorMaxLen]
	}
	r.rows[userID].LastError = &text
	r.rows[userID].UpdatedAt = now
	return nil
}

func (r *memRepo) DeleteRow(_ context.Context, userID string) error {
	delete(r.rows, userID)
	return nil
}

func (r *memRepo) ListStaleQueued(_ context.Context, olderThan time.Time, limit int) ([]string, error) {
	var out []string
	for id, row := range r.rows {
		if row.State != purgeStateQueued && row.State != purgeStateFailed {
			continue
		}
		if row.Attempts >= maxPurgeAttempts {
			continue
		}
		if row.UpdatedAt.Before(olderThan) {
			out = append(out, id)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// newTestService 组装被测服务（不限流）。
func newTestService(repo purgeRepo, v PasswordVerifier, mq MQPublisher) *Service {
	return NewService(repo, v, nil, mq, zerolog.Nop())
}

const uid = "01962000-0000-7000-8000-00000000abcd"

// errsFrom 断言辅助：把任意错误归一为 *errs.Error（与 resp 同一入口语义）。
func errsFrom(err error) *errs.Error { return errs.From(err) }

// ---- 导出 ----

// TestExportPasswordWrong 密码错误统一返回 400/15200「密码不正确」。
func TestExportPasswordWrong(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	s := newTestService(&memRepo{}, v, nil)
	_, err := s.Export(context.Background(), uid, "wrong-password")
	be := errsFrom(err)
	if be == nil || be.HTTP != 400 || be.UserMsg != "密码不正确" {
		t.Fatalf("应返回 400 密码不正确，got %v", err)
	}
}

// TestExportRateLimited 限速超限返回 429。
func TestExportRateLimited(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	lim := newMemoryLimiter()
	s := NewService(&memRepo{}, v, lim, nil, zerolog.Nop())
	for i := 0; i < exportLimit; i++ {
		if _, err := s.Export(context.Background(), uid, "right-password"); errsFrom(err) == errTooFrequent {
			t.Fatalf("第 %d 次不应被限流: %v", i+1, err)
		}
	}
	if _, err := s.Export(context.Background(), uid, "right-password"); errsFrom(err) != errTooFrequent {
		t.Fatalf("超过额度应返回 429，got %v", err)
	}
}

// TestRateLimiterFallbackStillLimits（P1-A）：Redis 故障时限速不能失效——
// 降级限流器是 Service 级单例，桶跨请求累积，超过限额同样 429。
func TestRateLimiterFallbackStillLimits(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	s := NewService(&memRepo{}, v, errLimiter{}, nil, zerolog.Nop())
	s.SetExports([]NamedExporter{{Key: "ok", Impl: fakeExporter{}}})
	for i := 0; i < exportLimit; i++ {
		if _, err := s.Export(context.Background(), uid, "right-password"); err != nil {
			t.Fatalf("降级期间前 %d 次应放行: %v", i+1, err)
		}
	}
	if _, err := s.Export(context.Background(), uid, "right-password"); errsFrom(err) != errTooFrequent {
		t.Fatalf("降级限流器超限应返回 429，got %v", err)
	}
}

// TestExportDeletedRejected 已注销账号不再放行任何高危操作。
func TestExportDeletedRejected(t *testing.T) {
	v := &fakeVerifier{deleted: true, passwords: map[string]string{uid: "right-password"}}
	s := newTestService(&memRepo{}, v, nil)
	_, err := s.Export(context.Background(), uid, "right-password")
	if errsFrom(err) != errAccountGone {
		t.Fatalf("已注销应返回 403/15201，got %v", err)
	}
}

// TestExportSectionsAndNoSecrets 导出的分节结构与敏感字段断言：
// 密码哈希、刷新令牌、API Key、入站令牌、鉴权头密文绝不出现在导出 JSON 里。
func TestExportSectionsAndNoSecrets(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	s := newTestService(&memRepo{}, v, nil)
	authExp := NamedExporter{Key: "account", Title: "账号资料", Impl: fakeExporter{payload: map[string]any{
		"profile": map[string]any{"id": uid},
		"devices": []map[string]any{{"id": "d1", "device_name": "web"}},
	}}}
	// 模拟一个含掩码等安全字段的普通分节（掩码可以出现在导出里）
	masked := NamedExporter{Key: "masked", Impl: fakeExporter{payload: map[string]any{
		"api_key_masked": "sk-****abcd",
	}}}
	s.SetExports([]NamedExporter{authExp, masked})
	doc, err := s.Export(context.Background(), uid, "right-password")
	if err != nil {
		t.Fatalf("导出不应失败: %v", err)
	}
	raw, _ := json.Marshal(doc)
	text := string(raw)
	for _, banned := range []string{"password_hash", "$argon2", "refresh_jti_hash", "api_key_encrypted", "webhook_token_hash", "auth_header_encrypted", "token_hash"} {
		if strings.Contains(text, banned) {
			t.Fatalf("导出 JSON 不应包含 %s", banned)
		}
	}
	if len(doc.Sections) != 2 || doc.Sections[0].Key != "account" || doc.Format != exportFormat {
		t.Fatalf("分节结构不对: %+v", doc.Sections)
	}
	if doc.Sections[1].Key != "masked" {
		t.Fatalf("分节应保持装配顺序: %+v", doc.Sections)
	}
}

// TestExportModuleFailureFailsWhole 一个模块失败则整体失败，不静默缺一块。
func TestExportModuleFailureFailsWhole(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	s := newTestService(&memRepo{}, v, nil)
	s.SetExports([]NamedExporter{
		{Key: "ok", Title: "正常", Impl: fakeExporter{}},
		{Key: "bad", Title: "失败", Impl: failExporter{}},
	})
	_, err := s.Export(context.Background(), uid, "right-password")
	if errsFrom(err) == nil || errsFrom(err).Code != errExportFailed.Code {
		t.Fatalf("模块失败应整体失败（15202），got %v", err)
	}
}

// ---- 注销 ----

// TestDeleteAccountFlow 注销：密码错被拒；密码对则停在工作、登记、标记、投递。
// 登记在标记之前（顺序 + 补偿保证不留死角）；标记成功后进度行存在。
func TestDeleteAccountFlow(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	repo := &memRepo{}
	mq := &fakeMQ{}
	s := newTestService(repo, v, mq)
	if err := s.DeleteAccount(context.Background(), uid, "wrong"); errsFrom(err) != errPasswordWrong {
		t.Fatalf("密码错应 400/15200，got %v", err)
	}
	if v.marked != 0 {
		t.Fatal("密码错不应标记注销")
	}
	if err := s.DeleteAccount(context.Background(), uid, "right-password"); err != nil {
		t.Fatalf("注销不应失败: %v", err)
	}
	if v.marked != 1 {
		t.Fatal("注销应标记已注销")
	}
	if repo.rows[uid] == nil {
		t.Fatal("注销后进度行应存在")
	}
	if len(mq.published) != 1 {
		t.Fatalf("应投递一条清理消息，got %d", len(mq.published))
	}
	var msg purgeMessage
	if err := json.Unmarshal(mq.published[0], &msg); err != nil || msg.UserID != uid {
		t.Fatalf("消息形状不对: %v %s", err, mq.published[0])
	}
}

// cancelOnMarkVerifier 在 MarkDeleted 时取消请求 ctx 并返回错误——模拟
// 客户端断开导致请求超时的真实场景（P0-1c：补偿必须脱离已取消的 ctx）。
type cancelOnMarkVerifier struct {
	fakeVerifier
	cancel context.CancelFunc
}

func (f *cancelOnMarkVerifier) MarkDeleted(context.Context, string) error {
	f.cancel()
	return errors.New("ctx cancelled during mark")
}

// ctxAwareRepo 的 DeleteRow 记录拿到的 ctx 是否已被取消。
type ctxAwareRepo struct {
	memRepo
	deleteCtxErrs []error
}

func (r *ctxAwareRepo) DeleteRow(ctx context.Context, userID string) error {
	r.deleteCtxErrs = append(r.deleteCtxErrs, ctx.Err())
	delete(r.rows, userID)
	return nil
}

// TestDeleteAccountMarkFailureCompensates（P2-C / P0-1c）：标记注销失败时
// 补偿删行，且补偿用的 ctx 已脱离请求取消（客户端断开也能删干净），
// 不留下指向未注销账号的进度行。
func TestDeleteAccountMarkFailureCompensates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v := &cancelOnMarkVerifier{fakeVerifier{passwords: map[string]string{uid: "right-password"}}, cancel}
	repo := &ctxAwareRepo{memRepo: memRepo{}}
	s := newTestService(repo, v, &fakeMQ{})
	if err := s.DeleteAccount(ctx, uid, "right-password"); err == nil {
		t.Fatal("标记失败应返回错误")
	}
	if _, ok := repo.rows[uid]; ok {
		t.Fatal("标记失败应补偿删除进度行（用户可原样重试）")
	}
	for i, err := range repo.deleteCtxErrs {
		if err != nil {
			t.Fatalf("补偿删行第 %d 次拿到的 ctx 已被取消：%v（应脱离请求取消）", i+1, err)
		}
	}
}

// TestLastAdminCannotDelete（P2-L）：最后一个启用中的管理员注销被拒（422）。
func TestLastAdminCannotDelete(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}, lastAdmin: true}
	s := newTestService(&memRepo{}, v, &fakeMQ{})
	err := s.DeleteAccount(context.Background(), uid, "right-password")
	be := errs.From(err)
	if be.Code != errLastAdmin.Code || be.HTTP != 422 {
		t.Fatalf("最后一个管理员注销应 422/15205，got %v", err)
	}
	if v.marked != 0 {
		t.Fatal("被拒绝的注销不应标记已注销")
	}
}

// TestStopInflightWorkOnHighRiskOps（P1-B.1）：注销与清空都先停在工作
// （任务 / 生图 / 生视频 / 生成），清空还会吊销分享链接。
func TestStopInflightWorkOnHighRiskOps(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	s := newTestService(&memRepo{}, v, &fakeMQ{})
	stopped := 0
	cleared := 0
	s.SetTaskCanceller(countingCanceller{calls: &stopped})
	s.SetImageJobCanceller(countingCanceller{calls: &stopped})
	s.SetVideoJobCanceller(countingCanceller{calls: &stopped})
	s.SetGenerationStopper(countingStopper{calls: &stopped, cleared: &cleared})
	if err := s.DeleteAccount(context.Background(), uid, "right-password"); err != nil {
		t.Fatalf("注销不应失败: %v", err)
	}
	if stopped != 4 {
		t.Fatalf("注销应停四类在途工作，got %d", stopped)
	}
	if cleared != 0 {
		t.Fatalf("注销成功不应撤销停止标记，got %d", cleared)
	}

	// 清空对话：停任务 / 生图 / 生视频 + 吊销分享（生成本身由 clear 停）
	s2 := newTestService(&memRepo{}, v, nil)
	v.deleted = false
	calls := 0
	cleared2 := 0
	s2.SetConversationCleaner(fakeCleaner{})
	s2.SetTaskCanceller(countingCanceller{calls: &calls})
	s2.SetImageJobCanceller(countingCanceller{calls: &calls})
	s2.SetVideoJobCanceller(countingCanceller{calls: &calls})
	s2.SetShareRevoker(countingRevoker{calls: &calls})
	s2.SetGenerationStopper(countingStopper{calls: &calls, cleared: &cleared2})
	if _, err := s2.ClearConversations(context.Background(), uid, "right-password"); err != nil {
		t.Fatalf("清空不应失败: %v", err)
	}
	if calls != 5 { // 任务/生图/生视频/生成本体(StopUserGenerations)/吊销分享
		t.Fatalf("清空应停四类在途工作并吊销分享，got %d", calls)
	}
	if cleared2 != 0 {
		t.Fatalf("清空成功不应撤销停止标记，got %d", cleared2)
	}
}

// markButErrorVerifier 模拟「事务其实已提交，但调用方收到错误」：
// MarkDeleted 先置注销态再返回错误（P2-4 的补偿复核用）。
type markButErrorVerifier struct {
	fakeVerifier
}

func (f *markButErrorVerifier) MarkDeleted(_ context.Context, _ string) error {
	f.deleted = true
	f.marked++
	return errors.New("ctx cancelled after commit")
}

// TestDeleteAccountKeepsRowWhenCommitSucceeded（P2-4）：标记事务已提交但
// 调用方收到错误时，进度行必须保留（交给兜底扫描完成清理），停止标记撤销。
func TestDeleteAccountKeepsRowWhenCommitSucceeded(t *testing.T) {
	repo := &memRepo{rows: map[string]*accountPurge{}}
	mq := &fakeMQ{}
	inner := fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	v := &markButErrorVerifier{fakeVerifier: inner}
	s := newTestService(repo, v, mq)
	cleared := 0
	s.SetGenerationStopper(countingStopper{calls: &cleared, cleared: &cleared})
	// 事务已提交：进度行保留、调用方拿到 nil（错误只进日志），
	// 停止标记已撤销（账号状态以服务端为准）
	if err := s.DeleteAccount(context.Background(), uid, "right-password"); err != nil {
		t.Fatalf("事务已提交的注销不应再报错: %v", err)
	}
	// 进度行保留（注销已生效），停止标记已撤销
	if row := repo.rows[uid]; row == nil || row.State != purgeStateQueued {
		t.Fatalf("已提交的注销应保留进度行，got %+v", row)
	}
	if cleared != 1 {
		t.Fatalf("失败路径应撤销停止标记，got %d", cleared)
	}
	// 兜底扫描重投后消费者能继续完成清理（DeletionState=已注销）
	v.failMark = false
	calls := &[]string{}
	s.SetPurgers([]NamedPurger{{Name: "ok", Impl: &fakePurger{name: "ok", calls: calls}}})
	repo.rows[uid].UpdatedAt = time.Now().Add(-3 * time.Minute)
	body, _ := json.Marshal(purgeMessage{UserID: uid})
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("保留的清理任务应能继续: %v", err)
	}
	if len(*calls) == 0 {
		t.Fatal("第一遍清理应已执行")
	}
}

// TestPurgeConsumerGuards（P0-1a / P2-D / P1-B.2）：
//   - 未注销账号的清理消息被安全忽略并删掉残留进度行（进度行存在也不豁免复核）；
//   - 首次尝试前等收尾窗口（新入队 2 分钟内 ACK 不清理，等兜底重投）；
//   - 第一遍清理后进入 settling，未到 11 分钟不跑第二遍；到点后终局复查
//     清掉迟到写入，完成删进度行。
func TestPurgeConsumerGuards(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	repo := &memRepo{}
	s := newTestService(repo, v, &fakeMQ{})
	calls := &[]string{}
	late := &fakePurger{name: "chat", calls: calls, lateWrites: 1}
	s.SetPurgers([]NamedPurger{
		{Name: "chat", Impl: late},
		{Name: "auth", Impl: &fakePurger{name: "auth", calls: calls}},
	})

	// 未注销但残留进度行（登记成功、标记失败的补偿残留）：忽略且删行
	repo.rows = map[string]*accountPurge{}
	repo.rows[uid] = &accountPurge{UserID: uid, State: purgeStateQueued, UpdatedAt: time.Now().Add(-time.Hour)}
	body, _ := json.Marshal(purgeMessage{UserID: uid})
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("未注销的清理消息应被忽略: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatal("未注销不应执行任何清理")
	}
	if _, ok := repo.rows[uid]; ok {
		t.Fatal("未注销账号的残留进度行应被删除")
	}

	// 正常注销入队（行是新鲜的）：收尾窗口内 ACK，不清理
	if err := s.DeleteAccount(context.Background(), uid, "right-password"); err != nil {
		t.Fatalf("注销不应失败: %v", err)
	}
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("收尾窗口内的消息应安全 ACK: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatal("收尾窗口内不应开始清理")
	}

	// 收尾窗口已过：第一遍清理 → settling（不再背靠背跑第二遍）
	repo.rows[uid].UpdatedAt = time.Now().Add(-3 * time.Minute)
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("第一遍清理不应失败: %v", err)
	}
	if repo.rows[uid].State != purgeStateSettling {
		t.Fatalf("第一遍后应进入 settling，got %s", repo.rows[uid].State)
	}
	if len(*calls) != 2 { // chat×1 + auth×1
		t.Fatalf("settling 之前只应跑一遍，got %v", *calls)
	}

	// settling 未到点（首次清理开始仅 2 分钟）：ACK，不跑第二遍
	start := time.Now().Add(-2 * time.Minute)
	repo.rows[uid].RunStartedAt = &start
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("settling 未到点应安全 ACK: %v", err)
	}
	if len(*calls) != 2 {
		t.Fatalf("11 分钟内不应跑终局复查，got %v", *calls)
	}

	// 到点（首次清理开始 12 分钟）：终局复查清掉迟到写入 → done + 删行
	start = time.Now().Add(-12 * time.Minute)
	repo.rows[uid].RunStartedAt = &start
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("终局复查不应失败: %v", err)
	}
	if len(*calls) != 4 { // chat×2 + auth×2
		t.Fatalf("到点应跑终局复查，got %v", *calls)
	}
	if late.residue != 0 {
		t.Fatalf("终局复查应清掉迟到的写入，残留 %d", late.residue)
	}
	if _, ok := repo.rows[uid]; ok {
		t.Fatal("清理完成后进度行应被删除")
	}
}

// TestPurgeDeliveryRetryAndIdempotent Worker 清理：某模块失败 → 记 failed
// （last_error 含模块名与根因摘要）→ 重试成功 → 完成后删进度行；重复投递幂等。
func TestPurgeDeliveryRetryAndIdempotent(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	repo := &memRepo{}
	mq := &fakeMQ{}
	s := newTestService(repo, v, mq)
	_ = s.DeleteAccount(context.Background(), uid, "right-password")

	calls := &[]string{}
	s.SetPurgers([]NamedPurger{
		{Name: "chat", Impl: &fakePurger{name: "chat", calls: calls}},
		{Name: "todo", Impl: &fakePurger{name: "todo", calls: calls, failAt: "todo", failTimes: 1}},
		{Name: "auth", Impl: &fakePurger{name: "auth", calls: calls}},
	})

	body, _ := json.Marshal(purgeMessage{UserID: uid})
	// 首次消费前越过收尾窗口
	repo.rows[uid].UpdatedAt = time.Now().Add(-3 * time.Minute)
	// 第一次消费：todo 失败 → 返回错误（队列按既有口径延迟重试），
	// 进度记 failed 与 last_error（含失败模块名）
	if err := s.HandlePurgeDelivery(context.Background(), body); err == nil {
		t.Fatal("模块失败时消费应返回错误（走队列重试）")
	}
	row := repo.rows[uid]
	if row.State != purgeStateFailed || row.LastError == nil {
		t.Fatalf("失败应记 failed 与 last_error，got %+v", row)
	}
	if !strings.Contains(*row.LastError, "todo") {
		t.Fatalf("last_error 应包含失败模块名: %q", *row.LastError)
	}
	// 重试（failed 不受收尾窗口约束）：第一遍成功 → settling
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("重试应继续: %v", err)
	}
	if repo.rows[uid].State != purgeStateSettling {
		t.Fatalf("第一遍成功后应进入 settling，got %s", repo.rows[uid].State)
	}
	// 到点后终局复查 → done + 删行
	start := time.Now().Add(-12 * time.Minute)
	repo.rows[uid].RunStartedAt = &start
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("终局复查不应失败: %v", err)
	}
	if _, ok := repo.rows[uid]; ok {
		t.Fatal("清理完成后进度行应被删除")
	}
	// 重复投递（进度行已删、用户行已硬删 → DeletionState exists=false）：幂等成功
	v.userGone = true
	callsBefore := len(*calls)
	if err := s.HandlePurgeDelivery(context.Background(), body); err != nil {
		t.Fatalf("done 后重复投递应幂等成功: %v", err)
	}
	if len(*calls) != callsBefore {
		t.Fatal("用户行已硬删后重复投递不应执行任何清理")
	}
}

// TestPurgeSweepRequeuesStale 兜底扫描重投久未推进的 queued / failed 行；
// 达到尝试上限的不再重投。
func TestPurgeSweepRequeuesStale(t *testing.T) {
	v := &fakeVerifier{passwords: map[string]string{uid: "right-password"}}
	repo := &memRepo{}
	mq := &fakeMQ{}
	s := newTestService(repo, v, mq)
	_ = repo.Enqueue(context.Background(), uid, time.Now().Add(-time.Hour))
	stuck := "01962000-0000-7000-8000-00000000ffff"
	_ = repo.Enqueue(context.Background(), stuck, time.Now().Add(-time.Hour))
	repo.rows[stuck].State = purgeStateFailed
	repo.rows[stuck].Attempts = maxPurgeAttempts

	if err := s.RunPurgeSweep(context.Background()); err != nil {
		t.Fatalf("扫描不应失败: %v", err)
	}
	if len(mq.published) != 1 {
		t.Fatalf("应只重投未达上限的一条，got %d", len(mq.published))
	}
	var msg purgeMessage
	_ = json.Unmarshal(mq.published[0], &msg)
	if msg.UserID != uid {
		t.Fatalf("重投的应是未达上限的任务: %s", msg.UserID)
	}
}

// TestSanitizeLastError（P3-14）：last_error 写入前对疑似凭据片段做保守清洗。
func TestSanitizeLastError(t *testing.T) {
	in := `dial failed: password=sup3rsecret1 and token: a1b2c3d4e5f6a7b8c9d0e1f2;` +
		` Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig; host=db.internal`
	out := sanitizeLastError(in)
	if strings.Contains(out, "sup3rsecret1") ||
		strings.Contains(out, "a1b2c3d4e5f6a7b8c9d0e1f2") ||
		strings.Contains(out, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("疑似凭据应被脱敏: %s", out)
	}
	if !strings.Contains(out, "host=db.internal") {
		t.Fatalf("非敏感信息应保留: %s", out)
	}
}
