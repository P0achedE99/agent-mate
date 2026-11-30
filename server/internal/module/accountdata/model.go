// Package accountdata 实现数据自主权：导出全部数据、清空全部对话、注销账号。
// 三个操作都是高危动作，统一要求输入当前登录密码二次确认，并按用户限速。
// 注销是异步清理：服务端只做「校验密码 → 吊销登录态 → 标记已注销 → 入队」，
// 各业务模块数据的实际删除由 Worker 消费 agentmate.account.purge 队列完成。
package accountdata

import "time"

// PasswordRequest 是三个高危操作共用的请求体：当前登录密码。密码只在
// 内存里校验一次，绝不写进日志、错误信息或任何表。
type PasswordRequest struct {
	Password string `json:"password" binding:"required"`
}

// 导出文档的固定标识与版本：客户端（网站 / 安卓）按它识别文件类型。
const (
	exportFormat    = "agentmate-export"
	exportVersion   = 1
	exportFileName  = "agentmate-export" // 文件名前缀，后缀为日期与 .json
	purgeMsgVersion = 1
)

// ExportSection 是导出文档里一个模块的分节。Data 的形状由各模块自己的
// export.go 决定（本包不感知），Key 用于前端与安卓端定位分节。
type ExportSection struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Data        any    `json:"data"`
}

// ExportDocument 是导出 JSON 文档的顶层结构。Sections 保序：registry 里
// 登记的顺序就是文档里分节出现的顺序，不用 map 是因为 JSON 对象键序不保证。
type ExportDocument struct {
	Format     string          `json:"format"`
	Version    int             `json:"version"`
	ExportedAt string          `json:"exported_at"`
	Notes      []string        `json:"notes"`
	Sections   []ExportSection `json:"sections"`
}

// accountPurge 是 account_purges 表的行模型（迁移 000058）：注销清理进度。
type accountPurge struct {
	UserID       string     `gorm:"column:user_id;type:uuid;primaryKey"`
	State        string     `gorm:"column:state"`
	Attempts     int        `gorm:"column:attempts"`
	RunStartedAt *time.Time `gorm:"column:run_started_at"`
	LastError    *string    `gorm:"column:last_error"`
	UpdatedAt    time.Time  `gorm:"column:updated_at"`
}

// TableName 指定表名。
func (accountPurge) TableName() string { return "account_purges" }

// 清理状态的固定取值，与迁移 000058 的 CHECK 约束一致。
const (
	purgeStateQueued   = "queued"   // 已受理，等待 Worker 清理（先等 2 分钟收尾窗口）
	purgeStateRunning  = "running"  // 某次尝试进行中
	purgeStateSettling = "settling" // 第一遍清理完成，等在途工作收尾（11 分钟）后跑终局复查
	purgeStateDone     = "done"     // 全部模块清理完成（用户行已硬删）
	purgeStateFailed   = "failed"   // 最近一次尝试失败（队列重试或已进死信）
)

// purgeMessage 是 agentmate.account.purge 队列消息的形状。只带用户 ID：
// 清理所需的一切都在数据库里，消息可安全重投（消费幂等）。
type purgeMessage struct {
	Version int    `json:"version"`
	UserID  string `json:"user_id"`
}

// lastErrorMaxLen 是 last_error 列的写入上限：失败原因截断到这个长度，
// 防御异常长的底层错误文本把行撑大。
const lastErrorMaxLen = 500
