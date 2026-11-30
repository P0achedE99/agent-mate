package media

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newVideoClient(ts *httptest.Server, mutate func(*Options)) VideoClient {
	return NewVideoClient(VideoConfig{
		BaseURL:    ts.URL,
		APIKey:     "unit-test-secret",
		Model:      "sora-2",
		ProviderID: "prov_video",
	}, testOptions(ts, mutate))
}

// 创建任务：multipart 字段与参考图 part 按约定发送，响应里的 id 作为任务号，
// 用量按秒数上报。
func TestVideoCreateJob(t *testing.T) {
	ref := []byte("REFERENCE-IMAGE")
	obs := &fakeObserver{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/videos" || r.Method != http.MethodPost {
			t.Errorf("应为 POST /videos，得到 %s %s", r.Method, r.URL.Path)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer unit-test-secret" {
			t.Errorf("鉴权头不对: %q", got)
		}
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			t.Errorf("应为 multipart 请求: %v", err)
			return
		}
		if got := r.FormValue("model"); got != "sora-2" {
			t.Errorf("model 不对: %q", got)
		}
		if got := r.FormValue("prompt"); got != "一只柯基在雪地奔跑" {
			t.Errorf("prompt 不对: %q", got)
		}
		if got := r.FormValue("seconds"); got != "8" {
			t.Errorf("seconds 不对: %q", got)
		}
		if got := r.FormValue("size"); got != "720x1280" {
			t.Errorf("size 不对: %q", got)
		}
		refs := r.MultipartForm.File["input_reference"]
		if len(refs) != 1 {
			t.Errorf("应有 1 个 input_reference part，得到 %d", len(refs))
			return
		}
		f, _ := refs[0].Open()
		body, _ := io.ReadAll(f)
		_ = f.Close()
		if !bytes.Equal(body, ref) {
			t.Errorf("参考图内容不对")
		}
		_, _ = w.Write([]byte(`{"id":"video_abc","status":"queued","progress":0}`))
	}))
	defer ts.Close()

	jobID, err := newVideoClient(ts, func(o *Options) { o.Observer = obs }).
		CreateJob(context.Background(), VideoCreateRequest{
			Prompt: "一只柯基在雪地奔跑", Seconds: "8", Size: "720x1280",
			InputReference: ref, UserID: "user-2", RequestID: "req-v1", SessionID: "sess-v1",
		})
	if err != nil {
		t.Fatalf("创建任务不应失败: %v", err)
	}
	if jobID != "video_abc" {
		t.Fatalf("任务号不对: %q", jobID)
	}
	records := obs.all()
	if len(records) != 1 {
		t.Fatalf("应上报 1 条用量，得到 %d", len(records))
	}
	rec := records[0]
	if rec.BusinessType != BizVideoGeneration || rec.Quantity != 8 || rec.Unit != UnitSeconds {
		t.Fatalf("视频用量应按秒数上报: %+v", rec)
	}
	if rec.UserID != "user-2" || rec.RequestID != "req-v1" || rec.SessionID != "sess-v1" {
		t.Fatalf("用量字段不对: %+v", rec)
	}
}

// 拿不到秒数时按一次调用计。
func TestVideoCreateUsageByCalls(t *testing.T) {
	obs := &fakeObserver{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"video_x","status":"queued"}`))
	}))
	defer ts.Close()

	if _, err := newVideoClient(ts, func(o *Options) { o.Observer = obs }).
		CreateJob(context.Background(), VideoCreateRequest{Prompt: "海浪", Model: "sora-2"}); err != nil {
		t.Fatalf("创建任务不应失败: %v", err)
	}
	rec := obs.all()[0]
	if rec.Quantity != 1 || rec.Unit != UnitCalls {
		t.Fatalf("无秒数时应按一次调用上报: %+v", rec)
	}
}

// 查询任务：进行中返回进度；失败返回失败原因。
func TestVideoGetJob(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/videos/video_abc" || r.Method != http.MethodGet {
			t.Errorf("应为 GET /videos/video_abc，得到 %s %s", r.Method, r.URL.Path)
			return
		}
		_, _ = w.Write([]byte(`{"id":"video_abc","status":"in_progress","progress":40.5}`))
	}))
	defer ts.Close()

	job, err := newVideoClient(ts, nil).GetJob(context.Background(), "video_abc")
	if err != nil {
		t.Fatalf("查询任务不应失败: %v", err)
	}
	if job.ID != "video_abc" || job.Status != VideoStatusInProgress || job.Progress != 40.5 || job.Failure != "" {
		t.Fatalf("任务状态解析不对: %+v", job)
	}
}

func TestVideoGetJobFailed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"video_abc","status":"failed","progress":100,"error":{"message":"prompt violates policy"}}`))
	}))
	defer ts.Close()

	job, err := newVideoClient(ts, nil).GetJob(context.Background(), "video_abc")
	if err != nil {
		t.Fatalf("查询失败任务本身不应报错: %v", err)
	}
	if job.Status != VideoStatusFailed || !bytes.Contains([]byte(job.Failure), []byte("violates policy")) {
		t.Fatalf("失败原因应带回: %+v", job)
	}
}

// 下载成片：返回原始字节流。
func TestVideoDownload(t *testing.T) {
	videoBytes := []byte("FAKE-MP4-BYTES")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/videos/video_abc/content" || r.Method != http.MethodGet {
			t.Errorf("应为 GET /videos/video_abc/content，得到 %s %s", r.Method, r.URL.Path)
			return
		}
		_, _ = w.Write(videoBytes)
	}))
	defer ts.Close()

	rc, err := newVideoClient(ts, nil).Download(context.Background(), "video_abc")
	if err != nil {
		t.Fatalf("下载不应失败: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("读取流不应失败: %v", err)
	}
	if !bytes.Equal(got, videoBytes) {
		t.Fatalf("下载内容不对: %q", got)
	}
}

// 视频侧鉴权失败：用户提示明确指出「生视频服务的密钥无效」。
func TestVideoAuthError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"invalid key"}}`, http.StatusUnauthorized)
	}))
	defer ts.Close()

	_, err := newVideoClient(ts, nil).CreateJob(context.Background(), VideoCreateRequest{Prompt: "测试"})
	wantBizErr(t, err, codeVideoAuth, "生视频服务的密钥无效", http.StatusUnauthorized)
}

// 参数校验在本地完成，不发请求。
func TestVideoInvalidParamsNoRequest(t *testing.T) {
	var requested bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	client := newVideoClient(ts, nil)
	ctx := context.Background()
	if _, err := client.CreateJob(ctx, VideoCreateRequest{}); err == nil {
		t.Fatal("空 prompt 应报参数不合法")
	}
	if _, err := client.CreateJob(ctx, VideoCreateRequest{Prompt: "x", Model: " "}); err == nil {
		t.Fatal("无模型应报参数不合法")
	}
	if _, err := client.GetJob(ctx, ""); err == nil {
		t.Fatal("空任务号应报参数不合法")
	}
	if _, err := client.Download(ctx, "  "); err == nil {
		t.Fatal("空白任务号应报参数不合法")
	}
	if requested {
		t.Fatal("参数不合法不应发起请求")
	}
}
