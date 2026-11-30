package auth

// 安全加固相关守卫的单测：登录时序对齐的哑哈希、单台设备吊销的归属条件、
// 头像校验器缺失时的行为。涉及的问题与修法见各用例注释。

import (
	"context"
	"net/http"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// resetDummyHashForTest 清空包级哑哈希缓存：时序对齐的用例需要从零构造
// 「首次计算被中断」的场景（测试串行执行，不存在并发干扰）。
func resetDummyHashForTest() {
	dummyHashMu.Lock()
	defer dummyHashMu.Unlock()
	dummyHash = ""
}

// 时序对齐的哑哈希不得被一次取消永久禁用：Argon2 信号量满载时，首个「用户
// 不存在」的登录请求即使已取消，哑哈希也只应推迟完成（用 Background 等信号
// 量），而不是把「只算一次」的标记消耗掉。旧实现（sync.Once + 请求 ctx）在
// 同样场景下会永久跳过 Argon2，「账号不存在」的响应时间差重新变成邮箱枚举
// 的侧信道。
func TestDummyHashRecoversAfterCanceledFirstCall(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	resetDummyHashForTest()

	// 占满 Argon2 信号量，模拟满载
	n := cap(s.argonSem)
	for i := 0; i < n; i++ {
		s.argonSem <- struct{}{}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // 模拟请求在排队等待信号量期间已被取消
		s.dummyArgon(ctx, "some-guessed-password")
	}()
	// 让出一个名额：修复后的实现用 context.Background() 等信号量，拿到名额
	// 后会完成计算；旧实现在这里直接返回且从此永久跳过
	<-s.argonSem
	<-done

	if dummyHash == "" {
		t.Fatal("首次调用被取消后哑哈希应仍能就绪（不得把一次性标记消耗掉）")
	}

	// 还信号量于后续用例
	for len(s.argonSem) > 0 {
		<-s.argonSem
	}

	// 第二次调用：哑哈希已就绪，等价开销照常执行且不重算
	s.dummyArgon(context.Background(), "another-guess")
	if dummyHash == "" {
		t.Fatal("第二次调用后哑哈希应保持就绪")
	}
}

// 单台设备吊销的 UPDATE 带归属条件：拿别人的设备 ID 登出按 404（不存在或
// 无权）处理且设备保持未吊销；自己的设备照常下线。行级兜底不再只依赖服务
// 层「先查后改」的读窗口。
func TestRevokeDeviceOwnershipGuard(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, newFakeLimiter())
	seedUser(t, f, "guard-owner@example.com", "password-123", statusActive)
	seedUser(t, f, "guard-other@example.com", "password-123", statusActive)
	_, devOwner := loginFor(t, s, f, "guard-owner@example.com", "password-123")
	_, devOther := loginFor(t, s, f, "guard-other@example.com", "password-123")

	// owner 冒用 other 的设备 ID 登出：UPDATE 的归属条件不命中 → 404
	err := s.Logout(context.Background(), devOwner.UserID, devOther.ID, false)
	if errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("吊销他人设备应按不存在处理（404），得到 %v", err)
	}
	if devOther.RevokedAt != nil {
		t.Fatal("他人设备不应被吊销")
	}

	// 自己的设备照常吊销
	if err := s.Logout(context.Background(), devOther.UserID, devOther.ID, false); err != nil {
		t.Fatalf("登出自己的设备应成功: %v", err)
	}
	if devOther.RevokedAt == nil {
		t.Fatal("自己的设备应被吊销")
	}
}

// 头像校验器未装配时不得静默跳过归属校验：设置头像应报内部错误且不写入，
// 而不是把任意文件 ID 直接写进头像；清除头像（不指定文件）不依赖校验器，
// 照常放行。
func TestUpdateProfileAvatarCheckerRequired(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil) // 未注入头像校验器
	u := seedUser(t, f, "nochecker@example.com", "password-123", statusActive)
	avatar := "01960000-0000-7000-8000-00000000b010"

	_, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Avatar: &avatar, AvatarSet: true})
	if errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("校验器缺失应报内部错误，得到 %v", err)
	}
	if f.byID[u.ID].AvatarFileID != nil {
		t.Fatal("校验器缺失时不应写入头像")
	}

	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{AvatarSet: true}); err != nil {
		t.Fatalf("清除头像不应依赖校验器: %v", err)
	}
}
