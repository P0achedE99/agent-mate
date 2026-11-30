package knowledge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// fakeVerifier 是恒通过的令牌校验器：所有请求都认作 uidA。
type fakeVerifier struct{}

func (fakeVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: uidA}, nil
}

// newTestRouter 挂载 Handler 并返回可直连的 gin 引擎（挂载这一步本身
// 就能暴露路由冲突——gin 在同方法树下静/参数段冲突会 panic）。
func newTestRouter(t *testing.T, svc *Service) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1")
	if err := NewHandler(svc, fakeVerifier{}, testLogger()).Mount(g); err != nil {
		t.Fatalf("挂载路由失败: %v", err)
	}
	return r
}

// doJSON 向 gin 引擎发请求并解析统一响应包（带 Bearer 头过鉴权中间件）。
func doJSON(t *testing.T, r *gin.Engine, method, path, body string) (int, resp.Envelope) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env resp.Envelope
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是统一响应包: %s", w.Body.String())
		}
	}
	return w.Code, env
}

func newHandlerFixture(t *testing.T) (*gin.Engine, *ingestFixture) {
	t.Helper()
	fx := newIngestFixture(t)
	return newTestRouter(t, fx.svc), fx
}

func TestHandlerRoutesExist(t *testing.T) {
	r, _ := newHandlerFixture(t)
	// 建库（201）
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases",
		`{"name":"契约库","visibility":"private","chunking":{"strategy":"separator","chunk_size":300,"overlap":50,"separator":"\n"}}`)
	if code != http.StatusCreated {
		t.Fatalf("建库应 201: %d %s", code, env.Message)
	}
	data, _ := env.Data.(map[string]any)
	kbID, _ := data["id"].(string)
	if data["embedding"] == nil || data["chunking"] == nil || data["is_owner"] != true ||
		data["document_status_counts"] == nil {
		t.Fatalf("KnowledgeBase 契约字段缺失: %v", data)
	}
	embedding, _ := data["embedding"].(map[string]any)
	if embedding["provider_id"] == "" || embedding["model"] == "" || embedding["dims"] == nil {
		t.Fatalf("embedding 三元组缺失: %v", embedding)
	}
	chunking, _ := data["chunking"].(map[string]any)
	if chunking["chunk_size"] != float64(300) || chunking["overlap"] != float64(50) {
		t.Fatalf("chunking 应回显配置: %v", chunking)
	}

	// 列表（200，分页包装）
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases?scope=all&q=", "")
	if code != http.StatusOK {
		t.Fatalf("列表应 200: %d", code)
	}
	pageData, _ := env.Data.(map[string]any)
	for _, k := range []string{"list", "total", "page", "page_size"} {
		if _, ok := pageData[k]; !ok {
			t.Fatalf("分页包装缺 %s: %v", k, pageData)
		}
	}

	// 详情 / 修改 / 删除（204 无响应体）
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases/"+kbID, "")
	if code != http.StatusOK {
		t.Fatalf("详情应 200: %d", code)
	}
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/knowledge-bases/"+kbID, `{"description":"新描述"}`)
	if code != http.StatusOK {
		t.Fatalf("修改应 200: %d", code)
	}
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/knowledge-bases/"+kbID+"?cascade=false", "")
	if code != http.StatusNoContent {
		t.Fatalf("删除应 204: %d", code)
	}

	// 非法 UUID 路径参数 → 404
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases/not-a-uuid", "")
	if code != http.StatusNotFound {
		t.Fatalf("非法 UUID 应 404: %d", code)
	}
}

func TestHandlerDocumentEndpoints(t *testing.T) {
	r, fx := newHandlerFixture(t)
	kbID := fx.kb.ID
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "doc.txt", []byte("正文。"))

	// 建文档（202）
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/documents",
		`{"file_id":"`+fileID+`"}`)
	if code != http.StatusAccepted {
		t.Fatalf("建文档应 202: %d %s", code, env.Message)
	}
	data, _ := env.Data.(map[string]any)
	docID, _ := data["id"].(string)
	if data["status"] != StatusPending {
		t.Fatalf("新文档应 pending: %v", data["status"])
	}

	// from-url（202）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/documents/from-url",
		`{"url":"https://example.com/a"}`)
	if code != http.StatusAccepted {
		t.Fatalf("from-url 应 202: %d %s", code, env.Message)
	}
	// 非 http(s) → 422
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/documents/from-url",
		`{"url":"ftp://example.com/a"}`)
	if code != http.StatusUnprocessableEntity || env.Code != 12100 {
		t.Fatalf("非 http url 应 422/12100: %d %d", code, env.Code)
	}

	// 文档列表 / 详情 / PATCH 标题
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases/"+kbID+"/documents?page=1&page_size=10", "")
	if code != http.StatusOK {
		t.Fatalf("文档列表应 200: %d", code)
	}
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/knowledge-bases/"+kbID+"/documents/"+docID,
		`{"title":"新标题"}`)
	if code != http.StatusOK {
		t.Fatalf("改标题应 200: %d %s", code, env.Message)
	}

	// retry（非 failed → 409/12103）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/documents/"+docID+"/retry", "")
	if code != http.StatusConflict || env.Code != 12103 {
		t.Fatalf("pending 文档重试应 409/12103: %d %d", code, env.Code)
	}
	// reindex（202）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/documents/"+docID+"/reindex", "")
	if code != http.StatusAccepted {
		t.Fatalf("reindex 应 202: %d %s", code, env.Message)
	}
	// replace（202）
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/documents/"+docID+"/replace",
		`{"file_id":"`+fileID+`"}`)
	if code != http.StatusAccepted {
		t.Fatalf("replace 应 202: %d", code)
	}
	// 删除（204）
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/knowledge-bases/"+kbID+"/documents/"+docID, "")
	if code != http.StatusNoContent {
		t.Fatalf("删除文档应 204: %d", code)
	}
	// 删除不存在的文档 → 404
	code, _ = doJSON(t, r, http.MethodDelete, "/api/v1/knowledge-bases/"+kbID+"/documents/"+idgen.NewID(), "")
	if code != http.StatusNotFound {
		t.Fatalf("删除不存在文档应 404: %d", code)
	}
}

func TestHandlerReindexAndPreviewAndSearch(t *testing.T) {
	r, fx := newHandlerFixture(t)
	kbID := fx.kb.ID
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "doc.txt", []byte("关于猫的正文。"))

	// 全库重建 → 202 {queued: n}
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/reindex", "")
	if code != http.StatusAccepted {
		t.Fatalf("重建应 202: %d %s", code, env.Message)
	}
	data, _ := env.Data.(map[string]any)
	if _, ok := data["queued"]; !ok {
		t.Fatalf("重建响应应带 queued: %v", data)
	}

	// 预览 → 200 {chunks: [...]}
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/chunks/preview",
		`{"text":"文本"}`)
	if code != http.StatusOK {
		t.Fatalf("预览应 200: %d %s", code, env.Message)
	}
	data, _ = env.Data.(map[string]any)
	if _, ok := data["chunks"]; !ok {
		t.Fatalf("预览响应应带 chunks: %v", data)
	}
	// 二选一校验 → 422
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/chunks/preview", `{}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("预览无来源应 422: %d", code)
	}

	// 检索（空库：无命中但 200 {hits: []}）
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/search",
		`{"query":"猫","top_k":5,"rerank":false}`)
	if code != http.StatusOK {
		t.Fatalf("检索应 200: %d %s", code, env.Message)
	}
	data, _ = env.Data.(map[string]any)
	if _, ok := data["hits"]; !ok {
		t.Fatalf("检索响应应带 hits: %v", data)
	}
	// query 超长 → 422（binding 层）
	long := strings.Repeat("字", 2001)
	body, _ := json.Marshal(map[string]string{"query": long})
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+kbID+"/search", string(body))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("超长 query 应 422: %d", code)
	}
}

// 检索测试端点不多返回：top_k=1 严格只回 1 条（修复前端点共用对话侧入口，
// 超量返回库里全部 4 块候选，违反契约「top_k 是返回条数上限」）。
func TestHandlerSearchStrictTopK(t *testing.T) {
	fx := newSearchFixture(t)
	r := newTestRouter(t, fx.svc)
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+fx.kb.ID+"/search",
		`{"query":"猫","top_k":1}`)
	if code != http.StatusOK {
		t.Fatalf("检索应 200: %d %s", code, env.Message)
	}
	data, _ := env.Data.(map[string]any)
	hits, _ := data["hits"].([]any)
	if len(hits) != 1 {
		t.Fatalf("top_k=1 应只返回 1 条，得到 %d: %v", len(hits), data["hits"])
	}
}

// 检索测试端点的可访问性：对他人的私有库检索返回 404（修复前按对话侧口径
// 跳过不可访问的库，返回 200 空结果，掩盖了库不存在/无权访问的事实）。
func TestHandlerSearchInaccessibleKB(t *testing.T) {
	fx := newSearchFixture(t)
	r := newTestRouter(t, fx.svc)
	otherKB, err := fx.svc.CreateKB(context.Background(), uidB, KnowledgeBaseCreateRequest{Name: "他人私有库"})
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	code, _ := doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+otherKB.ID+"/search", `{"query":"猫"}`)
	if code != http.StatusNotFound {
		t.Fatalf("他人私有库检索应 404: %d", code)
	}
	// 已删除的库同样 404
	fx.st.mu.Lock()
	delete(fx.st.kbs, fx.kb.ID)
	fx.st.mu.Unlock()
	code, _ = doJSON(t, r, http.MethodPost, "/api/v1/knowledge-bases/"+fx.kb.ID+"/search", `{"query":"猫"}`)
	if code != http.StatusNotFound {
		t.Fatalf("已删除库检索应 404: %d", code)
	}
}

func TestHandlerNotFoundAndAuth(t *testing.T) {
	r, fx := newHandlerFixture(t)
	// 他人（这里 fixture 只有 uidA 能过验证器）→ 用不存在的 kb 走 404
	code, _ := doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases/"+idgen.NewID(), "")
	if code != http.StatusNotFound {
		t.Fatalf("不存在的库应 404: %d", code)
	}
	// scope 非法 → 12100
	code, env := doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases?scope=bogus", "")
	if code != http.StatusUnprocessableEntity || env.Code != 12100 {
		t.Fatalf("非法 scope 应 422/12100: %d %d", code, env.Code)
	}
	// 文档挂在别的库下 → 404（归属链校验）
	other, err := fx.svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{Name: "另一个库"})
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "doc.txt", []byte("正文。"))
	dto, err := fx.svc.CreateDocumentFromFile(context.Background(), uidA, fx.kb.ID, CreateDocumentRequest{FileID: fileID})
	if err != nil {
		t.Fatalf("建文档失败: %v", err)
	}
	code, _ = doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases/"+other.ID+"/documents/"+dto.ID, "")
	if code != http.StatusNotFound {
		t.Fatalf("跨库访问文档应 404: %d", code)
	}
	// 错误码统一走 errs 号段：响应包 data 为 null 时也不缺字段
	_, env = doJSON(t, r, http.MethodGet, "/api/v1/knowledge-bases/"+idgen.NewID(), "")
	if env.Code != errs.CodeNotFound {
		t.Fatalf("404 响应包业务码应为 10004: %d", env.Code)
	}
}
