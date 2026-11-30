package providers

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// 能力→模型 挑选规则的表驱动用例（规则本体见 model_select.go）：rerank
// 优先选「专司重排序」的模型，跳过被渠道误标能力的向量模型；embedding
// 同理反向；全部模型兼任两种能力时退回第一个（历史预置渠道数据的形态，
// 选择侧会记 Warn 提示标注能力）；chat 等单一能力照旧取第一个。

func caps(list ...string) []string { return list }

// TestSelectCapabilityModel 覆盖四种渠道形状下 rerank 与 embedding 的选择。
func TestSelectCapabilityModel(t *testing.T) {
	emb, rr := CapEmbedding, CapRerank
	cases := []struct {
		name       string
		models     []ModelCaps
		capability string
		want       string
	}{
		// 形状 1：预置渠道的两个模型（经 bootstrap 特判修正后的标注）
		{"预置渠道_取重排", []ModelCaps{
			{ID: "BAAI/bge-m3", Capabilities: caps(emb)},
			{ID: "BAAI/bge-reranker-v2-m3", Capabilities: caps(rr)},
		}, rr, "BAAI/bge-reranker-v2-m3"},
		{"预置渠道_取向量", []ModelCaps{
			{ID: "BAAI/bge-m3", Capabilities: caps(emb)},
			{ID: "BAAI/bge-reranker-v2-m3", Capabilities: caps(rr)},
		}, emb, "BAAI/bge-m3"},
		// 形状 2：只有一个模型（同时具备两种能力），没有更专司的选择
		{"单模型兼任_取重排", []ModelCaps{
			{ID: "only", Capabilities: caps(emb, rr)},
		}, rr, "only"},
		{"单模型兼任_取向量", []ModelCaps{
			{ID: "only", Capabilities: caps(emb, rr)},
		}, emb, "only"},
		// 形状 3：顺序颠倒（重排序模型排在最前）
		{"顺序颠倒_取向量", []ModelCaps{
			{ID: "rr-model", Capabilities: caps(rr)},
			{ID: "emb-model", Capabilities: caps(emb)},
		}, emb, "emb-model"},
		{"顺序颠倒_取重排", []ModelCaps{
			{ID: "rr-model", Capabilities: caps(rr)},
			{ID: "emb-model", Capabilities: caps(emb)},
		}, rr, "rr-model"},
		// 形状 4：用户在模型上单独标注过能力（以标注为准）。规则 2 只在
		// 「没有任何专司候选」时才会执行，不会推翻明确标注——即使兼任
		// 模型的 ID 更符合命名惯例
		{"单独标注_取重排", []ModelCaps{
			{ID: "bge-m3", Capabilities: caps(emb)},
			{ID: "custom-rerank", Capabilities: caps(rr)},
		}, rr, "custom-rerank"},
		{"单独标注_取向量", []ModelCaps{
			{ID: "bge-m3", Capabilities: caps(emb, rr)},
			{ID: "only-emb", Capabilities: caps(emb)},
		}, emb, "only-emb"},
		{"单独标注优先于命名启发式", []ModelCaps{
			{ID: "rerank-in-name", Capabilities: caps(emb, rr)},
			{ID: "no-keyword", Capabilities: caps(rr)},
		}, rr, "no-keyword"},
		// 存量预置渠道的形状（渠道能力整份复制给每个模型，全部候选兼任）：
		// 规则 2 的命名启发式——rerank 选 ID 含 rerank 的，embedding 选不含的
		{"存量复制渠道_取重排", []ModelCaps{
			{ID: "BAAI/bge-m3", Capabilities: caps(emb, rr)},
			{ID: "BAAI/bge-reranker-v2-m3", Capabilities: caps(emb, rr)},
		}, rr, "BAAI/bge-reranker-v2-m3"},
		{"存量复制渠道_取向量", []ModelCaps{
			{ID: "BAAI/bge-m3", Capabilities: caps(emb, rr)},
			{ID: "BAAI/bge-reranker-v2-m3", Capabilities: caps(emb, rr)},
		}, emb, "BAAI/bge-m3"},
		{"存量复制渠道_顺序颠倒_取向量", []ModelCaps{
			{ID: "BAAI/bge-reranker-v2-m3", Capabilities: caps(emb, rr)},
			{ID: "BAAI/bge-m3", Capabilities: caps(emb, rr)},
		}, emb, "BAAI/bge-m3"},
		// 大小写变体（Reranker / RERANK）同样命中命名启发式
		{"大小写变体_Reranker", []ModelCaps{
			{ID: "Qwen/Qwen3-Reranker-8B", Capabilities: caps(emb, rr)},
			{ID: "Qwen/Qwen3-Embedding-8B", Capabilities: caps(emb, rr)},
		}, rr, "Qwen/Qwen3-Reranker-8B"},
		{"大小写变体_RERANK", []ModelCaps{
			{ID: "RERANK-XL", Capabilities: caps(emb, rr)},
			{ID: "EMBED-XL", Capabilities: caps(emb, rr)},
		}, rr, "RERANK-XL"},
		// 启发式的局限：候选全都不含 rerank 字样，区分不出来，退回第一个
		{"全都不含rerank字样_取重排退回第一个", []ModelCaps{
			{ID: "model-a", Capabilities: caps(emb, rr)},
			{ID: "model-b", Capabilities: caps(emb, rr)},
		}, rr, "model-a"},
		{"全都含rerank字样_取向量退回第一个", []ModelCaps{
			{ID: "rerank-a", Capabilities: caps(emb, rr)},
			{ID: "rerank-b", Capabilities: caps(emb, rr)},
		}, emb, "rerank-a"},
		// chat 等单一能力照旧取第一个具备的
		{"对话取第一个", []ModelCaps{
			{ID: "chat-a", Capabilities: caps(CapChat)},
			{ID: "chat-b", Capabilities: caps(CapChat)},
		}, CapChat, "chat-a"},
		// 没有具备该能力的模型：空串
		{"无具备模型返回空", []ModelCaps{
			{ID: "emb-only", Capabilities: caps(emb)},
		}, rr, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SelectCapabilityModel(tc.models, tc.capability); got != tc.want {
				t.Fatalf("选中 %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestTestAutoSelectsSpecializedRerankModel 连通性测试省略 model_id 时的
// 自动选模型与运行时选择走同一份规则：rerank 自动选中重排序模型而不是
// 排在前面的向量模型。上游探测用不可达地址（不连真实服务），断言的是
// 选中的模型 ID 本身。
func TestTestAutoSelectsSpecializedRerankModel(t *testing.T) {
	logger := zerolog.Nop()
	st := newFakeStore()
	svc := NewService(st, mustCodec(t), usagex.NewRecorder(nil, logger), logger)
	p := &Provider{
		ID:           "01970000-0000-7000-8000-00000000aa01",
		UserID:       userIDPtr("01970000-0000-7000-8000-00000000b001"),
		Name:         "硅基流动 向量",
		Type:         "deepseek",
		BaseURL:      "http://127.0.0.1:1", // 不可达端口，探测必失败且瞬间返回
		Capabilities: []string{CapEmbedding, CapRerank},
		Models: []ModelRecord{
			{ID: "BAAI/bge-m3", Label: "BAAI/bge-m3", Capabilities: []string{CapEmbedding}},
			{ID: "BAAI/bge-reranker-v2-m3", Label: "BAAI/bge-reranker-v2-m3", Capabilities: []string{CapRerank}},
		},
		Status: statusEnabled,
	}
	// 密钥先加密入库（用明显的假密钥），Test 才能走到探测
	enc, _, err := svc.encryptKey("unit-test-secret", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	p.APIKeyEncrypted = enc
	if err := st.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Test(context.Background(), *p.UserID, p.ID, TestRequest{Capability: CapRerank})
	if err != nil {
		t.Fatal(err)
	}
	if res.ModelID != "BAAI/bge-reranker-v2-m3" {
		t.Fatalf("rerank 自动选模型应选中重排序模型，得到 %q", res.ModelID)
	}
	if res.Success {
		t.Fatal("不可达地址的探测不应成功")
	}
	// 对照：embedding 自动选中向量模型
	res2, err := svc.Test(context.Background(), *p.UserID, p.ID, TestRequest{Capability: CapEmbedding})
	if err != nil {
		t.Fatal(err)
	}
	if res2.ModelID != "BAAI/bge-m3" {
		t.Fatalf("embedding 自动选模型应选中向量模型，得到 %q", res2.ModelID)
	}

	// 存量预置渠道的形状：每个模型都带整份复制的渠道能力（emb+rerank），
	// rerank 自动选模型仍应选中 bge-reranker-v2-m3（规则 2 的命名启发式），
	// 而不是排在前面的向量模型
	legacy := &Provider{
		ID:           "01970000-0000-7000-8000-00000000aa02",
		UserID:       p.UserID, //nolint
		Name:         "存量形状 向量",
		Type:         "deepseek",
		BaseURL:      "http://127.0.0.1:1",
		Capabilities: []string{CapEmbedding, CapRerank},
		Models: []ModelRecord{
			{ID: "BAAI/bge-m3", Label: "BAAI/bge-m3", Capabilities: []string{CapEmbedding, CapRerank}},
			{ID: "BAAI/bge-reranker-v2-m3", Label: "BAAI/bge-reranker-v2-m3", Capabilities: []string{CapEmbedding, CapRerank}},
		},
		Status: statusEnabled,
	}
	enc2, _, encErr := svc.encryptKey("unit-test-secret", legacy.ID)
	if encErr != nil {
		t.Fatal(encErr)
	}
	legacy.APIKeyEncrypted = enc2
	if err := st.Create(context.Background(), legacy); err != nil {
		t.Fatal(err)
	}
	res3, err := svc.Test(context.Background(), *legacy.UserID, legacy.ID, TestRequest{Capability: CapRerank})
	if err != nil {
		t.Fatal(err)
	}
	if res3.ModelID != "BAAI/bge-reranker-v2-m3" {
		t.Fatalf("存量复制形状下 rerank 自动选模型应选中 bge-reranker-v2-m3，得到 %q", res3.ModelID)
	}
}
