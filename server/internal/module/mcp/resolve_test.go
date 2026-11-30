package mcp

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
)

// resolve_test.go：装配对话工具用的只读解析（ResolveMeta）——不解密鉴权头，
// 归属校验与 ResolveByID 同口径。

// TestResolveMetaNoDecrypt 只读解析不碰解密：codec 未配置（解密必然失败）
// 时仍能取到元信息——解密只该发生在真正执行调用的 CallTool 里；对照的
// ResolveByID 在同一状态下会因解密失败报错。
func TestResolveMetaNoDecrypt(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	svc := NewService(st, mustCodec(t), zerolog.Nop())
	req := sampleCreate("meta")
	req.AuthHeader = unitTestHeader // 已配置鉴权头的服务器
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}

	// 只读实例：codec 为 nil，任何解密都会失败
	ro := NewService(st, nil, zerolog.Nop())
	meta, err := ro.ResolveMeta(ctx, testUserA, dto.ID)
	if err != nil {
		t.Fatalf("只读解析不应解密鉴权头: %v", err)
	}
	if meta.ID != dto.ID || meta.Name != dto.Name || meta.Sensitive {
		t.Fatalf("元信息不对: %+v", meta)
	}
	if _, err := ro.ResolveByID(ctx, testUserA, dto.ID); err == nil {
		t.Fatal("对照：解密版解析在 codec 缺失时应报错（解密只属于执行路径）")
	}
}

// TestResolveMetaOwnership 归属校验与 ResolveByID 同口径：非本人的与不存在
// 的一律 404。
func TestResolveMetaOwnership(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	req := sampleCreate("meta-own")
	dto, err := svc.Create(ctx, testUserA, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolveMeta(ctx, testUserB, dto.ID); err == nil {
		t.Fatal("非本人服务器应 404")
	}
	if _, err := svc.ResolveMeta(ctx, testUserA, "not-a-uuid"); err == nil {
		t.Fatal("非 UUID 应 404")
	}
}
