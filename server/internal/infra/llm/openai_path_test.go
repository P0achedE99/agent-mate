package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 向量与重排序必须打到各自的路径上。
// 曾经有一个缺陷：共用的发送函数把路径写死成了对话接口，向量请求被发到了
// /chat/completions，而当时的假服务端不检查路径，没有测出来。
func TestEmbedAndRerankUseTheirOwnPaths(t *testing.T) {
	paths := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/embeddings":
			w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":1,"completion_tokens":0,"total_tokens":1}}`))
		case "/rerank":
			w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.9}]}`))
		default:
			w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2]}]}`))
		}
	}))
	defer srv.Close()

	ad, err := New(Endpoint{Type: "openai_compatible", BaseURL: srv.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatal(err)
	}
	embedder, ok := ad.(Embedder)
	if !ok {
		t.Fatal("适配器应实现 Embedder")
	}
	if _, _, err := embedder.Embed(context.Background(), "emb", []string{"甲"}); err != nil {
		t.Fatal(err)
	}
	reranker, ok := ad.(Reranker)
	if !ok {
		t.Fatal("适配器应实现 Reranker")
	}
	if _, err := reranker.Rerank(context.Background(), "rr", "查询", []string{"文档"}, 1); err != nil {
		t.Fatal(err)
	}
	first, second := <-paths, <-paths
	if first != "/embeddings" || second != "/rerank" {
		t.Fatalf("请求路径不对: 向量 %s，重排序 %s", first, second)
	}
}
