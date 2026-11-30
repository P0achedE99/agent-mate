package knowledge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// errsUserMsg 取业务错误给用户看的中文说明（剪藏的失败原因都在 UserMsg 里）。
func errsUserMsg(err error) string { return errs.From(err).UserMsg }

// clip_test.go：网页剪藏（D10）的服务层用例。抓取走 httptest 假上游
//（netguard 对测试进程放行环回地址，见 netguard.DisableForTests 的注释），
// 不连任何真实网站；入库与重复检测走内存假仓储。

// clipFixture 是剪藏用例的装置：标准摄取装置 + 关掉出站校验（httptest 的
// 上游是环回地址）。
func clipFixture(t *testing.T) *ingestFixture {
	t.Helper()
	fx := newIngestFixture(t)
	netguard.DisableForTests()
	t.Cleanup(netguard.EnableForTests)
	return fx
}

// clipServer 起一个返回固定内容与 Content-Type 的假上游。
func clipServer(t *testing.T, contentType, body string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestClipFromURLSuccess 新链接：抓取入库（pending、真实标题、来源链接、
// 排队摄取），返回正文前 2000 字与字数。
func TestClipFromURLSuccess(t *testing.T) {
	fx := clipFixture(t)
	long := strings.Repeat("味", 2500)
	srv := clipServer(t, "text/plain; charset=utf-8", long, http.StatusOK)
	res, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, srv.URL+"/chengdu-food")
	if err != nil {
		t.Fatal(err)
	}
	if res.Existed {
		t.Fatal("新链接不应标记为已存在")
	}
	doc := res.Document
	if doc.Status != StatusPending {
		t.Fatalf("新文档应为 pending（后台完成索引）: %s", doc.Status)
	}
	if doc.SourceURL == nil || *doc.SourceURL != srv.URL+"/chengdu-food" {
		t.Fatalf("应记录来源链接: %v", doc.SourceURL)
	}
	if got := len([]rune(res.Preview)); got != clipPreviewRunes {
		t.Fatalf("预览应截到前 %d 字: %d", clipPreviewRunes, got)
	}
	if res.CharCount != 2500 {
		t.Fatalf("字数应按字符计: %d", res.CharCount)
	}
	if doc.Filename != "chengdu-food" {
		t.Fatalf("filename 应取路径末段: %q", doc.Filename)
	}
	if fx.mq.published() != 1 {
		t.Fatalf("应排队摄取一次: %d", fx.mq.published())
	}
	// 与「从链接导入」同一条入库路径：文档在库里可查、来源一致
	stored, err := fx.st.GetDoc(context.Background(), doc.ID)
	if err != nil || stored == nil {
		t.Fatalf("文档应已入库: %v %v", err, stored)
	}
	if stored.KnowledgeBaseID != fx.kb.ID || stored.SourceType != SourceURL {
		t.Fatalf("入库形状不对: %+v", stored)
	}
}

// TestClipFromURLDuplicate 同一链接在同一库里已存过：不重复建文档，返回
// 已有文档并标记 Existed。
func TestClipFromURLDuplicate(t *testing.T) {
	fx := clipFixture(t)
	srv := clipServer(t, "text/plain; charset=utf-8", "第一次的内容", http.StatusOK)
	first, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, srv.URL+"/page")
	if err != nil {
		t.Fatal(err)
	}
	second, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, srv.URL+"/page")
	if err != nil {
		t.Fatal(err)
	}
	if !second.Existed {
		t.Fatal("第二次应标记为已存在")
	}
	if second.Document.ID != first.Document.ID {
		t.Fatalf("应返回已有文档: %s vs %s", second.Document.ID, first.Document.ID)
	}
	if second.Preview != "" {
		t.Fatalf("已存在时不需要正文预览: %q", second.Preview)
	}
	// 队列只在第一次入库时投递过（重复检测不建新文档、不排队）
	if fx.mq.published() != 1 {
		t.Fatalf("重复剪藏不应再次排队: %d", fx.mq.published())
	}
	// 同一链接在另一个库不算重复
	other := newPrivateKB(t, fx.svc, fx.userID)
	third, err := fx.svc.ClipFromURL(context.Background(), fx.userID, other.ID, srv.URL+"/page")
	if err != nil {
		t.Fatal(err)
	}
	if third.Existed || third.Document.ID == first.Document.ID {
		t.Fatal("另一个库应正常新建")
	}
}

// TestClipFromURLFetchFailures 抓取失败的中文原因：404、拒绝访问、空正文、
// 解析不了的类型，都按业务错误回给模型而不 panic。
func TestClipFromURLFetchFailures(t *testing.T) {
	fx := clipFixture(t)
	cases := []struct {
		name        string
		contentType string
		status      int
		body        string
		want        string
	}{
		{"404", "text/plain", http.StatusNotFound, "", "HTTP 404"},
		{"403", "text/plain", http.StatusForbidden, "", "HTTP 403"},
		{"空正文", "text/plain", http.StatusOK, "   ", "没有可提取的正文"},
		{"解析不了", "text/html", http.StatusOK, "<html><body>只有 HTML</body></html>", "暂不支持解析"},
	}
	for _, c := range cases {
		srv := clipServer(t, c.contentType, c.body, c.status)
		_, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, srv.URL+"/x")
		if err == nil || !strings.Contains(errsUserMsg(err), c.want) {
			t.Fatalf("%s 应回含 %q 的中文原因: %v", c.name, c.want, err)
		}
	}
}

// TestClipFromURLGuards 装配前的守门：非 http(s) 链接拒绝；别人的库拒绝；
// 内网地址被出站防护拦下（不关 netguard 的单独用例）。
func TestClipFromURLGuards(t *testing.T) {
	fx := newIngestFixture(t)
	srv := clipServer(t, "text/plain; charset=utf-8", "内容", http.StatusOK)
	// 非 http(s) scheme
	if _, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, "ftp://example.com/a"); err == nil ||
		!strings.Contains(errsUserMsg(err), "http") {
		t.Fatalf("非 http(s) 链接应拒绝: %v", err)
	}
	// 别人的库：ownKB 校验按不存在处理
	if _, err := fx.svc.ClipFromURL(context.Background(), "22222222-2222-2222-2222-222222222222", fx.kb.ID, srv.URL+"/a"); err == nil {
		t.Fatal("别人的库应拒绝")
	}
	// 不存在的库
	if _, err := fx.svc.ClipFromURL(context.Background(), fx.userID, "33333333-3333-3333-3333-333333333333", srv.URL+"/a"); err == nil {
		t.Fatal("不存在的库应拒绝")
	}
	// 环回地址在真实校验下被 netguard 拒绝（本用例不关出站校验）
	if _, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, srv.URL+"/a"); err == nil ||
		!strings.Contains(errsUserMsg(err), "内网或保留地址") {
		t.Fatalf("环回地址应被出站防护拒绝: %v", err)
	}
}

// TestFetchViaChannelSharedWithIngest 抓取渠道路径与摄取流水线共用：
// 配了抓取渠道时剪藏走同一入口，正文为空按「没有可提取的正文」回。
func TestFetchViaChannelSharedWithIngest(t *testing.T) {
	fx := clipFixture(t)
	fx.svc.fetch = &fakeFetch{hasChan: true, title: "抓到的标题", content: "# 网页正文\n有内容。"}
	res, err := fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, "https://example.com/via-channel")
	if err != nil {
		t.Fatal(err)
	}
	if res.Document.Title != "抓到的标题" {
		t.Fatalf("应使用抓取渠道带回的标题: %q", res.Document.Title)
	}
	if !strings.Contains(res.Preview, "网页正文") {
		t.Fatalf("预览应来自渠道正文: %q", res.Preview)
	}
	// 空正文
	fx.svc.fetch = &fakeFetch{hasChan: true, title: "t", content: "   "}
	_, err = fx.svc.ClipFromURL(context.Background(), fx.userID, fx.kb.ID, "https://example.com/empty")
	if err == nil || !strings.Contains(errsUserMsg(err), "没有可提取的正文") {
		t.Fatalf("渠道空正文应给出中文原因: %v", err)
	}
}
