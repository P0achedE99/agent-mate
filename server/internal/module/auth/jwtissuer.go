package auth

import (
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// jwtIssuer 把 jwtx.Manager 适配成模块内的 JWTIssuer 接口，
// 让业务层不直接依赖签名库的具体类型，单测可替换。
type jwtIssuer struct{ mgr *jwtx.Manager }

// NewJWTIssuer 用配置好的 jwtx 管理器构造签发适配器。
func NewJWTIssuer(mgr *jwtx.Manager) JWTIssuer { return &jwtIssuer{mgr: mgr} }

// IssueAccess 实现 JWTIssuer。
func (a *jwtIssuer) IssueAccess(userID, deviceID string) (string, time.Time, error) {
	return a.mgr.IssueAccess(userID, deviceID)
}

// IssueRefresh 实现 JWTIssuer。
func (a *jwtIssuer) IssueRefresh(userID, deviceID string) (string, string, time.Time, error) {
	rt, err := a.mgr.IssueRefresh(userID, deviceID)
	if err != nil {
		return "", "", time.Time{}, err
	}
	return rt.Token, rt.JTI, rt.ExpiresAt, nil
}

// ParseRefresh 实现 JWTIssuer：解出主体、设备与 jti；失败透传 jwtx 的 401 业务错误。
func (a *jwtIssuer) ParseRefresh(tokenStr string) (string, string, string, error) {
	claims, err := a.mgr.ParseRefresh(tokenStr)
	if err != nil {
		return "", "", "", err
	}
	return claims.UserID, claims.DeviceID, claims.ID, nil
}
