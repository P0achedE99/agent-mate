package videogen

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/media"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// mutableClock 可拨动的时间源：RunPass 的轮询到期、退避与超时判定都依赖它。
type mutableClock struct{ t time.Time }

func (c *mutableClock) Now() time.Time      { return c.t }
func (c *mutableClock) Add(d time.Duration) { c.t = c.t.Add(d) }

// newTestService 构造带固定时间源的提交服务（只测提交路径时用）。
func newTestService(st *fakeStore, ch *fakeChannels, fs *fakeFiles, us *fakeUsage) *Service {
	svc := NewService(st, ch, fs, us, zerolog.Nop())
	svc.now = func() time.Time { return fixedTime }
	return svc
}

// newPassFixture 构造可拨动时间的执行服务装置：返回服务、各假依赖与时钟。
// 网关由 tests 通过 setGateway 换上。
func newPassFixture(t *testing.T) (*Service, *fakeStore, *fakeChannels, *fakeFiles, *fakeUsage, *mutableClock) {
	t.Helper()
	st := newFakeStore()
	ch := okChannel()
	fs := newFakeFiles()
	us := &fakeUsage{}
	svc := NewService(st, ch, fs, us, zerolog.Nop())
	clock := &mutableClock{t: fixedTime}
	svc.now = clock.Now
	return svc, st, ch, fs, us, clock
}

// okChannel 是测试用的生视频渠道（密钥是明显的假值，仅断言传递路径）。
// stored 里预置同一渠道：执行期按任务保存的渠道 ID 解析（与生产装配一致）。
func okChannel() *fakeChannels {
	ch := &Channel{
		ID:      "prov_video_1",
		BaseURL: "https://relay.example.test/v1",
		APIKey:  "unit-test-secret",
		Models: []ChannelModel{
			{ID: "seedance-2.5", Capabilities: []string{capVideoGeneration}},
			{ID: "some-chat-model", Capabilities: []string{"chat"}},
			{ID: "video-preview", Capabilities: []string{capVideoGeneration, "chat"}},
		},
	}
	return &fakeChannels{channel: ch, stored: map[string]*Channel{"prov_video_1": ch}}
}

// okGateway 是成功路径的假网关：创建返回任务号，轮询返回完成，下载返回
// 合法 MP4 字节；创建成功时按秒数上报用量（模拟真实客户端的观察者）。
// us 传 nil 时自动补一个空的记录器（避免 typed-nil 接口陷阱）。
func okGateway(us *fakeUsage) *fakeGateway {
	if us == nil {
		us = &fakeUsage{}
	}
	return &fakeGateway{
		remoteID: "video_abc",
		job:      media.VideoJob{ID: "video_abc", Status: media.VideoStatusCompleted, Progress: 100},
		download: mp4Magic,
		sink:     us,
	}
}

// queuedJob 落一条排队任务（提交路径已完成后的在途任务）。
func queuedJob(t *testing.T, st *fakeStore, prompt string) VideoJob {
	t.Helper()
	j := VideoJob{
		ID: testID(len(st.jobs) + 1), UserID: testUserID, Status: StatusQueued,
		Prompt: prompt, Model: "seedance-2.5", Seconds: defaultSeconds, Size: defaultSize,
		ProviderID: strPtr("prov_video_1"),
		CreatedAt:  fixedTime, UpdatedAt: fixedTime,
	}
	st.jobs[j.ID] = j
	return j
}

func strPtr(s string) *string { return &s }

// assertCode 断言业务错误码。
func assertCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("应返回业务码 %d，得到 nil", want)
	}
	if got := errs.From(err).Code; got != want {
		t.Fatalf("应返回业务码 %d，得到 %d（%v）", want, got, err)
	}
}

// ─── 提交：校验、默认值与保护上限 ───

func TestSubmitDefaults(t *testing.T) {
	st, ch, fs, us := newFakeStore(), okChannel(), newFakeFiles(), &fakeUsage{}
	svc := newTestService(st, ch, fs, us)
	res, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "一只柯基在雪地奔跑"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if !res.Created || res.Job.Status != StatusQueued || res.Job.Model != "seedance-2.5" {
		t.Fatalf("新任务应为 queued + 渠道第一个生视频模型: %+v", res)
	}
	if res.Job.Seconds != defaultSeconds || res.Job.Size != defaultSize {
		t.Fatalf("seconds/size 应取默认值 5/720p: %+v", res.Job)
	}
	if res.Job.HasFirstFrame {
		t.Fatal("文生视频不应有首帧")
	}
}

func TestSubmitValidation(t *testing.T) {
	svc := newTestService(newFakeStore(), okChannel(), newFakeFiles(), &fakeUsage{})
	ctx := context.Background()
	long := strings.Repeat("长", promptMaxRunes+1)
	cases := []VideoGenerateRequest{
		{Prompt: long},
		{Prompt: "画", Seconds: maxSeconds + 1},
		{Prompt: "画", Seconds: -3},
		{Prompt: "画", Size: strings.Repeat("p", maxSizeLen+1)},
	}
	// model 超长由 HTTP 层的 binding max=128 拦截（见 handler_test），服务层
	// 与生图同序：先校验模型归属再校验长度
	for _, req := range cases {
		if _, err := svc.Submit(ctx, testUserID, req); errs.From(err).Code != 14400 {
			t.Fatalf("请求 %+v 应返回 14400，得到 %v", req, err)
		}
	}
}

func TestSubmitDedupReturnsExisting(t *testing.T) {
	svc, st, _, _, _, clock := newPassFixture(t)
	res1, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "海浪"})
	if err != nil || !res1.Created {
		t.Fatalf("首次提交应新建: %+v err=%v", res1, err)
	}
	// 60 秒内同一提示词 → 返回已有任务而不是新建
	clock.Add(30 * time.Second)
	res2, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "海浪"})
	if err != nil {
		t.Fatalf("重复提交不应失败: %v", err)
	}
	if res2.Created {
		t.Fatal("60 秒内的重复提交应命中去重")
	}
	if res2.Job.ID != res1.Job.ID || res2.Job.Status != StatusQueued {
		t.Fatalf("应返回已有任务: %+v vs %+v", res2.Job, res1.Job)
	}
	if len(st.jobs) != 1 {
		t.Fatalf("不应新建任务行，得到 %d", len(st.jobs))
	}
	// 超过 60 秒且已有任务已结束 → 允许新建（去重只看在途任务）
	clock.Add(61 * time.Second)
	done := st.jobs[res1.Job.ID]
	done.Status = StatusSucceeded
	st.jobs[res1.Job.ID] = done
	res3, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "海浪"})
	if err != nil {
		t.Fatalf("超窗后提交不应失败: %v", err)
	}
	if !res3.Created || res3.Job.ID == res1.Job.ID {
		t.Fatal("超过 60 秒的同一提示词应新建任务")
	}
}

// TestDeleteQueuedJustClaimedConflict 删除排队任务时 DeleteQueued 未命中
// （任务刚被周期任务领取）：返回 409/14407「任务已开始执行，请先取消」，
// 不再照常放行导致已付费任务丢失。
func TestDeleteQueuedJustClaimedConflict(t *testing.T) {
	svc, st, _, _, _, _ := newPassFixture(t)
	job := queuedJob(t, st, "手快删掉的")
	st.queuedJustTaken = true
	err := svc.Delete(context.Background(), testUserID, job.ID)
	be := errs.From(err)
	if be.HTTP != http.StatusConflict || be.Code != 14407 {
		t.Fatalf("应 409/14407，得到 %d/%d (%v)", be.HTTP, be.Code, err)
	}
	if be.UserMsg == "" || !strings.Contains(be.UserMsg, "任务已开始执行") {
		t.Fatalf("对用户说明不对：%q", be.UserMsg)
	}
}

// TestCancelJustFinalizedConflict 取消在途任务时 CancelActive 未命中
// （任务刚被并发取消/删除/超时清理）：返回 409/14407，不再误报 404。
func TestCancelJustFinalizedConflict(t *testing.T) {
	svc, st, _, _, _, _ := newPassFixture(t)
	svc.newGateway = func(*Channel) videoGateway { return okGateway(nil) }
	job := queuedJob(t, st, "刚收口的")
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.activeJustGone = true
	_, err := svc.Cancel(context.Background(), testUserID, job.ID)
	be := errs.From(err)
	if be.HTTP != http.StatusConflict || be.Code != 14407 {
		t.Fatalf("应 409/14407，得到 %d/%d (%v)", be.HTTP, be.Code, err)
	}
}

// TestRunPassDownloadRetriesThenSucceeds 下载传输失败最多重试 3 次：
// 前两次失败、第三次成功 → 任务成功（付费成片不再因一次抖动丢失）。
func TestRunPassDownloadRetriesThenSucceeds(t *testing.T) {
	old := downloadRetryDelay
	downloadRetryDelay = time.Millisecond
	t.Cleanup(func() { downloadRetryDelay = old })

	svc, st, _, fs, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	gw.downloadErrSeq = 2 // 前两次 Download 返回错误
	svc.newGateway = func(*Channel) videoGateway { return gw }
	job := queuedJob(t, st, "抖动中下载的")
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), testUserID, job.ID)
	if got.Status != StatusSucceeded || len(fs.saved) != 1 {
		t.Fatalf("重试后应成功落库: %+v saved=%v", got, fs.saved)
	}
	if len(gw.downloadCalls) != 3 {
		t.Fatalf("应下载 3 次（2 失败 1 成功）：%v", gw.downloadCalls)
	}
}

// TestRunPassDownloadRetriesExhausted 连续 3 次下载失败才置失败。
func TestRunPassDownloadRetriesExhausted(t *testing.T) {
	old := downloadRetryDelay
	downloadRetryDelay = time.Millisecond
	t.Cleanup(func() { downloadRetryDelay = old })

	svc, st, _, fs, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	gw.downloadErrSeq = 99 // 一直失败
	svc.newGateway = func(*Channel) videoGateway { return gw }
	job := queuedJob(t, st, "一直失败的")
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(context.Background(), testUserID, job.ID)
	if got.Status != StatusFailed || len(fs.saved) != 0 {
		t.Fatalf("重试耗尽应置失败: %+v", got)
	}
	if len(gw.downloadCalls) != 3 {
		t.Fatalf("应恰好尝试 3 次：%v", gw.downloadCalls)
	}
}

func TestSubmitConcurrentLimit(t *testing.T) {
	svc, st, _, fs, _, _ := newPassFixture(t)
	queuedJob(t, st, "画第一段") // 唯一的在途任务
	_, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "画第二段"})
	assertCode(t, err, 14402)
	_ = fs
}

func TestSubmitDailyLimit(t *testing.T) {
	svc, st, _, fs, _, _ := newPassFixture(t)
	for i := 0; i < dailyLimitPerUser; i++ {
		// 预置 10 条已完成的今日任务（每日上限按创建数计，与状态无关）
		j := VideoJob{ID: testID(i + 1), UserID: testUserID, Status: StatusSucceeded,
			Prompt: "旧", Model: "m", Seconds: 5, Size: "720p",
			CreatedAt: fixedTime, UpdatedAt: fixedTime}
		st.jobs[j.ID] = j
	}
	_, err := svc.Submit(context.Background(), testUserID, VideoGenerateRequest{Prompt: "新的一段"})
	assertCode(t, err, 14403)
	_ = fs
}

func TestSubmitFirstFrame(t *testing.T) {
	svc, st, _, fs, _, _ := newPassFixture(t)
	ctx := context.Background()
	res, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "让照片动起来", FirstFrameFileID: testFileID})
	if err != nil {
		t.Fatalf("带本人图片文件的首帧提交不应失败: %v", err)
	}
	if !res.Job.HasFirstFrame {
		t.Fatal("图生视频任务应带首帧")
	}
	got, _ := st.GetByID(ctx, testUserID, res.Job.ID)
	if got.FirstFrameFileID == nil || *got.FirstFrameFileID != testFileID {
		t.Fatalf("首帧文件 ID 应落库: %+v", got)
	}
	// 非图片用途的文件 → 14400
	fs.files[testID(99)] = StoredFile{ID: testID(99), Purpose: "document"}
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "让文档动起来", FirstFrameFileID: testID(99)}); errs.From(err).Code != 14400 {
		t.Fatalf("首帧不是图片应返回 14400，得到 %v", err)
	}
}

func TestSubmitChannelErrors(t *testing.T) {
	ctx := context.Background()
	// 没有可用渠道 → 14401
	svc := newTestService(newFakeStore(), &fakeChannels{err: errsNoProvider()}, newFakeFiles(), &fakeUsage{})
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{Prompt: "画"}); errs.From(err).Code != 14401 {
		t.Fatalf("应为 14401，得到 %v", err)
	}
	// 指定渠道资格不通过 → 14404
	svc = newTestService(newFakeStore(), &fakeChannels{byIDErr: errsNoProvider()}, newFakeFiles(), &fakeUsage{})
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{Prompt: "画", ProviderID: testID(5)}); errs.From(err).Code != 14404 {
		t.Fatalf("应为 14404，得到 %v", err)
	}
	// 模型不属于渠道 → 14404（模型口径）
	svc = newTestService(newFakeStore(), okChannel(), newFakeFiles(), &fakeUsage{})
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{Prompt: "画", Model: "gpt-image-2.6-exact"}); errs.From(err).Code != 14404 {
		t.Fatalf("应为 14404，得到 %v", err)
	}
	// 渠道里没有生视频模型 → 14400
	ch := &fakeChannels{channel: &Channel{ID: "p", Models: []ChannelModel{{ID: "chat-only", Capabilities: []string{"chat"}}}}}
	svc = newTestService(newFakeStore(), ch, newFakeFiles(), &fakeUsage{})
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{Prompt: "画"}); errs.From(err).Code != 14400 {
		t.Fatalf("应为 14400，得到 %v", err)
	}
}

// ─── 周期任务：提交 → 轮询 → 完成 的主链路 ───

func TestRunPassHappyPath(t *testing.T) {
	svc, st, _, fs, us, clock := newPassFixture(t)
	gw := okGateway(us)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	job := queuedJob(t, st, "一只柯基在雪地奔跑")
	if _, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{Prompt: "占位不触发"}); err == nil {
		t.Fatal("占位提交不该成功（并发上限）")
	}

	// 第一轮：领取 → 创建远端任务 → 保存任务号、排第一次轮询
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("第一轮不应失败: %v", err)
	}
	if len(gw.createReqs) != 1 {
		t.Fatalf("应向上游提交一次，得到 %d", len(gw.createReqs))
	}
	req := gw.createReqs[0]
	if req.Model != "seedance-2.5" || req.Prompt != "一只柯基在雪地奔跑" ||
		req.Seconds != "5" || req.Size != defaultSize {
		t.Fatalf("创建远端任务的入参不对: %+v", req)
	}
	if req.UserID != testUserID || req.RequestID != job.ID {
		t.Fatalf("用量归属字段不对: %+v", req)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusSubmitted || got.RemoteJobID == nil || *got.RemoteJobID != "video_abc" {
		t.Fatalf("任务应变为 submitted 且带远端任务号: %+v", got)
	}
	if got.NextPollAt == nil || !got.NextPollAt.Equal(fixedTime.Add(pollInterval)) {
		t.Fatalf("第一次轮询应排在 15 秒后: %v", got.NextPollAt)
	}
	// 用量：创建成功即按秒数上报
	if len(us.entries) != 1 || us.entries[0].Quantity != 5 || us.entries[0].Unit != usagex.UnitSeconds {
		t.Fatalf("用量应按 5 秒上报: %+v", us.entries)
	}
	if us.entries[0].BusinessType != usagex.BizVideoGeneration || us.entries[0].RequestID != job.ID {
		t.Fatalf("用量的业务类型与请求 ID 不对: %+v", us.entries[0])
	}

	// 第二轮（未到期）：什么都不做，绝不重复提交
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("第二轮不应失败: %v", err)
	}
	if len(gw.createReqs) != 1 || len(gw.getCalls) != 0 {
		t.Fatalf("未到期不应轮询、更不应重复提交: create=%d get=%d", len(gw.createReqs), len(gw.getCalls))
	}

	// 第三轮（到期）：上游进行中，带进度
	clock.Add(20 * time.Second)
	gw.job = media.VideoJob{ID: "video_abc", Status: media.VideoStatusInProgress, Progress: 40}
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("轮询轮不应失败: %v", err)
	}
	got, _ = st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusRunning || got.Progress == nil || *got.Progress != 40 ||
		got.RemoteStatus == nil || *got.RemoteStatus != media.VideoStatusInProgress {
		t.Fatalf("任务应变为 running 且带进度: %+v", got)
	}

	// 第四轮（到期）：上游完成 → 同一轮下载、校验、登记、落库
	clock.Add(20 * time.Second)
	gw.job = media.VideoJob{ID: "video_abc", Status: media.VideoStatusCompleted, Progress: 100}
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("完成轮不应失败: %v", err)
	}
	if len(gw.downloadCalls) != 1 {
		t.Fatalf("完成轮应立即下载一次，得到 %d", len(gw.downloadCalls))
	}
	got, _ = st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusSucceeded || got.VideoFileID == nil || got.DurationMS == nil ||
		got.CompletedAt == nil || got.Progress == nil || *got.Progress != 100 {
		t.Fatalf("任务应成功并带全部结果字段: %+v", got)
	}
	if len(fs.saved) != 1 || fs.purposes[0] != "video" {
		t.Fatalf("成片应按 purpose=video 登记: %v %v", fs.saved, fs.purposes)
	}
	// 用量只记创建那一次（轮询与下载不重复计）
	if len(us.entries) != 1 {
		t.Fatalf("用量只应上报一次，得到 %d", len(us.entries))
	}
	// 详情带预签名地址
	dto, err := svc.Get(ctx, testUserID, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dto.VideoURL == nil || !strings.HasPrefix(*dto.VideoURL, fs.presign) {
		t.Fatalf("详情应带预签名地址: %+v", dto.VideoURL)
	}
}

func TestRunPassImageToVideo(t *testing.T) {
	svc, st, _, fs, us, _ := newPassFixture(t)
	gw := okGateway(us)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	// 首帧回源下载走 httptest 假 MinIO
	var served bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served = true
		_, _ = w.Write([]byte("PNG-FIRST-FRAME"))
	}))
	defer ts.Close()
	fs.presign = ts.URL + "/presigned/"
	ctx := context.Background()

	res, err := svc.Submit(ctx, testUserID, VideoGenerateRequest{
		Prompt: "让照片动起来", FirstFrameFileID: testFileID})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	if !served {
		t.Fatal("首帧应经预签名地址回源下载")
	}
	req := gw.createReqs[0]
	if !bytes.Contains(req.InputReference, []byte("PNG-FIRST-FRAME")) || req.ReferenceMIME != "image/png" {
		t.Fatalf("创建请求应带首帧字节与 MIME: %+v", req)
	}
	job, _ := st.GetByID(ctx, testUserID, res.Job.ID)
	if job.Status != StatusSubmitted {
		t.Fatalf("图生视频任务应提交成功: %+v", job)
	}
}

func TestRunPassCreateFailureNoRetry(t *testing.T) {
	svc, st, _, _, us, clock := newPassFixture(t)
	// 网络类失败：置 failed 且绝不重试（重复提交会重复计费）
	gw := &fakeGateway{createErr: errs.New(11826, http.StatusServiceUnavailable, "生视频服务暂时不可用，请稍后再试")}
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusFailed || got.ErrorMessage == nil ||
		!strings.Contains(*got.ErrorMessage, "生视频服务暂时不可用") {
		t.Fatalf("创建失败应置 failed 并落中文原因: %+v", got)
	}
	if len(us.entries) != 0 {
		t.Fatalf("创建失败不应计用量: %+v", us.entries)
	}
	// 再跑一轮：失败任务不会被再次领取，上游只被调用一次
	clock.Add(time.Minute)
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("二次执行不应失败: %v", err)
	}
	if len(gw.createReqs) != 1 {
		t.Fatalf("创建失败不自动重试，应只调用一次上游，得到 %d", len(gw.createReqs))
	}
}

// shortenCreateRetryDelay 把「请求未发出」重试的间隔压到毫秒级，重试用例
// 不拖慢套件（包级变量，测试结束恢复原值）。
func shortenCreateRetryDelay(t *testing.T, d time.Duration) {
	t.Helper()
	old := createRetryDelay
	createRetryDelay = d
	t.Cleanup(func() { createRetryDelay = old })
}

// notSentCreateErr 造一个「请求未发出」形态的创建失败错误：经
// media.MarkRequestNotSent 包装（与生产客户端在连接/TLS 握手阶段失败时
// 产生的错误同型），errs.From 仍穿透取到 11826 业务错误。
func notSentCreateErr() error {
	return media.MarkRequestNotSent(errs.New(11826, http.StatusServiceUnavailable, "生视频服务暂时不可用，请稍后再试"))
}

// 前两次「请求未发出」、第三次成功：任务拿到远端任务号、保持 submitted、
// 用量只随成功创建上报一次，CreateJob 共调用 3 次。
func TestSubmitOneRetriesWhenRequestNotSent(t *testing.T) {
	shortenCreateRetryDelay(t, time.Millisecond)
	svc, st, _, _, us, _ := newPassFixture(t)
	gw := &fakeGateway{remoteID: "video_abc", sink: us,
		createErrs: []error{notSentCreateErr(), notSentCreateErr()}}
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	if got := len(gw.createReqs); got != 3 {
		t.Fatalf("应共尝试 3 次（1 次原始 + 2 次重试），得到 %d", got)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusSubmitted || got.RemoteJobID == nil || *got.RemoteJobID != "video_abc" {
		t.Fatalf("重试成功后应有远端任务号且保持 submitted: %+v", got)
	}
	if len(us.entries) != 1 {
		t.Fatalf("用量只应随成功创建上报一次: %+v", us.entries)
	}
}

// 请求已写出后的普通网络错误（不带「未发出」标记）：上游可能已建任务，
// 绝不重试——一次失败即终态，CreateJob 只调用 1 次。
func TestSubmitOneNoRetryOnRequestWrittenNetworkError(t *testing.T) {
	shortenCreateRetryDelay(t, time.Millisecond)
	svc, st, _, _, us, _ := newPassFixture(t)
	gw := &fakeGateway{createErr: errors.New("net/http: TLS handshake timeout（请求已写出后断开，测试模拟）")}
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	if len(gw.createReqs) != 1 {
		t.Fatalf("非「未发出」错误不应重试，实际调用 %d 次", len(gw.createReqs))
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusFailed || got.RemoteJobID != nil {
		t.Fatalf("应终态失败且无远端任务号: %+v", got)
	}
	if len(us.entries) != 0 {
		t.Fatalf("失败不应计用量: %+v", us.entries)
	}
}

// 三次都是「请求未发出」：重试用尽后终态失败，落库的用户提示与现状一致
// （仍是 11826 的中文提示），用量不上报、远端任务号不写。
func TestSubmitOneRetryExhaustedTerminal(t *testing.T) {
	shortenCreateRetryDelay(t, time.Millisecond)
	svc, st, _, _, us, _ := newPassFixture(t)
	gw := &fakeGateway{createErrs: []error{notSentCreateErr(), notSentCreateErr(), notSentCreateErr()}}
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	if got := len(gw.createReqs); got != 3 {
		t.Fatalf("重试用尽应共尝试 3 次，得到 %d", got)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusFailed || got.ErrorMessage == nil ||
		!strings.Contains(*got.ErrorMessage, "生视频服务暂时不可用，请稍后再试") {
		t.Fatalf("重试用尽应终态失败且用户提示与现状一致: %+v", got)
	}
	if got.RemoteJobID != nil {
		t.Fatalf("失败任务不应有远端任务号: %+v", got.RemoteJobID)
	}
	if len(us.entries) != 0 {
		t.Fatalf("失败不应计用量: %+v", us.entries)
	}
}

// context 结束（createTimeout 到点）后不再重试：按最后一次的失败收尾。
func TestCreateRemoteJobStopsWhenContextEnds(t *testing.T) {
	shortenCreateRetryDelay(t, 20*time.Millisecond)
	svc, st, _, _, _, _ := newPassFixture(t)
	gw := &fakeGateway{createErrs: []error{notSentCreateErr(), notSentCreateErr(), notSentCreateErr()}}
	svc.newGateway = func(*Channel) videoGateway { return gw }

	job := queuedJob(t, st, "海浪")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, attempts, err := svc.createRemoteJob(ctx, job)
	if err == nil || !media.RequestNotSent(err) {
		t.Fatalf("context 结束应返回最后一次「未发出」错误: %v", err)
	}
	if attempts >= createMaxAttempts {
		t.Fatalf("context 结束不应把重试用尽，实际尝试 %d 次", attempts)
	}
}

func TestRunPassCreateChannelGone(t *testing.T) {
	svc, st, _, _, _, _ := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()
	job := queuedJob(t, st, "海浪")
	// 渠道被删除（执行期按保存的渠道取，取不到 → 任务失败）
	job.ProviderID = strPtr("deleted-provider")
	st.jobs[job.ID] = job
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusFailed || got.ErrorMessage == nil || !strings.Contains(*got.ErrorMessage, "渠道已被删除") {
		t.Fatalf("渠道被删除应任务失败并给出中文原因: %+v", got)
	}
	if len(gw.createReqs) != 0 {
		t.Fatal("渠道取不到不应打到上游")
	}
}

func TestRunPassPollBackoffAndFatal(t *testing.T) {
	svc, st, _, _, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()
	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	gw.job = media.VideoJob{ID: "video_abc", Status: media.VideoStatusInProgress}
	gw.getErr = errs.New(11826, http.StatusServiceUnavailable, "生视频服务暂时不可用，请稍后再试")

	// 连续失败 1-4 次：按指数退避（15s→30s→60s→120s），任务保持在途
	wantDelays := []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}
	for i, want := range wantDelays {
		clock.Add(want + time.Second)
		if err := svc.RunPass(ctx); err != nil {
			t.Fatal(err)
		}
		got, _ := st.GetByID(ctx, testUserID, job.ID)
		if got.Status == StatusFailed {
			t.Fatalf("第 %d 次失败不应终态", i+1)
		}
		if got.PollFailures != i+1 {
			t.Fatalf("第 %d 次失败后 poll_failures 应为 %d，得到 %d", i+1, i+1, got.PollFailures)
		}
		if got.NextPollAt == nil || got.NextPollAt.Sub(clock.t) != want {
			t.Fatalf("第 %d 次失败后应退避 %v，得到 %v", i+1, want, got.NextPollAt)
		}
	}
	// 第 5 次连续失败 → failed
	clock.Add(4 * time.Minute)
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusFailed || got.ErrorMessage == nil ||
		!strings.Contains(*got.ErrorMessage, "生视频服务暂时不可用") {
		t.Fatalf("连续失败 5 次应置 failed 并落原因: %+v", got)
	}
	if got.PollFailures != 4 {
		t.Fatalf("终态前最后一次退避记录应停在 4，得到 %d", got.PollFailures)
	}
}

func TestRunPassPollUpstreamFailed(t *testing.T) {
	svc, st, _, _, us, clock := newPassFixture(t)
	gw := okGateway(us)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()
	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	gw.job = media.VideoJob{ID: "video_abc", Status: media.VideoStatusFailed,
		Failure: "prompt violates policy"}
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusFailed || got.ErrorMessage == nil ||
		!strings.Contains(*got.ErrorMessage, "violates policy") {
		t.Fatalf("上游失败应透出原因: %+v", got)
	}
	if got.RemoteStatus == nil || *got.RemoteStatus != media.VideoStatusFailed {
		t.Fatalf("remote_status 应原样保留: %+v", got.RemoteStatus)
	}
}

func TestRunPassDownloadRejectsBadContent(t *testing.T) {
	cases := []struct {
		name     string
		data     []byte
		wantMsgs []string
	}{
		{"HTML 错误页", []byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>"), []string{"不是受支持的视频格式"}},
		{"空文件", nil, []string{"内容为空"}},
		{"超大文件", make([]byte, MaxVideoBytes+1), []string{"超过大小上限"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, st, _, fs, _, clock := newPassFixture(t)
			gw := okGateway(nil)
			gw.download = c.data
			svc.newGateway = func(*Channel) videoGateway { return gw }
			ctx := context.Background()
			job := queuedJob(t, st, "海浪")
			if err := svc.RunPass(ctx); err != nil {
				t.Fatal(err)
			}
			clock.Add(pollInterval + time.Second)
			gw.job = media.VideoJob{ID: "video_abc", Status: media.VideoStatusCompleted, Progress: 100}
			if err := svc.RunPass(ctx); err != nil {
				t.Fatal(err)
			}
			got, _ := st.GetByID(ctx, testUserID, job.ID)
			if got.Status != StatusFailed || got.ErrorMessage == nil {
				t.Fatalf("%s 应被拒绝并置失败: %+v", c.name, got)
			}
			for _, want := range c.wantMsgs {
				if !strings.Contains(*got.ErrorMessage, want) {
					t.Fatalf("%s 的错误信息应包含 %q: %q", c.name, want, *got.ErrorMessage)
				}
			}
			if len(fs.saved) != 0 {
				t.Fatalf("%s 不应登记任何文件: %v", c.name, fs.saved)
			}
		})
	}
}

func TestRunPassCancelMidFlight(t *testing.T) {
	svc, st, _, fs, _, clock := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()
	job := queuedJob(t, st, "海浪")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	// 场景一：提交后、轮询前用户取消 → 已取消的行不再进入轮询清单，
	// 不产生任何下载，状态保持 canceled
	if _, err := svc.Cancel(ctx, testUserID, job.ID); err != nil {
		t.Fatalf("取消不应失败: %v", err)
	}
	clock.Add(pollInterval + time.Second)
	gw.job = media.VideoJob{ID: "video_abc", Status: media.VideoStatusCompleted, Progress: 100}
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetByID(ctx, testUserID, job.ID)
	if got.Status != StatusCanceled || got.VideoFileID != nil {
		t.Fatalf("取消后的任务不应被写结果: %+v", got)
	}
	if len(gw.downloadCalls) != 0 {
		t.Fatalf("已取消的任务不应被下载: %v", gw.downloadCalls)
	}

	// 场景二：下载完成、落库前任务才被取消（用户取消与 Worker 落库并发）：
	// MarkSucceeded 条件更新不命中（errRowGone），已登记的视频成为孤儿，
	// 执行方要尽力回收
	job2 := queuedJob(t, st, "下载中被取消的")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	// 落库前行已取消（真实场景是用户取消与 Worker 落库并发）：MarkSucceeded
	// 条件更新不命中（errRowGone），已登记的视频成为孤儿，执行方要回收
	st.succeedErr = errRowGone
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fs.saved) != 1 || len(fs.deleted) != 1 {
		t.Fatalf("下载后发现的取消应回收已登记文件: saved=%v deleted=%v", fs.saved, fs.deleted)
	}
	got2, _ := st.GetByID(ctx, testUserID, job2.ID)
	if got2.Status != StatusSubmitted {
		t.Fatalf("行未被写结果，状态应保持领取时: %+v", got2)
	}

	// 场景三：MarkSucceeded 遇到数据库瞬时错误——不是「已取消」，不得删
	// 成片也不得置失败，任务留在在途状态等下一轮重试收尾
	st.succeedErr = errors.New("db unit-test boom")
	job3 := queuedJob(t, st, "数据库抖动的")
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Add(pollInterval + time.Second)
	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fs.deleted) != 1 {
		t.Fatalf("数据库瞬时错误不应回收成片: deleted=%v", fs.deleted)
	}
	got3, _ := st.GetByID(ctx, testUserID, job3.ID)
	if got3.Status != StatusSubmitted || got3.VideoFileID != nil {
		t.Fatalf("瞬时错误后任务应保持在途且未写结果: %+v", got3)
	}
}

func TestRunPassTimeouts(t *testing.T) {
	svc, st, _, _, _, _ := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }
	ctx := context.Background()

	// 排队超时：11 分钟未领取 → failed「排队超时」
	stale := queuedJob(t, st, "很久以前的")
	stale.CreatedAt = fixedTime.Add(-11 * time.Minute)
	st.jobs[stale.ID] = stale
	// 生成超时：31 分钟前提交且仍 running → timeout（轮询未到期，不会先被完成）
	old := VideoJob{ID: testID(50), UserID: testUserID, Status: StatusRunning,
		Prompt: "跑太久的", Model: "seedance-2.5", Seconds: 5, Size: "720p",
		ProviderID:  strPtr("prov_video_1"),
		RemoteJobID: strPtr("video_old"),
		NextPollAt:  ptrTime(fixedTime.Add(time.Hour)),
		SubmittedAt: ptrTime(fixedTime.Add(-31 * time.Minute)),
		CreatedAt:   fixedTime.Add(-31 * time.Minute), UpdatedAt: fixedTime}
	st.jobs[old.ID] = old
	// 正常在途：提交 5 分钟、下次轮询在一小时后，不受影响
	fresh := queuedJob(t, st, "刚提交的")
	fresh.Status = StatusRunning
	fresh.RemoteJobID = strPtr("video_fresh")
	fresh.NextPollAt = ptrTime(fixedTime.Add(time.Hour))
	fresh.SubmittedAt = ptrTime(fixedTime.Add(-5 * time.Minute))
	st.jobs[fresh.ID] = fresh

	if err := svc.RunPass(ctx); err != nil {
		t.Fatal(err)
	}
	gotStale, _ := st.GetByID(ctx, testUserID, stale.ID)
	if gotStale.Status != StatusFailed || gotStale.ErrorMessage == nil ||
		!strings.Contains(*gotStale.ErrorMessage, "排队超时") {
		t.Fatalf("排队超时应置 failed「排队超时」: %+v", gotStale)
	}
	gotOld, _ := st.GetByID(ctx, testUserID, old.ID)
	if gotOld.Status != StatusTimeout || gotOld.ErrorMessage == nil ||
		!strings.Contains(*gotOld.ErrorMessage, "生成超时") || gotOld.CompletedAt == nil {
		t.Fatalf("生成超时应置 timeout: %+v", gotOld)
	}
	gotFresh, _ := st.GetByID(ctx, testUserID, fresh.ID)
	if gotFresh.Status != StatusRunning {
		t.Fatalf("未超时的任务不应被清理: %+v", gotFresh)
	}
	if len(gw.getCalls) != 0 {
		t.Fatalf("未到期的任务不应被轮询，得到 %d 次查询", len(gw.getCalls))
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

// ─── 取消与删除 ───

func TestCancelAndDeleteFlows(t *testing.T) {
	ctx := context.Background()
	svc, st, _, fs, _, _ := newPassFixture(t)
	gw := okGateway(nil)
	svc.newGateway = func(*Channel) videoGateway { return gw }

	// 排队中的取消
	q := queuedJob(t, st, "排队中的")
	dto, err := svc.Cancel(ctx, testUserID, q.ID)
	if err != nil || dto.Status != StatusCanceled {
		t.Fatalf("排队中的任务应可取消: %+v err=%v", dto, err)
	}
	// 已提交上游的取消
	s := queuedJob(t, st, "提交了的")
	s.Status = StatusSubmitted
	s.SubmittedAt = ptrTime(fixedTime)
	st.jobs[s.ID] = s
	dto, err = svc.Cancel(ctx, testUserID, s.ID)
	if err != nil || dto.Status != StatusCanceled {
		t.Fatalf("已提交的任务应可取消: %+v err=%v", dto, err)
	}
	// 终态取消 → 409/14407
	f := queuedJob(t, st, "已完成的")
	f.Status = StatusSucceeded
	f.VideoFileID = strPtr(testID(20))
	st.jobs[f.ID] = f
	if _, err := svc.Cancel(ctx, testUserID, f.ID); errs.From(err).Code != 14407 {
		t.Fatalf("终态任务取消应 14407，得到 %v", err)
	}
	// 删除终态任务：视频文件一并删除
	if err := svc.Delete(ctx, testUserID, f.ID); err != nil {
		t.Fatalf("删除终态任务不应失败: %v", err)
	}
	if len(fs.deleted) != 1 || fs.deleted[0] != testID(20) {
		t.Fatalf("终态删除应连带删视频文件: %v", fs.deleted)
	}
	if _, err := svc.Get(ctx, testUserID, f.ID); errs.From(err).Code != 14405 {
		t.Fatalf("删除后查询应 404/14405，得到 %v", err)
	}
	// 删除已提交上游的任务：先取消再删行
	d := queuedJob(t, st, "要删的进行中任务")
	d.Status = StatusRunning
	d.SubmittedAt = ptrTime(fixedTime)
	st.jobs[d.ID] = d
	if err := svc.Delete(ctx, testUserID, d.ID); err != nil {
		t.Fatalf("删除进行中任务不应失败: %v", err)
	}
	if _, err := svc.Get(ctx, testUserID, d.ID); errs.From(err).Code != 14405 {
		t.Fatal("进行中任务删除后行应消失")
	}
	// 删除排队中的任务：直接删行
	q2 := queuedJob(t, st, "要删的排队任务")
	if err := svc.Delete(ctx, testUserID, q2.ID); err != nil {
		t.Fatalf("删除排队任务不应失败: %v", err)
	}
	if _, err := svc.Get(ctx, testUserID, q2.ID); errs.From(err).Code != 14405 {
		t.Fatal("排队任务删除后行应消失")
	}
	// 别人的任务一律 404
	other := queuedJob(t, st, "别人的")
	if _, err := svc.Get(ctx, "another-user", other.ID); errs.From(err).Code != 14405 {
		t.Fatal("别人的任务应 404")
	}
}

// 成片文件已经不在（会话删除后被单独清理过）：删除终态任务不应被文件的
// 404 卡住，任务行照常删除；文件因引用冲突删不掉（409）时任务行保持不动。
func TestDeleteFinishedToleratesMissingVideo(t *testing.T) {
	ctx := context.Background()
	svc, st, _, fs, _, _ := newPassFixture(t)

	gone := queuedJob(t, st, "成片已不在的")
	gone.Status = StatusSucceeded
	gone.VideoFileID = strPtr(testID(30))
	st.jobs[gone.ID] = gone
	fs.deleteErr = errs.ErrNotFound.WithDetail("文件不存在")
	if err := svc.Delete(ctx, testUserID, gone.ID); err != nil {
		t.Fatalf("成片已不在时删除任务不应失败: %v", err)
	}
	if _, err := svc.Get(ctx, testUserID, gone.ID); errs.From(err).Code != 14405 {
		t.Fatalf("任务行应已删除，得到 %v", err)
	}

	stuck := queuedJob(t, st, "成片仍被引用的")
	stuck.Status = StatusSucceeded
	stuck.VideoFileID = strPtr(testID(31))
	st.jobs[stuck.ID] = stuck
	fs.deleteErr = errs.ErrConflict.WithDetail("文件正在被使用")
	if err := svc.Delete(ctx, testUserID, stuck.ID); errs.From(err).Code != errs.CodeConflict {
		t.Fatalf("引用冲突应原样返回 409，得到 %v", err)
	}
	if _, err := svc.Get(ctx, testUserID, stuck.ID); err != nil {
		t.Fatalf("引用冲突时任务行不应删除，得到 %v", err)
	}
}

// ─── 校验与工具函数 ───

func TestValidateVideoBytes(t *testing.T) {
	if ext, mime, err := validateVideoBytes(mp4Magic); err != nil || ext != "mp4" || mime != "video/mp4" {
		t.Fatalf("MP4 头应通过: %v %v %v", ext, mime, err)
	}
	if ext, _, err := validateVideoBytes(webmMagic); err != nil || ext != "webm" {
		t.Fatalf("WebM 头应通过: %v %v", ext, err)
	}
	if _, _, err := validateVideoBytes([]byte("<html>502</html>")); err == nil {
		t.Fatal("HTML 错误页应被拒绝")
	}
	if _, _, err := validateVideoBytes(nil); err == nil {
		t.Fatal("空内容应被拒绝")
	}
	if _, _, err := validateVideoBytes(make([]byte, MaxVideoBytes+1)); err == nil {
		t.Fatal("超大内容应被拒绝")
	}
}

func TestPollBackoff(t *testing.T) {
	svc, _, _, _, _, _ := newPassFixture(t)
	cases := map[int]time.Duration{
		0: pollInterval, 1: 15 * time.Second, 2: 30 * time.Second,
		3: 60 * time.Second, 4: 120 * time.Second, 9: pollBackoffFatalCap,
	}
	for failures, want := range cases {
		if got := svc.pollDelay(failures); got != want {
			t.Fatalf("pollDelay(%d) 应为 %v，得到 %v", failures, want, got)
		}
	}
}

func TestDayStartOf(t *testing.T) {
	// UTC 2026-11-28 20:00 = UTC+8 2026-11-29 04:00，日界应落在 11-29 00:00 +08
	now := time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)
	start := dayStartOf(now)
	if y, m, d := start.In(time.FixedZone("UTC+8", 8*3600)).Date(); y != 2026 || m != 11 || d != 29 {
		t.Fatalf("日界应按 UTC+8 计算，得到 %v", start)
	}
	if start.Hour() != 0 || start.Minute() != 0 || start.Second() != 0 {
		t.Fatalf("日界应为零点，得到 %v", start)
	}
}

func fjobs(st *fakeStore) []VideoJob { return st.sortedJobs() }
