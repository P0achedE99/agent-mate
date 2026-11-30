package ctxx

import (
	"context"
	"testing"
)

func TestUserIDRoundtrip(t *testing.T) {
	ctx := context.Background()
	if _, ok := UserID(ctx); ok {
		t.Fatal("空 context 不应有用户 ID")
	}
	if MustUserID(ctx) != "" {
		t.Fatal("缺失时应为空串")
	}
	ctx = WithUserID(ctx, "0195e6c1-7e1f-7cc2-b3a4-9d1a0c5e7f01")
	got, ok := UserID(ctx)
	if !ok || got != "0195e6c1-7e1f-7cc2-b3a4-9d1a0c5e7f01" {
		t.Fatalf("得到 (%q, %v)", got, ok)
	}
}

func TestDeviceIDRoundtrip(t *testing.T) {
	ctx := context.Background()
	if _, ok := DeviceID(ctx); ok {
		t.Fatal("空 context 不应有设备 ID")
	}
	if MustDeviceID(ctx) != "" {
		t.Fatal("缺失时应为空串")
	}
	ctx = WithDeviceID(ctx, "0195e6c1-7e1f-7cc2-b3a4-9d1a0c5e7f02")
	got, ok := DeviceID(ctx)
	if !ok || got != "0195e6c1-7e1f-7cc2-b3a4-9d1a0c5e7f02" {
		t.Fatalf("得到 (%q, %v)", got, ok)
	}
}

// 三个 key 互不串扰。
func TestKeysIndependent(t *testing.T) {
	ctx := WithUserID(WithDeviceID(WithRequestID(context.Background(), "req-1"), "dev-1"), "user-1")
	if MustUserID(ctx) != "user-1" || MustDeviceID(ctx) != "dev-1" || RequestID(ctx) != "req-1" {
		t.Fatal("ID 互相串扰")
	}
}

func TestRequestIDRoundtrip(t *testing.T) {
	ctx := WithRequestID(context.Background(), "req-1")
	if got := RequestID(ctx); got != "req-1" {
		t.Fatalf("得到 %q", got)
	}
	if RequestID(context.Background()) != "" {
		t.Fatal("缺失时应为空串")
	}
}
