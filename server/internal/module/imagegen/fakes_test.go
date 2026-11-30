package imagegen

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/media"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// errsNoProvider 模拟渠道模块「该能力没有可用渠道」的 404 业务错误
// （与 providers 的 errNoProvider 同码同义，此处独立构造避免依赖其内部符号）。
func errsNoProvider() error {
	return errs.New(11205, 404, "该能力还没有可用的服务渠道")
}

// ---- 单元测试的假实现：不连数据库、不调外部服务、不产生真实费用 ----

var (
	testUserID = "01960000-0000-7000-8000-000000000201"
	testJobID  = "01960000-0000-7000-8000-000000000202"
	testFileID = "01960000-0000-7000-8000-000000000203"
	fixedTime  = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
)

// errRowGoneBoom 与 repo 的 errRowGone 同义：假实现用它模拟「行已不是 running」。
var errRowGoneBoom = errors.New("生图任务已被并发修改")

// fakeStore 实现 store。行为可配置，调用被记录供断言。
type fakeStore struct {
	jobs map[string]ImageJob

	// 配置区
	activeCount int        // CountActive 的返回值（默认按 jobs 现算）
	claimOut    []ImageJob // ClaimBatch 的返回值（nil 表示按 jobs 现算：取 pending）
	succeedErr  error      // MarkSucceeded 的注入错误（模拟并发取消）
	getErr      error      // GetByID 的注入错误（模拟数据库故障）

	// 记录区
	claimedBatches int
	markTimeouts   []time.Time // 每次超时清理的 before 参数
	timeoutMsg     string
	succeeded      []string // 成功落库的任务 ID
	appliedMarks   []string // 头像落库标记写过的任务 ID
	failedMsgs     map[string]string
	canceled       []string
	deletedPending []string
	deletedDone    []string
}

func newFakeStore() *fakeStore {
	return &fakeStore{jobs: map[string]ImageJob{}, failedMsgs: map[string]string{}}
}

func (f *fakeStore) Create(_ context.Context, j *ImageJob) error {
	if j.ID == "" {
		j.ID = testID(len(f.jobs) + 1)
	}
	f.jobs[j.ID] = *j
	return nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*ImageJob, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID {
		return nil, nil // 别人的或不存在，不区分
	}
	return &j, nil
}

func (f *fakeStore) List(_ context.Context, userID, status string, offset, limit int) ([]ImageJob, int64, error) {
	var all []ImageJob
	for _, j := range f.jobs {
		if j.UserID == userID && (status == "" || j.Status == status) {
			all = append(all, j)
		}
	}
	total := int64(len(all))
	if offset >= len(all) {
		return nil, total, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], total, nil
}

func (f *fakeStore) DeletePending(_ context.Context, userID, id string) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID || j.Status != StatusPending {
		return false, nil
	}
	delete(f.jobs, id)
	f.deletedPending = append(f.deletedPending, id)
	return true, nil
}

func (f *fakeStore) DeleteFinished(_ context.Context, userID, id string) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID || !isTerminalStatus(j.Status) {
		return false, nil
	}
	delete(f.jobs, id)
	f.deletedDone = append(f.deletedDone, id)
	return true, nil
}

func (f *fakeStore) CancelRunning(_ context.Context, userID, id string, now time.Time) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID || j.Status != StatusRunning {
		return false, nil
	}
	j.Status = StatusCanceled
	j.CompletedAt = &now
	f.jobs[id] = j
	f.canceled = append(f.canceled, id)
	return true, nil
}

func (f *fakeStore) CountActive(_ context.Context, userID string) (int64, error) {
	if f.activeCount > 0 {
		return int64(f.activeCount), nil
	}
	var n int64
	for _, j := range f.jobs {
		if j.UserID == userID && (j.Status == StatusPending || j.Status == StatusRunning) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ClaimBatch(_ context.Context, now time.Time, _ int) ([]ImageJob, error) {
	f.claimedBatches++
	if f.claimOut != nil {
		out := f.claimOut
		f.claimOut = nil
		for i := range out {
			out[i].Status = StatusRunning
			out[i].Attempts++
			t := now
			out[i].ClaimedAt = &t
			f.jobs[out[i].ID] = out[i]
		}
		return out, nil
	}
	var out []ImageJob
	for id, j := range f.jobs {
		if j.Status == StatusPending && j.UserID != "" {
			j.Status = StatusRunning
			j.Attempts++
			t := now
			j.ClaimedAt = &t
			f.jobs[id] = j
			out = append(out, j)
			break // 假实现一轮只领一个，够用
		}
	}
	return out, nil
}

func (f *fakeStore) MarkTimeout(_ context.Context, before time.Time, msg string, _ time.Time) (int64, error) {
	f.markTimeouts = append(f.markTimeouts, before)
	f.timeoutMsg = msg
	return 0, nil
}

func (f *fakeStore) MarkSucceeded(_ context.Context, id string, upd SuccessUpdate) error {
	if f.succeedErr != nil {
		return f.succeedErr
	}
	j, ok := f.jobs[id]
	if !ok || j.Status != StatusRunning {
		return errRowGoneBoom
	}
	j.Status = StatusSucceeded
	j.ImageFileID = &upd.ImageFileID
	j.RevisedPrompt = upd.RevisedPrompt
	j.DurationMS = &upd.DurationMS
	j.CompletedAt = &upd.CompletedAt
	f.jobs[id] = j
	f.succeeded = append(f.succeeded, id)
	return nil
}

func (f *fakeStore) MarkFailed(_ context.Context, id, msg string, _ time.Time) error {
	j, ok := f.jobs[id]
	if !ok || j.Status != StatusRunning {
		return errRowGoneBoom
	}
	j.Status = StatusFailed
	j.ErrorMessage = &msg
	f.jobs[id] = j
	f.failedMsgs[id] = msg
	return nil
}

// ---- 头像回调的内存实现（avatarStore）：applyAvatar 的标记与失败原因
// 在单测里也走真实路径。----

// MarkAvatarApplied 实现 avatarStore。
func (f *fakeStore) MarkAvatarApplied(_ context.Context, id string, at time.Time) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.AgentID == nil {
		return false, nil
	}
	j.AvatarAppliedAt = &at
	f.jobs[id] = j
	f.appliedMarks = append(f.appliedMarks, id)
	return true, nil
}

// SetAvatarApplyError 实现 avatarStore。
func (f *fakeStore) SetAvatarApplyError(_ context.Context, id, msg string) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.AgentID == nil {
		return false, nil
	}
	j.ErrorMessage = &msg
	f.jobs[id] = j
	return true, nil
}

// fakeChannels 实现 ChannelGateway。行为可配置，调用被记录供断言。
type fakeChannels struct {
	channel *Channel            // ResolveImageChannel（默认解析）的返回值
	err     error               // ResolveImageChannel 的注入错误
	byID    map[string]*Channel // ResolveImageChannelByID 的返回值（渠道 ID → 渠道）
	byIDErr error               // ResolveImageChannelByID 的注入错误（模拟资格不通过）
	stored  map[string]*Channel // ResolveStoredChannel 的返回值（渠道 ID → 渠道）

	// 记录区
	defaultCalls int      // 默认解析被调用的次数
	byIDCalls    []string // 按 ID 解析请求过的渠道 ID
	storedCalls  []string // 执行期取渠道请求过的渠道 ID
}

func (f *fakeChannels) ResolveImageChannel(_ context.Context, _ string) (*Channel, error) {
	f.defaultCalls++
	return f.channel, f.err
}

func (f *fakeChannels) ResolveImageChannelByID(_ context.Context, _ string, providerID string) (*Channel, error) {
	f.byIDCalls = append(f.byIDCalls, providerID)
	if f.byIDErr != nil {
		return nil, f.byIDErr
	}
	if ch, ok := f.byID[providerID]; ok {
		return ch, nil
	}
	return nil, errs.ErrNotFound.WithDetail("渠道不存在")
}

func (f *fakeChannels) ResolveStoredChannel(_ context.Context, _ string, providerID string) (*Channel, error) {
	f.storedCalls = append(f.storedCalls, providerID)
	if ch, ok := f.stored[providerID]; ok {
		return ch, nil
	}
	return nil, errs.ErrNotFound.WithDetail("渠道不存在")
}

// fakeFiles 实现 FileStore。
type fakeFiles struct {
	saved         []string // 登记过的文件 ID
	deleted       []string // 删除过的文件 ID
	files         map[string]StoredFile
	getErr        error
	presign       string
	presignExpiry *time.Time // 随预签名结果带回的文件预计过期时刻
	presignGone   bool       // 置真时 Presign 返回 410（模拟文件已过期被清理）
	headroomErr   error      // 置非 nil 时额度预检失败（模拟存储已满）
	headroomCalls []int64    // 预检收到的估算量（断言拦截点用了估算）
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{files: map[string]StoredFile{}, presign: "https://oss.example.test/presigned/"}
}

// CheckStorageHeadroom 实现 FileStore 的只读预检；记录估算量便于断言。
func (f *fakeFiles) CheckStorageHeadroom(_ context.Context, _ string, estimateBytes int64) error {
	f.headroomCalls = append(f.headroomCalls, estimateBytes)
	if f.headroomErr != nil {
		return f.headroomErr
	}
	return nil
}

func (f *fakeFiles) SaveBytes(_ context.Context, _ string, purpose, _ string, _ []byte) (*StoredFile, error) {
	id := testID(len(f.saved) + 10)
	f.saved = append(f.saved, id)
	sf := StoredFile{ID: id, MimeType: "image/png", Purpose: purpose}
	f.files[id] = sf
	return &sf, nil
}

func (f *fakeFiles) Get(_ context.Context, _ string, fileID string) (*StoredFile, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if sf, ok := f.files[fileID]; ok {
		return &sf, nil
	}
	// 预置的参考图：归属当前用户、purpose=image
	return &StoredFile{ID: fileID, MimeType: "image/png", Purpose: "image"}, nil
}

func (f *fakeFiles) Presign(_ context.Context, _, fileID string, _ time.Duration) (*PresignedFile, error) {
	if f.presignGone {
		return nil, errs.New(11309, http.StatusGone, "文件已过期")
	}
	return &PresignedFile{URL: f.presign + fileID, ExpiresAt: f.presignExpiry}, nil
}

func (f *fakeFiles) Delete(_ context.Context, _, fileID string) error {
	f.deleted = append(f.deleted, fileID)
	delete(f.files, fileID)
	return nil
}

// fakeUsage 实现 UsageSink，记录收到的条目。
type fakeUsage struct{ entries []usagex.Entry }

func (f *fakeUsage) Record(e usagex.Entry) { f.entries = append(f.entries, e) }

// fakeGateway 实现 imageGateway。
type fakeGateway struct {
	resp   *media.ImageResponse
	genErr error
	bytes  []byte
	b64Err error

	genReq   []media.GenerateRequest
	editReq  []media.EditRequest
	imgCalls int
}

func (f *fakeGateway) Generate(_ context.Context, req media.GenerateRequest) (*media.ImageResponse, error) {
	f.genReq = append(f.genReq, req)
	return f.resp, f.genErr
}

func (f *fakeGateway) Edit(_ context.Context, req media.EditRequest) (*media.ImageResponse, error) {
	f.editReq = append(f.editReq, req)
	return f.resp, f.genErr
}

func (f *fakeGateway) ImageBytes(_ context.Context, _ media.ImageResult) ([]byte, error) {
	f.imgCalls++
	if f.b64Err != nil {
		return nil, f.b64Err
	}
	return f.bytes, nil
}

// stubVerifier 永远通过，身份固定为指定用户。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: testID(9)}, nil
}

// testID 按序号生成稳定合法的 uuid 字符串。
func testID(n int) string {
	u := uuid.MustParse("01960000-0000-7000-8000-000000000000")
	u[15] = byte(n)
	return u.String()
}
