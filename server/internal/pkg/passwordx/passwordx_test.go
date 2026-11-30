package passwordx

import (
	"strings"
	"testing"
)

func TestHashVerifyRoundtrip(t *testing.T) {
	h, err := Hash("fake-test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$") {
		t.Fatalf("哈希串前缀不对: %s", h)
	}
	ok, err := Verify("fake-test-password-123", h)
	if err != nil {
		t.Fatalf("校验出错: %v", err)
	}
	if !ok {
		t.Fatal("正确密码应通过校验")
	}
	ok, _ = Verify("wrong-password", h)
	if ok {
		t.Fatal("错误密码不应通过校验")
	}
}

func TestHashUniqueSalts(t *testing.T) {
	h1, _ := Hash("same-password")
	h2, _ := Hash("same-password")
	if h1 == h2 {
		t.Fatal("同密码两次哈希应因随机盐而不同")
	}
}

func TestVerifyBadEncoded(t *testing.T) {
	for _, bad := range []string{
		"",
		"$argon2id$short",
		"$bcrypt$v=19$m=1,t=1,p=1$abc$def",
		"$argon2id$noversion$m=1,t=1,p=1$abc$def",
	} {
		if _, err := Verify("x", bad); err == nil {
			t.Fatalf("非法哈希串 %q 应报错", bad)
		}
	}
}

// 哈希串解析出的参数越界：返回错误而不是 panic（m=0/t=0 会让 argon2 panic，
// 巨大 m 会把校验接口变成内存耗尽的拒绝服务入口）。
func TestVerifyRejectsOutOfBoundsParams(t *testing.T) {
	valid := "password-under-test-0001"
	h, err := Hash(valid)
	if err != nil {
		t.Fatal(err)
	}
	// 用合法哈希替换参数段，构造越界变体
	parts := strings.Split(h, "$")
	if _, err := Verify(valid, strings.Join([]string{"", "argon2id", "v=19", "m=0,t=0,p=0", parts[4], parts[5]}, "$")); err == nil {
		t.Fatal("m=0 应返回错误而不是 panic")
	}
	if _, err := Verify(valid, strings.Join([]string{"", "argon2id", "v=19", "m=16777216,t=1048577,p=200", parts[4], parts[5]}, "$")); err == nil {
		t.Fatal("越界的巨大参数应返回错误")
	}
}
