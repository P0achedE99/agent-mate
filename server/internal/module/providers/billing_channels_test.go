package providers

// 用量对账窄方法（ListBillingChannels）的单测。fakeStore 的新方法放在
// 本文件：共享的 service_test.go 不动，避免与并行切片互相踩。

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
)

// ListEnabledByIDs 让 fakeStore 满足扩展后的 store 接口：返回测试里登记的、
// 指定类型且启用中、且在 ID 列表里的渠道。
func (f *fakeStore) ListEnabledByIDs(_ context.Context, providerType string, providerIDs []string) ([]Provider, error) {
	want := map[string]bool{}
	for _, id := range providerIDs {
		want[id] = true
	}
	var out []Provider
	for _, p := range f.items {
		if p.Status == statusEnabled && p.Type == providerType && want[p.ID] {
			out = append(out, *p)
		}
	}
	return out, nil
}

// TestListBillingChannelsSkipsUndecryptable 只返回启用中的 openai_compatible
// 渠道；密文坏掉的渠道跳过，不挡住其余渠道。
func TestListBillingChannelsSkipsUndecryptable(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.Nop())
	ctx := context.Background()

	good, err := svc.Create(ctx, unitTestUser, sampleCreate("中转站"))
	if err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}
	// 启用中的异类渠道不该出现
	other := sampleCreate("异类渠道")
	other.Type = "anthropic"
	if _, err := svc.Create(ctx, unitTestUser, other); err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}

	// 密文坏掉的同类渠道：应被跳过而不是报错
	brokenCh, err := svc.Create(ctx, unitTestUser, sampleCreate("坏密文渠道"))
	if err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}
	st.items[brokenCh.ID].APIKeyEncrypted = "not-a-valid-ciphertext"

	chans, err := svc.ListBillingChannels(ctx, []string{good.ID, brokenCh.ID})
	if err != nil {
		t.Fatalf("ListBillingChannels 失败: %v", err)
	}
	if len(chans) != 1 || chans[0].ID != good.ID {
		t.Fatalf("应只剩 ID 列表里启用中的 openai_compatible 渠道，得到 %+v", chans)
	}
	if chans[0].APIKey != "sk-unit-test-1234567890abcdef" {
		t.Fatalf("密钥应已解密：%q", chans[0].APIKey)
	}
	if chans[0].Type != providerTypeOpenAICompatible {
		t.Fatalf("类型应原样带出：%+v", chans[0])
	}
}

// TestListBillingChannelsOnlyRequestedIDs 只解密 ID 列表里的渠道：列表外的
// 启用渠道（本轮没有活动用量）不出现，明文密钥不进内存。
func TestListBillingChannelsOnlyRequestedIDs(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.Nop())
	ctx := context.Background()

	inList, err := svc.Create(ctx, unitTestUser, sampleCreate("列表内"))
	if err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}
	outside, err := svc.Create(ctx, unitTestUser, sampleCreate("列表外"))
	if err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}

	chans, err := svc.ListBillingChannels(ctx, []string{inList.ID})
	if err != nil {
		t.Fatalf("ListBillingChannels 失败: %v", err)
	}
	if len(chans) != 1 || chans[0].ID != inList.ID {
		t.Fatalf("应只返回列表内的渠道，得到 %+v", chans)
	}
	_ = outside // 列表外渠道已在库里，但本轮未返回
}
