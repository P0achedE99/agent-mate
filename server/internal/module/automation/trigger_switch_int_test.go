package automation

// trigger_switch_int_test.go：触发器切换（迁移 000054 的 CHECK 约束）在
// 真实 PostgreSQL 上的往返——trigger 与 run_at / next_run_at / 令牌哈希
// 必须在同一条 UPDATE 里落库，四个切换方向（once↔webhook、once↔schedule
// 中的 once 相关两向与 webhook→once、schedule→once）以及 Toggle、对话
// 创建路径都不撞 ck_automations_trigger_once_run_at /
// ck_automations_run_at_only_once。内存假仓储不执行数据库约束，测不出
// 「分两步写」的 500；这里补齐。环境变量与 setupIntDB 相同
// （AGENTMATE_TEST_PG_DSN，一次性容器，不要占用开发库的 5433）。

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// newIntService 用真库仓储构造业务服务，并固定时钟（now 可推进，run_at
// 断言才能精确比较）。智能体校验器不注入（跳过归属校验，agent_id 只需
// 合法 UUID 以通过 uuid 列）。
func newIntService(t *testing.T, db *gorm.DB, base time.Time) (*Service, *time.Time) {
	t.Helper()
	pub := &fakePublisher{}
	svc := NewService(NewRepo(db), testCodec, pub, zerolog.Nop())
	now := base
	svc.setNow(func() time.Time { return now })
	return svc, &now
}

// intCreateReq 造创建请求：agent_id 用现造的合法 UUID（uuid 列），动作
// 固定 notify（不涉及外部服务）。
func intCreateReq(trigger TriggerInput) AutomationCreateRequest {
	return AutomationCreateRequest{
		Name:    "切换-" + idgen.NewID(),
		AgentID: idgen.NewID(),
		Prompt:  "集成测试提示词",
		Trigger: trigger,
		Actions: []ActionInput{{Type: ActionNotify}},
	}
}

// cleanupUser 清掉测试用户的数据（automations 无跨模块外键，运行记录由
// DeleteCascade 或按 user_id 直删兜底）。
func cleanupUser(db *gorm.DB, userID string) func() {
	return func() {
		_ = db.Exec(`DELETE FROM automation_runs WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM automations WHERE user_id = ?`, userID).Error
	}
}

// TestRealUpdateTriggerSwitchOnceFourDirections 四个涉及 once 的切换方向
// 各自：Update 成功（不撞 000054 的 CHECK 约束）、回读 trigger / run_at /
// next_run_at 正确。
func TestRealUpdateTriggerSwitchOnceFourDirections(t *testing.T) {
	db := setupIntDB(t)
	base := time.Now().UTC().Truncate(time.Second)
	svc, nowp := newIntService(t, db, base)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(cleanupUser(db, userID))

	runAt := base.Add(2 * time.Hour)

	t.Run("once到webhook", func(t *testing.T) {
		dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerOnce, RunAt: &runAt}))
		if err != nil {
			t.Fatalf("创建 once 失败: %v", err)
		}
		got, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
			Trigger: &TriggerInput{Type: TriggerWebhook},
		})
		if err != nil {
			t.Fatalf("once→webhook 应成功（旧实现撞 CHECK 约束 500）: %v", err)
		}
		if got.Trigger.Type != TriggerWebhook || got.Trigger.RunAt != nil || got.NextRunAt != nil {
			t.Fatalf("回读 trigger/next_run_at 不对: %+v", got.Trigger)
		}
		if got.WebhookToken == nil || !got.WebhookTokenSet {
			t.Fatalf("切换为 webhook 应返回新令牌: %+v", got.WebhookToken)
		}
		reloaded, err := svc.Get(ctx, userID, dto.ID)
		if err != nil {
			t.Fatalf("回读失败: %v", err)
		}
		if reloaded.Trigger.Type != TriggerWebhook || reloaded.Trigger.RunAt != nil || reloaded.NextRunAt != nil {
			t.Fatalf("库里 trigger/next_run_at 不对: %+v", reloaded.Trigger)
		}
		if !reloaded.WebhookTokenSet {
			t.Fatal("库里应有令牌哈希")
		}
	})

	t.Run("once到schedule", func(t *testing.T) {
		dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerOnce, RunAt: &runAt}))
		if err != nil {
			t.Fatalf("创建 once 失败: %v", err)
		}
		cron := "0 9 * * 1-5"
		got, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
			Trigger: &TriggerInput{Type: TriggerSchedule, Cron: cron},
		})
		if err != nil {
			t.Fatalf("once→schedule 应成功: %v", err)
		}
		want, _ := NextRunAfter(cron, *nowp)
		if got.Trigger.Type != TriggerSchedule || got.Trigger.RunAt != nil {
			t.Fatalf("回读 trigger 不对: %+v", got.Trigger)
		}
		if got.NextRunAt == nil || !got.NextRunAt.Equal(want) {
			t.Fatalf("next_run_at 应按 cron 重算为 %v，得到 %v", want, got.NextRunAt)
		}
		reloaded, err := svc.Get(ctx, userID, dto.ID)
		if err != nil {
			t.Fatalf("回读失败: %v", err)
		}
		if reloaded.Trigger.RunAt != nil || reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(want) {
			t.Fatalf("库里 run_at 应清空、next_run_at 应为 %v: %v / %v", want, reloaded.Trigger.RunAt, reloaded.NextRunAt)
		}
	})

	t.Run("schedule到once", func(t *testing.T) {
		dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerSchedule, Cron: "0 9 * * *"}))
		if err != nil {
			t.Fatalf("创建 schedule 失败: %v", err)
		}
		got, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
			Trigger: &TriggerInput{Type: TriggerOnce, RunAt: &runAt},
		})
		if err != nil {
			t.Fatalf("schedule→once 应成功（旧实现撞 CHECK 约束 500）: %v", err)
		}
		if got.Trigger.Type != TriggerOnce || got.Trigger.RunAt == nil || !got.Trigger.RunAt.Equal(runAt) {
			t.Fatalf("回读 trigger 不对: %+v", got.Trigger)
		}
		if got.NextRunAt == nil || !got.NextRunAt.Equal(runAt) {
			t.Fatalf("next_run_at 应等于 run_at %v，得到 %v", runAt, got.NextRunAt)
		}
		reloaded, err := svc.Get(ctx, userID, dto.ID)
		if err != nil {
			t.Fatalf("回读失败: %v", err)
		}
		if reloaded.Trigger.Type != TriggerOnce || reloaded.Trigger.RunAt == nil || !reloaded.Trigger.RunAt.Equal(runAt) {
			t.Fatalf("库里 trigger/run_at 不对: %+v", reloaded.Trigger)
		}
		if reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(runAt) {
			t.Fatalf("库里 next_run_at 应为 %v: %v", runAt, reloaded.NextRunAt)
		}
	})

	t.Run("webhook到once", func(t *testing.T) {
		dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerWebhook}))
		if err != nil {
			t.Fatalf("创建 webhook 失败: %v", err)
		}
		oldToken := mustToken(t, dto.WebhookToken)
		got, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
			Trigger: &TriggerInput{Type: TriggerOnce, RunAt: &runAt},
		})
		if err != nil {
			t.Fatalf("webhook→once 应成功（旧实现撞 CHECK 约束 500）: %v", err)
		}
		if got.Trigger.Type != TriggerOnce || got.Trigger.RunAt == nil || !got.Trigger.RunAt.Equal(runAt) {
			t.Fatalf("回读 trigger 不对: %+v", got.Trigger)
		}
		if got.NextRunAt == nil || !got.NextRunAt.Equal(runAt) {
			t.Fatalf("next_run_at 应等于 run_at %v，得到 %v", runAt, got.NextRunAt)
		}
		// webhook→once 不换令牌：哈希保留（复用 GetByTokenHash 断言库里哈希未变）
		byToken, err := NewRepo(db).GetByTokenHash(ctx, HashWebhookToken(oldToken))
		if err != nil || byToken == nil || byToken.ID != dto.ID {
			t.Fatalf("原令牌哈希应保留在库: %v %v", byToken, err)
		}
		if byToken.RunAt == nil || !byToken.RunAt.Equal(runAt) ||
			byToken.NextRunAt == nil || !byToken.NextRunAt.Equal(runAt) {
			t.Fatalf("库里 run_at/next_run_at 应都为 %v: %v / %v", runAt, byToken.RunAt, byToken.NextRunAt)
		}
	})
}

// TestRealUpdateTriggerSwitchWebhookSchedule 补两个不涉及 once 的方向
// （原实现已可用，修复后不得回退）：schedule→webhook 与 webhook→schedule
// 在同一条 UPDATE 里联动令牌哈希与调度列。
func TestRealUpdateTriggerSwitchWebhookSchedule(t *testing.T) {
	db := setupIntDB(t)
	base := time.Now().UTC().Truncate(time.Second)
	svc, nowp := newIntService(t, db, base)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(cleanupUser(db, userID))

	dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerSchedule, Cron: "30 8 * * *"}))
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	// schedule→webhook：生成令牌、清调度列
	got, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
		Trigger: &TriggerInput{Type: TriggerWebhook},
	})
	if err != nil {
		t.Fatalf("schedule→webhook 失败: %v", err)
	}
	token := mustToken(t, got.WebhookToken)
	reloaded, _ := svc.Get(ctx, userID, dto.ID)
	if reloaded.NextRunAt != nil || !reloaded.WebhookTokenSet {
		t.Fatalf("应为 webhook 且无调度列: %+v", reloaded)
	}
	// webhook→schedule：令牌哈希清除、next_run_at 重算
	cron := "*/15 * * * *"
	got, err = svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
		Trigger: &TriggerInput{Type: TriggerSchedule, Cron: cron},
	})
	if err != nil {
		t.Fatalf("webhook→schedule 失败: %v", err)
	}
	if got.WebhookTokenSet {
		t.Fatal("改回 schedule 后令牌应失效")
	}
	want, _ := NextRunAfter(cron, *nowp)
	reloaded, _ = svc.Get(ctx, userID, dto.ID)
	if reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(want) {
		t.Fatalf("next_run_at 应为 %v，得到 %v", want, reloaded.NextRunAt)
	}
	if reloaded.WebhookTokenSet {
		t.Fatal("改回 schedule 后库里不应再有令牌哈希")
	}
	byToken, err := NewRepo(db).GetByTokenHash(ctx, HashWebhookToken(token))
	if err != nil || byToken != nil {
		t.Fatalf("哈希应已从库里清除: %v %v", byToken, err)
	}
}

// TestRealToggleOnceRoundTrip Toggle 路径在真库上的往返：once 自动化
// 停用/启用不撞约束、run_at 与 next_run_at 语义正确（未过点保持 run_at；
// 过点后重新启用不复活时刻）。
func TestRealToggleOnceRoundTrip(t *testing.T) {
	db := setupIntDB(t)
	base := time.Now().UTC().Truncate(time.Second)
	svc, nowp := newIntService(t, db, base)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(cleanupUser(db, userID))

	runAt := base.Add(time.Hour)
	dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerOnce, RunAt: &runAt}))
	if err != nil {
		t.Fatalf("创建 once 失败: %v", err)
	}

	// 停用：enabled 翻转，run_at / next_run_at 保持
	if _, err := svc.Toggle(ctx, userID, dto.ID, false); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	got, err := svc.Get(ctx, userID, dto.ID)
	if err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if got.Enabled || got.Trigger.RunAt == nil || !got.Trigger.RunAt.Equal(runAt) ||
		got.NextRunAt == nil || !got.NextRunAt.Equal(runAt) {
		t.Fatalf("停用后状态不对: enabled=%v run_at=%v next=%v", got.Enabled, got.Trigger.RunAt, got.NextRunAt)
	}

	// 未过点重新启用：next_run_at 保持 run_at
	if _, err := svc.Toggle(ctx, userID, dto.ID, true); err != nil {
		t.Fatalf("启用失败: %v", err)
	}
	got, _ = svc.Get(ctx, userID, dto.ID)
	if !got.Enabled || got.NextRunAt == nil || !got.NextRunAt.Equal(runAt) {
		t.Fatalf("启用后应保持 run_at 作为 next_run_at: %+v", got)
	}

	// 时间拨过 run_at 后停用再启用：不复活过去的时刻（next_run_at 保持空）
	*nowp = base.Add(2 * time.Hour)
	if _, err := svc.Toggle(ctx, userID, dto.ID, false); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	if _, err := svc.Toggle(ctx, userID, dto.ID, true); err != nil {
		t.Fatalf("过点后启用失败: %v", err)
	}
	got, _ = svc.Get(ctx, userID, dto.ID)
	if !got.Enabled || got.NextRunAt != nil {
		t.Fatalf("过点后启用应 enabled=true 且 next_run_at 为空: %+v", got)
	}
	if got.Trigger.RunAt == nil || !got.Trigger.RunAt.Equal(runAt) {
		t.Fatalf("run_at 应保留（唯一一次的记账）: %+v", got.Trigger)
	}
}

// TestRealToggleScheduleRecomputeOnEnable Toggle 对 schedule 的既有口径在
// 真库上不回退：重新启用且 next_run_at 已过期时按当前时间重算（列级推进）。
func TestRealToggleScheduleRecomputeOnEnable(t *testing.T) {
	db := setupIntDB(t)
	base := time.Now().UTC().Truncate(time.Second)
	svc, nowp := newIntService(t, db, base)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(cleanupUser(db, userID))

	cron := "0 9 * * *"
	dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerSchedule, Cron: cron}))
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if _, err := svc.Toggle(ctx, userID, dto.ID, false); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	// 模拟停用期间错过原定时刻：把 next_run_at 拨到过去
	stale := base.Add(-24 * time.Hour)
	if err := NewRepo(db).UpdateNextRunAt(ctx, dto.ID, &stale); err != nil {
		t.Fatalf("拨动 next_run_at 失败: %v", err)
	}
	// 时间拨到一天后重新启用：重算到未来的下一次触发
	*nowp = base.Add(24 * time.Hour)
	if _, err := svc.Toggle(ctx, userID, dto.ID, true); err != nil {
		t.Fatalf("启用失败: %v", err)
	}
	want, _ := NextRunAfter(cron, *nowp)
	reloaded, err := svc.Get(ctx, userID, dto.ID)
	if err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if !reloaded.Enabled || reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(want) {
		t.Fatalf("启用应重算 next_run_at 为 %v: %+v", want, reloaded)
	}
}

// TestRealChatCreateOnceRoundTrip 对话创建路径（CreateFromConversation）在
// 真库上的往返：once 触发器带 run_at、next_run_at 对齐，「结果回到对话」
// 的落点经 UpdateDeliverTarget 落库且不破坏约束。
func TestRealChatCreateOnceRoundTrip(t *testing.T) {
	db := setupIntDB(t)
	base := time.Now().UTC().Truncate(time.Second)
	svc, _ := newIntService(t, db, base)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(cleanupUser(db, userID))

	runAt := base.Add(2 * time.Hour)
	convID := "01970000-0000-7000-8000-00000000c001"
	dto, err := svc.CreateFromConversation(ctx, userID, ChatCreateInput{
		Name:           "对话取快递",
		Prompt:         "提醒用户去取快递",
		RunAt:          &runAt,
		AgentID:        idgen.NewID(),
		ConversationID: convID,
	})
	if err != nil {
		t.Fatalf("对话创建失败: %v", err)
	}
	if dto.Trigger.Type != TriggerOnce || dto.Trigger.RunAt == nil || !dto.Trigger.RunAt.Equal(runAt) {
		t.Fatalf("触发器应为 once 且带 run_at: %+v", dto.Trigger)
	}
	if dto.NextRunAt == nil || !dto.NextRunAt.Equal(runAt) {
		t.Fatalf("next_run_at 应等于 run_at: %v", dto.NextRunAt)
	}
	if !dto.DeliverToConversation || dto.ConversationID == nil || *dto.ConversationID != convID {
		t.Fatalf("结果落点应回发起会话: %+v", dto)
	}
	// 库里逐列核对（DTO 来自回读，直接再查一次仓储口径的行）
	repo := NewRepo(db)
	row, err := repo.GetByID(ctx, userID, dto.ID)
	if err != nil || row == nil {
		t.Fatalf("查询失败: %v", err)
	}
	if row.Trigger.Type != TriggerOnce || row.RunAt == nil || !row.RunAt.Equal(runAt) ||
		row.NextRunAt == nil || !row.NextRunAt.Equal(runAt) {
		t.Fatalf("库里 trigger/run_at/next_run_at 不对: %+v run_at=%v next=%v", row.Trigger, row.RunAt, row.NextRunAt)
	}
	if !row.DeliverToConversation || row.ConversationID == nil || *row.ConversationID != convID {
		t.Fatalf("库里落点不对: %+v", row)
	}

	// 对话创建的 once 再经 PATCH 改成 schedule：切换路径同样不撞约束
	got, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
		Trigger: &TriggerInput{Type: TriggerSchedule, Cron: "0 10 * * *"},
	})
	if err != nil {
		t.Fatalf("对话创建的 once→schedule 应成功: %v", err)
	}
	if got.Trigger.Type != TriggerSchedule || got.Trigger.RunAt != nil {
		t.Fatalf("切换后触发器不对: %+v", got.Trigger)
	}
}

// saveHookStore 在 Save 委托给真仓储之前回调钩子：复刻「读到之后、写入
// 之前」另一请求改行的竞态窗口（真并发没法在测试里稳定卡进这个间隙）。
type saveHookStore struct {
	store
	hook func()
}

func (s *saveHookStore) Save(ctx context.Context, a *Automation) error {
	if s.hook != nil {
		s.hook()
	}
	return s.store.Save(ctx, a)
}

// TestRealPatchWithoutTriggerKeepsConcurrentSwitchAndToggle 不带 trigger 的
// PATCH 不再写回 enabled / trigger：mustGet 与 Save 之间另一请求把触发器
// 切走（SaveWithTrigger）或停用（SetEnabled）时，旧实现把读到的旧值整列
// 写回——触发器旧值与行上刚更新的 run_at 组成违反 000054 CHECK 约束的行
// （500，归一后也是无谓的 422），开关旧值把停用静默回退。新实现不写这两
// 列，竞态从根上消失。
func TestRealPatchWithoutTriggerKeepsConcurrentSwitchAndToggle(t *testing.T) {
	db := setupIntDB(t)
	base := time.Now().UTC().Truncate(time.Second)
	ctx := context.Background()
	userID := idgen.NewID()
	t.Cleanup(cleanupUser(db, userID))
	runAt := base.Add(2 * time.Hour)
	newPrompt := "竞态窗口里的无关修改"

	t.Run("并发切换触发器不回退不500", func(t *testing.T) {
		repo := NewRepo(db)
		other := NewService(repo, testCodec, &fakePublisher{}, zerolog.Nop())
		var hook func()
		svc := NewService(&saveHookStore{store: repo, hook: func() { hook() }},
			testCodec, &fakePublisher{}, zerolog.Nop())
		now := base
		svc.setNow(func() time.Time { return now })

		dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerOnce, RunAt: &runAt}))
		if err != nil {
			t.Fatalf("创建 once 失败: %v", err)
		}
		hook = func() {
			// 读写间隙里另一请求把触发器切成 webhook（run_at 清空）
			if _, err := other.Update(ctx, userID, dto.ID, AutomationUpdateRequest{
				Trigger: &TriggerInput{Type: TriggerWebhook},
			}); err != nil {
				t.Errorf("并发切换触发器失败: %v", err)
			}
		}
		if _, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{Prompt: &newPrompt}); err != nil {
			t.Fatalf("不带 trigger 的 PATCH 在并发切换后应成功（旧实现写回旧 trigger 撞 CHECK 约束）: %v", err)
		}
		// 返回的 DTO 来自 PATCH 自己的读取，触发器以库里最新值为准
		reloaded, err := svc.Get(ctx, userID, dto.ID)
		if err != nil {
			t.Fatalf("回读失败: %v", err)
		}
		if reloaded.Trigger.Type != TriggerWebhook || reloaded.Trigger.RunAt != nil {
			t.Fatalf("库里触发器应保持 webhook 且 run_at 为空: %+v", reloaded.Trigger)
		}
		if reloaded.Prompt != newPrompt {
			t.Fatalf("PATCH 本身的修改应生效: %q", reloaded.Prompt)
		}
	})

	t.Run("并发停用不回退", func(t *testing.T) {
		repo := NewRepo(db)
		var hook func()
		svc := NewService(&saveHookStore{store: repo, hook: func() { hook() }},
			testCodec, &fakePublisher{}, zerolog.Nop())
		now := base
		svc.setNow(func() time.Time { return now })

		dto, err := svc.Create(ctx, userID, intCreateReq(TriggerInput{Type: TriggerSchedule, Cron: "0 9 * * *"}))
		if err != nil {
			t.Fatalf("创建失败: %v", err)
		}
		hook = func() {
			// 读写间隙里另一请求停用（列级更新）
			if err := repo.SetEnabled(ctx, userID, dto.ID, false); err != nil {
				t.Errorf("并发停用失败: %v", err)
			}
		}
		if _, err := svc.Update(ctx, userID, dto.ID, AutomationUpdateRequest{Prompt: &newPrompt}); err != nil {
			t.Fatalf("不带 trigger 的 PATCH 在并发停用后应成功: %v", err)
		}
		reloaded, err := svc.Get(ctx, userID, dto.ID)
		if err != nil {
			t.Fatalf("回读失败: %v", err)
		}
		if reloaded.Enabled {
			t.Fatal("PATCH 不应把并发的停用回退成启用")
		}
		if reloaded.Prompt != newPrompt {
			t.Fatalf("PATCH 本身的修改应生效: %q", reloaded.Prompt)
		}
	})
}
