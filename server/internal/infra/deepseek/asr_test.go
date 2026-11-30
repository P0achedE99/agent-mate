package deepseek

import (
	"context"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// parseUpload 解析 multipart 上传，返回文件部分与普通字段，供契约断言。
func parseUpload(t *testing.T, r *http.Request) (fileName, fileCT string, fileData []byte, fields map[string]string) {
	t.Helper()
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		t.Fatalf("解析 multipart 失败: %v", err)
	}
	fields = map[string]string{}
	for k, vs := range r.MultipartForm.Value {
		if len(vs) > 0 {
			fields[k] = vs[0]
		}
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		t.Fatalf("缺少 file 字段: %v", err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("读取上传文件失败: %v", err)
	}
	return header.Filename, header.Header.Get("Content-Type"), data, fields
}

func TestASRContract(t *testing.T) {
	var gotPath string
	var fileName, fileCT string
	var fileData []byte
	var fields map[string]string
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		fileName, fileCT, fileData, fields = parseUpload(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request_id":"req-a","text":"你好世界","duration_ms":5000}`))
	}))
	defer h.Close()

	rec := &recorder{}
	c := newTestClient(h)
	c.observer = rec

	res, err := c.RecognizeSpeech(context.Background(), SpeechRequest{Audio: []byte("fake-wav-bytes")})
	if err != nil {
		t.Fatalf("识别应成功: %v", err)
	}
	if gotPath != "/v1/tools/asr" {
		t.Fatalf("路径 = %s", gotPath)
	}
	if fileName != "audio.wav" {
		t.Fatalf("默认文件名 = %s", fileName)
	}
	if fileCT != "audio/wav" {
		t.Fatalf("文件类型 = %s", fileCT)
	}
	if string(fileData) != "fake-wav-bytes" {
		t.Fatalf("音频字节未按原样上传: %s", fileData)
	}
	if len(fields) != 0 {
		t.Fatalf("语音识别不应带普通字段: %v", fields)
	}
	if res.RequestID != "req-a" || res.Text != "你好世界" || res.DurationMS != 5000 {
		t.Fatalf("结果映射错误: %+v", res)
	}
	recs := rec.all()
	if len(recs) != 1 || recs[0].BusinessType != BizASR || recs[0].Quantity != 5 || recs[0].Unit != UnitSeconds {
		t.Fatalf("用量应按秒上报: %+v", recs)
	}
}

func TestASROggContentType(t *testing.T) {
	var fileCT string
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, fileCT, _, _ = parseUpload(t, r)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	if _, err := c.RecognizeSpeech(context.Background(), SpeechRequest{Audio: []byte("ogg"), Filename: "clip.ogg"}); err != nil {
		t.Fatalf("识别应成功: %v", err)
	}
	if fileCT != "audio/ogg" {
		t.Fatalf("Ogg 文件应声明 audio/ogg: %s", fileCT)
	}
}

func TestASRInvalidParams(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("参数不合法不应发出请求")
	}))
	defer h.Close()

	c := newTestClient(h)
	if _, err := c.RecognizeSpeech(context.Background(), SpeechRequest{}); categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("空音频应归类参数不合法: %v", err)
	}
	if _, err := c.RecognizeSpeech(context.Background(), SpeechRequest{Audio: make([]byte, maxASRBytes+1)}); categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("超过 8 MiB 应归类参数不合法: %v", err)
	}
}

func TestASRRetryOn503(t *testing.T) {
	var calls int
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"request_id":"r","text":"ok","duration_ms":1000}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	res, err := c.RecognizeSpeech(context.Background(), SpeechRequest{Audio: []byte("wav")})
	if err != nil || res.Text != "ok" {
		t.Fatalf("重试后应成功: %v, %+v", err, res)
	}
	if calls != 2 {
		t.Fatalf("请求次数 = %d, 期望 2", calls)
	}
}

func TestASRErrorMapping(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"audio too long"}}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	c.maxRetries = 0
	_, err := c.RecognizeSpeech(context.Background(), SpeechRequest{Audio: []byte("wav")})
	if categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("400 应归类参数不合法: %v", err)
	}
	// 内部细节只进 Detail()（日志），不随 Error() 外发
	if !strings.Contains(errs.From(err).Detail(), "audio too long") {
		t.Fatalf("内部细节应保留在 Detail: %v", err)
	}
}

func TestASRCtxTimeout(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer h.Close()

	c := newTestClient(h)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.RecognizeSpeech(ctx, SpeechRequest{Audio: []byte("wav")})
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("超时应归类 timeout: %v", err)
	}
}
