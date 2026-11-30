package voicenote

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 单元测试的假实现：内存版 store 与三个网关，语义与真实 SQL 对齐
//（领取条件更新、结果落库带领取时间条件等）；真正的 SQL 行为由集成测试验证。

// fixedTime 是全部单测共用的固定时钟。
var fixedTime = time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)

// nopLogger 给测试一个安静日志。
func nopLogger() zerolog.Logger { return zerolog.Nop() }

// fakeStore 是 store 的内存实现，模拟与真实 SQL 相同的状态机语义。
type fakeStore struct {
	mu      sync.Mutex
	notes   map[string]*VoiceNote
	segs    map[string][]VoiceNoteSegment // noteID → 段（按 position 排序）
	minutes map[string]*VoiceNoteMinute   // noteID → 纪要（一篇速记最多一份）
}

func newFakeStore() *fakeStore {
	return &fakeStore{notes: map[string]*VoiceNote{}, segs: map[string][]VoiceNoteSegment{},
		minutes: map[string]*VoiceNoteMinute{}}
}

func (f *fakeStore) note(noteID string) *VoiceNote {
	if n, ok := f.notes[noteID]; ok {
		cp := *n
		return &cp
	}
	return nil
}

func (f *fakeStore) InsertNote(_ context.Context, note *VoiceNote, segments []VoiceNoteSegment) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *note
	f.notes[note.ID] = &cp
	out := make([]VoiceNoteSegment, 0, len(segments))
	for _, s := range segments {
		out = append(out, s)
	}
	f.segs[note.ID] = out
	return nil
}

func (f *fakeStore) GetNote(_ context.Context, userID, noteID string) (*VoiceNote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.notes[noteID]
	if !ok || n.UserID != userID {
		return nil, errRowGone
	}
	cp := *n
	cp.HasMinutes = f.minutes[noteID] != nil // 与真实 repo 的 EXISTS 投影对齐
	return &cp, nil
}

func (f *fakeStore) ListSegments(_ context.Context, noteID string) ([]VoiceNoteSegment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	segs := f.segs[noteID]
	out := make([]VoiceNoteSegment, len(segs))
	copy(out, segs)
	return out, nil
}

func (f *fakeStore) List(_ context.Context, userID string, fl ListFilter, page, pageSize int) ([]VoiceNote, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []VoiceNote
	for _, n := range f.notes {
		if n.UserID != userID {
			continue
		}
		if fl.Status != "" && n.Status != fl.Status {
			continue
		}
		if fl.Q != "" && !strings.Contains(n.Title, fl.Q) && !strings.Contains(n.Text, fl.Q) {
			continue
		}
		if fl.Tag != "" {
			hit := false
			for _, t := range n.Tags {
				if t == fl.Tag {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		all = append(all, *n)
	}
	for i := range all {
		all[i].HasMinutes = f.minutes[all[i].ID] != nil // 与真实 repo 的投影对齐
	}
	total := int64(len(all))
	if page < 1 || pageSize <= 0 || int64((page-1)*pageSize) >= total {
		return nil, total, nil
	}
	end := page * pageSize
	if end > len(all) {
		end = len(all)
	}
	return all[(page-1)*pageSize : end], total, nil
}

// updateFieldNames 列出 UpdateFields 会出现的列名，避免 map 反射。
var updateFieldNames = []string{
	"title", "text", "tags", "updated_at",
	"refine_status", "refine_instruction", "refine_error", "refine_attempts", "refine_claimed_at", "refined_text",
}

func (f *fakeStore) UpdateFields(_ context.Context, userID, noteID string, fields map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.notes[noteID]
	if !ok || n.UserID != userID {
		return errRowGone
	}
	for k, v := range fields {
		switch k {
		case "title":
			n.Title = v.(string)
		case "text":
			n.Text = v.(string)
		case "tags":
			n.Tags = v.(TagList)
		case "updated_at":
			n.UpdatedAt = v.(time.Time)
		case "refine_status":
			n.RefineStatus = v.(string)
		case "refine_instruction":
			// Refine 路径写非空 string，其余场景写 nil/*string
			switch val := v.(type) {
			case string:
				n.RefineInstruction = &val
			case *string:
				n.RefineInstruction = val
			case nil:
				n.RefineInstruction = nil
			default:
				return fmt.Errorf("refine_instruction 列类型不支持: %T", v)
			}
		case "refine_error":
			if s, ok := v.(*string); ok {
				n.RefineError = s
			} else {
				n.RefineError = nil
			}
		case "refine_attempts":
			if i, ok := v.(int); ok {
				n.RefineAttempts = i
			} else {
				n.RefineAttempts++ // gorm.Expr("refine_attempts + 1") 的等价语义
			}
		case "refine_claimed_at":
			if p, ok := v.(*time.Time); ok {
				n.RefineClaimedAt = p
			} else {
				n.RefineClaimedAt = nil
			}
		case "refined_text":
			if p, ok := v.(*string); ok {
				n.RefinedText = p
			} else {
				n.RefinedText = nil
			}
		default:
			return fmt.Errorf("fakeStore 不认识的更新列: %s（合法列: %v）", k, updateFieldNames)
		}
	}
	return nil
}

func (f *fakeStore) DeleteNote(_ context.Context, userID, noteID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.notes[noteID]
	if !ok || n.UserID != userID {
		return nil, errRowGone
	}
	segs := f.segs[noteID]
	fileIDs := make([]string, 0, len(segs))
	for _, s := range segs {
		fileIDs = append(fileIDs, s.FileID)
	}
	delete(f.notes, noteID)
	delete(f.segs, noteID)
	delete(f.minutes, noteID) // 删除速记连带删纪要（与真实 repo 的同事务级联对齐）
	return fileIDs, nil
}

// ---- 会议纪要（S17）的数据访问假实现 ----

// GetMinutes 取本人速记的纪要；非本人或没有返回 errRowGone。
func (f *fakeStore) GetMinutes(_ context.Context, userID, noteID string) (*VoiceNoteMinute, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.minutes[noteID]
	if !ok || m.UserID != userID {
		return nil, errRowGone
	}
	cp := *m
	return &cp, nil
}

// UpsertMinutes 覆盖写（一篇速记一份，语义与真实 repo 的先更新后插入对齐）。
func (f *fakeStore) UpsertMinutes(_ context.Context, m *VoiceNoteMinute) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.notes[m.VoiceNoteID]; !ok || f.notes[m.VoiceNoteID].UserID != m.UserID {
		return errRowGone
	}
	cp := *m
	if _, exists := f.minutes[m.VoiceNoteID]; exists {
		cp.CreatedAt = f.minutes[m.VoiceNoteID].CreatedAt // 覆盖不改变创建时间
	}
	f.minutes[m.VoiceNoteID] = &cp
	return nil
}

// DeleteMinutes 删除本人速记的纪要；没有纪要返回 errRowGone。
func (f *fakeStore) DeleteMinutes(_ context.Context, userID, noteID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.minutes[noteID]
	if !ok || m.UserID != userID {
		return errRowGone
	}
	delete(f.minutes, noteID)
	return nil
}

// ClaimTranscribe 模拟条件更新：pending → transcribing，返回领取的行。
func (f *fakeStore) ClaimTranscribe(_ context.Context, now time.Time, limit int) ([]claimRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now = dbTime(now)
	var out []claimRow
	for _, n := range f.notes {
		if len(out) >= limit {
			break
		}
		if n.Status != StatusPending {
			continue
		}
		n.Status = StatusTranscribing
		n.ClaimedAt = &now
		out = append(out, claimRow{ID: n.ID, UserID: n.UserID, ClaimedAt: &now})
	}
	return out, nil
}

// ClaimRefine 模拟条件更新：pending → processing。
func (f *fakeStore) ClaimRefine(_ context.Context, now time.Time, limit int) ([]claimRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now = dbTime(now)
	var out []claimRow
	for _, n := range f.notes {
		if len(out) >= limit {
			break
		}
		if n.RefineStatus != RefinePending {
			continue
		}
		n.RefineStatus = RefineProcessing
		n.RefineClaimedAt = &now
		out = append(out, claimRow{ID: n.ID, UserID: n.UserID, RefineClaimedAt: &now})
	}
	return out, nil
}

func (f *fakeStore) ReleaseStuckTranscribe(_ context.Context, before, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, note := range f.notes {
		if note.Status == StatusTranscribing && note.ClaimedAt != nil && note.ClaimedAt.Before(before) {
			note.Status = StatusPending
			note.ClaimedAt = nil
			note.UpdatedAt = dbTime(now)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ReleaseStuckRefine(_ context.Context, before, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, note := range f.notes {
		if note.RefineStatus == RefineProcessing && note.RefineClaimedAt != nil && note.RefineClaimedAt.Before(before) {
			note.RefineStatus = RefinePending
			note.RefineClaimedAt = nil
			note.UpdatedAt = dbTime(now)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) SaveSegmentResult(_ context.Context, segID, status, text string, errMsg *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, segs := range f.segs {
		for i := range segs {
			if segs[i].ID == segID {
				segs[i].Status = status
				segs[i].Text = text
				segs[i].ErrorMessage = errMsg
				return nil
			}
		}
	}
	return nil
}

func (f *fakeStore) FinishTranscribe(_ context.Context, noteID string, claimedAt time.Time, ok bool, text string, errMsg *string, durationMS int64, finishedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, okNote := f.notes[noteID]
	if !okNote || n.Status != StatusTranscribing || n.ClaimedAt == nil || !n.ClaimedAt.Equal(dbTime(claimedAt)) {
		return false, nil
	}
	now := dbTime(finishedAt)
	n.ClaimedAt = nil
	n.UpdatedAt = now
	if ok {
		n.Status = StatusReady
		n.Text = text
		n.ErrorMessage = nil
		n.DurationMS = durationMS
		n.TranscribedAt = &now
	} else {
		n.Status = StatusFailed
		n.ErrorMessage = errMsg
	}
	return true, nil
}

func (f *fakeStore) FinishRefine(_ context.Context, noteID string, claimedAt time.Time, ok, retry bool, refinedText string, errMsg *string, finishedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, okNote := f.notes[noteID]
	if !okNote || n.RefineStatus != RefineProcessing || n.RefineClaimedAt == nil || !n.RefineClaimedAt.Equal(dbTime(claimedAt)) {
		return false, nil
	}
	now := dbTime(finishedAt)
	n.RefineClaimedAt = nil
	n.UpdatedAt = now
	n.RefineError = errMsg
	switch {
	case ok:
		n.RefineStatus = RefineReady
		n.RefinedText = &refinedText
		n.RefineError = nil
		n.RefineAttempts = 0
	case retry:
		n.RefineStatus = RefinePending
		n.RefineAttempts++
	default:
		n.RefineStatus = RefineFailed
		n.RefineAttempts++
	}
	return true, nil
}

func (f *fakeStore) ResetFailedTranscribe(_ context.Context, userID, noteID string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.notes[noteID]
	if !ok || n.UserID != userID || n.Status != StatusFailed {
		return false, nil
	}
	n.Status = StatusPending
	n.ErrorMessage = nil
	n.ClaimedAt = nil
	n.UpdatedAt = dbTime(now)
	for i := range f.segs[noteID] {
		if f.segs[noteID][i].Status != SegmentDone {
			f.segs[noteID][i].Status = SegmentPending
			f.segs[noteID][i].ErrorMessage = nil
		}
	}
	return true, nil
}

func (f *fakeStore) ResetFailedRefine(_ context.Context, userID, noteID string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.notes[noteID]
	if !ok || n.UserID != userID || n.RefineStatus != RefineFailed {
		return false, nil
	}
	n.RefineStatus = RefinePending
	n.RefineError = nil
	n.RefineAttempts = 0
	n.RefineClaimedAt = nil
	n.UpdatedAt = dbTime(now)
	return true, nil
}

func (f *fakeStore) CountCreatedBetween(_ context.Context, userID string, from, to time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, note := range f.notes {
		if note.UserID == userID && !note.CreatedAt.Before(from) && note.CreatedAt.Before(to) {
			n++
		}
	}
	return n, nil
}

// fakeFiles 是 FileGateway 的内存实现。Get 对不存在的文件返回 404 业务错误，
// 与真实文件模块一致；Delete 可配置部分文件已被删（404）验证尽力而为。
type fakeFiles struct {
	mu      sync.Mutex
	meta    map[string]AudioFileMeta
	audio   map[string][]byte
	deleted []string
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{meta: map[string]AudioFileMeta{}, audio: map[string][]byte{}}
}

func (f *fakeFiles) add(fileID, fileName string, purpose string, audio []byte) {
	f.meta[fileID] = AudioFileMeta{ID: fileID, FileName: fileName, MimeType: "audio/wav", Purpose: purpose}
	f.audio[fileID] = audio
}

func (f *fakeFiles) Get(_ context.Context, _ string, fileID string) (*AudioFileMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.meta[fileID]
	if !ok {
		return nil, errs.ErrNotFound
	}
	return &m, nil
}

func (f *fakeFiles) Download(_ context.Context, _ string, fileID string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.audio[fileID]
	if !ok {
		return nil, errs.ErrNotFound
	}
	return b, nil
}

func (f *fakeFiles) Presign(_ context.Context, _ string, fileID string, _ time.Duration) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.meta[fileID]; !ok {
		return "", errs.ErrNotFound
	}
	return "https://signed.example/" + fileID, nil
}

func (f *fakeFiles) Delete(_ context.Context, _ string, fileID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.meta[fileID]; !ok {
		return errs.ErrNotFound
	}
	delete(f.meta, fileID)
	delete(f.audio, fileID)
	f.deleted = append(f.deleted, fileID)
	return nil
}

// fakeASR 是 ASRGateway 的脚本化假实现：按文件名后缀给文字或失败，并统计
// 每个文件名的调用次数（部分失败续传用例据此断言已完成的段不被重转）。
type fakeASR struct {
	mu    sync.Mutex
	calls map[string]int
	fn    func(filename string, attempt int) (string, error)
}

func newFakeASR(fn func(filename string, attempt int) (string, error)) *fakeASR {
	return &fakeASR{calls: map[string]int{}, fn: fn}
}

func (f *fakeASR) Recognize(_ context.Context, _ string, seg SpeechSegment) (string, error) {
	f.mu.Lock()
	f.calls[seg.Filename]++
	attempt := f.calls[seg.Filename]
	f.mu.Unlock()
	return f.fn(seg.Filename, attempt)
}

// fakeChat 是 ChatGateway 的脚本化假实现，记录收到的提示词供断言。
type fakeChat struct {
	mu      sync.Mutex
	prompts []string // 每次调用的 system+"\x00"+user
	fn      func(system, user string, attempt int) (string, error)
}

func (f *fakeChat) Chat(_ context.Context, _, system, user string) (string, error) {
	f.mu.Lock()
	attempt := len(f.prompts) + 1
	f.prompts = append(f.prompts, system+"\x00"+user)
	f.mu.Unlock()
	return f.fn(system, user, attempt)
}

func (f *fakeChat) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prompts...)
}

// stubVerifier 给 handler 测试固定登录态。
type stubVerifier struct {
	userID string
}

func (s stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: s.userID, DeviceID: "device-test"}, nil
}

// 编译期断言：假实现实现各自接口。
var (
	_ store                = (*fakeStore)(nil)
	_ FileGateway          = (*fakeFiles)(nil)
	_ ASRGateway           = (*fakeASR)(nil)
	_ ChatGateway          = (*fakeChat)(nil)
	_ MinutesGateway       = (*fakeMinutesGw)(nil)
	_ HitCounter           = (*fakeHits)(nil)
	_ TodoCreator          = (*fakeTodoCreator)(nil)
	_ authmw.TokenVerifier = stubVerifier{}
)

// fakeMinutesGw 是纪要生成模型网关的脚本化假实现：返回固定的回复文本或错误，
// 记录收到的提示词与调用次数供断言。
type fakeMinutesGw struct {
	mu     sync.Mutex
	calls  int
	prompt string // 最后一次调用的 system+"\x00"+user
	out    string
	err    error
}

func (f *fakeMinutesGw) ChatWithUsage(_ context.Context, _, system, user string) (string, TokenUsage, error) {
	f.mu.Lock()
	f.calls++
	f.prompt = system + "\x00" + user
	out, err := f.out, f.err
	f.mu.Unlock()
	return out, TokenUsage{InputTokens: 120, OutputTokens: 80, TotalTokens: 200}, err
}

func (f *fakeMinutesGw) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeHits 是 HitCounter 的内存实现：INCR + 首次过期 + 可注入故障。
type fakeHits struct {
	mu   sync.Mutex
	bins map[string]int64
	fail bool // 置 true 模拟 Redis 故障（限流应放行）
}

func newFakeHits() *fakeHits { return &fakeHits{bins: map[string]int64{}} }

func (f *fakeHits) Increment(_ context.Context, key string, _ time.Duration) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return 0, errors.New("redis down")
	}
	f.bins[key]++
	return f.bins[key], nil
}

// fakeTodoCreator 是待办创建窄接口的内存实现：记录收到的草稿，可配置第
// 几次调用失败（部分失败用例）与失败原因。
type fakeTodoCreator struct {
	mu     sync.Mutex
	items  []TodoDraft
	ids    []string
	failAt int // 1 起；0 表示不失败
	err    error
}

func (f *fakeTodoCreator) CreateTodo(_ context.Context, _ string, d TodoDraft) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.items) + 1
	if f.failAt == n {
		if f.err != nil {
			f.items = append(f.items, d)
			return "", f.err
		}
		f.items = append(f.items, d)
		return "", errs.ErrInvalidParams.WithUserMsg("title 不能超过 200 个字符")
	}
	id := fmt.Sprintf("task-%d", n)
	f.items = append(f.items, d)
	f.ids = append(f.ids, id)
	return id, nil
}

// newFixture 组装单测装置：内存 store + 假网关 + 固定时钟。
type fixture struct {
	st    *fakeStore
	files *fakeFiles
	asr   *fakeASR
	chat  *fakeChat
	svc   *Service
}

func newFixture(asrFn func(filename string, attempt int) (string, error), chatFn func(system, user string, attempt int) (string, error)) *fixture {
	st := newFakeStore()
	files := newFakeFiles()
	asr := newFakeASR(asrFn)
	chat := &fakeChat{fn: chatFn}
	svc := NewService(st, files, asr, chat, nopLogger()).withNow(func() time.Time { return fixedTime })
	return &fixture{st: st, files: files, asr: asr, chat: chat, svc: svc}
}

// seedNote 绕过 Create 直接落一篇速记与若干段（构造各种状态用）。
func (f *fixture) seedNote(t *testing.T, userID string, segFiles []string, status, refineStatus string) string {
	t.Helper()
	noteID := fmt.Sprintf("note-%s-%d", userID, len(f.st.notes)+1)
	now := fixedTime.Add(time.Duration(len(f.st.notes)) * time.Second)
	errMsg := status == StatusFailed
	n := &VoiceNote{
		ID: noteID, UserID: userID, Title: "速记 " + noteID,
		Status: status, SegmentCount: len(segFiles),
		RefineStatus: refineStatus, Tags: TagList{},
		CreatedAt: now, UpdatedAt: now,
	}
	if errMsg {
		msg := "旧的失败原因"
		n.ErrorMessage = &msg
	}
	segs := make([]VoiceNoteSegment, 0, len(segFiles))
	for i, fid := range segFiles {
		segs = append(segs, VoiceNoteSegment{
			ID: fmt.Sprintf("%s-seg-%d", noteID, i), VoiceNoteID: noteID, UserID: userID,
			Position: i, FileID: fid, DurationMS: 1000, Status: SegmentPending, CreatedAt: now,
		})
	}
	if err := f.st.InsertNote(context.Background(), n, segs); err != nil {
		t.Fatal(err)
	}
	return noteID
}

// errText 断言业务错误的对外说明包含子串。
func errText(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("期望出错，实际成功")
	}
	return errs.From(err).UserMsg
}
