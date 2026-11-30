package file

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// avatarSweepFixture 是孤儿头像清理循环的记录式装置（与 expireLoopFixture
// 同构）：fetch 从固定清单按键集分页取数，schedule / restore 记录调用。
type avatarSweepFixture struct {
	files       []File
	batchSize   int
	totalCap    int
	scheduled   []string // 被安排过期的文件 ID（按调用顺序）
	restored    []string // 被恢复长期保留的文件 ID
	fetchErr    error
	scheduleErr func(id string) bool // 返回 true 表示这次安排失败
	restoreErr  func(id string) bool // 返回 true 表示这次恢复失败
}

// refSetOf 把「仍被引用」的文件 ID 清单变成集合。
func refSetOf(ids ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

// avatarID 生成不重复的假文件 ID（序号进末段，字典序与序号同向）。
func avatarID(n int) string {
	return fmt.Sprintf("01990000-0000-7000-8000-%012d", n)
}

// avatarRowAt 造一行 avatar 文件：createdAt 相对 now、expiresAt 可为 nil。
func avatarRowAt(id string, createdAt time.Time, expiresAt *time.Time) File {
	return File{ID: id, Purpose: "avatar", CreatedAt: createdAt, ExpiresAt: expiresAt}
}

func (fx *avatarSweepFixture) run(t *testing.T, now time.Time, refSet map[string]struct{}) error {
	t.Helper()
	totalCap := fx.totalCap
	if totalCap == 0 {
		totalCap = avatarSweepTotalCap
	}
	batch := fx.batchSize
	if batch == 0 {
		batch = avatarSweepBatchSize
	}
	return avatarSweepLoop(context.Background(), totalCap, batch, now, refSet,
		func(_ context.Context, limit int, afterCreated time.Time, afterID string) ([]File, error) {
			if fx.fetchErr != nil {
				return nil, fx.fetchErr
			}
			out := make([]File, 0, limit)
			passed := afterCreated.IsZero()
			for i := range fx.files {
				f := fx.files[i]
				if !passed {
					if f.CreatedAt.After(afterCreated) || (f.CreatedAt.Equal(afterCreated) && f.ID > afterID) {
						passed = true
					} else {
						continue
					}
				}
				out = append(out, f)
				if len(out) >= limit {
					break
				}
			}
			return out, nil
		},
		func(_ context.Context, id string, _ time.Time) error {
			if fx.scheduleErr != nil && fx.scheduleErr(id) {
				return errFileNotFound
			}
			fx.scheduled = append(fx.scheduled, id)
			return nil
		},
		func(_ context.Context, id string) error {
			if fx.restoreErr != nil && fx.restoreErr(id) {
				return errFileNotFound
			}
			fx.restored = append(fx.restored, id)
			return nil
		})
}

// TestAvatarSweepDecisions 清理循环的行级判定：无引用且超过宽限 → 安排过期；
// 无引用但在宽限窗口内（上传 → 设置头像的路上）→ 跳过；无引用且已安排 →
// 跳过（幂等）；仍被引用且无保留期 → 跳过；仍被引用却带着保留期（安排过后
// 又被重新设为头像）→ 恢复长期保留。
func TestAvatarSweepDecisions(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-8 * 24 * time.Hour)  // 远超宽限窗口
	recent := now.Add(-time.Hour)        // 宽限窗口内
	mid := now.Add(-48 * time.Hour)      // 超过宽限、未过 7 天保留期
	scheduled := mid.Add(MediaRetention) // 已安排（未来某刻）
	fx := &avatarSweepFixture{
		files: []File{
			avatarRowAt(avatarID(1), old, nil),        // 无引用、超宽限：安排
			avatarRowAt(avatarID(2), recent, nil),     // 无引用、宽限内：跳过
			avatarRowAt(avatarID(3), mid, &scheduled), // 无引用、已安排：跳过
			avatarRowAt(avatarID(4), old, nil),        // 有引用、无保留期：跳过
			avatarRowAt(avatarID(5), old, &scheduled), // 有引用、带保留期：恢复
		},
	}
	err := fx.run(t, now, refSetOf(avatarID(4), avatarID(5)))
	if err != nil {
		t.Fatalf("清理循环不应报错: %v", err)
	}
	if len(fx.scheduled) != 1 || fx.scheduled[0] != avatarID(1) {
		t.Fatalf("只有无引用且超宽限的头像被安排过期，实际 %v", fx.scheduled)
	}
	if len(fx.restored) != 1 || fx.restored[0] != avatarID(5) {
		t.Fatalf("只有被引用却带保留期的头像被恢复长期保留，实际 %v", fx.restored)
	}
}

// TestAvatarSweepSchedulesAtCreatedPlusRetention 安排的过期时刻是
// created_at + 7 天（与 ReleasePersistent 同口径）：上传已久才被换下的头像
// 立即过线（额度即刻释放），刚上传就换上的仍有完整的 7 天。
func TestAvatarSweepSchedulesAtCreatedPlusRetention(t *testing.T) {
	now := time.Now().UTC()
	createdAt := now.Add(-30 * 24 * time.Hour)
	var got time.Time
	fx := &avatarSweepFixture{
		files: []File{avatarRowAt(avatarID(1), createdAt, nil)},
	}
	err := avatarSweepLoop(context.Background(), avatarSweepTotalCap, avatarSweepBatchSize, now,
		map[string]struct{}{},
		func(_ context.Context, limit int, _ time.Time, _ string) ([]File, error) {
			if len(fx.files) == 0 {
				return nil, nil
			}
			out := fx.files
			fx.files = nil
			return out, nil
		},
		func(_ context.Context, _ string, expiresAt time.Time) error {
			got = expiresAt
			return nil
		},
		func(_ context.Context, _ string) error { return nil })
	if err != nil {
		t.Fatalf("清理循环不应报错: %v", err)
	}
	if !got.Equal(createdAt.Add(MediaRetention)) {
		t.Fatalf("安排的过期时刻应为上传 + 7 天，得到 %v（上传 %v）", got, createdAt)
	}
}

// TestAvatarSweepBatching 分批推进：batchSize=2 时 5 行要 3 次取数
// （最后一批不满即收尾），逐批的判定互不遗漏。
func TestAvatarSweepBatching(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-30 * 24 * time.Hour)
	files := make([]File, 0, 5)
	for i := 1; i <= 5; i++ {
		files = append(files, avatarRowAt(avatarID(i), old.Add(time.Duration(i)*time.Minute), nil))
	}
	fx := &avatarSweepFixture{files: files, batchSize: 2}
	if err := fx.run(t, now, refSetOf()); err != nil {
		t.Fatalf("清理循环不应报错: %v", err)
	}
	if len(fx.scheduled) != 5 {
		t.Fatalf("5 个无引用头像都应被安排过期，实际 %d: %v", len(fx.scheduled), fx.scheduled)
	}
}

// TestAvatarSweepUpdateFailAborts 任一行更新失败立即上抛（整轮记为失败，
// 条件更新保证已处理过的行下轮幂等跳过），不在引用状态可疑时继续推进。
func TestAvatarSweepUpdateFailAborts(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-30 * 24 * time.Hour)
	fx := &avatarSweepFixture{
		files: []File{
			avatarRowAt(avatarID(1), old, nil),
			avatarRowAt(avatarID(2), old, nil),
		},
		scheduleErr: func(id string) bool { return id == avatarID(1) },
	}
	if err := fx.run(t, now, refSetOf()); err == nil {
		t.Fatal("安排失败应上抛错误")
	}
	if len(fx.scheduled) != 0 {
		t.Fatalf("失败的安排不应被记录: %v", fx.scheduled)
	}
}

// TestAvatarSweepContextCancel ctx 取消立即返回，不再继续推进批次。
func TestAvatarSweepContextCancel(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-30 * 24 * time.Hour)
	files := make([]File, 0, 4)
	for i := 1; i <= 4; i++ {
		files = append(files, avatarRowAt(avatarID(i), old, nil))
	}
	ctx, cancel := context.WithCancel(context.Background())
	scheduled := 0
	err := avatarSweepLoop(ctx, avatarSweepTotalCap, 2, now, map[string]struct{}{},
		func(_ context.Context, limit int, _ time.Time, _ string) ([]File, error) {
			if len(files) == 0 {
				return nil, nil
			}
			out := files[:limit]
			files = files[len(out):]
			return out, nil
		},
		func(_ context.Context, _ string, _ time.Time) error {
			scheduled++
			cancel() // 第一次安排后就取消
			return nil
		},
		func(_ context.Context, _ string) error { return nil })
	if err == nil {
		t.Fatal("ctx 取消后应返回取消错误")
	}
	if scheduled != 1 {
		t.Fatalf("取消后不应继续处理，实际安排了 %d 个", scheduled)
	}
}

// TestAvatarSweepNoRefsWiredSkip 服务未装配引用来源时的口径：孤儿清理直接
// 跳过（返回 nil）、ScheduleAvatarExpiry 拒绝——绝不把「查不到引用」当
// 「没有引用」（部分单测环境如此，生产装配恒注入）。
func TestAvatarSweepNoRefsWiredSkip(t *testing.T) {
	s := &service{log: zerolog.Nop()}
	if err := s.RunAvatarOrphanSweep(context.Background()); err != nil {
		t.Fatalf("未装配引用来源时孤儿清理应跳过: %v", err)
	}
	if err := s.ScheduleAvatarExpiry(context.Background(), "01960000-0000-7000-8000-000000000001", avatarID(1)); err == nil {
		t.Fatal("未装配引用来源时安排过期应拒绝")
	}
}

// failingRefSource 是恒失败的引用来源（引用状态不明时放弃整轮的用例）。
type failingRefSource struct{}

func (failingRefSource) ReferencedAvatarFileIDs(context.Context) (map[string]struct{}, error) {
	return nil, errFileNotFound
}

// TestAvatarSweepRefQueryFailAborts 任一引用来源查询失败即放弃整轮：
// 误清一个在用头像的代价远大于晚一小时清理。（ScheduleAvatarExpiry 在引用
// 查询失败时同样拒绝，该路径要连库，由集成测试覆盖。）
func TestAvatarSweepRefQueryFailAborts(t *testing.T) {
	s := &service{log: zerolog.Nop(), avatarRefs: []AvatarRefSource{failingRefSource{}}}
	if err := s.RunAvatarOrphanSweep(context.Background()); err == nil {
		t.Fatal("引用查询失败应放弃整轮")
	}
}
