package usagex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/time/rate"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// gormOpen 连接真实数据库，仅供集成测试使用。
// 连接后先把迁移跑到最新，测试不依赖数据库的既有状态，指向一个空库也能跑。
func gormOpen(dsn string) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	if err := migrations.Up(sqlDB); err != nil {
		return nil, err
	}
	return db, nil
}

// fakeStore 记录每次落库的批次，用通道通知测试同步。
type fakeStore struct {
	mu      sync.Mutex
	batches [][]usageLog
	signal  chan struct{} // 每次落库（无论成败）发一个信号；可为 nil
	err     error         // 非 nil 时落库返回该错误
}

func (f *fakeStore) insertBatch(_ context.Context, rows []usageLog) error {
	f.mu.Lock()
	clone := append([]usageLog(nil), rows...)
	f.batches = append(f.batches, clone)
	n := len(f.batches)
	f.mu.Unlock()
	if f.signal != nil {
		select {
		case f.signal <- struct{}{}:
		default:
		}
	}
	_ = n
	return f.err
}

func (f *fakeStore) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.batches {
		n += len(b)
	}
	return n
}

func (f *fakeStore) allRows() []usageLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []usageLog
	for _, b := range f.batches {
		out = append(out, b...)
	}
	return out
}

// newTestRecorder 跳过 gorm，直接注入假 store。
func newTestRecorder(st store, buf, batch int, interval time.Duration) *Recorder {
	r := &Recorder{
		buf:      make(chan Entry, buf),
		st:       st,
		logger:   zerolog.Nop(),
		interval: interval,
		batch:    batch,
		dropLog:  rate.NewLimiter(rate.Limit(1), 1),
		stopped:  make(chan struct{}),
		flushed:  make(chan struct{}),
	}
	go r.run()
	return r
}

// 集成测试会把这些值写进 uuid 列，所以用合法 UUID 而不是占位词。
const (
	testUserID  = "01950000-0000-7000-8000-000000000001"
	testProvID  = "01950000-0000-7000-8000-000000000002"
	testSessUID = "01950000-0000-7000-8000-000000000003"
)

func testEntry(i int) Entry {
	return Entry{
		UserID:       testUserID,
		ProviderID:   testProvID,
		BusinessType: BizChat,
		Quantity:     float64(100 + i),
		Unit:         UnitTokens,
		InputTokens:  int64(80 + i),
		OutputTokens: int64(20),
		Cost:         0.012,
		RequestID:    "req-1",
		SessionID:    testSessUID,
	}
}

// toRow 透传 model；未传 model 的旧调用方保持空串，行为不变。
func TestToRowCarriesModel(t *testing.T) {
	withModel := toRow(Entry{UserID: testUserID, BusinessType: BizChat, Model: "deepseek-chat", Unit: UnitTokens})
	if withModel.Model != "deepseek-chat" {
		t.Fatalf("model 应写进行: %+v", withModel)
	}
	legacy := toRow(Entry{UserID: testUserID, BusinessType: BizChat, Unit: UnitTokens})
	if legacy.Model != "" {
		t.Fatalf("未传 model 应保持空串: %+v", legacy)
	}
}

// 批量写入：攒满 batch 条立即落库，剩余条目在 Close 时排空。
func TestFlushByBatchSizeAndOnClose(t *testing.T) {
	fs := &fakeStore{signal: make(chan struct{}, 8)}
	r := newTestRecorder(fs, 64, 5, time.Hour)

	for i := 0; i < 7; i++ {
		r.Record(context.Background(), testEntry(i))
	}
	select {
	case <-fs.signal:
	case <-time.After(2 * time.Second):
		t.Fatal("攒满批量后应立即落库")
	}
	if got := fs.total(); got != 5 {
		t.Fatalf("第一批应为 5 条，得到 %d", got)
	}
	// 剩余 2 条未达批量阈值，靠 Close 排空
	r.Close()
	if got := fs.total(); got != 7 {
		t.Fatalf("Close 后应全部落库，得到 %d", got)
	}
	rows := fs.allRows()
	if rows[0].ID == "" || rows[0].UserID != testUserID || rows[0].BusinessType != "chat" {
		t.Fatalf("行字段不对: %+v", rows[0])
	}
	if rows[0].ProviderID == nil || *rows[0].ProviderID != testProvID {
		t.Fatalf("provider_id 应写入: %+v", rows[0])
	}
}

// 定时刷写：不足一批的低峰记录也能按间隔落库。
func TestFlushByInterval(t *testing.T) {
	fs := &fakeStore{signal: make(chan struct{}, 4)}
	r := newTestRecorder(fs, 64, 100, 20*time.Millisecond)

	r.Record(context.Background(), testEntry(1))
	select {
	case <-fs.signal:
	case <-time.After(2 * time.Second):
		t.Fatal("到间隔应定时刷写")
	}
	r.Close()
}

// 进程退出路径：Close 必须等到排空完成才返回。
func TestCloseDrainsAndBlocks(t *testing.T) {
	fs := &fakeStore{}
	r := newTestRecorder(fs, 256, 1000, time.Hour)

	for i := 0; i < 50; i++ {
		r.Record(context.Background(), testEntry(i))
	}
	r.Close() // 阻塞直到剩余 50 条全部写入
	if got := fs.total(); got != 50 {
		t.Fatalf("Close 应排空全部记录，得到 %d", got)
	}
}

// Record 永不阻塞：缓冲远小于写入量时，Record 也不能卡住业务。
// 溢出条目要么被丢弃、要么被刷写循环及时吸收进待写批次，两者都合法，
// 所以只断言"全部调用快速返回 + Close 排空所有已接收条目"。
func TestRecordNeverBlocks(t *testing.T) {
	fs := &fakeStore{}
	r := newTestRecorder(fs, 2, 1000, time.Hour)

	const total = 500
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < total; i++ {
			r.Record(context.Background(), testEntry(i))
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Record 在缓冲满时不应阻塞")
	}
	r.Close() // 阻塞直到已接收的条目全部写入
	if got := fs.total(); got == 0 {
		t.Fatal("至少应写入一部分记录")
	}
}

// Close 之后再 Record 应直接丢弃，不 panic、不阻塞。
func TestRecordAfterCloseDrops(t *testing.T) {
	fs := &fakeStore{}
	r := newTestRecorder(fs, 8, 4, time.Hour)

	r.Record(context.Background(), testEntry(1))
	r.Close()
	before := fs.total()
	r.Record(context.Background(), testEntry(2)) // 不应 panic
	if got := fs.total(); got != before {
		t.Fatalf("Close 后不应再落库，得到 %d", got)
	}
}

// 落库失败不影响记录器继续工作。
func TestInsertErrorKeepsWorking(t *testing.T) {
	fs := &fakeStore{err: errors.New("db down")}
	r := newTestRecorder(fs, 8, 2, time.Hour)

	r.Record(context.Background(), testEntry(1))
	r.Record(context.Background(), testEntry(2))
	r.Close() // 出错也不应卡死
	r2 := newTestRecorder(fs, 8, 2, time.Hour)
	r2.Record(context.Background(), testEntry(3))
	r2.Close()
}

// 无数据库连接时（开发环境占位）不应 panic。
func TestNilStoreNoPanic(t *testing.T) {
	r := NewRecorder(nil, zerolog.Nop())
	r.Record(context.Background(), testEntry(1))
	r.Close()
}

// 集成测试：需要真实 PostgreSQL（开发依赖栈）。设置环境变量才执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:5433/agentmate?sslmode=disable' go test ./internal/infra/usagex -run TestRealDatabase
//
// 用途：验证用量记录真正写进 usage_logs 表。
func TestRealDatabase(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过用量落库集成测试")
	}
	db, err := gormOpen(dsn)
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	r := NewRecorder(db, zerolog.Nop())
	for i := 0; i < 3; i++ {
		r.Record(context.Background(), testEntry(i))
	}
	r.Close()

	var count int64
	if err := db.Table("usage_logs").Where("user_id = ?", testUserID).Count(&count).Error; err != nil {
		t.Fatalf("查询 usage_logs 失败: %v", err)
	}
	if count < 3 {
		t.Fatalf("usage_logs 应至少有 3 条新记录，得到 %d", count)
	}
}

// TestRealDatabaseBadUserIsolated 集成：同一批里混入缺用户 ID 的非法记录时，
// 非法记录被丢弃、合法记录照常落库，整批不因一条坏数据而失败（P1-1）。
func TestRealDatabaseBadUserIsolated(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过用量落库集成测试")
	}
	db, err := gormOpen(dsn)
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	_ = db.Exec(`DELETE FROM usage_logs WHERE request_id LIKE 'baduser-%'`).Error

	r := NewRecorder(db, zerolog.Nop())
	r.interval = 50 * time.Millisecond // 缩短刷写间隔，加快测试
	marker := fmt.Sprintf("baduser-%d", time.Now().UnixNano())
	// 合法、非法、合法交错
	r.Record(context.Background(), Entry{UserID: testUserID, BusinessType: BizSearch, Quantity: 1, Unit: UnitCalls, RequestID: marker})
	r.Record(context.Background(), Entry{UserID: "", BusinessType: BizSearch, Quantity: 1, Unit: UnitCalls, RequestID: marker})
	r.Record(context.Background(), Entry{UserID: testUserID, BusinessType: BizFetch, Quantity: 1, Unit: UnitCalls, RequestID: marker})
	r.Close()

	var invalid int64
	if err := db.Table("usage_logs").Where("request_id = ?", marker).Count(&invalid).Error; err != nil {
		t.Fatal(err)
	}
	if invalid != 2 {
		t.Fatalf("两条合法记录都应落库，得到 %d 条", invalid)
	}
	// user_id 列是 uuid NOT NULL：空用户 ID 的行根本插不进去——
	// 落库总数为 2 即说明非法记录已被丢弃、且没有拖垮整批
}
