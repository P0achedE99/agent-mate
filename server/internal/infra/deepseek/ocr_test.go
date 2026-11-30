package deepseek

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOCRContract(t *testing.T) {
	var gotPath string
	var fileName, fileCT string
	var fileData []byte
	var fields map[string]string
	// 前置换行符模拟上游识别期间发换行保活：整个响应体仍是合法 JSON
	respJSON := "\n\n" + `{
		"id": "ocr-1",
		"object": "ocr.result",
		"created": 1760000000,
		"purpose": "rich_layout_recognition",
		"page_count": 2,
		"pages": [
			{"index": 0, "text": "第一页文字", "finish_reason": "stop"},
			{"index": 1, "text": "第二页被截断", "finish_reason": "length"}
		],
		"usage": {"input_tokens": 10, "output_tokens": 20, "total_tokens": 30}
	}`
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		fileName, fileCT, fileData, fields = parseUpload(t, r)
		_, _ = w.Write([]byte(respJSON))
	}))
	defer h.Close()

	rec := &recorder{}
	c := newTestClient(h)
	c.observer = rec

	res, err := c.RecognizeDocument(context.Background(), DocumentRequest{
		File:     []byte("%PDF-fake"),
		Filename: "doc.pdf",
		Purpose:  PurposeRichLayoutRecognition,
	})
	if err != nil {
		t.Fatalf("识别应成功: %v", err)
	}
	if gotPath != "/v1/tools/ocr" {
		t.Fatalf("路径 = %s", gotPath)
	}
	if fields["purpose"] != "rich_layout_recognition" {
		t.Fatalf("purpose 字段 = %v", fields)
	}
	if len(fields) != 1 {
		t.Fatalf("只允许 purpose + file 两个字段: %v", fields)
	}
	if fileName != "doc.pdf" || fileCT != "application/pdf" || string(fileData) != "%PDF-fake" {
		t.Fatalf("上传契约错误: %s %s %s", fileName, fileCT, fileData)
	}
	if res.ID != "ocr-1" || res.Object != "ocr.result" || res.Created != 1760000000 {
		t.Fatalf("结果头映射错误: %+v", res)
	}
	if res.Purpose != PurposeRichLayoutRecognition || res.PageCount != 2 || len(res.Pages) != 2 {
		t.Fatalf("页信息映射错误: %+v", res)
	}
	if res.Pages[0].Index != 0 || res.Pages[0].FinishReason != "stop" || res.Pages[0].Text != "第一页文字" {
		t.Fatalf("第 0 页映射错误: %+v", res.Pages[0])
	}
	if res.Pages[1].FinishReason != "length" {
		t.Fatalf("第 1 页 finish_reason 映射错误: %+v", res.Pages[1])
	}
	if res.Usage.TotalTokens != 30 {
		t.Fatalf("usage 映射错误: %+v", res.Usage)
	}
	recs := rec.all()
	if len(recs) != 1 || recs[0].BusinessType != BizOCR || recs[0].Quantity != 2 || recs[0].Unit != UnitPages {
		t.Fatalf("用量应按页上报: %+v", recs)
	}
}

func TestOCRDefaultsFilename(t *testing.T) {
	var fileName string
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fileName, _, _, _ = parseUpload(t, r)
		_, _ = w.Write([]byte(`{"page_count":3}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	res, err := c.RecognizeDocument(context.Background(), DocumentRequest{
		File:    []byte("x"),
		Purpose: PurposeTextRecognition,
	})
	if err != nil {
		t.Fatalf("识别应成功: %v", err)
	}
	if fileName != "file.pdf" {
		t.Fatalf("默认文件名 = %s", fileName)
	}
	// 上游给了 page_count 就原样保留
	if res.PageCount != 3 {
		t.Fatalf("PageCount 应为 3: %d", res.PageCount)
	}
}

func TestOCRInvalidParams(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("参数不合法不应发出请求")
	}))
	defer h.Close()

	c := newTestClient(h)
	cases := []DocumentRequest{
		{Purpose: PurposeTextRecognition},                                    // 空文件
		{File: []byte("x")},                                                  // 缺 purpose
		{File: []byte("x"), Purpose: DocumentPurpose("page_extract")},        // 非法 purpose
		{File: make([]byte, maxOCRBytes+1), Purpose: PurposeTextRecognition}, // 超 100 MiB
	}
	for i, req := range cases {
		if _, err := c.RecognizeDocument(context.Background(), req); categoryOf(err) != CategoryInvalidParams {
			t.Fatalf("用例 %d 应归类参数不合法: %v", i, err)
		}
	}
}

func TestOCRErrorMapping(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"unsupported file"}}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	c.maxRetries = 0
	_, err := c.RecognizeDocument(context.Background(), DocumentRequest{
		File:    []byte("x"),
		Purpose: PurposeTextRecognition,
	})
	if categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("400 应归类参数不合法: %v", err)
	}
}

func TestOCRRetryOn503(t *testing.T) {
	var calls int
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"page_count":1,"pages":[{"index":0,"text":"页","finish_reason":"stop"}]}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	res, err := c.RecognizeDocument(context.Background(), DocumentRequest{
		File:    []byte("x"),
		Purpose: PurposeTextRecognition,
	})
	if err != nil || res.PageCount != 1 {
		t.Fatalf("重试后应成功: %v, %+v", err, res)
	}
	if calls != 3 {
		t.Fatalf("请求次数 = %d, 期望 3", calls)
	}
}

func TestOCRCtxTimeout(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer h.Close()

	c := newTestClient(h)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.RecognizeDocument(ctx, DocumentRequest{File: []byte("x"), Purpose: PurposeTextRecognition})
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("超时应归类 timeout: %v", err)
	}
}
