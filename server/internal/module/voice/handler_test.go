package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// envResp 是统一响应包的测试解析形态。
type envResp struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// newTestHandler 构造挂好路由的 gin 引擎（身份固定 user-1）。
func newTestHandler(svc *Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(svc, stubVerifier{userID: "user-1"}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		panic(err)
	}
	return r
}

// doMultipart 发一次 multipart 上传请求。
func doMultipart(r *gin.Engine, field, filename string, content []byte, form map[string]string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile(field, filename)
	if err != nil {
		panic(err)
	}
	if _, err := fw.Write(content); err != nil {
		panic(err)
	}
	for k, v := range form {
		if err := w.WriteField(k, v); err != nil {
			panic(err)
		}
	}
	w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/voice/transcriptions", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer test-access-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// doJSON 发一次 JSON POST。
func doJSON(r *gin.Engine, path string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-access-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestHandlerVoices(t *testing.T) {
	r := newTestHandler(newTestService(&fakeResolver{}, &fakeUsageSink{}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/voice/voices", nil)
	req.Header.Set("Authorization", "Bearer test-access-token")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("应返回 200，得到 %d", rec.Code)
	}
	var env envResp
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if env.Code != 0 {
		t.Fatalf("业务码应为 0: %s", rec.Body.String())
	}
	var data struct {
		Voices []VoiceOption `json:"voices"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("data 解析失败: %v", err)
	}
	if len(data.Voices) != 2 {
		t.Fatalf("应返回两种音色: %+v", data.Voices)
	}
	if data.Voices[0].ID != "stella" || data.Voices[1].ID != "tide" {
		t.Fatalf("音色清单错误: %+v", data.Voices)
	}
	if data.Voices[0].Name != "星遥" || data.Voices[1].Name != "潮汐" {
		t.Fatalf("音色中文名错误: %+v", data.Voices)
	}
}

func TestHandlerTranscriptions(t *testing.T) {
	var hits atomic.Int32
	srv := newFakeASRServer(t, http.StatusOK, `{"request_id":"r","text":"识别结果","duration_ms":900}`, &hits)
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	r := newTestHandler(newTestService(resolver, &fakeUsageSink{}))

	t.Run("成功识别", func(t *testing.T) {
		rec := doMultipart(r, "file", "rec.wav", buildWAV(t, 1), map[string]string{"language": "zh"})
		if rec.Code != http.StatusOK {
			t.Fatalf("应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
		}
		var env envResp
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是合法 JSON: %v", err)
		}
		var out Transcription
		if err := json.Unmarshal(env.Data, &out); err != nil {
			t.Fatalf("data 解析失败: %v", err)
		}
		if out.Text != "识别结果" || out.DurationMS == nil || *out.DurationMS != 900 {
			t.Fatalf("识别结果错误: %+v", out)
		}
	})

	t.Run("超过 8MiB 返回 413", func(t *testing.T) {
		oversize := append([]byte("RIFF"), bytes.Repeat([]byte{0}, maxAudioBytes+1)...)
		rec := doMultipart(r, "file", "rec.wav", oversize, nil)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("应返回 413，得到 %d: %s", rec.Code, rec.Body.String())
		}
		var env envResp
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Code != 13201 {
			t.Fatalf("业务码应为 13201: %s", rec.Body.String())
		}
	})

	t.Run("格式不支持返回 422 并点名 file 字段", func(t *testing.T) {
		rec := doMultipart(r, "file", "note.txt", []byte("纯文本不是音频"), nil)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("应返回 422，得到 %d", rec.Code)
		}
		var env envResp
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Code != 13200 || !strings.Contains(env.Message, "file") {
			t.Fatalf("应返回 13200 且点名 file 字段: %s", rec.Body.String())
		}
	})

	t.Run("缺少 file 字段返回 422", func(t *testing.T) {
		rec := doMultipart(r, "attachment", "rec.wav", buildWAV(t, 1), nil)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("应返回 422，得到 %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "file") {
			t.Fatalf("对外说明应点名 file 字段: %s", rec.Body.String())
		}
	})
}

func TestHandlerSpeechStreaming(t *testing.T) {
	srv := newFakeTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText(nil)
		s.sendBinary([]byte("chunk-1"))
		s.sendBinary([]byte("chunk-2"))
		s.sendFinishSuccess()
	}, nil)
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	r := newTestHandler(newTestService(resolver, &fakeUsageSink{}))

	t.Run("opus 流式输出", func(t *testing.T) {
		rec := doJSON(r, "/api/v1/voice/speech", `{"text":"朗读这段话"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
		}
		h := rec.Header()
		if got := h.Get("Content-Type"); got != "audio/ogg" {
			t.Fatalf("opus 的 Content-Type 应为 audio/ogg，得到 %q", got)
		}
		if got := h.Get("X-Accel-Buffering"); got != "no" {
			t.Fatalf("应禁止代理缓冲: %q", got)
		}
		if got := h.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("应禁止缓存: %q", got)
		}
		if got := h.Get("X-Audio-Format"); got != "" {
			t.Fatalf("opus 不应携带 X-Audio-Format: %q", got)
		}
		if got := rec.Body.String(); got != "chunk-1chunk-2" {
			t.Fatalf("响应体应为全部音频帧: %q", got)
		}
	})

	t.Run("pcm 带采样规格说明", func(t *testing.T) {
		rec := doJSON(r, "/api/v1/voice/speech", `{"text":"朗读","format":"pcm"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "audio/pcm" {
			t.Fatalf("pcm 的 Content-Type 应为 audio/pcm，得到 %q", got)
		}
		if got := rec.Header().Get("X-Audio-Format"); got != pcmFormatTag {
			t.Fatalf("pcm 应说明采样规格: %q", got)
		}
	})
}

func TestHandlerSpeechErrors(t *testing.T) {
	resolver := &fakeResolver{err: errors.New("没有任何渠道")}
	r := newTestHandler(newTestService(resolver, &fakeUsageSink{}))

	t.Run("无合成渠道返回 422 且不带音频头", func(t *testing.T) {
		rec := doJSON(r, "/api/v1/voice/speech", `{"text":"朗读这段话"}`)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("应返回 422，得到 %d: %s", rec.Code, rec.Body.String())
		}
		var env envResp
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是合法 JSON: %v", err)
		}
		if env.Code != 13204 {
			t.Fatalf("业务码应为 13204: %s", rec.Body.String())
		}
		if !strings.Contains(env.Message, "语音合成") {
			t.Fatalf("对外说明应指出需要语音合成能力: %s", env.Message)
		}
		// 未写出任何帧时不能污染成音频响应
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Fatalf("错误响应应为 JSON 类型，得到 %q", got)
		}
	})

	t.Run("请求体解析失败", func(t *testing.T) {
		rec := doJSON(r, "/api/v1/voice/speech", `{bad json`)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("应返回 422，得到 %d", rec.Code)
		}
		var env envResp
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Code != 13209 {
			t.Fatalf("业务码应为 13209: %s", rec.Body.String())
		}
	})

	t.Run("字段校验失败", func(t *testing.T) {
		cases := []struct {
			body string
			want int
		}{
			{`{"voice":"tide"}`, 13209},             // 缺 text（binding required）
			{`{"text":"你好","voice":"echo"}`, 13209}, // voice 取值不在契约内
			{`{"text":"你好","format":"wav"}`, 13209}, // format 取值不在契约内
		}
		for _, tc := range cases {
			rec := doJSON(r, "/api/v1/voice/speech", tc.body)
			var env envResp
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			if env.Code != tc.want {
				t.Fatalf("body=%s 业务码应为 %d，得到 %d: %s", tc.body, tc.want, env.Code, rec.Body.String())
			}
		}
		// 超长 text 通过 binding 但被 service 校验拦下
		var long strings.Builder
		long.WriteString(`{"text":"`)
		long.WriteString(strings.Repeat("字", 5001))
		long.WriteString(`"}`)
		rec := doJSON(r, "/api/v1/voice/speech", long.String())
		var env envResp
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env.Code != 13205 {
			t.Fatalf("超长 text 业务码应为 13205: %s", rec.Body.String())
		}
	})
}

func TestHandlerUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(newTestService(&fakeResolver{}, &fakeUsageSink{}), denyVerifier{}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v1/voice/voices"},
		{http.MethodPost, "/api/v1/voice/speech"},
		{http.MethodPost, "/api/v1/voice/transcriptions"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 应返回 401，得到 %d", tc.method, tc.path, rec.Code)
		}
	}
}

// denyVerifier 永远拒绝，模拟未登录。
type denyVerifier struct{}

func (denyVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{}, errs.ErrUnauthorized
}
