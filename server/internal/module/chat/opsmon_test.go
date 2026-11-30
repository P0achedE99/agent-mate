package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
)

// opsmon_test.go：运行监控两个上报能力的单测——在途生成快照（0 个 / 多个
// 且最早开始时刻正确、并发登记下自洽）与最近失败查询的形状映射、limit
// 兜底与错误包装。SQL 语义由 opsmon_int_test.go 的门控真库用例覆盖。

// fakeOpsmonStore 是 opsmonStore 的假实现：内嵌单测通用假仓储补齐 store
// 大接口，只覆写最近失败查询本身（记录收到的 limit 供兜底断言）。
type fakeOpsmonStore struct {
	fakeStore
	rows     []opsmonFailureRow
	err      error
	gotLimit int
}

func (f *fakeOpsmonStore) RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error) {
	f.gotLimit = limit
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

// newOpsmonTestService 构造只够运行监控用例用的最小 Service（不触库）。
func newOpsmonTestService(st store) *Service {
	return &Service{st: st, log: zerolog.Nop(), actives: newActiveRegistry()}
}

// TestGenerationStatsEmpty 没有在途生成：数量为 0、最早开始时刻为 nil。
func TestGenerationStatsEmpty(t *testing.T) {
	svc := newOpsmonTestService(&fakeStore{})
	got := svc.GenerationStats()
	if got.InFlight != 0 {
		t.Fatalf("在途数量应为 0，得到 %d", got.InFlight)
	}
	if got.OldestStartedAt != nil {
		t.Fatalf("无在途生成时最早开始时刻应为 nil，得到 %v", got.OldestStartedAt)
	}
}

// TestGenerationStatsTwoActive 两个在途生成：数量为 2、最早开始时刻取更早
// 的那个（登记顺序与开始顺序无关）。
func TestGenerationStatsTwoActive(t *testing.T) {
	svc := newOpsmonTestService(&fakeStore{})
	early := time.Now().Add(-time.Minute).Truncate(time.Second)
	late := time.Now().Add(-10 * time.Second)
	// 后登记的开始时刻更早：验证「最早」按 startedAt 比较，不按登记顺序
	for _, g := range []*activeGen{
		{conversationID: "conv-late", userID: "user-a", startedAt: late, stop: make(chan struct{})},
		{conversationID: "conv-early", userID: "user-b", startedAt: early, stop: make(chan struct{})},
	} {
		if !svc.actives.register(g) {
			t.Fatalf("登记在途生成失败: %s", g.conversationID)
		}
	}
	got := svc.GenerationStats()
	if got.InFlight != 2 {
		t.Fatalf("在途数量应为 2，得到 %d", got.InFlight)
	}
	if got.OldestStartedAt == nil || !got.OldestStartedAt.Equal(early) {
		t.Fatalf("最早开始时刻应为 %v，得到 %v", early, got.OldestStartedAt)
	}
}

// TestGenerationStatsConcurrent 并发登记 / 注销下的快照：不炸、且数字自洽
// （数量非负；有在途必有最早开始时刻——构造点都填 startedAt，快照不该把
// 零值时刻当成「无」报出去）。读与写在 registry 锁内完成，race 下也应干净；
// 结束时全部生成已注销，在途归零。
func TestGenerationStatsConcurrent(t *testing.T) {
	svc := newOpsmonTestService(&fakeStore{})
	const total = 500
	ids := make(chan string, 64)
	regDone := make(chan struct{})
	unregDone := make(chan struct{})
	go func() { // 登记者：会话与用户各不相同（避开单用户并发上限），登记完关管道
		defer close(ids)
		defer close(regDone)
		for i := 0; i < total; i++ {
			g := &activeGen{
				conversationID: fmt.Sprintf("conv-%d", i),
				userID:         fmt.Sprintf("user-%d", i),
				startedAt:      time.Now(),
				stop:           make(chan struct{}),
			}
			if svc.actives.register(g) {
				ids <- g.conversationID
			}
		}
	}()
	go func() { // 注销者：排空管道直到登记端关闭
		defer close(unregDone)
		for id := range ids {
			if g := svc.actives.get(id); g != nil {
				svc.actives.unregister(g)
			}
		}
	}()
	// 与登记 / 注销并发的读侧：固定次数，断言快照自洽
	for i := 0; i < 2000; i++ {
		n, oldest := svc.actives.snapshot()
		if n < 0 {
			t.Fatalf("在途数量不应为负: %d", n)
		}
		if n > 0 && (oldest == nil || oldest.IsZero()) {
			t.Fatalf("有 %d 个在途生成时最早开始时刻不应缺失或为零值", n)
		}
	}
	<-regDone
	<-unregDone
	if got := svc.GenerationStats(); got.InFlight != 0 || got.OldestStartedAt != nil {
		t.Fatalf("全部注销后在途应归零，得到 %+v", got)
	}
}

// TestRecentFailuresWithoutRepoCapability store 不带运行监控取数能力（单测
// 假实现）时返回中文业务错误而不是空列表——静默空列表会把装配缺口伪装成
// 「没有失败」，监控页要能显示「这一类没取到」（四个兄弟模块同一口径）。
func TestRecentFailuresWithoutRepoCapability(t *testing.T) {
	svc := newOpsmonTestService(&fakeStore{})
	_, err := svc.RecentFailures(context.Background(), time.Now().UTC().Add(-time.Hour), 10)
	if err == nil {
		t.Fatal("store 缺少取数能力时应报错，得到 nil")
	}
	be := errs.From(err)
	if be.Code != errs.CodeInternal || be.HTTP != http.StatusInternalServerError {
		t.Fatalf("应归一为内部错误(%d/%d)，得到 (%d/%d)",
			errs.CodeInternal, http.StatusInternalServerError, be.Code, be.HTTP)
	}
	if be.UserMsg != "该模块未接入数据库，读不到失败记录" {
		t.Fatalf("对外说明应是中文缺口提示，得到 %q", be.UserMsg)
	}
}

// TestRecentFailuresLimitFallback limit<=0 兜底成 opsmon.DefaultLimit 下发给
// 仓储（PG 的 LIMIT 拒绝负数，0 条会让监控页开出空窗）。
func TestRecentFailuresLimitFallback(t *testing.T) {
	st := &fakeOpsmonStore{}
	svc := newOpsmonTestService(st)
	if _, err := svc.RecentFailures(context.Background(), time.Now().UTC(), 0); err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if st.gotLimit != opsmon.DefaultLimit {
		t.Fatalf("limit=0 应按 DefaultLimit(%d) 下发，得到 %d", opsmon.DefaultLimit, st.gotLimit)
	}
	if _, err := svc.RecentFailures(context.Background(), time.Now().UTC(), -7); err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if st.gotLimit != opsmon.DefaultLimit {
		t.Fatalf("limit=-7 应按 DefaultLimit(%d) 下发，得到 %d", opsmon.DefaultLimit, st.gotLimit)
	}
}

// TestRecentFailuresShape 形状映射：来源、类别、错误信息按字符截到 300、
// 失败时间透传。
func TestRecentFailuresShape(t *testing.T) {
	failedAt := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)
	longMsg := strings.Repeat("错", 500)
	st := &fakeOpsmonStore{rows: []opsmonFailureRow{
		{ID: "row-1", UserID: "user-1", ErrorMessage: longMsg, FailedAt: failedAt},
		{ID: "row-2", UserID: "user-2", ErrorMessage: "", FailedAt: failedAt.Add(time.Minute)},
	}}
	svc := newOpsmonTestService(st)
	got, err := svc.RecentFailures(context.Background(), time.Now().UTC().Add(-time.Hour), 10)
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应返回 2 条，得到 %d", len(got))
	}
	first := got[0]
	if first.Source != opsmon.SourceChatMessage {
		t.Fatalf("来源应为 chat_message，得到 %q", first.Source)
	}
	if first.Kind != "对话生成" {
		t.Fatalf("类别应为「对话生成」，得到 %q", first.Kind)
	}
	if first.ID != "row-1" || first.UserID != "user-1" || !first.FailedAt.Equal(failedAt) {
		t.Fatalf("主键 / 归属 / 失败时间映射不对: %+v", first)
	}
	if utf8.RuneCountInString(first.ErrorMessage) != 300 {
		t.Fatalf("错误信息应按字符截到 300，得到 %d", utf8.RuneCountInString(first.ErrorMessage))
	}
	if got[1].ErrorMessage != "" {
		t.Fatalf("空错误信息应保持为空串: %q", got[1].ErrorMessage)
	}
}

// TestRecentFailuresStoreError 查询失败时报错上抛（监控分区据此标记 partial）。
func TestRecentFailuresStoreError(t *testing.T) {
	st := &fakeOpsmonStore{err: errors.New("db down")}
	svc := newOpsmonTestService(st)
	if _, err := svc.RecentFailures(context.Background(), time.Now().UTC(), 10); err == nil {
		t.Fatal("查询失败应报错")
	}
}
