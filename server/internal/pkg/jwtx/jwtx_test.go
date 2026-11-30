package jwtx

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// 测试一律使用假的密钥，与生产无关；长度必须满足 NewManager 的最小长度
// 断言（32 字节）。
const testSecret = "unit-test-secret-not-a-real-key-with-extra-padding"

func newManager() *Manager {
	return NewManager(testSecret, 15*time.Minute, 7*24*time.Hour)
}

func TestAccessRoundtrip(t *testing.T) {
	m := newManager()
	token, exp, err := m.IssueAccess("0195-user-uuid", "0195-device-uuid")
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if !exp.After(time.Now()) {
		t.Fatal("过期时间应晚于现在")
	}
	claims, err := m.ParseAccess(token)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.UserID != "0195-user-uuid" || claims.DeviceID != "0195-device-uuid" || claims.Type != TokenAccess {
		t.Fatalf("声明不对: %+v", claims)
	}
	// 访问令牌同样携带 jti，便于全链路追踪同一次签发
	if claims.ID == "" {
		t.Fatal("访问令牌应带 jti")
	}
}

func TestRefreshRoundtrip(t *testing.T) {
	m := newManager()
	rt, err := m.IssueRefresh("0195-user-uuid", "0195-device-uuid")
	if err != nil {
		t.Fatal(err)
	}
	if rt.JTI == "" {
		t.Fatal("刷新令牌应返回 jti")
	}
	if !rt.ExpiresAt.After(time.Now().Add(6 * 24 * time.Hour)) {
		t.Fatalf("过期时间应接近刷新 TTL: %v", rt.ExpiresAt)
	}
	claims, err := m.ParseRefresh(rt.Token)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.UserID != "0195-user-uuid" || claims.DeviceID != "0195-device-uuid" || claims.Type != TokenRefresh {
		t.Fatalf("声明不对: %+v", claims)
	}
	if claims.ID != rt.JTI {
		t.Fatalf("令牌内 jti %q 应与返回值 %q 一致", claims.ID, rt.JTI)
	}
}

// 每次签发的 jti 必须不同，否则设备表的轮换校验会把新旧令牌混同。
func TestRefreshJTIUnique(t *testing.T) {
	m := newManager()
	a, _ := m.IssueRefresh("u", "d")
	b, _ := m.IssueRefresh("u", "d")
	if a.JTI == b.JTI {
		t.Fatalf("两次签发的 jti 不应相同: %s", a.JTI)
	}
}

func TestTokenTypeConfusion(t *testing.T) {
	m := newManager()
	refresh, _ := m.IssueRefresh("1", "d")
	if _, err := m.ParseAccess(refresh.Token); err == nil {
		t.Fatal("刷新令牌不应通过访问令牌校验")
	}
	access, _, _ := m.IssueAccess("1", "d")
	if _, err := m.ParseRefresh(access); err == nil {
		t.Fatal("访问令牌不应通过刷新令牌校验")
	}
}

func TestExpiredToken(t *testing.T) {
	m := NewManager(testSecret, -time.Minute, time.Hour)
	token, _, _ := m.IssueAccess("1", "d")
	if _, err := m.ParseAccess(token); err == nil {
		t.Fatal("过期令牌应解析失败")
	}
}

func TestWrongSecret(t *testing.T) {
	m := newManager()
	token, _, _ := m.IssueAccess("1", "d")
	other := NewManager("another-fake-secret-but-long-enough-for-hmac", time.Minute, time.Hour)
	if _, err := other.ParseAccess(token); err == nil {
		t.Fatal("换密钥后应解析失败")
	}
}

func TestGarbageToken(t *testing.T) {
	m := newManager()
	if _, err := m.Parse("not-a-token"); err == nil {
		t.Fatal("垃圾令牌应解析失败")
	}
}

// shortSecretRejected 断言密钥长度下限：过短的 HS256 密钥会被离线暴力穷举，
// NewManager 必须拒绝（ panic）。用 defer recover 捕获，不污染测试输出。
func TestShortSecretRejected(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("过短的签名密钥应触发长度断言")
		}
	}()
	NewManager("too-short", time.Minute, time.Hour)
}

// craftToken 用给定声明与算法手工签令牌，构造攻击样本（算法混淆、缺 exp、
// iss 不符）。
func craftToken(t *testing.T, alg jwt.SigningMethod, key any, claims Claims) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(alg, claims).SignedString(key)
	if err != nil {
		t.Fatalf("构造样本令牌失败: %v", err)
	}
	return signed
}

// validClaims 是除被测字段外都合法的声明样本。
func validClaims() Claims {
	return Claims{
		UserID:   "01960000-0000-7000-8000-000000000001",
		DeviceID: "01960000-0000-7000-8000-000000000002",
		Type:     TokenAccess,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    tokenIssuer,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
}

// 算法混淆（none）：签名算法白名单必须拦下，不能进入取密钥的分支。
func TestRejectNoneAlgorithm(t *testing.T) {
	m := newManager()
	signed := craftToken(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, validClaims())
	if _, err := m.Parse(signed); err == nil {
		t.Fatal("none 算法令牌应被拒绝")
	}
}

// 算法混淆（RS256）：持自己公私钥的攻击者把 alg 换成 RS256 试图让服务端
// 按公钥验签，必须被白名单拦下。
func TestRejectRS256Algorithm(t *testing.T) {
	m := newManager()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signed := craftToken(t, jwt.SigningMethodRS256, key, validClaims())
	if _, err := m.Parse(signed); err == nil {
		t.Fatal("RS256 令牌应被拒绝")
	}
}

// 缺 exp 的令牌等于永不过期，必须拒绝（WithExpirationRequired）。
func TestRejectMissingExp(t *testing.T) {
	m := newManager()
	claims := validClaims()
	claims.ExpiresAt = nil
	signed := craftToken(t, jwt.SigningMethodHS256, []byte(testSecret), claims)
	if _, err := m.Parse(signed); err == nil {
		t.Fatal("缺 exp 的令牌应被拒绝")
	}
}

// iss 与本服务不符的令牌必须拒绝：防止其他系统误用同一密钥签出的令牌
// 被本服务当有效凭据接受。
func TestRejectWrongIssuer(t *testing.T) {
	m := newManager()
	claims := validClaims()
	claims.Issuer = "other-service"
	signed := craftToken(t, jwt.SigningMethodHS256, []byte(testSecret), claims)
	if _, err := m.Parse(signed); err == nil {
		t.Fatal("签发者不符的令牌应被拒绝")
	}
	// 对照组：iss 正确的同构令牌可正常解析
	signed = craftToken(t, jwt.SigningMethodHS256, []byte(testSecret), validClaims())
	if _, err := m.Parse(signed); err != nil {
		t.Fatalf("iss 正确的令牌应可解析: %v", err)
	}
}
