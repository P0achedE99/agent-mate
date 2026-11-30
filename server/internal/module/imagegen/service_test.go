package imagegen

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

// pngMagic 是一段带 PNG 文件头的假图片内容（不需要真的可解码：本模块只按
// 文件头判断）。
var pngMagic = append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0}, 16)...)

// newTestService 组装带全部假依赖的服务。
func newTestService(st *fakeStore, ch *fakeChannels, fs *fakeFiles, us *fakeUsage) *Service {
	svc := NewService(st, ch, fs, us, zerolog.Nop())
	svc.now = func() time.Time { return fixedTime }
	return svc
}

// okChannel 是测试用的生图渠道（密钥是明显的假值，仅断言传递路径）。
func okChannel() *fakeChannels {
	return &fakeChannels{channel: &Channel{
		ID:      "prov_image_1",
		BaseURL: "https://relay.example.test/v1",
		APIKey:  "unit-test-secret",
		Models: []ChannelModel{
			{ID: "gpt-image-2.6-exact", Capabilities: []string{"image_generation"}},
			{ID: "some-chat-model", Capabilities: []string{"chat"}},
			{ID: "img-preview", Capabilities: []string{"image_generation", "chat"}},
		},
	}}
}

// okGateway 是成功路径的假网关：返回地址格式结果与合法 PNG 字节。
func okGateway() *fakeGateway {
	return &fakeGateway{
		resp:  &media.ImageResponse{Data: []media.ImageResult{{URL: "https://up.example.test/img/a.png", RevisedPrompt: "改写后的提示词"}}},
		bytes: pngMagic,
	}
}

// pendingJob 落一条待执行任务。
func pendingJob(t *testing.T, st *fakeStore) ImageJob {
	t.Helper()
	j := ImageJob{
		ID: testJobID, UserID: testUserID, Status: StatusPending,
		Prompt: "星环方向的扁平 logo", Model: "gpt-image-2.6-exact",
		Size: "auto", Quality: "auto", Background: "auto",
		CreatedAt: fixedTime, UpdatedAt: fixedTime,
	}
	if err := st.Create(context.Background(), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// TestSubmitValidation 提交参数校验：prompt 长度、参考图归属。
func TestSubmitValidation(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})

	// prompt 为空
	if _, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: ""}); err == nil {
		t.Fatal("空 prompt 应被拒绝")
	} else if got := errs.From(err); got.Code != 13400 {
		t.Fatalf("空 prompt 应返回业务码 13400，得到 %d", got.Code)
	}
	// prompt 超 4000 字
	long := strings.Repeat("字", 4001)
	if _, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: long}); err == nil {
		t.Fatal("超长 prompt 应被拒绝")
	} else if got := errs.From(err); got.Code != 13400 {
		t.Fatalf("超长 prompt 应返回业务码 13400，得到 %d", got.Code)
	}
	// 4000 字恰好通过
	if _, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: strings.Repeat("字", 4000)}); err != nil {
		t.Fatalf("4000 字 prompt 应通过: %v", err)
	}
	// 参考图不属于当前用户
	fs.getErr = errors.New("not found")
	if _, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt: "画", ReferenceImageFileID: testFileID}); err == nil {
		t.Fatal("别人的参考图应被拒绝")
	} else if got := errs.From(err); got.Code != 13400 {
		t.Fatalf("参考图校验失败应返回 13400，得到 %d", got.Code)
	}
}

// TestSubmitNoChannel 用户没有带生图能力的渠道 → 422/13402。
func TestSubmitNoChannel(t *testing.T) {
	st := newFakeStore()
	ch := &fakeChannels{err: errs.New(11205, 404, "该能力还没有可用的服务渠道")}
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
	_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err == nil {
		t.Fatal("无渠道应报错")
	}
	be := errs.From(err)
	if be.Code != 13402 || be.HTTP != 422 {
		t.Fatalf("应返回 422/13402，得到 %d/%d", be.HTTP, be.Code)
	}
	if !strings.Contains(be.UserMsg, "图片生成") {
		t.Fatalf("错误说明应指出生图渠道缺失，得到 %q", be.UserMsg)
	}
}

// TestSubmitConcurrencyLimit 每用户在途任务达到上限 → 429（通用限流错误包）。
func TestSubmitConcurrencyLimit(t *testing.T) {
	st := newFakeStore()
	st.activeCount = maxActiveJobsPerUser
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err == nil {
		t.Fatal("超并发上限应报错")
	}
	be := errs.From(err)
	if be.HTTP != 429 || be.Code != errs.CodeRateLimited {
		t.Fatalf("应返回 429/10006，得到 %d/%d", be.HTTP, be.Code)
	}
}

// TestSubmitDefaults 默认值与模型解析：model 省略取渠道第一个生图模型，
// size/quality/background 缺省 auto。
func TestSubmitDefaults(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	dto, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if dto.Model != "gpt-image-2.6-exact" {
		t.Fatalf("model 应回退到渠道第一个生图模型，得到 %q", dto.Model)
	}
	if dto.Size != "auto" || dto.Quality != "auto" || dto.Background != "auto" {
		t.Fatalf("缺省参数应为 auto，得到 %s/%s/%s", dto.Size, dto.Quality, dto.Background)
	}
	if dto.Status != StatusPending || dto.HasReferenceImage {
		t.Fatalf("新任务应为 pending 且无参考图，得到 %+v", dto)
	}
	// 显式 model 优先（须属于渠道清单）
	dto2, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画", Model: "img-preview", Size: "1024x1024"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if dto2.Model != "img-preview" || dto2.Size != "1024x1024" {
		t.Fatalf("显式参数应保留，得到 %+v", dto2)
	}
}

// TestSubmitChannelWithoutModel 渠道没有模型清单且未显式指定 → 422。
func TestSubmitChannelWithoutModel(t *testing.T) {
	st := newFakeStore()
	ch := okChannel()
	ch.channel.Models = nil
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
	if _, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"}); err == nil {
		t.Fatal("无模型应报错")
	} else if got := errs.From(err); got.Code != 13400 {
		t.Fatalf("应返回 13400，得到 %d", got.Code)
	}
}

// TestSubmitWithProviderID 带 provider_id 提交：按指定渠道解析，不再做
// 默认解析，且解析出的渠道随任务保存。
func TestSubmitWithProviderID(t *testing.T) {
	st := newFakeStore()
	ch := okChannel()
	specified := testID(31)
	ch.byID = map[string]*Channel{specified: {
		ID: specified, BaseURL: "https://relay.example.test/v2", APIKey: "unit-test-secret-2",
		Models: []ChannelModel{{ID: "img-pro", Capabilities: []string{"image_generation"}}},
	}}
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
	dto, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt: "画", ProviderID: specified, Model: "img-pro"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if len(ch.byIDCalls) != 1 || ch.byIDCalls[0] != specified {
		t.Fatalf("应按 provider_id 解析渠道一次，得到 %v", ch.byIDCalls)
	}
	if ch.defaultCalls != 0 {
		t.Fatalf("带 provider_id 时不应再做默认解析，得到 %d 次", ch.defaultCalls)
	}
	saved := st.jobs[dto.ID]
	if saved.ProviderID == nil || *saved.ProviderID != specified {
		t.Fatalf("解析出的渠道应随任务保存，得到 %v", saved.ProviderID)
	}
}

// TestSubmitWithoutProviderIDSavesResolved 不带 provider_id：维持「默认渠道，
// 否则最新的一个启用的」解析，解析结果同样保存进任务。
func TestSubmitWithoutProviderIDSavesResolved(t *testing.T) {
	st := newFakeStore()
	ch := okChannel()
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
	dto, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if ch.defaultCalls != 1 || len(ch.byIDCalls) != 0 {
		t.Fatalf("省略 provider_id 应只做默认解析，得到 default=%d byID=%v", ch.defaultCalls, ch.byIDCalls)
	}
	saved := st.jobs[dto.ID]
	if saved.ProviderID == nil || *saved.ProviderID != "prov_image_1" {
		t.Fatalf("默认解析出的渠道应随任务保存，得到 %v", saved.ProviderID)
	}
}

// TestSubmitProviderRejected 指定渠道资格不通过统一返回 422/13404（不存在、
// 不是本人的、已停用、无图片生成能力，不区分原因）；基础设施故障（5xx）
// 按原始错误透传，不吞成 13404。
func TestSubmitProviderRejected(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"不存在", errs.New(errs.CodeNotFound, http.StatusNotFound, "渠道不存在")},
		{"不是本人的", errs.New(errs.CodeNotFound, http.StatusNotFound, "渠道不存在")},
		{"已停用", errs.New(errs.CodeNotFound, http.StatusNotFound, "渠道已停用")},
		{"无图片生成能力", errs.New(11202, http.StatusUnprocessableEntity, "能力或模型不在该渠道的配置中")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			ch := okChannel()
			ch.byIDErr = tc.err
			svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
			_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
				Prompt: "画", ProviderID: testID(31)})
			if err == nil {
				t.Fatal("渠道资格不通过应报错")
			}
			be := errs.From(err)
			if be.Code != 13404 || be.HTTP != 422 {
				t.Fatalf("应统一返回 422/13404，得到 %d/%d", be.HTTP, be.Code)
			}
			if len(st.jobs) != 0 {
				t.Fatal("校验不通过不应落库")
			}
		})
	}

	// 基础设施故障按原始错误透传
	st := newFakeStore()
	ch := okChannel()
	ch.byIDErr = errs.ErrInternal
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
	_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt: "画", ProviderID: testID(31)})
	if err == nil {
		t.Fatal("基础设施故障应报错")
	}
	if be := errs.From(err); be.Code != errs.CodeInternal || be.Code == 13404 {
		t.Fatalf("基础设施故障不应转成 13404，得到 %d/%d", be.HTTP, be.Code)
	}
}

// TestSubmitModelNotInChannel 显式 model 不属于解析出的渠道 → 422/13404：
// 不在清单里、或清单里但没有图片生成能力都算「模型不属于该渠道」。
func TestSubmitModelNotInChannel(t *testing.T) {
	st := newFakeStore()
	ch := okChannel()
	specified := testID(31)
	ch.byID = map[string]*Channel{specified: {
		ID: specified, BaseURL: "https://relay.example.test/v2", APIKey: "unit-test-secret-2",
		Models: []ChannelModel{{ID: "img-pro", Capabilities: []string{"image_generation"}}},
	}}
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})

	// 指定渠道 + 清单外模型
	_, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt: "画", ProviderID: specified, Model: "not-in-channel"})
	if err == nil {
		t.Fatal("清单外模型应被拒绝")
	}
	if be := errs.From(err); be.Code != 13404 || be.HTTP != 422 {
		t.Fatalf("应返回 422/13404，得到 %d/%d", be.HTTP, be.Code)
	}
	if !strings.Contains(errs.From(err).UserMsg, "模型不属于该渠道") {
		t.Fatalf("说明应指出模型不属于该渠道，得到 %q", errs.From(err).UserMsg)
	}

	// 默认渠道同样校验：清单里存在但只有对话能力的模型
	_, err = svc.Submit(context.Background(), testUserID, ImageGenerateRequest{
		Prompt: "画", Model: "some-chat-model"})
	if err == nil {
		t.Fatal("清单内非生图模型应被拒绝")
	}
	if be := errs.From(err); be.Code != 13404 {
		t.Fatalf("应返回 13404，得到 %d", be.Code)
	}

	// 校验不通过不落库
	if len(st.jobs) != 0 {
		t.Fatal("校验不通过不应落库")
	}
}

// TestRunUsesStoredProvider 在途任务不受渠道变更影响：提交时保存的渠道在
// 执行期按 ID 直接取用（ResolveStoredChannel），即使默认解析已指向别的渠道
// （模拟用户新增渠道或改了默认）。
func TestRunUsesStoredProvider(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	us := &fakeUsage{}
	ch := okChannel()
	svc := newTestService(st, ch, fs, us)

	// 提交（不带 provider_id）→ 保存解析出的 prov_image_1
	dto, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if st.jobs[dto.ID].ProviderID == nil || *st.jobs[dto.ID].ProviderID != "prov_image_1" {
		t.Fatalf("提交时应保存解析出的渠道，得到 %v", st.jobs[dto.ID].ProviderID)
	}

	// 提交之后渠道变更：默认解析换成一个新渠道，prov_image_1 不再是默认
	// （执行期按保存的 ID 仍能取到它）
	ch.channel = &Channel{
		ID: testID(33), BaseURL: "https://relay.example.test/v3", APIKey: "unit-test-secret-3",
		Models: []ChannelModel{{ID: "gpt-image-2.6-exact", Capabilities: []string{"image_generation"}}},
	}
	ch.stored = map[string]*Channel{"prov_image_1": okChannel().channel}

	// 领取执行：应按保存的渠道 ID 取用 prov_image_1
	var used *Channel
	gw := okGateway()
	svc.newGateway = func(c *Channel) imageGateway { used = c; return gw }
	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	if len(ch.storedCalls) != 1 || ch.storedCalls[0] != "prov_image_1" {
		t.Fatalf("执行期应按保存的渠道 ID 取渠道，得到 %v", ch.storedCalls)
	}
	if used == nil || used.ID != "prov_image_1" || used.APIKey != "unit-test-secret" {
		t.Fatalf("上游网关应使用保存的渠道，得到 %+v", used)
	}
	if st.jobs[dto.ID].Status != StatusSucceeded {
		t.Fatalf("任务应成功，得到 %s（error=%v）", st.jobs[dto.ID].Status, st.jobs[dto.ID].ErrorMessage)
	}
	// 用量归属是保存的渠道，不是新的默认渠道
	if len(us.entries) != 1 || us.entries[0].ProviderID != "prov_image_1" {
		t.Fatalf("用量应归属保存的渠道，得到 %+v", us.entries)
	}
}

// TestRunStoredProviderDeleted 渠道在执行期被删除：任务失败，错误信息是
// 中文说明（不含内部细节）。
func TestRunStoredProviderDeleted(t *testing.T) {
	st := newFakeStore()
	ch := okChannel()
	svc := newTestService(st, ch, newFakeFiles(), &fakeUsage{})
	dto, err := svc.Submit(context.Background(), testUserID, ImageGenerateRequest{Prompt: "画"})
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	// 渠道被删除：执行期按保存的 ID 取不到
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行轮不应失败: %v", err)
	}
	done := st.jobs[dto.ID]
	if done.Status != StatusFailed {
		t.Fatalf("渠道被删除的任务应失败，得到 %s", done.Status)
	}
	if done.ErrorMessage == nil || !strings.Contains(*done.ErrorMessage, "渠道已被删除") {
		t.Fatalf("错误信息应说明渠道已被删除，得到 %v", done.ErrorMessage)
	}
}

// TestRunClaimPassSuccess 提交 → 运行中 → 成功：图片经校验后登记，
// 计量带用户归属，结果写入 image_file_id 与 duration_ms。
func TestRunClaimPassSuccess(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	us := &fakeUsage{}
	job := pendingJob(t, st)
	gw := okGateway()
	svc := newTestService(st, okChannel(), fs, us)
	svc.newGateway = func(*Channel) imageGateway { return gw }

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	done := st.jobs[job.ID]
	if done.Status != StatusSucceeded {
		t.Fatalf("任务应成功，得到 %s（error=%v）", done.Status, done.ErrorMessage)
	}
	if done.ImageFileID == nil || len(fs.saved) != 1 || *done.ImageFileID != fs.saved[0] {
		t.Fatalf("生成图应经文件模块登记并写回任务，得到 %v / %v", done.ImageFileID, fs.saved)
	}
	if done.RevisedPrompt == nil || *done.RevisedPrompt != "改写后的提示词" {
		t.Fatalf("revised_prompt 应写回，得到 %v", done.RevisedPrompt)
	}
	if done.DurationMS == nil || done.CompletedAt == nil {
		t.Fatalf("终态应带耗时与完成时间，得到 %+v", done)
	}
	// 计量只记成功：恰好 1 条，单位 images，带用户与渠道归属
	if len(us.entries) != 1 {
		t.Fatalf("成功任务应恰好记 1 条用量，得到 %d", len(us.entries))
	}
	e := us.entries[0]
	if e.UserID != testUserID || e.ProviderID != "prov_image_1" ||
		e.BusinessType != usagex.BizImageGeneration || e.Quantity != 1 || e.Unit != usagex.UnitImages {
		t.Fatalf("用量条目不对: %+v", e)
	}
	// 每次只生成 1 张
	if len(gw.genReq) != 1 || gw.genReq[0].N != 1 {
		t.Fatalf("应只请求 1 张，得到 %+v", gw.genReq)
	}
	// auto 参数不下传上游
	if gw.genReq[0].Size != "" || gw.genReq[0].Quality != "" || gw.genReq[0].Background != "" {
		t.Fatalf("auto 参数应省略不下传，得到 %+v", gw.genReq[0])
	}
	// 领取互斥（假实现口径）：claimedBatches 为 1，任务已被置 running 不会重复领取
	if st.claimedBatches != 1 {
		t.Fatalf("应只领取一轮，得到 %d", st.claimedBatches)
	}
}

// TestRunClaimPassTimeoutMarksFailed 超时判定：超时清理以固定文案置失败。
func TestRunClaimPassTimeoutMarksFailed(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	if len(st.markTimeouts) != 1 {
		t.Fatalf("每轮应做一次超时清理，得到 %d", len(st.markTimeouts))
	}
	before := st.markTimeouts[0]
	if want := fixedTime.Add(-claimTimeout); !before.Equal(want) {
		t.Fatalf("超时阈值应为 now-5 分钟，得到 %v，期望 %v", before, want)
	}
	if st.timeoutMsg != timeoutMessage || timeoutMessage != "处理超时" {
		t.Fatalf("超时文案应为「处理超时」，得到 %q", st.timeoutMsg)
	}
}

// TestRunClaimPassGatewayFailure 上游失败 → failed + 中文错误信息，不计用量。
func TestRunClaimPassGatewayFailure(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	us := &fakeUsage{}
	job := pendingJob(t, st)
	gw := &fakeGateway{genErr: errs.New(11805, 504, "生图服务响应超时，请稍后再试")}
	svc := newTestService(st, okChannel(), fs, us)
	svc.newGateway = func(*Channel) imageGateway { return gw }

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("单任务失败不应让整轮失败: %v", err)
	}
	done := st.jobs[job.ID]
	if done.Status != StatusFailed {
		t.Fatalf("任务应失败，得到 %s", done.Status)
	}
	if done.ErrorMessage == nil || !strings.Contains(*done.ErrorMessage, "超时") {
		t.Fatalf("错误信息应为中文说明，得到 %v", done.ErrorMessage)
	}
	if !strings.Contains(gw.genErr.Error(), "11805") {
		t.Fatal("日志路径应保留底层业务错误（此处仅确认错误对象被传递）")
	}
	if len(fs.saved) != 0 || len(us.entries) != 0 {
		t.Fatalf("失败不应登记文件或计用量，得到 %v / %v", fs.saved, us.entries)
	}
	if done.ImageFileID != nil {
		t.Fatal("失败任务不应有 image_file_id")
	}
}

// TestRunClaimPassNonImageRejected 上游返回的内容不是图片 → 拒绝。
func TestRunClaimPassNonImageRejected(t *testing.T) {
	st := newFakeStore()
	job := pendingJob(t, st)
	gw := &fakeGateway{
		resp:  &media.ImageResponse{Data: []media.ImageResult{{URL: "https://up.example.test/img/x"}}},
		bytes: []byte("<html>402 Payment Required</html>"),
	}
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return gw }

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	done := st.jobs[job.ID]
	if done.Status != StatusFailed {
		t.Fatalf("非图片内容应导致失败，得到 %s", done.Status)
	}
	if done.ErrorMessage == nil || !strings.Contains(*done.ErrorMessage, "图片格式") {
		t.Fatalf("错误信息应说明格式问题，得到 %v", done.ErrorMessage)
	}
}

// TestRunClaimPassCanceledDoesNotWriteResult 已取消的任务不写结果：
// 条件更新未命中时回收已登记的文件，且不计量。
func TestRunClaimPassCanceledDoesNotWriteResult(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	us := &fakeUsage{}
	job := pendingJob(t, st)
	svc := newTestService(st, okChannel(), fs, us)
	svc.newGateway = func(*Channel) imageGateway { return okGateway() }
	st.succeedErr = errRowGoneBoom // 模拟落库前行已被取消（条件更新 0 行）

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	done := st.jobs[job.ID]
	if done.Status != StatusRunning {
		t.Fatalf("取消的任务状态不应被改写，得到 %s", done.Status)
	}
	if len(fs.deleted) != 1 || fs.deleted[0] != fs.saved[0] {
		t.Fatalf("已登记的生成图应被回收，得到 saved=%v deleted=%v", fs.saved, fs.deleted)
	}
	if len(us.entries) != 0 {
		t.Fatalf("未成功落库不应计量，得到 %d 条", len(us.entries))
	}
}

// TestRunClaimPassImageToImage 图生图：带参考图时经预签名地址回源取图，
// 走编辑接口；参考图字节原样传给网关。
func TestRunClaimPassImageToImage(t *testing.T) {
	// 假的「MinIO 回源」服务：预签名地址指向它，返回一段 PNG
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(pngMagic)
	}))
	defer ts.Close()

	st := newFakeStore()
	fs := newFakeFiles()
	fs.presign = ts.URL + "/ref?file="
	ref := testFileID
	j := ImageJob{
		ID: testJobID, UserID: testUserID, Status: StatusPending,
		Prompt: "把参考图改成扁平风", Model: "gpt-image-2.6-exact",
		Size: "1024x1024", Quality: "auto", Background: "transparent",
		ReferenceImageFileID: &ref,
		CreatedAt:            fixedTime, UpdatedAt: fixedTime,
	}
	if err := st.Create(context.Background(), &j); err != nil {
		t.Fatal(err)
	}
	gw := okGateway()
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})
	svc.newGateway = func(*Channel) imageGateway { return gw }

	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("执行不应失败: %v", err)
	}
	if len(gw.editReq) != 1 {
		t.Fatalf("图生图应走编辑接口，得到 %+v", gw.editReq)
	}
	req := gw.editReq[0]
	if len(req.Images) != 1 || !bytes.Equal(req.Images[0], pngMagic) || req.ImageMIME != "image/png" || req.N != 1 {
		t.Fatalf("编辑请求参数不对: images=%d mime=%q n=%d", len(req.Images), req.ImageMIME, req.N)
	}
	if req.Size != "1024x1024" {
		t.Fatalf("非 auto 的 size 应下传，得到 %q", req.Size)
	}
	if req.Background != "transparent" {
		t.Fatalf("非 auto 的 background 应下传，得到 %q", req.Background)
	}
}

// TestGetAndPresign 查询：成功任务的 image_url 是现生成的预签名地址。
func TestGetAndPresign(t *testing.T) {
	st := newFakeStore()
	fs := newFakeFiles()
	svc := newTestService(st, okChannel(), fs, &fakeUsage{})
	fid := testFileID
	st.jobs[testJobID] = ImageJob{
		ID: testJobID, UserID: testUserID, Status: StatusSucceeded,
		Prompt: "画", Model: "m", Size: "auto", Quality: "auto", Background: "auto",
		ImageFileID: &fid, CreatedAt: fixedTime, UpdatedAt: fixedTime,
	}
	dto, err := svc.Get(context.Background(), testUserID, testJobID)
	if err != nil {
		t.Fatalf("查询不应失败: %v", err)
	}
	if dto.ImageURL == nil || *dto.ImageURL != fs.presign+testFileID {
		t.Fatalf("image_url 应为预签名地址，得到 %v", dto.ImageURL)
	}
	// 别人的任务查不到
	if _, err := svc.Get(context.Background(), "01960000-0000-7000-8000-000000000999", testJobID); err == nil {
		t.Fatal("别人的任务应查不到")
	} else if got := errs.From(err); got.Code != 13401 || got.HTTP != 404 {
		t.Fatalf("应返回 404/13401，得到 %d/%d", got.HTTP, got.Code)
	}
	// 不存在的任务同样 404
	if _, err := svc.Get(context.Background(), testUserID, testID(42)); err == nil {
		t.Fatal("不存在的任务应 404")
	}
	// 非法 UUID 直接 404，不打数据库
	if _, err := svc.Get(context.Background(), testUserID, "not-a-uuid"); err == nil {
		t.Fatal("非法 UUID 应 404")
	}
}

// TestListStatusFilter 列表：status 过滤合法值校验。
func TestListStatusFilter(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	if _, _, err := svc.List(context.Background(), testUserID, "bogus", 1, 20); err == nil {
		t.Fatal("非法 status 应报错")
	} else if got := errs.From(err); got.Code != 13400 {
		t.Fatalf("应返回 13400，得到 %d", got.Code)
	}
	if _, _, err := svc.List(context.Background(), testUserID, StatusFailed, 1, 20); err != nil {
		t.Fatalf("合法 status 不应报错: %v", err)
	}
}

// TestDeleteFlows 删除分流：pending 删行、running 标记取消、终态连文件一起删。
func TestDeleteFlows(t *testing.T) {
	// pending：直接删行
	st := newFakeStore()
	job := pendingJob(t, st)
	svc := newTestService(st, okChannel(), newFakeFiles(), &fakeUsage{})
	if err := svc.Delete(context.Background(), testUserID, job.ID); err != nil {
		t.Fatalf("删除 pending 不应失败: %v", err)
	}
	if _, ok := st.jobs[job.ID]; ok {
		t.Fatal("pending 任务应被删除")
	}

	// running：标记 canceled
	st2 := newFakeStore()
	j2 := pendingJob(t, st2)
	j2.Status = StatusRunning
	st2.jobs[j2.ID] = j2
	svc2 := newTestService(st2, okChannel(), newFakeFiles(), &fakeUsage{})
	if err := svc2.Delete(context.Background(), testUserID, j2.ID); err != nil {
		t.Fatalf("取消 running 不应失败: %v", err)
	}
	if st2.jobs[j2.ID].Status != StatusCanceled {
		t.Fatalf("running 任务应被标记 canceled，得到 %s", st2.jobs[j2.ID].Status)
	}

	// succeeded：先删文件再删任务
	st3 := newFakeStore()
	fs3 := newFakeFiles()
	j3 := pendingJob(t, st3)
	fid := testFileID
	j3.Status = StatusSucceeded
	j3.ImageFileID = &fid
	st3.jobs[j3.ID] = j3
	svc3 := newTestService(st3, okChannel(), fs3, &fakeUsage{})
	if err := svc3.Delete(context.Background(), testUserID, j3.ID); err != nil {
		t.Fatalf("删除终态任务不应失败: %v", err)
	}
	if len(fs3.deleted) != 1 || fs3.deleted[0] != fid {
		t.Fatalf("生成图文件应被删除，得到 %v", fs3.deleted)
	}
	if _, ok := st3.jobs[j3.ID]; ok {
		t.Fatal("任务行应被删除")
	}

	// 别人的任务删不掉
	st4 := newFakeStore()
	j4 := pendingJob(t, st4)
	svc4 := newTestService(st4, okChannel(), newFakeFiles(), &fakeUsage{})
	if err := svc4.Delete(context.Background(), "01960000-0000-7000-8000-000000000999", j4.ID); err == nil {
		t.Fatal("别人的任务应删不掉")
	} else if got := errs.From(err); got.Code != 13401 {
		t.Fatalf("应返回 13401，得到 %d", got.Code)
	}
}

// TestValidateImageBytes 文件头校验：三种支持格式放行，其余拒绝。
func TestValidateImageBytes(t *testing.T) {
	if _, _, err := validateImageBytes(pngMagic); err != nil {
		t.Fatalf("PNG 应放行: %v", err)
	}
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	if _, _, err := validateImageBytes(jpeg); err != nil {
		t.Fatalf("JPEG 应放行: %v", err)
	}
	webp := append([]byte("RIFF"), append([]byte{0x24, 0x00, 0x00, 0x00}, append([]byte("WEBP"), []byte("VP8 ")...)...)...)
	if _, _, err := validateImageBytes(webp); err != nil {
		t.Fatalf("WebP 应放行: %v", err)
	}
	if _, _, err := validateImageBytes([]byte("GIF89a.....")); err == nil {
		t.Fatal("GIF 不在支持范围，应拒绝")
	}
	if _, _, err := validateImageBytes([]byte("<html></html>")); err == nil {
		t.Fatal("HTML 应拒绝")
	}
	big := bytes.Repeat([]byte{0x89}, MaxImageBytes+1)
	if _, _, err := validateImageBytes(big); err == nil {
		t.Fatal("超过 20 MiB 应拒绝")
	}
}
