package videogen

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// opsmon_int_test.go：运行监控「最近失败」查询的真库用例（手写 SQL 的状态
// 过滤、COALESCE 兜底、倒序、limit、since 语义）。环境变量门控，与同目录
// integration_test.go 共用 setupIntegration：
//
//	AGENTMATE_VIDEOGEN_TEST_PG_DSN='postgres://agentmate:unit-test-secret@127.0.0.1:55435/postgres?sslmode=disable' \
//	  go test ./internal/module/videogen -run IntegrationOpsmon

// intOpsmonJob 插入一条指定状态 / 时间 / 错误信息的任务行（直接落库，绕过
// CreateJob 的去重与限额收口：这里只关心查询语义）。提示词每行唯一：在途
// 状态撞 uq_video_jobs_dedup_active（(user_id, prompt) 部分唯一索引，迁移
// 000051）会 23505，终态行也顺带不共享提示词。
func intOpsmonJob(t *testing.T, db *gorm.DB, userID, status string, createdAt time.Time, completedAt *time.Time, errMsg *string) VideoJob {
	t.Helper()
	j := VideoJob{
		ID:        idgen.NewID(),
		UserID:    userID,
		Status:    status,
		Prompt:    "运行监控用例 " + idgen.NewID(),
		Model:     "m",
		Seconds:   5,
		Size:      "720p",
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	}
	if completedAt != nil {
		j.CompletedAt = completedAt
	}
	if errMsg != nil {
		j.ErrorMessage = errMsg
	}
	if err := db.Create(&j).Error; err != nil {
		t.Fatalf("插入生视频任务失败: %v", err)
	}
	return j
}

// TestIntegrationOpsmonRecentFailures 最近失败查询的完整语义：failed 与
// timeout 都算失败、取消/成功/在途不算、按失败时间倒序、跨用户聚合、
// limit 与 since 生效、完成时间为空的行用创建时间兜底、错误信息截到 300 字符。
func TestIntegrationOpsmonRecentFailures(t *testing.T) {
	db, repo := setupIntegration(t)
	ctx := context.Background()

	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	at := func(min int) *time.Time {
		ts := base.Add(time.Duration(min) * time.Minute)
		return &ts
	}
	msg := func(s string) *string { return &s }

	longMsg := strings.Repeat("错", 500)
	// 失败行：userA 的超长错误、timeout、无完成时间的历史行，userB 一条
	// （跨用户聚合）；非失败行：成功 / 取消 / 在途，全部不应出现。
	legacyJob := intOpsmonJob(t, db, intUserA, StatusFailed, *at(0), nil, msg("历史失败行"))
	longJob := intOpsmonJob(t, db, intUserA, StatusFailed, *at(10), at(10), &longMsg)
	timeoutJob := intOpsmonJob(t, db, intUserA, StatusTimeout, *at(20), at(20), msg("生成超时"))
	otherJob := intOpsmonJob(t, db, intUserB, StatusFailed, *at(50), at(50), msg("别的用户的失败"))
	intOpsmonJob(t, db, intUserA, StatusSucceeded, *at(40), at(40), nil) // 成功不算
	intOpsmonJob(t, db, intUserA, StatusCanceled, *at(30), at(30), nil)  // 取消不算
	intOpsmonJob(t, db, intUserA, StatusRunning, *at(25), nil, nil)      // 在途不算
	intOpsmonJob(t, db, intUserA, StatusSubmitted, *at(26), nil, nil)    // 在途不算

	// ---- 全窗口：只含 failed/timeout，按失败时间倒序，且跨用户 ----
	rows, err := repo.RecentFailureRows(ctx, base.Add(-time.Minute), 10)
	if err != nil {
		t.Fatalf("查询最近失败失败: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("应只返回 4 条失败行（成功/取消/在途不算），得到 %d: %+v", len(rows), rows)
	}
	wantOrder := []string{otherJob.ID, timeoutJob.ID, longJob.ID, legacyJob.ID}
	for i, want := range wantOrder {
		if rows[i].ID != want {
			t.Fatalf("第 %d 行应是 %s，得到 %s（顺序或状态过滤不对）", i, want, rows[i].ID)
		}
	}
	// 完成时间为空的历史行用 created_at 兜底
	if !rows[3].FailedAt.Equal(*at(0)) {
		t.Fatalf("无完成时间的失败行 failed_at 应取 created_at: %v != %v", rows[3].FailedAt, *at(0))
	}

	// ---- since 过滤：只留 since 之后的 ----
	rows, err = repo.RecentFailureRows(ctx, at(10).Add(30*time.Second), 10)
	if err != nil {
		t.Fatalf("按 since 查询失败: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != otherJob.ID || rows[1].ID != timeoutJob.ID {
		t.Fatalf("since 之后应只剩 2 条（userB 与 timeout）: %+v", rows)
	}

	// ---- limit 生效 ----
	rows, err = repo.RecentFailureRows(ctx, base.Add(-time.Minute), 2)
	if err != nil {
		t.Fatalf("按 limit 查询失败: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != otherJob.ID || rows[1].ID != timeoutJob.ID {
		t.Fatalf("limit=2 应截到最新 2 条: %+v", rows)
	}

	// ---- service 层：形状、类别文案与 300 字符截断 ----
	svc := NewService(repo, nil, nil, nil, zerolog.Nop())
	fs, err := svc.RecentFailures(ctx, base.Add(-time.Minute), 10)
	if err != nil {
		t.Fatalf("service 查询失败: %v", err)
	}
	if len(fs) != 4 {
		t.Fatalf("service 应返回 4 条，得到 %d", len(fs))
	}
	first := fs[0]
	if first.Source != opsmon.SourceVideoJob || first.Kind != "生视频任务" || first.UserID != intUserB {
		t.Fatalf("形状不对: %+v", first)
	}
	if fs[1].ErrorMessage != "生成超时" {
		t.Fatalf("timeout 行的错误信息应原样返回: %q", fs[1].ErrorMessage)
	}
	if n := utf8.RuneCountInString(fs[2].ErrorMessage); n != 300 {
		t.Fatalf("超长错误信息应截到 300 字符，得到 %d", n)
	}
	if !fs[3].FailedAt.Equal(*at(0)) {
		t.Fatalf("service 的 failed_at 应与仓储的 COALESCE 口径一致: %v", fs[3].FailedAt)
	}

	// ---- 同刻并列的决胜列：失败时间相同的两条，limit=1 总返回 id 较大的
	// 那条（id 是 UUID v7，时间有序；时刻取在未来 1 小时外，避开同库其他
	// 用例可能留下的行）----
	tieA := intOpsmonJob(t, db, intUserA, StatusFailed, *at(120), at(120), msg("并列-甲"))
	tieB := intOpsmonJob(t, db, intUserA, StatusFailed, *at(120), at(120), msg("并列-乙"))
	wantTie := tieA.ID
	if tieB.ID > tieA.ID {
		wantTie = tieB.ID
	}
	for i := 0; i < 3; i++ {
		tie, terr := repo.RecentFailureRows(ctx, *at(119), 1)
		if terr != nil {
			t.Fatalf("并列决胜查询失败: %v", terr)
		}
		if len(tie) != 1 || tie[0].ID != wantTie {
			t.Fatalf("同刻并列时 limit=1 应稳定返回 id 较大的 %s，得到 %+v", wantTie, tie)
		}
	}
}
