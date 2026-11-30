package file

import (
	"context"
	"net/http"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 文件在删除前的引用检查：引用来源由各业务模块提供实现，在装配层
// （registry/file.go）汇总注入。本包只声明窄接口，不依赖业务模块的类型。

// 文件被引用的来源标识（契约 409 响应 data.reasons 的取值）。
const (
	ReasonUserAvatar        = "user_avatar"        // 用户头像
	ReasonAgentAvatar       = "agent_avatar"       // 智能体头像
	ReasonMessageAttachment = "message_attachment" // 会话消息附件
)

// ReferenceReasons 是 reasons 的固定输出顺序（与契约列举一致），保证响应稳定。
var ReferenceReasons = []string{ReasonUserAvatar, ReasonAgentAvatar, ReasonMessageAttachment}

// ReferenceChecker 是单个引用来源的检查能力（窄接口）：判断当前用户是否在
// 对应业务里引用了这个文件。查询条件必须按 user_id 收窄，不做全表扫描。
type ReferenceChecker interface {
	Referenced(ctx context.Context, userID, fileID string) (bool, error)
}

// ReferenceCheckers 是「引用来源 → 检查器」的汇总。某来源未注入时跳过
// （删除时不检查该来源，仅部分单测环境如此）。
type ReferenceCheckers map[string]ReferenceChecker

// ErrFileInUse 文件正被头像或消息附件引用（契约 409）。
// 引用来源清单经 errs.WithData 放进响应包的 data（见 service.Delete）。
var ErrFileInUse = errs.New(11308, http.StatusConflict, "这个文件正在被使用，不能删除")

// FileInUseData 是删除文件冲突（409）响应的 data：命中的引用来源清单。
type FileInUseData struct {
	Reasons []string `json:"reasons"`
}
