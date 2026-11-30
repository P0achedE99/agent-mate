package agenttask

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// opsmonFakeStore 是实现 opsmonStore 的假仓储（内嵌包内通用 fake 以满足
// store 接口）：单测直接驱动映射与错误包装，不连数据库。
type opsmonFakeStore struct {
	*fakeStore
	rows     []opsmonFailureRow
	err      error
	gotLimit int
}

func (f *opsmonFakeStore) RecentFailureRows(_ context.Context, _ time.Time, limit int) ([]opsmonFailureRow, error) {
	f.gotLimit = limit
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

// TestRecentFailuresWithoutRepoCapability 单测：store 不带运行监控取数能力
// （通用假仓储）时返回中文错误而不是空列表——静默空列表会把装配缺口伪装成
// 「没有失败」，监控页要能显示「这一类没取到」。
func TestRecentFailuresWithoutRepoCapability(t *testing.T) {
	svc := NewService(&fakeStore{}, nil, Limits{}, zerolog.Nop())
	_, err := svc.RecentFailures(context.Background(), time.Now().UTC().Add(-time.Hour), 10)
	if err == nil {
		t.Fatal("store 缺少取数能力时应报错，得到 nil")
	}
	be := errs.From(err)
	if be.Code != errs.CodeInternal || be.HTTP != http.StatusInternalServerError {
		t.Fatalf("应归一为内部错误(10000/500)，得到 (%d/%d)", be.Code, be.HTTP)
	}
	if be.UserMsg != "该模块未接入数据库，读不到失败记录" {
		t.Fatalf("对外说明应是中文缺口提示，得到 %q", be.UserMsg)
	}
}

// TestRecentFailuresMapsRows 单测：返回行时断言映射结果——Source、Kind、
// UserID、FailedAt 原样，超长错误信息按 rune 截到 300；limit<=0 兜底成
// opsmon.DefaultLimit 下发给仓储。
func TestRecentFailuresMapsRows(t *testing.T) {
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	long := strings.Repeat("错", 500)
	fake := &opsmonFakeStore{rows: []opsmonFailureRow{
		{ID: "01970000-0000-7000-8000-000000000001", UserID: "user-1", ErrorMessage: "上游超时", FailedAt: fixed},
		{ID: "01970000-0000-7000-8000-000000000002", UserID: "user-2", ErrorMessage: long, FailedAt: fixed.Add(time.Second)},
	}}
	svc := NewService(fake, nil, Limits{}, zerolog.Nop())
	got, err := svc.RecentFailures(context.Background(), fixed.Add(-time.Hour), 0)
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应返回 2 条，得到 %d", len(got))
	}
	first := got[0]
	if first.Source != opsmon.SourceAgentTask || first.Kind != "自主任务" ||
		first.ID != fake.rows[0].ID || first.UserID != "user-1" ||
		first.ErrorMessage != "上游超时" || !first.FailedAt.Equal(fixed) {
		t.Fatalf("映射结果不对: %+v", first)
	}
	if n := utf8.RuneCountInString(got[1].ErrorMessage); n != 300 {
		t.Fatalf("超长错误信息应截到 300 字符，得到 %d", n)
	}
	if fake.gotLimit != opsmon.DefaultLimit {
		t.Fatalf("limit=0 应按 DefaultLimit(%d) 下发，得到 %d", opsmon.DefaultLimit, fake.gotLimit)
	}
	// 负数同样兜底
	if _, err := svc.RecentFailures(context.Background(), fixed, -7); err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if fake.gotLimit != opsmon.DefaultLimit {
		t.Fatalf("limit=-7 应按 DefaultLimit(%d) 下发，得到 %d", opsmon.DefaultLimit, fake.gotLimit)
	}
}

// TestRecentFailuresWrapsStoreError 单测：仓储故障被包成中文的内部业务
// 错误，原始原因只进 Detail（不外发）。
func TestRecentFailuresWrapsStoreError(t *testing.T) {
	svc := NewService(&opsmonFakeStore{err: errors.New("数据库连接中断")}, nil, Limits{}, zerolog.Nop())
	_, err := svc.RecentFailures(context.Background(), time.Now().UTC().Add(-time.Hour), 10)
	if err == nil {
		t.Fatal("仓储故障应报错，得到 nil")
	}
	be := errs.From(err)
	if be.Code != errs.CodeInternal || be.HTTP != http.StatusInternalServerError {
		t.Fatalf("应归一为内部错误(10000/500)，得到 (%d/%d)", be.Code, be.HTTP)
	}
	if be.UserMsg != "服务开小差了，请稍后再试" {
		t.Fatalf("对外说明应是中文兜底文案，得到 %q", be.UserMsg)
	}
	if !strings.Contains(be.Detail(), "数据库连接中断") {
		t.Fatalf("内部细节应保留原始原因，得到 %q", be.Detail())
	}
}
