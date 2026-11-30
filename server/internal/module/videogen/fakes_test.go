package videogen

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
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
	testUserID = "01960000-0000-7000-8000-000000000401"
	testJobID  = "01960000-0000-7000-8000-000000000402"
	testFileID = "01960000-0000-7000-8000-000000000403"
	fixedTime  = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
)

// errRowGoneBoom 与 repo 的 errRowGone 同义：假实现用它模拟「行已不在途」。
var errRowGoneBoom = errors.New("生视频任务已被并发修改")

// mp4Magic 是测试用的合法 MP4 头（ftyp box，Go 嗅探口径同款）。
var mp4Magic = []byte("\x00\x00\x00\x10ftypmp42\x00\x00\x00\x00" + "fake-video-body")

// webmMagic 是测试用的合法 WebM 头（EBML）。
var webmMagic = []byte("\x1A\x45\xDF\xA3\x01\x00\x00\x00fake-video-body")

// fakeStore 实现 store。行为可配置，调用被记录供断言；状态推进语义按
// repo 的条件更新同款实现（条件不命中不动行）。
type fakeStore struct {
	jobs map[string]VideoJob

	// 配置区
	claimOut        []VideoJob // ClaimQueued 的返回值（nil 表示按 jobs 现算）
	dueOut          []VideoJob // DuePolls 的返回值（nil 表示按 jobs 现算）
	getErr          error      // GetByID 的注入错误（模拟数据库故障）
	countErr        error      // CreateJob 的注入错误（模拟数据库故障）
	succeedErr      error      // MarkSucceeded 的注入错误（模拟并发取消）
	queuedJustTaken bool       // DeleteQueued 强制未命中（任务刚被领取）
	activeJustGone  bool       // CancelActive 强制未命中（任务刚被并发收口）
	downloadFails   int        // 前置的网关无关字段不在这里：见 fakeGateway

	// 记录区
	claimedBatches    int
	dueBatches        int
	claimLimits       []int
	claimSinceBefores []time.Time
	queueTimeouts     []time.Time
	runTimeouts       []time.Time
	queueTimeoutMsg   string
	runTimeoutMsg     string
	succeeded         []string
	submitFailedMsgs  map[string]string // 创建远端任务失败的落库信息
	pollFailedMsgs    map[string]string // 轮询终态失败的落库信息
	canceled          []string
	deletedQueued     []string
	deletedDone       []string
	setRemoteIDs      map[string]string
	progressRecs      []progressRec
	pollFailureRecs   []failureRec
}

type progressRec struct {
	id           string
	status       string
	remoteStatus string
	progress     *int
}

type failureRec struct {
	id       string
	failures int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		jobs:             map[string]VideoJob{},
		submitFailedMsgs: map[string]string{},
		pollFailedMsgs:   map[string]string{},
		setRemoteIDs:     map[string]string{},
	}
}

// CreateJob 实现 store：按 repo 的收口语义实现——60 秒去重、每日上限、
// 并发上限与插入在同一“事务”里完成（内存版无并发，语义一致）。撞唯一
// 索引的场景由集成测试覆盖（需要真实 Postgres 的部分唯一索引）。
func (f *fakeStore) CreateJob(_ context.Context, j *VideoJob, dayStart, dedupeSince time.Time) (CreateJobResult, error) {
	if f.countErr != nil {
		return CreateJobResult{}, f.countErr
	}
	if j.ID == "" {
		j.ID = testID(len(f.jobs) + 1)
	}
	// 60 秒去重：同用户同提示词的在途任务
	for _, o := range f.sortedJobs() {
		if o.UserID == j.UserID && o.Prompt == j.Prompt && isActiveStatus(o.Status) &&
			!o.CreatedAt.Before(dedupeSince) {
			c := o
			return CreateJobResult{Duplicate: &c}, nil
		}
	}
	// 每日上限：按自 dayStart 起的创建数计
	var today int64
	for _, o := range f.jobs {
		if o.UserID == j.UserID && !o.CreatedAt.Before(dayStart) {
			today++
		}
	}
	if today >= dailyLimitPerUser {
		return CreateJobResult{}, errDailyLimitReached
	}
	// 并发上限：在途任务数
	var active int64
	for _, o := range f.jobs {
		if o.UserID == j.UserID && isActiveStatus(o.Status) {
			active++
		}
	}
	if active >= maxActiveJobsPerUser {
		return CreateJobResult{}, errActiveLimitReached
	}
	f.jobs[j.ID] = *j
	return CreateJobResult{Created: j}, nil
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*VideoJob, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID {
		return nil, nil // 别人的或不存在，不区分
	}
	return &j, nil
}

func (f *fakeStore) List(_ context.Context, userID, status string, offset, limit int) ([]VideoJob, int64, error) {
	var all []VideoJob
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

func (f *fakeStore) DeleteQueued(_ context.Context, userID, id string) (bool, error) {
	if f.queuedJustTaken {
		return false, nil // 模拟任务刚被周期任务领取
	}
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID || j.Status != StatusQueued {
		return false, nil
	}
	delete(f.jobs, id)
	f.deletedQueued = append(f.deletedQueued, id)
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

func (f *fakeStore) CancelQueued(_ context.Context, userID, id string, now time.Time) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID || j.Status != StatusQueued {
		return false, nil
	}
	j.Status = StatusCanceled
	j.CompletedAt = &now
	f.jobs[id] = j
	f.canceled = append(f.canceled, id)
	return true, nil
}

func (f *fakeStore) CancelActive(_ context.Context, userID, id string, now time.Time) (bool, error) {
	if f.activeJustGone {
		return false, nil // 模拟任务刚被并发取消/删除/超时清理
	}
	j, ok := f.jobs[id]
	if !ok || j.UserID != userID ||
		(j.Status != StatusSubmitted && j.Status != StatusRunning) {
		return false, nil
	}
	j.Status = StatusCanceled
	j.CompletedAt = &now
	f.jobs[id] = j
	f.canceled = append(f.canceled, id)
	return true, nil
}

func (f *fakeStore) ClaimQueued(_ context.Context, now time.Time, sinceBefore time.Time, limit int) ([]VideoJob, error) {
	f.claimedBatches++
	f.claimLimits = append(f.claimLimits, limit)
	f.claimSinceBefores = append(f.claimSinceBefores, sinceBefore)
	if f.claimOut != nil {
		out := f.claimOut
		f.claimOut = nil
		for i := range out {
			out[i].Status = StatusSubmitted
			t := now
			out[i].SubmittedAt = &t
			f.jobs[out[i].ID] = out[i]
		}
		return out, nil
	}
	var out []VideoJob
	for _, j := range f.sortedJobs() {
		if len(out) >= limit {
			break
		}
		if j.Status == StatusQueued && !j.CreatedAt.Before(sinceBefore) {
			j.Status = StatusSubmitted
			t := now
			j.SubmittedAt = &t
			f.jobs[j.ID] = j
			out = append(out, j)
		}
	}
	return out, nil
}

func (f *fakeStore) SetRemoteJob(_ context.Context, id, remoteJobID string, nextPollAt, now time.Time) (bool, error) {
	j, ok := f.jobs[id]
	if !ok || j.Status != StatusSubmitted || j.RemoteJobID != nil {
		return false, nil
	}
	j.RemoteJobID = &remoteJobID
	j.NextPollAt = &nextPollAt
	j.UpdatedAt = now
	f.jobs[id] = j
	f.setRemoteIDs[id] = remoteJobID
	return true, nil
}

func (f *fakeStore) MarkSubmitFailed(_ context.Context, id, msg string, now time.Time) error {
	j, ok := f.jobs[id]
	if !ok || j.Status != StatusSubmitted || j.RemoteJobID != nil {
		return errRowGoneBoom
	}
	j.Status = StatusFailed
	j.ErrorMessage = &msg
	j.CompletedAt = &now
	f.jobs[id] = j
	f.submitFailedMsgs[id] = msg
	return nil
}

func (f *fakeStore) DuePolls(_ context.Context, now time.Time, limit int) ([]VideoJob, error) {
	f.dueBatches++
	if f.dueOut != nil {
		out := f.dueOut
		f.dueOut = nil
		return out, nil
	}
	var out []VideoJob
	for _, j := range f.sortedJobs() {
		if len(out) >= limit {
			break
		}
		if j.Status != StatusSubmitted && j.Status != StatusRunning {
			continue
		}
		if j.NextPollAt == nil || !j.NextPollAt.After(now) {
			out = append(out, j)
		}
	}
	return out, nil
}

func (f *fakeStore) RecordPollProgress(_ context.Context, id, status, remoteStatus string, progress *int, nextPollAt, now time.Time) error {
	j, ok := f.jobs[id]
	if !ok || (j.Status != StatusSubmitted && j.Status != StatusRunning) {
		return errRowGoneBoom
	}
	j.Status = status
	j.RemoteStatus = &remoteStatus
	j.Progress = progress
	j.PollFailures = 0
	j.NextPollAt = &nextPollAt
	j.UpdatedAt = now
	f.jobs[id] = j
	f.progressRecs = append(f.progressRecs, progressRec{id: id, status: status, remoteStatus: remoteStatus, progress: progress})
	return nil
}

func (f *fakeStore) RecordPollFailure(_ context.Context, id string, failures int, nextPollAt, now time.Time) error {
	j, ok := f.jobs[id]
	if !ok || (j.Status != StatusSubmitted && j.Status != StatusRunning) {
		return errRowGoneBoom
	}
	j.PollFailures = failures
	j.NextPollAt = &nextPollAt
	j.UpdatedAt = now
	f.jobs[id] = j
	f.pollFailureRecs = append(f.pollFailureRecs, failureRec{id: id, failures: failures})
	return nil
}

func (f *fakeStore) MarkSucceeded(_ context.Context, id string, upd SuccessUpdate) error {
	// succeedErr 模拟数据库瞬时错误（服务层要保留成片重试收尾）；
	// 行已不在途返回 errRowGone（服务层确认取消/删除后才回收成片）
	if f.succeedErr != nil {
		return f.succeedErr
	}
	j, ok := f.jobs[id]
	if !ok || (j.Status != StatusSubmitted && j.Status != StatusRunning) {
		return errRowGone
	}
	j.Status = StatusSucceeded
	j.VideoFileID = &upd.VideoFileID
	j.RemoteStatus = &upd.RemoteStatus
	p := 100
	j.Progress = &p
	j.DurationMS = &upd.DurationMS
	j.CompletedAt = &upd.CompletedAt
	f.jobs[id] = j
	f.succeeded = append(f.succeeded, id)
	return nil
}

func (f *fakeStore) MarkPollFailed(_ context.Context, id, remoteStatus, msg string, now time.Time) error {
	j, ok := f.jobs[id]
	if !ok || (j.Status != StatusSubmitted && j.Status != StatusRunning) {
		return errRowGoneBoom
	}
	j.Status = StatusFailed
	if remoteStatus != "" {
		j.RemoteStatus = &remoteStatus
	}
	j.ErrorMessage = &msg
	j.CompletedAt = &now
	f.jobs[id] = j
	f.pollFailedMsgs[id] = msg
	return nil
}

func (f *fakeStore) MarkQueueTimeout(_ context.Context, before time.Time, msg string, _ time.Time) (int64, error) {
	f.queueTimeouts = append(f.queueTimeouts, before)
	f.queueTimeoutMsg = msg
	var n int64
	for _, j := range f.jobs {
		if j.Status == StatusQueued && j.CreatedAt.Before(before) {
			j.Status = StatusFailed
			m := msg
			j.ErrorMessage = &m
			f.jobs[j.ID] = j
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) MarkRunTimeout(_ context.Context, before time.Time, msg string, now time.Time) (int64, error) {
	f.runTimeouts = append(f.runTimeouts, before)
	f.runTimeoutMsg = msg
	var n int64
	for _, j := range f.jobs {
		if (j.Status == StatusSubmitted || j.Status == StatusRunning) &&
			j.SubmittedAt != nil && j.SubmittedAt.Before(before) {
			j.Status = StatusTimeout
			m := msg
			j.ErrorMessage = &m
			t := now
			j.CompletedAt = &t
			f.jobs[j.ID] = j
			n++
		}
	}
	return n, nil
}

// sortedJobs 按 ID 排序返回全部任务（map 遍历无序，让假实现的领取顺序可预期）。
func (f *fakeStore) sortedJobs() []VideoJob {
	ids := make([]string, 0, len(f.jobs))
	for id := range f.jobs {
		ids = append(ids, id)
	}
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
	out := make([]VideoJob, 0, len(ids))
	for _, id := range ids {
		out = append(out, f.jobs[id])
	}
	return out
}

// fakeChannels 实现 ChannelGateway。行为可配置，调用被记录供断言。
type fakeChannels struct {
	channel *Channel            // ResolveVideoChannel（默认解析）的返回值
	err     error               // ResolveVideoChannel 的注入错误
	byID    map[string]*Channel // ResolveVideoChannelByID 的返回值（渠道 ID → 渠道）
	byIDErr error               // ResolveVideoChannelByID 的注入错误（模拟资格不通过）
	stored  map[string]*Channel // ResolveStoredChannel 的返回值（渠道 ID → 渠道）

	defaultCalls int
	byIDCalls    []string
	storedCalls  []string
}

func (f *fakeChannels) ResolveVideoChannel(_ context.Context, _ string) (*Channel, error) {
	f.defaultCalls++
	return f.channel, f.err
}

func (f *fakeChannels) ResolveVideoChannelByID(_ context.Context, _ string, providerID string) (*Channel, error) {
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
	purposes      []string
	deleted       []string // 删除过的文件 ID
	files         map[string]StoredFile
	getErr        error
	deleteErr     error // 删除时返回的错误（模拟成片已被单独删除等）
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
	f.purposes = append(f.purposes, purpose)
	mime := "video/mp4"
	if purpose == "image" {
		mime = "image/png"
	}
	sf := StoredFile{ID: id, MimeType: mime, Purpose: purpose}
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
	// 预置的首帧图：归属当前用户、purpose=image
	return &StoredFile{ID: fileID, MimeType: "image/png", Purpose: "image"}, nil
}

func (f *fakeFiles) Presign(_ context.Context, _, fileID string, _ time.Duration) (*PresignedFile, error) {
	if f.presignGone {
		return nil, errs.New(11309, http.StatusGone, "文件已过期")
	}
	return &PresignedFile{URL: f.presign + fileID, ExpiresAt: f.presignExpiry}, nil
}

func (f *fakeFiles) Delete(_ context.Context, _, fileID string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, fileID)
	delete(f.files, fileID)
	return nil
}

// fakeUsage 实现 UsageSink，记录收到的条目。
type fakeUsage struct{ entries []usagex.Entry }

func (f *fakeUsage) Record(e usagex.Entry) { f.entries = append(f.entries, e) }

// fakeGateway 实现 videoGateway。行为可配置，调用被记录供断言。
type fakeGateway struct {
	remoteID       string         // CreateJob 的返回值
	createErr      error          // CreateJob 的注入错误
	createErrs     []error        // CreateJob 按序返回的错误序列（弹尽后走 createErr/成功；重试用例）
	job            media.VideoJob // GetJob 的返回值
	getErr         error          // GetJob 的注入错误
	download       []byte         // Download 的返回字节
	downloadErr    error          // Download 的注入错误
	downloadErrSeq int            // 前 N 次 Download 返回传输错误（下载重试用例）

	createReqs    []media.VideoCreateRequest
	getCalls      []string
	downloadCalls []string

	// sink 模拟真实客户端的用量观察者：创建成功即按秒数上报（测试断言用量）
	sink UsageSink
}

func (f *fakeGateway) CreateJob(_ context.Context, req media.VideoCreateRequest) (string, error) {
	f.createReqs = append(f.createReqs, req)
	if len(f.createErrs) > 0 {
		e := f.createErrs[0]
		f.createErrs = f.createErrs[1:]
		return "", e
	}
	if f.createErr != nil {
		return "", f.createErr
	}
	if f.sink != nil && f.remoteID != "" {
		f.sink.Record(usagex.Entry{
			UserID:       req.UserID,
			BusinessType: usagex.BizVideoGeneration,
			Model:        req.Model,
			Quantity:     float64(reqSeconds(req.Seconds)),
			Unit:         usagex.UnitSeconds,
			RequestID:    req.RequestID,
			SessionID:    req.SessionID,
		})
	}
	return f.remoteID, nil
}

func (f *fakeGateway) GetJob(_ context.Context, jobID string) (media.VideoJob, error) {
	f.getCalls = append(f.getCalls, jobID)
	return f.job, f.getErr
}

func (f *fakeGateway) Download(_ context.Context, jobID string) (io.ReadCloser, error) {
	f.downloadCalls = append(f.downloadCalls, jobID)
	if f.downloadErrSeq > 0 {
		f.downloadErrSeq--
		return nil, errors.New("download transport unit-test boom")
	}
	if f.downloadErr != nil {
		return nil, f.downloadErr
	}
	return io.NopCloser(bytes.NewReader(f.download)), nil
}

// reqSeconds 解析秒数字符串（解析不了按 1 次调用计，与网关口径一致）。
func reqSeconds(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 1
	}
	return n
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
