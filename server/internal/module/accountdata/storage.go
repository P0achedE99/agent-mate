// storage.go 是数据自主权里的存储空间入口：额度与四类别小计的只读概览
// （GET /account/storage）与「清除对话文件与语音」的高危清除
// （POST /account/storage/clear，输入密码二次确认并限速）。文件数据本身在
// file 模块，本模块只做确认与限速的门面；能力经窄接口由装配层注入。
package accountdata

import (
	"context"
	"time"
)

// StorageBucket 是单个存储类别的小计：字节数与件数。
type StorageBucket struct {
	Bytes int64 `json:"bytes"`
	Count int64 `json:"count"`
}

// StorageSummary GET /account/storage 的响应：额度、已用与四类别小计。
type StorageSummary struct {
	LimitBytes int64                    `json:"limit_bytes"`
	UsedBytes  int64                    `json:"used_bytes"`
	Categories map[string]StorageBucket `json:"categories"`
}

// 可清除的类别常量（与契约一致）；knowledge_base 与 avatar 恒不可清除——
// 知识库文件请用户到知识库里删，头像在设置里换。
const (
	StorageCategoryConversation  = "conversation"
	StorageCategoryVoice         = "voice"
	StorageCategoryKnowledgeBase = "knowledge_base"
	StorageCategoryAvatar        = "avatar"
)

// clearableCategories 一键清除允许的类别；缺省值即这两个。
var clearableCategories = map[string]bool{
	StorageCategoryConversation: true,
	StorageCategoryVoice:        true,
}

// defaultClearCategories 缺省清除范围：对话文件与语音。
var defaultClearCategories = []string{StorageCategoryConversation, StorageCategoryVoice}

// StorageManager 是存储空间能力（file 模块经装配层适配提供）：
// 概览与按类别的一键清除（硬删除对象并把行标为已清除）。
type StorageManager interface {
	// StorageOverview 存储概览：额度、已用与四类别小计。
	StorageOverview(ctx context.Context, userID string) (StorageSummary, error)
	// ClearStorageCategories 一键清除指定类别（只允许 conversation / voice），
	// 返回释放量与剩余量；不可清除的类别返回 422。
	ClearStorageCategories(ctx context.Context, userID string, categories []string) (StorageClearResult, error)
}

// StorageClearRequest 清除请求体：当前登录密码 + 可选类别（缺省清对话文件
// 与语音；传入 knowledge_base 或 avatar 一律 422）。
type StorageClearRequest struct {
	Password   string   `json:"password" binding:"required"`
	Categories []string `json:"categories"`
}

// StorageClearResult 清除结果：本次释放的字节数与件数、尚未清除的剩余件数
// （对象删除失败的文件留在 remaining，可重复调用，操作幂等）。
type StorageClearResult struct {
	ReleasedBytes int64 `json:"released_bytes"`
	ReleasedCount int64 `json:"released_count"`
	Remaining     int64 `json:"remaining"`
}

// storageLimit 存储清除的限速：次/小时/用户。比清空对话（6）宽：客户端对
// remaining > 0 会连着调几次直到清完，不能挤占清空对话的额度。
const storageLimit = 20

// StorageOverview 存储概览（只读，不需要密码）。
func (s *Service) StorageOverview(ctx context.Context, userID string) (StorageSummary, error) {
	if s.storage == nil {
		return StorageSummary{}, errNotConfigured
	}
	return s.storage.StorageOverview(ctx, userID)
}

// ClearStorage 一键清除：限速 → 已注销拦截 → 密码校验 → 归一化类别 → 清除。
// 类别为空（未提供或全空）按缺省的「对话文件与语音」处理。
func (s *Service) ClearStorage(ctx context.Context, userID, password string, categories []string) (StorageClearResult, error) {
	if err := s.guardRateAndPassword(ctx, kindStorage, userID, password); err != nil {
		return StorageClearResult{}, err
	}
	if s.storage == nil {
		return StorageClearResult{}, errNotConfigured
	}
	if len(categories) == 0 {
		categories = defaultClearCategories
	}
	for _, c := range categories {
		if !clearableCategories[c] {
			return StorageClearResult{}, errStorageCategoryNotClearable.WithDetail("类别 " + c + " 不允许清除")
		}
	}
	res, err := s.storage.ClearStorageCategories(ctx, userID, categories)
	if err != nil {
		return StorageClearResult{}, err
	}
	s.log.Info().Str("user_id", userID).Int64("released_bytes", res.ReleasedBytes).
		Int64("released_count", res.ReleasedCount).Int64("remaining", res.Remaining).
		Msg("用户清除了对话文件与语音")
	return res, nil
}

// storageClearTimeout 是清除调用的时长上限：分批推进有软预算（file 模块内），
// 这里再兜一层，避免异常存储把请求挂死。
const storageClearTimeout = 60 * time.Second
