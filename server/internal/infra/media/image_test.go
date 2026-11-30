package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func newImageClient(ts *httptest.Server, mutate func(*Options)) *ImageClient {
	return NewImageClient(ImageConfig{
		BaseURL:    ts.URL,
		APIKey:     "unit-test-secret",
		Model:      "gpt-image-2",
		ProviderID: "prov_image",
	}, testOptions(ts, mutate))
}

// 地址返回格式：请求体字段按约定序列化，响应里的 url 与 revised_prompt 被统一收进
// ImageResult，且 ImageBytes 能把地址下载成字节。
func TestGenerateURLResultAndDownload(t *testing.T) {
	pngBytes := []byte("PNG-IMAGE-CONTENT")
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/images/generations":
			if r.Method != http.MethodPost {
				t.Errorf("应为 POST，得到 %s", r.Method)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer unit-test-secret" {
				t.Errorf("鉴权头不对: %q", got)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("请求体应为 JSON: %v", err)
				return
			}
			if body["model"] != "gpt-image-2" {
				t.Errorf("默认模型应对齐渠道配置，得到 %v", body["model"])
			}
			if body["prompt"] != "一只柴犬" || body["n"] != float64(2) {
				t.Errorf("prompt/n 不对: %v", body)
			}
			if body["size"] != "1024x1024" || body["quality"] != "hd" || body["style"] != "vivid" || body["user"] != "u-1" {
				t.Errorf("可选字段不对: %v", body)
			}
			if _, has := body["response_format"]; has {
				t.Error("response_format 未传时不应出现在请求体里")
			}
			_, _ = w.Write([]byte(`{"created":1735689600,"data":[{"url":"` + ts.URL + `/img/a.png","revised_prompt":"一只秋田犬"}]}`))
		case "/img/a.png":
			_, _ = w.Write(pngBytes)
		default:
			t.Errorf("意外的路径 %s", r.URL.Path)
		}
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	resp, err := client.Generate(context.Background(), GenerateRequest{
		Prompt: "一只柴犬", N: 2, Size: "1024x1024", Quality: "hd", Style: "vivid", User: "u-1",
	})
	if err != nil {
		t.Fatalf("生成不应失败: %v", err)
	}
	if resp.Created != 1735689600 || len(resp.Data) != 1 {
		t.Fatalf("响应解析不对: %+v", resp)
	}
	if resp.Data[0].URL == "" || resp.Data[0].RevisedPrompt != "一只秋田犬" {
		t.Fatalf("url 格式结果解析不对: %+v", resp.Data[0])
	}
	got, err := client.ImageBytes(context.Background(), resp.Data[0])
	if err != nil {
		t.Fatalf("按地址下载不应失败: %v", err)
	}
	if !bytes.Equal(got, pngBytes) {
		t.Fatalf("下载内容不对: %q", got)
	}
}

// base64 返回格式：直接解码；data URI 前缀也应被剥掉。
func TestGenerateB64Result(t *testing.T) {
	raw := []byte("RAW-PNG-DATA")
	enc := base64.StdEncoding.EncodeToString(raw)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"` + enc + `"}]}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	resp, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
	if err != nil {
		t.Fatalf("生成不应失败: %v", err)
	}
	if resp.Data[0].B64JSON == "" || resp.Data[0].URL != "" {
		t.Fatalf("b64 格式结果解析不对: %+v", resp.Data[0])
	}
	got, err := client.ImageBytes(context.Background(), resp.Data[0])
	if err != nil {
		t.Fatalf("base64 解码不应失败: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("解码内容不对: %q", got)
	}

	// data URI 前缀形态
	dataURI := "data:image/png;base64," + enc
	got, err = client.ImageBytes(context.Background(), ImageResult{B64JSON: dataURI})
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("data URI 前缀应被剥掉后解码: %v %q", err, got)
	}
}

// 显式传入 response_format 时应原样透传。
func TestGenerateResponseFormatPassthrough(t *testing.T) {
	var raw []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"aGk="}]}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	if _, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫", ResponseFormat: ResponseFormatB64}); err != nil {
		t.Fatalf("生成不应失败: %v", err)
	}
	if !strings.Contains(string(raw), `"response_format":"b64_json"`) {
		t.Fatalf("response_format 应透传，请求体: %s", raw)
	}
}

// 多张图结果 + 用量按张数上报，观察者字段逐项对齐。
func TestGenerateMultipleImagesAndUsage(t *testing.T) {
	obs := &fakeObserver{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"created":9,"data":[{"url":"https://a.example/1.png"},{"b64_json":"aGk="}]}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, func(o *Options) { o.Observer = obs })
	resp, err := client.Generate(context.Background(), GenerateRequest{
		Prompt: "两张", N: 2, UserID: "user-1", RequestID: "req-9", SessionID: "sess-1",
	})
	if err != nil {
		t.Fatalf("生成不应失败: %v", err)
	}
	if len(resp.Data) != 2 {
		t.Fatalf("应解析出 2 张图片，得到 %d", len(resp.Data))
	}
	records := obs.all()
	if len(records) != 1 {
		t.Fatalf("应上报 1 条用量，得到 %d", len(records))
	}
	rec := records[0]
	if rec.UserID != "user-1" || rec.ProviderID != "prov_image" || rec.RequestID != "req-9" || rec.SessionID != "sess-1" {
		t.Fatalf("用量字段不对: %+v", rec)
	}
	if rec.BusinessType != BizImageGeneration || rec.Quantity != 2 || rec.Unit != UnitImages {
		t.Fatalf("图片用量应按张数上报: %+v", rec)
	}
}

// 编辑接口走 multipart：表单字段与文件 part 都要符合约定。
func TestEditMultipartForm(t *testing.T) {
	pngA := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 16)
	pngB := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 8)
	mask := []byte("MASK-PNG")

	obs := &fakeObserver{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/edits" || r.Method != http.MethodPost {
			t.Errorf("应为 POST /images/edits，得到 %s %s", r.Method, r.URL.Path)
			return
		}
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			t.Errorf("应为 multipart 请求: %v", err)
			return
		}
		if got := r.FormValue("prompt"); got != "把背景换成海滩" {
			t.Errorf("prompt 不对: %q", got)
		}
		if got := r.FormValue("model"); got != "gpt-image-2" {
			t.Errorf("model 不对: %q", got)
		}
		if got := r.FormValue("n"); got != "2" {
			t.Errorf("n 不对: %q", got)
		}
		if got := r.FormValue("size"); got != "1024x1024" {
			t.Errorf("size 不对: %q", got)
		}
		imgs := r.MultipartForm.File["image"]
		if len(imgs) != 2 {
			t.Errorf("应有 2 个 image part，得到 %d", len(imgs))
			return
		}
		if got := imgs[0].Header.Get("Content-Type"); got != "image/png" {
			t.Errorf("图片 part 的 MIME 应为 image/png，得到 %q", got)
		}
		f0, _ := imgs[0].Open()
		body0, _ := io.ReadAll(f0)
		_ = f0.Close()
		if !bytes.Equal(body0, pngA) {
			t.Errorf("第一张图内容不对")
		}
		f1, _ := imgs[1].Open()
		body1, _ := io.ReadAll(f1)
		_ = f1.Close()
		if !bytes.Equal(body1, pngB) {
			t.Errorf("第二张图内容不对")
		}
		masks := r.MultipartForm.File["mask"]
		if len(masks) != 1 {
			t.Errorf("应有 1 个 mask part，得到 %d", len(masks))
			return
		}
		fm, _ := masks[0].Open()
		bodyM, _ := io.ReadAll(fm)
		_ = fm.Close()
		if !bytes.Equal(bodyM, mask) {
			t.Errorf("蒙版内容不对")
		}
		_, _ = w.Write([]byte(`{"created":2,"data":[{"b64_json":"aGk="}]}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, func(o *Options) { o.Observer = obs })
	resp, err := client.Edit(context.Background(), EditRequest{
		Prompt: "把背景换成海滩",
		Images: [][]byte{pngA, pngB},
		Mask:   mask,
		N:      2,
		Size:   "1024x1024",
	})
	if err != nil {
		t.Fatalf("编辑不应失败: %v", err)
	}
	if len(resp.Data) != 1 {
		t.Fatalf("应解析出 1 张图片，得到 %d", len(resp.Data))
	}
	if records := obs.all(); len(records) != 1 || records[0].Quantity != 1 {
		t.Fatalf("编辑成功后应按张数上报用量: %+v", obs.all())
	}
}

// 主要错误路径：状态码语义优先，错误体关键词兜底识别审核与余额。
func TestImageErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantCode   int
		wantMsgSub string
		wantHTTP   int
	}{
		{"鉴权失败401", 401, `{"error":{"message":"Invalid API key","type":"invalid_request_error","code":"invalid_api_key"}}`,
			codeImageAuth, "生图服务的密钥无效", http.StatusUnauthorized},
		{"鉴权失败403", 403, `{"error":{"message":"permission denied"}}`,
			codeImageAuth, "生图服务的密钥无效", http.StatusUnauthorized},
		{"内容审核拦截", 400, `{"error":{"message":"your prompt was rejected by the content policy","type":"invalid_request_error","code":"content_policy_violation"}}`,
			codeImageModerated, "安全审核", http.StatusBadRequest},
		{"中文审核关键词", 400, "提示词包含敏感内容，已被拦截",
			codeImageModerated, "安全审核", http.StatusBadRequest},
		{"限流429", 429, `{"error":{"message":"rate limit exceeded","type":"rate_limit_error"}}`,
			codeImageRateLimited, "请求过于频繁", http.StatusTooManyRequests},
		{"429配额耗尽按余额", 429, `{"error":{"message":"You exceeded your current quota","code":"insufficient_quota","type":"insufficient_quota"}}`,
			codeImageNoBalance, "余额不足", http.StatusPaymentRequired},
		{"余额不足402", 402, `{"error":{"message":"insufficient balance"}}`,
			codeImageNoBalance, "余额不足", http.StatusPaymentRequired},
		{"参数不合法", 400, `{"error":{"message":"size 33x33 not supported"}}`,
			codeImageInvalidParams, "参数不合法", http.StatusBadRequest},
		{"上游故障500", 500, `{"error":{"message":"internal error"}}`,
			codeImageUpstream, "生图服务暂时不可用", http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			client := newImageClient(ts, nil)
			_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "测试"})
			wantBizErr(t, err, tc.wantCode, tc.wantMsgSub, tc.wantHTTP)
		})
	}
}

// 200 但错误体带 error 对象：按内容分类。
func TestImage200WithErrorObject(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":{"message":"content policy violation","type":"invalid_request_error"}}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "测试"})
	wantBizErr(t, err, codeImageModerated, "安全审核", 0)
}

// 空 data 与坏 JSON 都按上游故障处理。
func TestImageBadResponses(t *testing.T) {
	t.Run("空data", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"created":1,"data":[]}`))
		}))
		defer ts.Close()
		client := newImageClient(ts, nil)
		_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
		wantBizErr(t, err, codeImageUpstream, "生图服务暂时不可用", 0)
	})
	t.Run("坏JSON", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not-json-at-all"))
		}))
		defer ts.Close()
		client := newImageClient(ts, nil)
		_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
		wantBizErr(t, err, codeImageUpstream, "生图服务暂时不可用", 0)
	})
}

// 参数校验在本地完成，不发请求。
func TestImageInvalidParamsNoRequest(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	ctx := context.Background()
	if _, err := client.Generate(ctx, GenerateRequest{}); err == nil {
		t.Fatal("空 prompt 应报参数不合法")
	}
	if _, err := client.Generate(ctx, GenerateRequest{Prompt: "x", ResponseFormat: "xml"}); err == nil {
		t.Fatal("非法 response_format 应报参数不合法")
	}
	if _, err := client.Generate(ctx, GenerateRequest{Prompt: "x", Model: " "}); err == nil {
		t.Fatal("渠道与请求都没有模型应报参数不合法")
	}
	if _, err := client.Edit(ctx, EditRequest{Prompt: "x"}); err == nil {
		t.Fatal("无图片的编辑应报参数不合法")
	}
	if got := atomic.LoadInt32(&attempts); got != 0 {
		t.Fatalf("参数不合法不应发起请求，实际 %d 次", got)
	}
}

// 渠道缺密钥：不请求上游，直接给出配置类业务错误。
func TestImageConfigMissing(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("缺密钥不应发起请求")
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, Model: "gpt-image-2"}, testOptions(ts, nil))
	_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
	wantBizErr(t, err, codeImageConfig, "未配置", 0)
}

// 下载辅助函数的大小限制：超过 50 MB 拒绝，不无脑读进内存。
func TestImageBytesSizeLimit(t *testing.T) {
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big.png" {
			// 分块写出 50MB+1 字节；客户端读满上限即主动断开，后面的写失败是预期行为
			chunk := make([]byte, 4096)
			for written := 0; written < MaxImageBytes+1; written += len(chunk) {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
			return
		}
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"` + ts.URL + `/big.png"}]}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	resp, err := client.Generate(context.Background(), GenerateRequest{Prompt: "大图"})
	if err != nil {
		t.Fatalf("生成不应失败: %v", err)
	}
	_, err = client.ImageBytes(context.Background(), resp.Data[0])
	wantBizErr(t, err, codeImageTooLarge, "超过 50 MB", http.StatusRequestEntityTooLarge)
}

// 结果里既无地址也无 base64：按上游故障处理。
func TestImageBytesEmptyResult(t *testing.T) {
	client := NewImageClient(ImageConfig{BaseURL: "http://unused", APIKey: "unit-test-secret", Model: "gpt-image-2"}, Options{})
	_, err := client.ImageBytes(context.Background(), ImageResult{RevisedPrompt: "只有提示词"})
	wantBizErr(t, err, codeImageUpstream, "生图服务暂时不可用", 0)
}

// background 透传：传了时请求体带该键；没传（空串）时请求体没有该键。
func TestGenerateBackgroundPassthrough(t *testing.T) {
	var seenKeys []bool // 与请求数一一对应：是否有 background 键
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体应为 JSON: %v", err)
		}
		_, has := body["background"]
		if has && body["background"] != "transparent" {
			t.Errorf("background 值不对: %v", body["background"])
		}
		seenKeys = append(seenKeys, has)
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"aGVsbG8="}]}`))
	}))
	defer ts.Close()

	client := newImageClient(ts, nil)
	if _, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫", Background: "transparent"}); err != nil {
		t.Fatalf("带 background 生成不应失败: %v", err)
	}
	if _, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"}); err != nil {
		t.Fatalf("不带 background 生成不应失败: %v", err)
	}
	if len(seenKeys) != 2 {
		t.Fatalf("应收到两次请求: %v", seenKeys)
	}
	if !seenKeys[0] {
		t.Error("传了 background 时请求体应有该键")
	}
	if seenKeys[1] {
		t.Error("没传 background 时请求体不应有该键")
	}
}
