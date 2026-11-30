// Package jwtx 负责访问令牌与刷新令牌的签发和解析。
// 令牌一律携带设备 ID 与 jti：设备 ID 用于校验设备是否被吊销，
// jti 是刷新令牌的唯一编号，供设备表按哈希做轮换与吊销。
package jwtx

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// tokenIssuer 是本服务签发令牌的 iss 声明；解析侧用同一值校验，拒绝其他
// 系统（误用同一密钥）签出的令牌。
const tokenIssuer = "agentmate"

// minSecretLen 是签名密钥的最小字节数：HS256 密钥过短会被离线暴力穷举，
// 与配置层的生产校验（≥32 字符）同阈值兜底；模板配置的开发密钥为 42 字符，
// 不受影响。
const minSecretLen = 32

// TokenType 区分访问令牌与刷新令牌，防止刷新令牌被直接当访问令牌用。
type TokenType string

const (
	TokenAccess  TokenType = "access"
	TokenRefresh TokenType = "refresh"
)

// 解析失败的哨兵错误，调用方按需映射。
var (
	ErrTokenInvalid = errs.ErrUnauthorized.WithDetail("令牌无效")
	ErrTokenExpired = errs.ErrUnauthorized.WithDetail("令牌已过期")
	ErrTokenType    = errs.ErrUnauthorized.WithDetail("令牌类型不符")
)

// Claims 是本服务签发令牌的声明集合。UserID 与 DeviceID 是字符串形式的 UUID。
type Claims struct {
	UserID               string    `json:"uid"`
	DeviceID             string    `json:"did"`
	Type                 TokenType `json:"typ"`
	jwt.RegisteredClaims           // 嵌入标准声明，获得过期校验等方法；ID 字段即 jti
}

// RefreshToken 是签发刷新令牌的结果。
type RefreshToken struct {
	Token     string    // 签名后的令牌本体，只出现在响应体
	JTI       string    // 令牌唯一编号，认证模块存哈希用于轮换与吊销
	ExpiresAt time.Time // 过期时间，设备表的过期列以此为准
}

// Manager 持有签名密钥与两类令牌的有效期。
type Manager struct {
	secret     []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
}

// NewManager 构造 Manager。secret 由配置提供，不落日志；长度不足按编程或
// 配置缺陷直接 panic（错误信息只报长度，不回显密钥值）。配置层 Validate 已
// 在所有模式拦截短密钥，这里的 panic 只是给绕过配置层直接构造的调用方兜底。
func NewManager(secret string, accessTTL, refreshTTL time.Duration) *Manager {
	if len(secret) < minSecretLen {
		panic(fmt.Sprintf("jwt 签名密钥长度不足：至少 %d 字节，实际 %d 字节", minSecretLen, len(secret)))
	}
	return &Manager{secret: []byte(secret), accessTTL: accessTTL, refreshTTL: refreshTTL}
}

// AccessTTL 返回访问令牌有效期。
func (m *Manager) AccessTTL() time.Duration { return m.accessTTL }

// RefreshTTL 返回刷新令牌有效期。
func (m *Manager) RefreshTTL() time.Duration { return m.refreshTTL }

// IssueAccess 签发访问令牌，返回令牌与过期时间。
func (m *Manager) IssueAccess(userID, deviceID string) (string, time.Time, error) {
	token, exp, _, err := m.issue(userID, deviceID, TokenAccess, m.accessTTL)
	return token, exp, err
}

// IssueRefresh 签发刷新令牌。刷新令牌带随机 jti，返回令牌、jti 与过期时间。
func (m *Manager) IssueRefresh(userID, deviceID string) (RefreshToken, error) {
	token, exp, jti, err := m.issue(userID, deviceID, TokenRefresh, m.refreshTTL)
	if err != nil {
		return RefreshToken{}, err
	}
	return RefreshToken{Token: token, JTI: jti, ExpiresAt: exp}, nil
}

func (m *Manager) issue(userID, deviceID string, typ TokenType, ttl time.Duration) (string, time.Time, string, error) {
	now := time.Now()
	exp := now.Add(ttl)
	jti := idgen.NewID() // 辅助标识统一用 uuid v7（仓库规约）；旧令牌的 jti 是 v4，解析不受影响
	claims := Claims{
		UserID:   userID,
		DeviceID: deviceID,
		Type:     typ,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        jti,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
			Issuer:    tokenIssuer,
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, "", err
	}
	return signed, exp, jti, nil
}

// Parse 解析并校验令牌：只接受 HS256 签名（WithValidMethods 在解析前置阶段
// 拦下 none / RS256 等算法混淆）、必须携带 exp（没有过期时间的令牌等于永不过
// 期）、iss 必须是本服务。
func (m *Manager) Parse(tokenStr string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("签名算法不符")
		}
		return m.secret, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuer(tokenIssuer),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, ErrTokenExpired
		}
		return nil, ErrTokenInvalid
	}
	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, ErrTokenInvalid
	}
	return claims, nil
}

// ParseAccess 解析访问令牌，类型不符视为无效。
func (m *Manager) ParseAccess(tokenStr string) (*Claims, error) {
	claims, err := m.Parse(tokenStr)
	if err != nil {
		return nil, err
	}
	if claims.Type != TokenAccess {
		return nil, ErrTokenType
	}
	return claims, nil
}

// ParseRefresh 解析刷新令牌，类型不符视为无效。
func (m *Manager) ParseRefresh(tokenStr string) (*Claims, error) {
	claims, err := m.Parse(tokenStr)
	if err != nil {
		return nil, err
	}
	if claims.Type != TokenRefresh {
		return nil, ErrTokenType
	}
	return claims, nil
}
