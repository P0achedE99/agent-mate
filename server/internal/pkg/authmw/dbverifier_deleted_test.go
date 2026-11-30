package authmw

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// fakeDeletedChecker 是 deviceChecker 的假实现：账号已注销、设备本身可用，
// 设备归属与令牌声明里的主体一致（对照组要放行）。
type fakeDeletedChecker struct{ deleted bool }

func (f fakeDeletedChecker) deviceState(context.Context, string) (deviceStateResult, error) {
	return deviceStateResult{
		Alive:        true,
		Disabled:     false,
		Deleted:      f.deleted,
		Role:         "user",
		DeviceUserID: "user-1",
	}, nil
}

// TestVerifyAccessDeletedRejected（P2-K）：已注销账号的访问令牌在受保护
// 路由上一律被拒（403/15201「账号已注销」），优先于停用与设备状态判定。
func TestVerifyAccessDeletedRejected(t *testing.T) {
	mgr := jwtx.NewManager("unit-test-secret-not-a-real-key-with-extra-padding", time.Minute, time.Hour)
	v := &DBVerifier{mgr: mgr, device: fakeDeletedChecker{deleted: true}}

	// 签一枚访问令牌：IssueAccess 返回 (token, exp, err)
	token, _, err := mgr.IssueAccess("user-1", "device-1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.VerifyAccess(context.Background(), token)
	if err != ErrAccountDeleted {
		t.Fatalf("已注销账号应返回 ErrAccountDeleted，got %v", err)
	}

	// 对照组：未注销的正常账号放行
	v2 := &DBVerifier{mgr: mgr, device: fakeDeletedChecker{deleted: false}}
	idy, err := v2.VerifyAccess(context.Background(), token)
	if err != nil || idy.UserID != "user-1" {
		t.Fatalf("未注销账号应放行: %v %v", idy, err)
	}
}
