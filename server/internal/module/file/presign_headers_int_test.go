package file

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
)

// 集成测试（需真实 MinIO/PG，环境变量同 integration_test.go）：锁定 P0
// 「上传 HTML 同源执行」修复的运行时行为——
//  1. 文档用途对象以 application/octet-stream 入库（防线二）；
//  2. 文档用途预签名地址强制下载：attachment + octet-stream，文件名
//     RFC 5987 编码且参数在签名覆盖范围内（防线一）；
//  3. 篡改地址里的 response-content-* 参数必须验签失败（403）；
//  4. 图片用途保持内联展示（inline + 真实图片类型）。
//     html 保留在 document 白名单（既有能力），但永不下发可执行响应：
//     这里用带脚本的 .html 锁定「非内联用途一律不内联」的运行时口径。
func TestIntegrationPresignDisposition(t *testing.T) {
	e := setupIntegration(t)

	// ── 文档用途：带脚本的 HTML ──
	html := []byte("<!DOCTYPE html><html><body><script>alert('steal')</script></body></html>")
	doc := e.mustUploadOK(t, e.tokA, "document", "盗号页面.html", html)

	// 防线二：对象入库类型必须是二进制流，不能是 text/html
	docKey := testUserA + "/document/" + doc.ID + ".html"
	st, err := e.oss.StatObject(context.Background(), testBucket, docKey, minio.StatObjectOptions{})
	if err != nil {
		t.Fatalf("StatObject 失败: %v", err)
	}
	if st.ContentType != octetStream {
		t.Fatalf("文档对象入库类型应为 %s，得到 %s", octetStream, st.ContentType)
	}

	// 防线一：预签名地址响应头强制下载
	docURL, res := e.presignGet(t, doc.ID)
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("文档预签名地址应可下载，得到 HTTP %d", res.StatusCode)
	}
	cd := res.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment; filename*=UTF-8''") {
		t.Fatalf("文档预签名应强制下载 attachment，得到 %q", cd)
	}
	if want := filenameStarValue(doc.FileName); !strings.HasSuffix(cd, want) {
		t.Fatalf("Content-Disposition 应以编码后的原文件名收尾：got %q want 后缀 %q", cd, want)
	}
	if ct := res.Header.Get("Content-Type"); ct != octetStream {
		t.Fatalf("文档响应类型应为 %s，得到 %s", octetStream, ct)
	}

	// 篡改 response-content-disposition（改回 inline 试图绕过强制下载）→ 403
	tampered := tamperQueryParam(docURL, "response-content-disposition", "inline")
	res2, err := http.Get(tampered)
	if err != nil {
		t.Fatalf("篡改后的地址请求失败: %v", err)
	}
	defer res2.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res2.Body, 1<<10))
	if res2.StatusCode != http.StatusForbidden {
		t.Fatalf("篡改 response 参数应验签失败 403，得到 HTTP %d", res2.StatusCode)
	}

	// ── 图片用途：内联 + 真实图片类型 ──
	pic := e.mustUploadOK(t, e.tokA, "image", "风景 图.png", pngBytes(t, 3, 2))
	_, res3 := e.presignGet(t, pic.ID)
	defer res3.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res3.Body, 1<<20))
	if res3.StatusCode != http.StatusOK {
		t.Fatalf("图片预签名地址应可访问，得到 HTTP %d", res3.StatusCode)
	}
	cd3 := res3.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd3, "inline; filename*=UTF-8''") {
		t.Fatalf("图片预签名应内联 inline，得到 %q", cd3)
	}
	if ct := res3.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("图片响应类型应为 image/png，得到 %s", ct)
	}
}

// presignGet 取预签名地址并直接 GET，返回地址与响应（调用方负责关 body）。
func (e *testEnv) presignGet(t *testing.T, fileID string) (string, *http.Response) {
	t.Helper()
	status, env := e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+fileID+"/url", nil, "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("取地址应 200/码0，得到 HTTP %d 码 %d（%s）", status, env.Code, env.Message)
	}
	var u urlJSON
	if err := json.Unmarshal(env.Data, &u); err != nil {
		t.Fatalf("data 不是 FileAccessUrl 形状: %v", err)
	}
	res, err := http.Get(u.URL)
	if err != nil {
		t.Fatalf("预签名地址请求失败: %v", err)
	}
	return u.URL, res
}

// tamperQueryParam 替换 URL 查询参数的值，其余（含签名）原样保留。
func tamperQueryParam(raw, key, val string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set(key, val)
	u.RawQuery = q.Encode()
	return u.String()
}
