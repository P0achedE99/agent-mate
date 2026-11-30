package file

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 过期判定的单测：7 天保留期的口径（各用途、刚到期、未到期、已标记）与
// 11309 错误形状。清理任务的批量语义（先删后标、失败跳过、标记失败中断）
// 在 TestExpireBatchSemantics。

func mediaFixture(purpose string, createdAgo time.Duration) *File {
	created := time.Now().UTC().Add(-createdAgo)
	f := &File{
		ID:        "01990000-0000-7000-8000-00000000e001",
		Purpose:   purpose,
		CreatedAt: created,
	}
	// 写入路径（expiryAtFor）对 image/video/audio/document 都写保留期，
	// avatar 不写；fixture 按同一口径落列，模拟迁移 000069 之后的行
	if purpose != "avatar" {
		t := created.Add(MediaRetention)
		f.ExpiresAt = &t
	}
	return f
}

// TestMediaRetentionValue 保留期是固定口径：7 天（与契约描述一致）。
func TestMediaRetentionValue(t *testing.T) {
	if MediaRetention != 7*24*time.Hour {
		t.Fatalf("MediaRetention 应为 7 天，实际 %v", MediaRetention)
	}
}

// TestFileExpiresAt 各用途的预计过期时刻：写入时 image/video/audio/document
// 都带 7 天保留期，avatar 不带；长期保留（知识库文档，MarkPersistent 后）
// 的行 expires_at 为 NULL。
func TestFileExpiresAt(t *testing.T) {
	cases := []struct {
		purpose string
		wantNil bool
	}{
		{"image", false},
		{"video", false},
		{"audio", false},
		{"document", false},
		{"avatar", true},
	}
	for _, tc := range cases {
		f := mediaFixture(tc.purpose, 0)
		got := f.expiresAt()
		if tc.wantNil {
			if got != nil {
				t.Fatalf("%s 用途的 expires_at 应为 nil，得到 %v", tc.purpose, got)
			}
			continue
		}
		if got == nil {
			t.Fatalf("%s 用途的 expires_at 不应为 nil", tc.purpose)
		}
		if !got.Equal(f.CreatedAt.Add(MediaRetention)) {
			t.Fatalf("%s 用途的 expires_at 应为上传时间 + 7 天，得到 %v", tc.purpose, got)
		}
	}
	// 知识库引用的文档（长期保留）与头像一样不过期
	kbDoc := mediaFixture("document", 0)
	kbDoc.ExpiresAt = nil
	if kbDoc.expiresAt() != nil {
		t.Fatal("长期保留的文档 expires_at 应为 nil")
	}
	// 写入口径：avatar 无保留期，其余用途都有
	now := time.Now().UTC()
	if expiryAtFor("avatar", now) != nil {
		t.Fatal("avatar 写入时不应带保留期")
	}
	for _, p := range []string{"image", "video", "audio", "document"} {
		if expiryAtFor(p, now) == nil {
			t.Fatalf("%s 写入时应带保留期", p)
		}
	}
}

// TestFileExpiredByTime 时间口径的过期判定：过线即过期（不等清理任务），
// 已写清理标记的同样视为过期；长期保留（expires_at 为 NULL）与头像永不过期。
func TestFileExpiredByTime(t *testing.T) {
	cases := []struct {
		name    string
		purpose string
		ago     time.Duration
		marked  bool
		want    bool
	}{
		{"图片 8 天前已过线", "image", 8 * 24 * time.Hour, false, true},
		{"图片 6 天前未过线", "image", 6 * 24 * time.Hour, false, false},
		{"视频 8 天前已过线", "video", 8 * 24 * time.Hour, false, true},
		{"音频 8 天前已过线", "audio", 8 * 24 * time.Hour, false, true},
		{"对话文档 8 天前已过线", "document", 8 * 24 * time.Hour, false, true},
		{"头像 8 天前不受保留期约束", "avatar", 8 * 24 * time.Hour, false, false},
		{"已写清理标记的媒体视为过期", "image", time.Hour, true, true},
	}
	for _, tc := range cases {
		f := mediaFixture(tc.purpose, tc.ago)
		if tc.marked {
			marked := time.Now().UTC()
			f.ExpiredAt = &marked
		}
		if got := f.expiredByTime(); got != tc.want {
			t.Fatalf("%s：expiredByTime 应为 %v，得到 %v", tc.name, tc.want, got)
		}
	}
	// 长期保留（知识库文档，expires_at 为 NULL）不受时间约束
	kbDoc := mediaFixture("document", 8*24*time.Hour)
	kbDoc.ExpiresAt = nil
	if kbDoc.expiredByTime() {
		t.Fatal("长期保留的文档不应按时间过期")
	}
}

// TestFileToInfoExpired 元数据 DTO 的 expires_at / expired 投影：过期文件
// 的 Expired 取自清理标记；未过期媒体为 false、文档恒 false。
func TestFileToInfoExpired(t *testing.T) {
	old := mediaFixture("image", 8*24*time.Hour)
	if info := old.toInfo(); info.Expired || info.ExpiresAt == nil {
		t.Fatalf("已过线未标记的文件 Expired 应为 false（清理标记未写）、expires_at 应有值，得到 %v/%v", info.Expired, info.ExpiresAt)
	}
	marked := mediaFixture("image", 8*24*time.Hour)
	at := marked.CreatedAt.Add(MediaRetention).Add(time.Hour)
	marked.ExpiredAt = &at
	info := marked.toInfo()
	if !info.Expired {
		t.Fatal("已写清理标记的文件 Expired 应为 true")
	}
	// 长期保留的知识库文档：expires_at 投影为 null、未过期
	kbDoc := mediaFixture("document", 8*24*time.Hour)
	kbDoc.ExpiresAt = nil
	if info := kbDoc.toInfo(); info.Expired || info.ExpiresAt != nil {
		t.Fatalf("长期保留文档 Expired 应为 false、expires_at 应为 nil，得到 %v/%v", info.Expired, info.ExpiresAt)
	}
}

// TestEnsureAliveErrorShape 过期文件的访问错误形状：业务码 11309、HTTP 410，
// 文案与契约一致。
func TestEnsureAliveErrorShape(t *testing.T) {
	f := mediaFixture("image", 8*24*time.Hour)
	err := f.ensureAlive()
	if err == nil {
		t.Fatal("已过线的文件应被拦截")
	}
	be := errs.From(err)
	if be.Code != 11309 || be.HTTP != http.StatusGone {
		t.Fatalf("应为 410/11309，得到 %d/%d", be.HTTP, be.Code)
	}
	if be.UserMsg != "文件已过期（对话里的图片、视频、语音与文档附件只保留 7 天）" {
		t.Fatalf("文案不符: %s", be.UserMsg)
	}
	alive := mediaFixture("image", time.Hour)
	if err := alive.ensureAlive(); err != nil {
		t.Fatalf("未过期的文件不应被拦截: %v", err)
	}
}

// expireLoopFixture 是 TestExpireLoopSemantics 的记录式装置：fetch 从固定
// 的文件清单按键集分页取数，remove/mark/onSkip 记录调用。
type expireLoopFixture struct {
	files     []File // 全量待清理清单（fetch 按游标从这里取）
	batchSize int
	removed   []string
	marked    []string
	skipped   []string
	cursors   []string // fetch 收到的游标（"created|id" 形状，首个为空）
	fetchErr  error
	removeErr func(key string) bool // 返回 true 表示这次删除失败
	markErr   func(id string) bool  // 返回 true 表示这次标记失败
}

func (fx *expireLoopFixture) fetch(_ context.Context, limit int, afterCreated time.Time, afterID string) ([]File, error) {
	if fx.fetchErr != nil {
		return nil, fx.fetchErr
	}
	cursor := "|"
	if !afterCreated.IsZero() {
		cursor = afterCreated.Format(time.RFC3339Nano) + "|" + afterID
	}
	fx.cursors = append(fx.cursors, cursor)
	out := make([]File, 0, limit)
	passed := afterCreated.IsZero()
	for i := range fx.files {
		f := &fx.files[i]
		if !passed {
			if f.CreatedAt.After(afterCreated) || (f.CreatedAt.Equal(afterCreated) && f.ID > afterID) {
				passed = true
			} else {
				continue
			}
		}
		if passed {
			out = append(out, *f)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (fx *expireLoopFixture) remove(_ context.Context, key string) error {
	if fx.removeErr != nil && fx.removeErr(key) {
		return errors.New("minio 不可达")
	}
	fx.removed = append(fx.removed, key)
	return nil
}

func (fx *expireLoopFixture) mark(_ context.Context, id string, _ time.Time) error {
	if fx.markErr != nil && fx.markErr(id) {
		return errors.New("数据库不可达")
	}
	fx.marked = append(fx.marked, id)
	return nil
}

func (fx *expireLoopFixture) onSkip(fileID string, _ error) { fx.skipped = append(fx.skipped, fileID) }

// run 驱动一轮（cap 可调）。
func (fx *expireLoopFixture) run(t *testing.T, cap int) error {
	t.Helper()
	return expireLoop(context.Background(), cap, fx.batchSize, time.Now().UTC(),
		fx.fetch, fx.remove, fx.mark, fx.onSkip)
}

// TestExpireLoopSemantics 清理任务主循环的语义：
//   - 先删对象、后写标记（顺序不能反）；
//   - 删对象失败该文件不标记、键集分页越过它继续清后面的（不饿死）；
//   - 写标记失败收集起来继续处理，结尾汇总返回；
//   - 单轮总上限生效；取不满一批即收尾；游标按 (created_at, id) 前进。
func TestExpireLoopSemantics(t *testing.T) {
	mkFiles := func(n int) []File {
		base := time.Now().UTC().Add(-48 * time.Hour)
		out := make([]File, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, File{
				ID:        fmt.Sprintf("f%03d", i),
				ObjectKey: fmt.Sprintf("k%03d", i),
				CreatedAt: base.Add(time.Duration(i) * time.Second),
			})
		}
		return out
	}

	// 正常路径：先删后标、顺序正确、取不满一批即收尾
	{
		fx := &expireLoopFixture{files: mkFiles(5), batchSize: 500}
		if err := fx.run(t, 5000); err != nil {
			t.Fatalf("正常路径不应报错: %v", err)
		}
		if len(fx.marked) != 5 || len(fx.removed) != 5 {
			t.Fatalf("5 个文件都应删+标，得到删 %v 标 %v", fx.removed, fx.marked)
		}
		if fx.removed[0] != "k000" || fx.marked[0] != "f000" {
			t.Fatalf("应先删后标，得到 %v / %v", fx.removed, fx.marked)
		}
		if len(fx.cursors) != 1 || fx.cursors[0] != "|" {
			t.Fatalf("首批游标应为空（扫全量），得到 %v", fx.cursors)
		}
	}

	// 删除失败不饿死：k001 持续失败，后面的照常清（同一批与跨批都是）
	{
		fx := &expireLoopFixture{files: mkFiles(7), batchSize: 3}
		fx.removeErr = func(key string) bool { return key == "k001" }
		if err := fx.run(t, 5000); err != nil {
			t.Fatalf("删除失败不应报错: %v", err)
		}
		if len(fx.skipped) != 1 || fx.skipped[0] != "f001" {
			t.Fatalf("只有 f001 应被跳过，得到 %v", fx.skipped)
		}
		if len(fx.marked) != 6 {
			t.Fatalf("其余 6 个都应被标记，得到 %v", fx.marked)
		}
		if fx.marked[len(fx.marked)-1] != "f006" {
			t.Fatalf("队尾的 f006 不应被队首的失败挡住，得到 %v", fx.marked)
		}
		// 键集分页确实前进（3+3+1 三批，游标单调推进）
		if len(fx.cursors) != 3 {
			t.Fatalf("7 个文件 batch=3 应取 3 批，得到 %d 批（游标 %v）", len(fx.cursors), fx.cursors)
		}
	}

	// 标记失败：收集继续、结尾汇总返回
	{
		fx := &expireLoopFixture{files: mkFiles(4), batchSize: 500}
		fx.markErr = func(id string) bool { return id == "f001" }
		err := fx.run(t, 5000)
		var me markErrors
		if !errors.As(err, &me) {
			t.Fatalf("应返回 markErrors，得到 %v", err)
		}
		if len(me) != 1 {
			t.Fatalf("应汇总 1 个标记错误，得到 %d", len(me))
		}
		if len(fx.marked) != 3 {
			t.Fatalf("标记失败不应中断整批，其余 3 个应被标记，得到 %v", fx.marked)
		}
	}

	// 单轮总上限：清到 cap 即停，游标停在最后一个已处理文件
	{
		fx := &expireLoopFixture{files: mkFiles(10), batchSize: 500}
		if err := fx.run(t, 4); err != nil {
			t.Fatalf("上限内不应报错: %v", err)
		}
		if len(fx.marked) != 4 {
			t.Fatalf("总上限 4 应只清 4 个，得到 %v", fx.marked)
		}
	}

	// ctx 取消：立即返回 ctx 错误
	{
		fx := &expireLoopFixture{files: mkFiles(5), batchSize: 500}
		ctx, cancel := context.WithCancel(context.Background())
		fx.removeErr = func(string) bool { cancel(); return false }
		err := expireLoop(ctx, 5000, fx.batchSize, time.Now().UTC(),
			fx.fetch, fx.remove, fx.mark, fx.onSkip)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消后应返回 ctx 错误，得到 %v", err)
		}
	}
}

// TestContentDispositionHeader Content-Disposition 头的构造：ASCII 兜底名
// 与 RFC 5987 的 filename* 并存；中文名在兜底名中被清空（落回 file），
// 在 filename* 中按百分号编码保留；纯 ASCII 名两处一致；引号不逃出头部。
func TestContentDispositionHeader(t *testing.T) {
	cases := []struct {
		name string
		kind string
		want string
	}{
		{"photo.png", "inline", `inline; filename="photo.png"; filename*=UTF-8''photo.png`},
		{"截图 2024.png", "attachment",
			`attachment; filename="2024.png"; filename*=UTF-8''%E6%88%AA%E5%9B%BE%202024.png`},
		{`a"b.png`, "attachment",
			`attachment; filename="a_b.png"; filename*=UTF-8''a%22b.png`},
	}
	for _, tc := range cases {
		if got := contentDisposition(tc.kind, tc.name); got != tc.want {
			t.Fatalf("头不符（%q）:\n 得到 %s\n 想要 %s", tc.name, got, tc.want)
		}
	}
	// 纯非 ASCII 主名：兜底名只剩 ASCII 的扩展名部分
	if got := contentDisposition("attachment", "截图.png"); !strings.HasPrefix(got, `attachment; filename=".png"; filename*=UTF-8''`) {
		t.Fatalf("纯非 ASCII 主名的兜底名应只剩扩展名，得到 %s", got)
	}
}
