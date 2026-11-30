// lifecycle.go 暴露账号数据自主权的能力入口：registry 经 Module.AccountData()
// 把本模块适配成 accountdata 声明的窄接口（密码校验 / 注销标记 / 本模块
// 导出与清理），实现在 accountdata.go。
package auth

import "context"

// AccountDataService 是账号数据自主权能力接口（数据自主权功能专用）。
// *service 实现它。
type AccountDataService interface {
	VerifyPassword(ctx context.Context, userID, password string) (bool, error)
	MarkDeleted(ctx context.Context, userID string) error
	IsDeleted(ctx context.Context, userID string) (bool, error)
	DeletionState(ctx context.Context, userID string) (deleted, exists bool, err error)
	IsLastActiveAdmin(ctx context.Context, userID string) (bool, error)
	ExportUserData(ctx context.Context, userID string) (any, error)
	PurgeUserData(ctx context.Context, userID string) error
	// HardDeleteUser 终局硬删用户行（带 deleted_at 守卫，0 行报错）。
	HardDeleteUser(ctx context.Context, userID string) error
}

// AccountData 暴露账号数据自主权能力（registry 装配用）。
func (m *Module) AccountData() AccountDataService { return m.svc }
