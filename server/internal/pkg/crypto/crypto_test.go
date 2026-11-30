package crypto

import (
	"strings"
	"testing"
)

// 测试用假密钥：base64("0123456789abcdef0123456789abcdef")，仅用于单测。
const testKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

func mustCodec(t *testing.T) *Codec {
	t.Helper()
	c, err := NewCodec(testKey)
	if err != nil {
		// 上面常量若不是合法 32 字节 base64，这里直接失败提示
		t.Fatalf("构造 Codec 失败: %v", err)
	}
	return c
}

func TestCodecRoundtrip(t *testing.T) {
	c := mustCodec(t)
	for _, plain := range []string{"sk-abc123", "中文密钥内容", "", "with\nnewline"} {
		ct, err := c.Encrypt(plain)
		if err != nil {
			t.Fatalf("加密 %q 失败: %v", plain, err)
		}
		if strings.Contains(ct, plain) && plain != "" {
			t.Fatalf("密文不应包含明文: %s", ct)
		}
		got, err := c.Decrypt(ct)
		if err != nil {
			t.Fatalf("解密失败: %v", err)
		}
		if got != plain {
			t.Fatalf("得到 %q，期望 %q", got, plain)
		}
	}
}

func TestCodecWrongKey(t *testing.T) {
	c1 := mustCodec(t)
	ct, _ := c1.Encrypt("hello")
	other, err := NewCodec("ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA=")
	if err != nil {
		t.Fatalf("构造第二个 Codec 失败: %v", err)
	}
	if _, err := other.Decrypt(ct); err == nil {
		t.Fatal("换密钥解密应失败")
	}
}

func TestCodecTampered(t *testing.T) {
	c := mustCodec(t)
	ct, _ := c.Encrypt("hello")
	tampered := ct[:len(ct)-4] + "AAAA"
	if _, err := c.Decrypt(tampered); err == nil {
		t.Fatal("篡改后的密文应解密失败")
	}
}

func TestNewCodecRejects(t *testing.T) {
	if _, err := NewCodec("not-base64!!!"); err == nil {
		t.Fatal("非法 base64 应报错")
	}
	if _, err := NewCodec("c2hvcnQ="); err == nil {
		t.Fatal("不足 32 字节应报错")
	}
}

func TestRandomString(t *testing.T) {
	s1, err := RandomString(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1) != 32 {
		t.Fatalf("长度 %d", len(s1))
	}
	s2, _ := RandomString(32)
	if s1 == s2 {
		t.Fatal("两次随机串不应相同")
	}
	for _, r := range s1 {
		if !strings.ContainsRune(alphabet, r) {
			t.Fatalf("出现非法字符 %q", r)
		}
	}
	if _, err := RandomString(0); err == nil {
		t.Fatal("长度 0 应报错")
	}
}

func TestRandomBytesBase64(t *testing.T) {
	s, err := RandomBytesBase64(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) == 0 {
		t.Fatal("不应为空")
	}
	s2, _ := RandomBytesBase64(32)
	if s == s2 {
		t.Fatal("两次结果不应相同")
	}
}

// AAD（关联数据）绑定记录：v2 密文在记录之间调换即解密失败；
// 旧格式密文仍能解密，且可被识别为待迁移。
func TestEncryptWithAADBindsRecord(t *testing.T) {
	c, err := NewCodec(testKey)
	if err != nil {
		t.Fatal(err)
	}
	secret := "sk-unit-test-aad-0001"
	ct1, err := c.EncryptWithAAD(secret, "provider-A")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ct1, "v2.") {
		t.Fatalf("v2 密文应带前缀: %q", ct1[:8])
	}
	// 正常解密
	got, err := c.DecryptWithAAD(ct1, "provider-A")
	if err != nil || got != secret {
		t.Fatalf("应解出原文: %q %v", got, err)
	}
	// 用另一条记录的标识解密（记录间调换场景）：失败
	if _, err := c.DecryptWithAAD(ct1, "provider-B"); err == nil {
		t.Fatal("关联数据不符应解密失败")
	}
	// 无 AAD 的旧接口解 v2 密文：失败（AAD 参与认证，nil != "provider-A"）
	if _, err := c.Decrypt(ct1); err == nil {
		t.Fatal("旧解密接口不能解 v2 密文")
	}
}

func TestDecryptWithAADAcceptsLegacy(t *testing.T) {
	c, err := NewCodec(testKey)
	if err != nil {
		t.Fatal(err)
	}
	secret := "sk-unit-test-legacy-0001"
	legacy, err := c.Encrypt(secret) // 旧格式：无前缀、无 AAD
	if err != nil {
		t.Fatal(err)
	}
	if !IsLegacyFormat(legacy) {
		t.Fatal("旧格式应被识别为待迁移")
	}
	got, err := c.DecryptWithAAD(legacy, "provider-A")
	if err != nil || got != secret {
		t.Fatalf("旧密文应兼容解密: %q %v", got, err)
	}
	// 懒迁移路径：重新加密成 v2 后走新格式
	v2, err := c.EncryptWithAAD(got, "provider-A")
	if err != nil {
		t.Fatal(err)
	}
	if IsLegacyFormat(v2) {
		t.Fatal("v2 密文不应被识别为旧格式")
	}
	if got2, err := c.DecryptWithAAD(v2, "provider-A"); err != nil || got2 != secret {
		t.Fatalf("迁移后应可解密: %q %v", got2, err)
	}
}
