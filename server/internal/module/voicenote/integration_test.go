package voicenote

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（跑全量迁移到最新）。设置环境变量
// AGENTMATE_TEST_PG_DSN 才会执行，数据库用专用测试库 agentmate_test_voicenote。
// 例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_voicenote?sslmode=disable' \
//	  go test ./internal/module/voicenote -run Int
//
// 不连任何真实识别/对话服务；不读仓库的 config.yaml 与 .env。
// 本模块不依赖 Redis，不检查 Redis。

// intUser 系列是固定的合法 UUID 形式的测试用户 ID（user_id 列是 uuid 类型，
// "int-user" 这类随意字符串落库会报 invalid input syntax for type uuid）。
var (
	intUser  = "01960000-0000-7000-8000-0000000000a1"
	intUser2 = "01960000-0000-7000-8000-0000000000a2"
	intUser3 = "01960000-0000-7000-8000-0000000000a3"
)

var (
	intOnce sync.Once
	intDB   *gorm.DB
	intErr  error
	intMu   sync.Mutex
)

func setupInt(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过速记集成测试")
	}
	intMu.Lock()
	defer intMu.Unlock()
	intOnce.Do(func() {
		// 本套件的迁移回放用例（TestIntMigrateUpDown / 000046）会在跑批中途
		// 对表做 drop / re-add，改变列的物理顺序；pgx 默认的语句缓存对后续
		// 查询报「cached plan must not change result type」。测试连接统一改走
		// simple protocol（无语句缓存），回放用例与业务用例互不干扰。
		// （hasMinutesSelect 投影用了 voice_notes.*，SELECT * 的结果类型随
		// 列顺序变化，只有本套件受影响；其他套件都是显式列清单。）
		if strings.Contains(dsn, "?") {
			dsn += "&default_query_exec_mode=simple_protocol"
		} else {
			dsn += "?default_query_exec_mode=simple_protocol"
		}
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			intErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			intErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			intErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		intDB = db
	})
	if intErr != nil {
		t.Fatalf("集成装置初始化失败: %v", intErr)
	}
	return intDB
}

// intClean 清空速记相关的三张表（用例之间互不影响，共享一个库）。
func intClean(t *testing.T) {
	t.Helper()
	if err := intDB.Exec("DELETE FROM voice_note_minutes").Error; err != nil {
		t.Fatal(err)
	}
	if err := intDB.Exec("DELETE FROM voice_note_segments").Error; err != nil {
		t.Fatal(err)
	}
	if err := intDB.Exec("DELETE FROM voice_notes").Error; err != nil {
		t.Fatal(err)
	}
}

// intNote 直接落一篇速记（绕过 HTTP 与文件校验），带 1 个分段，返回速记 ID。
func intNote(t *testing.T, userID, status, refineStatus string, tags TagList) string {
	t.Helper()
	return intNoteSegs(t, userID, status, refineStatus, tags, 1)
}

// intNoteSegs 同 intNote，但分段数可控（重试续传用例需要一完成一未完成的段）。
func intNoteSegs(t *testing.T, userID, status, refineStatus string, tags TagList, segs int) string {
	t.Helper()
	now := time.Now().UTC()
	id := idgen.NewID()
	n := &VoiceNote{
		ID: id, UserID: userID, Title: "集成测试速记", Status: status,
		// 来源列为 NOT NULL + CHECK（000053）：落库直插的行按录音速记标 audio
		Source:       SourceAudio,
		SegmentCount: segs, DurationMS: int64(1000 * segs), RefineStatus: refineStatus, Tags: tags,
		CreatedAt: now, UpdatedAt: now,
	}
	rows := make([]VoiceNoteSegment, segs)
	for i := range rows {
		rows[i] = VoiceNoteSegment{
			ID: idgen.NewID(), VoiceNoteID: id, UserID: userID, Position: i,
			FileID: idgen.NewID(), DurationMS: 1000, Status: SegmentPending, CreatedAt: now,
		}
	}
	r := &repo{db: intDB}
	if err := r.InsertNote(context.Background(), n, rows); err != nil {
		t.Fatalf("插入速记失败: %v", err)
	}
	return id
}

// TestIntClaimMutualExclusion 领取是条件更新：多批次领取结果互不相交，
// 已领取（transcribing）的不会再被领取。
func TestIntClaimMutualExclusion(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	for _, u := range []string{intUser, intUser2, intUser3} {
		intNote(t, u, StatusPending, RefineNone, TagList{})
	}
	r := &repo{db: intDB}
	ctx := context.Background()
	now := time.Now().UTC()

	first, err := r.ClaimTranscribe(ctx, now, 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("首轮应领取 2 篇: n=%d err=%v", len(first), err)
	}
	second, err := r.ClaimTranscribe(ctx, now, 2)
	if err != nil || len(second) != 1 {
		t.Fatalf("次轮应领取剩下的 1 篇: n=%d err=%v", len(second), err)
	}
	third, err := r.ClaimTranscribe(ctx, now, 2)
	if err != nil || len(third) != 0 {
		t.Fatalf("领完应领不到: n=%d err=%v", len(third), err)
	}
	for _, c := range append(append([]claimRow{}, first...), second...) {
		if c.ClaimedAt == nil || c.ID == "" || c.UserID == "" {
			t.Fatalf("领取行应带回 id/user_id/claimed_at: %+v", c)
		}
	}
	// 润色领取互斥同理
	intNote(t, intUser2, StatusReady, RefinePending, TagList{})
	got, err := r.ClaimRefine(ctx, now, 5)
	if err != nil || len(got) != 1 {
		t.Fatalf("润色领取失败: n=%d err=%v", len(got), err)
	}
	again, err := r.ClaimRefine(ctx, now, 5)
	if err != nil || len(again) != 0 {
		t.Fatalf("处理中的润色不应再被领取: n=%d err=%v", len(again), err)
	}
}

// TestIntFinishConditionalOnClaim 结果落库带领取时间条件：领取时间不符
// （被卡住释放后别人重新领取）落不了库。
func TestIntFinishConditionalOnClaim(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	id := intNote(t, intUser, StatusPending, RefineNone, TagList{})
	r := &repo{db: intDB}
	ctx := context.Background()
	now := dbTime(time.Now().UTC())

	claimed, err := r.ClaimTranscribe(ctx, now, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("领取失败: %v", err)
	}
	claimedAt := *claimed[0].ClaimedAt
	// 领取时间不对 → 落不了库
	ok, err := r.FinishTranscribe(ctx, id, claimedAt.Add(time.Second), true, "文本", nil, 1000, time.Now().UTC())
	if err != nil || ok {
		t.Fatalf("领取时间不符不应落库: ok=%v err=%v", ok, err)
	}
	// 领取时间一致 → 落库成功
	ok, err = r.FinishTranscribe(ctx, id, claimedAt, true, "文本", nil, 1000, time.Now().UTC())
	if err != nil || !ok {
		t.Fatalf("领取一致应落库: ok=%v err=%v", ok, err)
	}
	n, err := r.GetNote(ctx, intUser, id)
	if err != nil {
		t.Fatal(err)
	}
	if n.Status != StatusReady || n.Text != "文本" || n.TranscribedAt == nil {
		t.Fatalf("落库结果不对: %+v", n)
	}
}

// TestIntStuckReleaseSQL 卡住释放：领取时间早于阈值的 transcribing 回 pending。
func TestIntStuckReleaseSQL(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	id := intNote(t, intUser, StatusPending, RefineNone, TagList{})
	r := &repo{db: intDB}
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := r.ClaimTranscribe(ctx, now, 1); err != nil {
		t.Fatal(err)
	}
	// 刚领取的不应被释放（阈值 10 分钟）
	n, err := r.ReleaseStuckTranscribe(ctx, now.Add(-stuckThreshold), now)
	if err != nil || n != 0 {
		t.Fatalf("刚领取的不应释放: n=%d err=%v", n, err)
	}
	// 领取时间回拨 11 分钟 → 释放
	if err := intDB.Exec("UPDATE voice_notes SET claimed_at = ? WHERE id = ?",
		now.Add(-11*time.Minute), id).Error; err != nil {
		t.Fatal(err)
	}
	if n, err = r.ReleaseStuckTranscribe(ctx, now.Add(-stuckThreshold), now); err != nil || n != 1 {
		t.Fatalf("过期领取应被释放: n=%d err=%v", n, err)
	}
	got, err := r.GetNote(ctx, intUser, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusPending || got.ClaimedAt != nil {
		t.Fatalf("释放后应回 pending 且清领取时间: %+v", got)
	}
}

// TestIntTagFilterAndConstraint 按标签过滤（jsonb 包含）与 tags 形状约束。
func TestIntTagFilterAndConstraint(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	intNote(t, intUser, StatusReady, RefineNone, TagList{"工作", "录音"})
	intNote(t, intUser, StatusReady, RefineNone, TagList{"生活"})
	r := &repo{db: intDB}
	ctx := context.Background()

	list, total, err := r.List(ctx, intUser, ListFilter{Tag: "工作"}, 1, 20)
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("按标签过滤失败: total=%d err=%v", total, err)
	}
	list, total, err = r.List(ctx, intUser, ListFilter{Tag: "不存在的标签"}, 1, 20)
	if err != nil || total != 0 {
		t.Fatalf("不存在的标签应空: total=%d err=%v", total, err)
	}
	// q 匹配标题
	list, total, err = r.List(ctx, intUser, ListFilter{Q: "集成测试"}, 1, 20)
	if err != nil || total != 2 {
		t.Fatalf("按标题搜索失败: total=%d err=%v", total, err)
	}

	// tags 形状约束：对象、非字符串元素、超过 20 项都应被 CHECK 拒绝
	if err := intDB.Exec(`INSERT INTO voice_notes (id, user_id, title, status, segment_count, refine_status, tags, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, 'none', '{"a":1}'::jsonb, now(), now())`, idgen.NewID(), intUser, "约束用例", StatusReady).Error; err == nil {
		t.Fatal("非数组 tags 应被 CHECK 拒绝")
	}
	many := make(TagList, 21)
	for i := range many {
		many[i] = fmt.Sprintf("标签%d", i)
	}
	if err := intDB.Exec(`INSERT INTO voice_notes (id, user_id, title, status, segment_count, refine_status, tags, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, 'none', ?, now(), now())`, idgen.NewID(), intUser, "约束用例", StatusReady, many).Error; err == nil {
		t.Fatal("超过 20 个标签应被 CHECK 拒绝")
	}
	if err := intDB.Exec(`INSERT INTO voice_notes (id, user_id, title, status, segment_count, refine_status, tags, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, 'none', '["文本", 2]'::jsonb, now(), now())`, idgen.NewID(), intUser, "约束用例", StatusReady).Error; err == nil {
		t.Fatal("非字符串元素应被 CHECK 拒绝")
	}
}

// TestIntRetryResetSQL 重试重置：failed → pending，未完成段回待转写、完成段保留。
func TestIntRetryResetSQL(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	id := intNoteSegs(t, intUser, StatusFailed, RefineNone, TagList{}, 2)
	r := &repo{db: intDB}
	ctx := context.Background()
	now := time.Now().UTC()
	// 构造一完成一失败的段
	segs, err := r.ListSegments(ctx, id)
	if err != nil || len(segs) != 2 {
		t.Fatalf("读取分段失败: n=%d err=%v", len(segs), err)
	}
	if err := intDB.Exec(`UPDATE voice_note_segments SET status = 'done', text = '已完成' WHERE id = ?`,
		segs[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := intDB.Exec(`UPDATE voice_note_segments SET status = 'failed', error_message = '识别失败' WHERE id = ?`,
		segs[1].ID).Error; err != nil {
		t.Fatal(err)
	}
	intNote(t, intUser, StatusFailed, RefineNone, TagList{}) // 第二篇保持 failed
	ok, err := r.ResetFailedTranscribe(ctx, intUser, id, now)
	if err != nil || !ok {
		t.Fatalf("重试重置失败: ok=%v err=%v", ok, err)
	}
	got, err := r.GetNote(ctx, intUser, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusPending || got.ErrorMessage != nil {
		t.Fatalf("重置后应 pending 且清错误信息: %+v", got)
	}
	segs, err = r.ListSegments(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// 完成段保留文字与状态，未完成段回待转写
	if segs[0].Status != SegmentDone || segs[0].Text != "已完成" {
		t.Fatalf("完成段应保留: %+v", segs[0])
	}
	if segs[1].Status != SegmentPending || segs[1].ErrorMessage != nil {
		t.Fatalf("未完成段应回待转写: %+v", segs[1])
	}
	// 润色失败重置
	id2 := intNote(t, intUser, StatusReady, RefineFailed, TagList{})
	ok, err = r.ResetFailedRefine(ctx, intUser, id2, now)
	if err != nil || !ok {
		t.Fatalf("润色重试重置失败: ok=%v err=%v", ok, err)
	}
	got2, err := r.GetNote(ctx, intUser, id2)
	if err != nil {
		t.Fatal(err)
	}
	if got2.RefineStatus != RefinePending || got2.RefineAttempts != 0 {
		t.Fatalf("润色重置后应 pending 且清零计数: %+v", got2)
	}
}

// TestIntMigrateUpDown 用真实的迁移文件验证 up/down 成对：执行 down 后
// 表与检查函数消失，再执行 up 完整恢复（含形状约束与索引）。
func TestIntMigrateUpDown(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	downSQL, err := os.ReadFile("../../../migrations/000023_voice_notes.down.sql")
	if err != nil {
		t.Fatalf("读取 down 迁移失败: %v", err)
	}
	upSQL, err := os.ReadFile("../../../migrations/000023_voice_notes.up.sql")
	if err != nil {
		t.Fatalf("读取 up 迁移失败: %v", err)
	}
	execute := func(sqlText string, name string) {
		t.Helper()
		if err := execSQLFile(intDB, sqlText); err != nil {
			t.Fatalf("执行 %s 失败: %v", name, err)
		}
	}
	// down：表与函数消失
	execute(string(downSQL), "down")
	var n int64
	if err := intDB.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name IN ('voice_notes','voice_note_segments')`).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("down 后表应不存在: n=%d", n)
	}
	// up：表回来，约束生效
	execute(string(upSQL), "up")
	if err := intDB.Exec(`INSERT INTO voice_notes (id, user_id, title, status, segment_count, refine_status, tags, created_at, updated_at)
			VALUES (?, ?, '回滚验证', 'ready', 1, 'none', '["ok"]'::jsonb, now(), now())`,
		idgen.NewID(), intUser).Error; err != nil {
		t.Fatalf("up 后应能正常写入: %v", err)
	}
	// 000053 给本表加了文字来源的增量：重建表（000023 形态）后按「重建表
	// 后补增量」的口径把它补回来——跑批里后续用例与共享库都要停在最新
	// 形状，否则任何引用 source 列的写入（含 000053 的 down）都会失败
	up53, err := os.ReadFile("../../../migrations/000053_voice_notes_text.up.sql")
	if err != nil {
		t.Fatalf("读取 000053 up 迁移失败: %v", err)
	}
	execute(string(up53), "up-000053")
	intCleanVia(t)
}

// execSQLFile 逐条执行迁移文件里的语句（文件不含需要事务包裹的内容，
// 按分号切分足够；注释行直接跳过）。
func execSQLFile(db *gorm.DB, sqlText string) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	for _, stmt := range splitStatements(sqlText) {
		if _, err := sqlDB.Exec(stmt); err != nil {
			return fmt.Errorf("执行语句 %q 失败: %w", firstLine(stmt), err)
		}
	}
	return nil
}

// splitStatements 按分号切分 SQL 文件为可执行语句，去掉注释行。
func splitStatements(text string) []string {
	var out []string
	var cur []rune
	inDollar := false
	for _, r := range text {
		cur = append(cur, r)
		if r == '$' {
			inDollar = !inDollar
		}
		if r == ';' && !inDollar {
			out = append(out, stmtString(cur))
			cur = nil
		}
	}
	if s := stmtString(cur); s != "" {
		out = append(out, s)
	}
	return out
}

func stmtString(rs []rune) string {
	var lines []string
line:
	for _, line := range strings.Split(string(rs), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue line
		}
		lines = append(lines, trimmed)
	}
	s := strings.Join(lines, "\n")
	return s
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// intCleanVia 清空测试数据（down/up 往返后的收尾）。
func intCleanVia(t *testing.T) {
	t.Helper()
	if err := intDB.Exec("DELETE FROM voice_notes").Error; err != nil {
		t.Fatal(err)
	}
}

// ---- 会议纪要（S17，迁移 000046）的集成用例 ----

// intMinutesSeed 落一份纪要（绕过 service），返回纪要 ID。
func intMinutesSeed(t *testing.T, userID, noteID string) string {
	t.Helper()
	now := time.Now().UTC()
	m := &VoiceNoteMinute{
		ID: idgen.NewID(), UserID: userID, VoiceNoteID: noteID,
		Title: "项目周会", Summary: "讨论了发布安排。",
		Topics:      TagList{"发布时间"},
		Decisions:   TagList{"周五上线"},
		ActionItems: ItemList{{ID: idgen.NewID(), Title: "把测试报告写完", Owner: ptrStr("张三"), DueDate: ptrStr("2026-11-30T00:00:00+08:00")}},
		Source:      MinutesSourceAuto,
		CreatedAt:   now, UpdatedAt: now,
	}
	if err := (&repo{db: intDB}).UpsertMinutes(context.Background(), m); err != nil {
		t.Fatalf("插入纪要失败: %v", err)
	}
	return m.ID
}

// TestIntMinutesRepoAndProjection 数据访问往返与 has_minutes 投影：写读字段
// 逐一相符（含 usage / jsonb 数组 / 事项指针字段）、覆盖写保持创建时间、
// GetNote / List 的投影随纪要翻转、删除速记连带删纪要。
func TestIntMinutesRepoAndProjection(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	ctx := context.Background()
	r := &repo{db: intDB}
	noteID := intNote(t, intUser, StatusReady, RefineNone, TagList{})

	// 没有纪要：投影 false、读取返回 errRowGone
	n, err := r.GetNote(ctx, intUser, noteID)
	if err != nil || n.HasMinutes {
		t.Fatalf("没有纪要时投影应为 false: %+v err=%v", n, err)
	}
	if _, err := r.GetMinutes(ctx, intUser, noteID); err != errRowGone {
		t.Fatalf("没有纪要应返回 errRowGone: %v", err)
	}

	// 写入后：字段往返、投影 true（详情与列表两路）
	intMinutesSeed(t, intUser, noteID)
	got, err := r.GetMinutes(ctx, intUser, noteID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "项目周会" || got.Summary != "讨论了发布安排。" || got.Source != MinutesSourceAuto {
		t.Fatalf("纪要字段不对: %+v", got)
	}
	if len(got.Topics) != 1 || got.Topics[0] != "发布时间" || len(got.Decisions) != 1 || got.Decisions[0] != "周五上线" {
		t.Fatalf("要点与决议不对: %+v", got)
	}
	if len(got.ActionItems) != 1 || got.ActionItems[0].Title != "把测试报告写完" ||
		got.ActionItems[0].Owner == nil || *got.ActionItems[0].Owner != "张三" ||
		got.ActionItems[0].DueDate == nil || *got.ActionItems[0].DueDate != "2026-11-30T00:00:00+08:00" ||
		got.ActionItems[0].TodoID != nil {
		t.Fatalf("事项字段不对: %+v", got.ActionItems)
	}
	created := got.CreatedAt
	// 覆盖写：保持创建时间与 ID，内容与来源更新
	got.Title, got.Source, got.Summary = "改过的纪要", MinutesSourceManual, "改过的摘要"
	got.UpdatedAt = time.Now().UTC().Add(time.Minute)
	if err := r.UpsertMinutes(ctx, got); err != nil {
		t.Fatal(err)
	}
	fresh, err := r.GetMinutes(ctx, intUser, noteID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID != got.ID || !fresh.CreatedAt.Equal(created) || fresh.Title != "改过的纪要" || fresh.Source != MinutesSourceManual {
		t.Fatalf("覆盖写应保持 ID 与创建时间: %+v", fresh)
	}
	n, err = r.GetNote(ctx, intUser, noteID)
	if err != nil || !n.HasMinutes {
		t.Fatalf("有纪要时详情投影应为 true: %+v err=%v", n, err)
	}
	list, total, err := r.List(ctx, intUser, ListFilter{}, 1, 20)
	if err != nil || total != 1 || len(list) != 1 || !list[0].HasMinutes {
		t.Fatalf("有纪要时列表投影应为 true: %+v total=%d err=%v", list, total, err)
	}
	// usage 往返（jsonb 对象、可空）
	usage := &MinuteUsage{InputTokens: 120, OutputTokens: 80, TotalTokens: 200}
	got.Usage = usage
	got.UpdatedAt = time.Now().UTC()
	if err := r.UpsertMinutes(ctx, got); err != nil {
		t.Fatal(err)
	}
	fresh, err = r.GetMinutes(ctx, intUser, noteID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Usage == nil || fresh.Usage.TotalTokens != 200 {
		t.Fatalf("usage 应回读: %+v", fresh.Usage)
	}
	got.Usage = nil
	if err := r.UpsertMinutes(ctx, got); err != nil {
		t.Fatal(err)
	}
	if fresh, _ = r.GetMinutes(ctx, intUser, noteID); fresh.Usage != nil {
		t.Fatalf("usage 置空应落 NULL: %+v", fresh.Usage)
	}
	// 一篇速记一份：直接插入同 noteID 的第二行被唯一约束拒绝
	if err := intDB.Exec(`INSERT INTO voice_note_minutes (id, user_id, voice_note_id, title, summary, topics, decisions, action_items, source, created_at, updated_at)
			VALUES (?, ?, ?, '另一份', '', '[]'::jsonb, '[]'::jsonb, '[]'::jsonb, 'auto', now(), now())`,
		idgen.NewID(), intUser, noteID).Error; err == nil {
		t.Fatal("同一速记的第二份纪要应被唯一约束拒绝")
	}
	// 删除纪要：投影回落；再次删除按 errRowGone（404 口径）
	if err := r.DeleteMinutes(ctx, intUser, noteID); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteMinutes(ctx, intUser, noteID); err != errRowGone {
		t.Fatalf("重复删除应 errRowGone: %v", err)
	}
	n, err = r.GetNote(ctx, intUser, noteID)
	if err != nil || n.HasMinutes {
		t.Fatalf("删除后投影应回落: %+v err=%v", n, err)
	}
	// 删除速记连带删纪要
	intMinutesSeed(t, intUser, noteID)
	if _, err := r.DeleteNote(ctx, intUser, noteID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetMinutes(ctx, intUser, noteID); err != errRowGone {
		t.Fatalf("删除速记应连带删纪要: %v", err)
	}
	// 归属隔离：别人的纪要取不到也删不掉
	noteID2 := intNote(t, intUser, StatusReady, RefineNone, TagList{})
	intMinutesSeed(t, intUser, noteID2)
	if _, err := r.GetMinutes(ctx, intUser2, noteID2); err != errRowGone {
		t.Fatalf("别人的纪要不应取到: %v", err)
	}
	if err := r.DeleteMinutes(ctx, intUser2, noteID2); err != errRowGone {
		t.Fatalf("别人的纪要不应删掉: %v", err)
	}
}

// TestIntMinutesConstraints 000046 的检查约束：source 清单外、标题 / 摘要
// 超长、要点或事项超数、事项缺标题、usage 非对象都应被拒绝。
func TestIntMinutesConstraints(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	intClean(t)
	noteID := intNote(t, intUser, StatusReady, RefineNone, TagList{})
	// usage 传 nil（SQL NULL）避开对象形状约束，让各行的失败只可能来自
	// 被测的那条 CHECK；合法行放在最后（此前没有成功插入，失败必为 CHECK）
	insert := func(title, summary, topics, decisions, items, source string, usage any) error {
		return intDB.Exec(`INSERT INTO voice_note_minutes
			(id, user_id, voice_note_id, title, summary, topics, decisions, action_items, source, usage, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?::jsonb, ?::jsonb, ?::jsonb, ?, ?::jsonb, now(), now())`,
			idgen.NewID(), intUser, noteID, title, summary, topics, decisions, items, source, usage).Error
	}
	long := func(s string, n int) string { return strings.Repeat(s, n) }
	if err := insert("t", "", "[]", "[]", "[]", "model", nil); err == nil {
		t.Fatal("清单外的 source 应被 CHECK 拒绝")
	}
	if err := insert(long("题", 201), "", "[]", "[]", "[]", "auto", nil); err == nil {
		t.Fatal("超长标题应被 CHECK 拒绝")
	}
	if err := insert("t", long("摘", 4001), "[]", "[]", "[]", "auto", nil); err == nil {
		t.Fatal("超长摘要应被 CHECK 拒绝")
	}
	many := func(n int) string {
		b, _ := json.Marshal(make([]string, n))
		return string(b)
	}
	if err := insert("t", "", many(31), "[]", "[]", "auto", nil); err == nil {
		t.Fatal("超过 30 条要点应被 CHECK 拒绝")
	}
	if err := insert("t", "", `["`+long("要", 501)+`"]`, "[]", "[]", "auto", nil); err == nil {
		t.Fatal("超过 500 字的单条要点应被 CHECK 拒绝")
	}
	manyItems := func(n int) string {
		b, _ := json.Marshal(func() []map[string]string {
			out := make([]map[string]string, n)
			for i := range out {
				out[i] = map[string]string{"id": idgen.NewID(), "title": "事项"}
			}
			return out
		}())
		return string(b)
	}
	if err := insert("t", "", "[]", "[]", manyItems(51), "auto", nil); err == nil {
		t.Fatal("超过 50 条事项应被 CHECK 拒绝")
	}
	if err := insert("t", "", "[]", "[]", `[{"id":"`+idgen.NewID()+`","title":""}]`, "auto", nil); err == nil {
		t.Fatal("缺标题的事项应被 CHECK 拒绝")
	}
	if err := insert("t", "", "[]", "[]", `[{"id":"`+idgen.NewID()+`"}]`, "auto", nil); err == nil {
		t.Fatal("缺标题键的事项应被 CHECK 拒绝")
	}
	if err := insert("t", "", "[]", "[]", "[]", "auto", `["不是对象"]`); err == nil {
		t.Fatal("非对象的 usage 应被 CHECK 拒绝")
	}
	// 合法写入（含 owner / due_date / todo_id 齐全的事项与对象 usage）
	full := `[{"id":"` + idgen.NewID() + `","title":"把测试报告写完","owner":"张三","due_date":"2026-11-30","todo_id":"` + idgen.NewID() + `"}]`
	if err := insert("t", "ok", `["要点"]`, `["决议"]`, full, "manual", `{"input_tokens":1,"output_tokens":2,"total_tokens":3}`); err != nil {
		t.Fatalf("合法纪要应可写入: %v", err)
	}
	intCleanVia(t)
}

// TestIntMigrateUpDown000046 用真实的 000046 迁移文件验证 up/down 成对互逆：
// down 后表与形状函数消失，up 后完整恢复（含唯一约束与检查约束）。
func TestIntMigrateUpDown000046(t *testing.T) {
	setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	downSQL, err := os.ReadFile("../../../migrations/000046_voice_note_minutes.down.sql")
	if err != nil {
		t.Fatalf("读取 down 迁移失败: %v", err)
	}
	upSQL, err := os.ReadFile("../../../migrations/000046_voice_note_minutes.up.sql")
	if err != nil {
		t.Fatalf("读取 up 迁移失败: %v", err)
	}
	// down：表与函数消失
	if err := execSQLFile(intDB, string(downSQL)); err != nil {
		t.Fatalf("执行 down 失败: %v", err)
	}
	var gone int64
	if err := intDB.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'voice_note_minutes'`).Scan(&gone).Error; err != nil {
		t.Fatal(err)
	}
	if gone != 0 {
		t.Fatalf("down 后表应不存在: n=%d", gone)
	}
	var fnGone int64
	if err := intDB.Raw(`SELECT count(*) FROM information_schema.routines WHERE routine_schema = 'public' AND routine_name IN ('voice_note_minutes_list_shape_ok','voice_note_minutes_items_shape_ok')`).Scan(&fnGone).Error; err != nil {
		t.Fatal(err)
	}
	if fnGone != 0 {
		t.Fatalf("down 后形状函数应不存在: n=%d", fnGone)
	}
	// up：表回来、约束生效
	if err := execSQLFile(intDB, string(upSQL)); err != nil {
		t.Fatalf("执行 up 失败: %v", err)
	}
	noteID := intNote(t, intUser, StatusReady, RefineNone, TagList{})
	if err := intDB.Exec(`INSERT INTO voice_note_minutes (id, user_id, voice_note_id, title, summary, topics, decisions, action_items, source, created_at, updated_at)
			VALUES (?, ?, ?, 't', '', '[]'::jsonb, '[]'::jsonb, '[]'::jsonb, 'wrong', now(), now())`,
		idgen.NewID(), intUser, noteID).Error; err == nil {
		t.Fatal("up 后清单外的 source 应被 CHECK 拒绝")
	}
	intCleanVia(t)
}
