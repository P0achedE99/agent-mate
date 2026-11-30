// storage.go 是单用户存储额度与一键清除：额度是固定口径（500 MB，不加配置
// 项），= 该用户名下所有未清理（expired_at IS NULL）文件的 size_bytes 之和，
// 上传与服务端落盘（SaveBytes）在写对象前先查已用量，超限拒绝（413/11310）。
// 一键清除按类别硬删除 MinIO 对象并把 expired_at 标为现在（沿用清理任务
// 「先删对象、后标记」的顺序与失败不阻塞的口径），行保留供消息占位与导出；
// 幂等：已标记的行天然不再命中。知识库文档与头像不可经此清除。
package file

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// StorageQuotaBytes 单用户存储总额：500 MiB（产品固定口径，模块内常量）。
const StorageQuotaBytes int64 = 500 * 1024 * 1024

// ErrStorageQuotaExceeded 上传将超过单用户存储总额（契约 413）。data 带
// StorageQuotaData，客户端展示已用量与上限。
var ErrStorageQuotaExceeded = errs.New(11310, http.StatusRequestEntityTooLarge, "存储空间不足")

// StorageQuotaData 是存储超限（413/11310）响应的 data：已用字节数与上限字节数。
type StorageQuotaData struct {
	UsedBytes  int64 `json:"used_bytes"`
	LimitBytes int64 `json:"limit_bytes"`
}

// 存储类别的固定取值（契约 AccountStorageCategory）。小计按用途 + 是否长期
// 保留归类：图片 / 视频与「仍在保留期内（或已过期未清理）的文档」归对话；
// audio 归语音；expires_at 为 NULL 的 document 归知识库（知识库引用的文档
// 长期保留）；avatar 归头像。
const (
	StorageCategoryConversation  = "conversation"
	StorageCategoryVoice         = "voice"
	StorageCategoryKnowledgeBase = "knowledge_base"
	StorageCategoryAvatar        = "avatar"
)

// storageCategories 是小计响应里四类别的固定顺序。
var storageCategories = []string{
	StorageCategoryConversation, StorageCategoryVoice,
	StorageCategoryKnowledgeBase, StorageCategoryAvatar,
}

// ClearableCategories 可经一键清除的类别（默认值即这两个）；knowledge_base
// 与 avatar 恒不可清除——知识库文件请用户到知识库里删，头像在设置里换。
var ClearableCategories = []string{StorageCategoryConversation, StorageCategoryVoice}

// StorageBucket 是单个存储类别的小计：字节数与件数。
type StorageBucket struct {
	Bytes int64 `json:"bytes"`
	Count int64 `json:"count"`
}

// StorageSummary 是存储概览：总额度、已用与四类别小计。
type StorageSummary struct {
	LimitBytes int64                    `json:"limit_bytes"`
	UsedBytes  int64                    `json:"used_bytes"`
	Categories map[string]StorageBucket `json:"categories"`
}

// StorageClearResult 是一键清除的结果：本次释放的字节数与件数、尚未清除的
// 剩余件数（对象删除失败的文件不计入释放、留在 remaining 里，可重复调用）。
type StorageClearResult struct {
	ReleasedBytes int64 `json:"released_bytes"`
	ReleasedCount int64 `json:"released_count"`
	Remaining     int64 `json:"remaining"`
}

const (
	// clearBatchSize 单批取行数：与清理任务的批次同量级。
	clearBatchSize = 200
	// clearTotalCap 单次调用的处理上限：防止超大库存把一次同步请求拖满
	// 整个超时预算；没清完的留在 remaining 里，客户端可再次调用（幂等）。
	clearTotalCap = 5000
	// clearDeadlineBudget 单次调用的软预算：临近预算就收手，把已删对象的
	// 文件标完、返回剩余量，不在请求超时边缘硬抢。
	clearDeadlineBudget = 45 * time.Second
	// clearCountTimeout 最终剩余计数的时长上限：软预算耗尽（context 已取消）
	// 后也要把 remaining 报给客户端，这里换一个不随请求取消的 context 短超时。
	clearCountTimeout = 10 * time.Second
)

// storageUsageRow 是用量分组查询的一行：按用途 + 是否长期保留（expires_at
// IS NULL）分组，小计在应用侧归类。
type storageUsageRow struct {
	Purpose    string `gorm:"column:purpose"`
	Persistent bool   `gorm:"column:persistent"`
	Count      int64  `gorm:"column:count"`
	Bytes      int64  `gorm:"column:bytes"`
}

// categoryOf 用途 + 是否长期保留 → 存储类别（小计与可清除范围共用同一归类）。
func categoryOf(purpose string, persistent bool) string {
	switch purpose {
	case "image", "video":
		return StorageCategoryConversation
	case "audio":
		return StorageCategoryVoice
	case "avatar":
		return StorageCategoryAvatar
	case "document":
		if persistent {
			return StorageCategoryKnowledgeBase
		}
		return StorageCategoryConversation
	default:
		// 历史脏数据兜底：用途不认识的按对话文件处理（计入额度）
		return StorageCategoryConversation
	}
}

// StorageOverview 存储概览：额度、已用与四类别小计。已用只统计未清理的行
// （expired_at IS NULL）——被清理的行只留审计痕迹，对象已删，不再占额度；
// 已过线但尚未被清理的行（expires_at < now）同样不计入：它们的对象即将被
// 清理任务删除，算进已用会让用户看到的释放量永远滞后于实际。
func (s *service) StorageOverview(ctx context.Context, userID string) (StorageSummary, error) {
	var rows []storageUsageRow
	err := s.repo.db.WithContext(ctx).
		Table("files").
		Select("purpose, (expires_at IS NULL) AS persistent, COUNT(*) AS count, COALESCE(SUM(size_bytes), 0) AS bytes").
		Where("user_id = ? AND expired_at IS NULL AND (expires_at IS NULL OR expires_at >= ?)", userID, time.Now().UTC()).
		Group("purpose, (expires_at IS NULL)").
		Scan(&rows).Error
	if err != nil {
		return StorageSummary{}, errs.ErrInternal.WithDetail("存储用量查询失败: " + err.Error())
	}
	categories := make(map[string]StorageBucket, len(storageCategories))
	for _, c := range storageCategories {
		categories[c] = StorageBucket{}
	}
	var used int64
	for _, r := range rows {
		used += r.Bytes
		b := categories[categoryOf(r.Purpose, r.Persistent)]
		b.Bytes += r.Bytes
		b.Count += r.Count
		categories[categoryOf(r.Purpose, r.Persistent)] = b
	}
	return StorageSummary{
		LimitBytes: StorageQuotaBytes,
		UsedBytes:  used,
		Categories: categories,
	}, nil
}

// CheckStorageHeadroom 只读额度预检：调用方（生图 / 生视频模块）在上游出
// 结果并计费之前按估算体量询问「存得下吗」，超限返回 413/11310（data 带
// used/limit）。不写任何数据；真正的闸仍在 store（SaveBytes）里兜底——
// 预检通过到落盘之间用户仍可能并发上传占满额度。
func (s *service) CheckStorageHeadroom(ctx context.Context, userID string, estimateBytes int64) error {
	return s.checkQuota(ctx, userID, estimateBytes)
}

// checkQuota 上传 / 落盘前的额度闸：已用 + 本次 > 上限即拒绝（软限制——
// 并发上传同用户时存在窗口，按「超一点可接受」的产品口径不做跨请求加锁）。
// 已用口径与 StorageOverview 一致：已过线未清理的行不计入。错误文案带已用
// 量（MB，向上保留一位小数）与固定上限，data 带精确字节数。
func (s *service) checkQuota(ctx context.Context, userID string, incoming int64) error {
	var used int64
	if err := s.repo.db.WithContext(ctx).Model(&File{}).
		Where("user_id = ? AND expired_at IS NULL AND (expires_at IS NULL OR expires_at >= ?)",
			userID, time.Now().UTC()).
		Select("COALESCE(SUM(size_bytes), 0)").Scan(&used).Error; err != nil {
		return errs.ErrInternal.WithDetail("存储已用量查询失败: " + err.Error())
	}
	if used+incoming <= StorageQuotaBytes {
		return nil
	}
	usedMB := float64(used) / (1024 * 1024)
	return ErrStorageQuotaExceeded.
		WithUserMsg(fmt.Sprintf("存储空间不足（已用 %.1f / 500 MB），请清理后再试", usedMB)).
		WithData(StorageQuotaData{UsedBytes: used, LimitBytes: StorageQuotaBytes})
}

// ClearStorageCategories 一键清除：对指定类别的文件删对象并把 expired_at
// 标为现在。knowledge_base 与 avatar 在这里再拦一次（调用方 accountdata
// 已按契约校验过，双保险），返回 422。
//
// 并发与大量文件的处理：同步分批推进——单批 clearBatchSize 行、单次调用
// 最多 clearTotalCap 行或耗尽 clearDeadlineBudget 软预算（取先到），返回
// released 与 remaining，客户端对 remaining > 0 可重复调用（幂等：已标记
// 的行不再命中）。每行在事务里 FOR UPDATE 复核可清除条件后再删对象：批次
// 查出与真正删除之间，文档可能刚被知识库建档（MarkPersistent 把 expires_at
// 置 NULL）——不复核就会把知识库正在引用的源文件对象删掉。不走路由队列的
// 原因：新队列名要在 internal/infra/mq 的拓扑表一次性声明，属于另一条改造
// 线；同步分批在这个量级（≤ 500 MB）下一到两次调用即清完，用户能立刻看到
// 释放结果。
func (s *service) ClearStorageCategories(ctx context.Context, userID string, categories []string) (StorageClearResult, error) {
	var (
		out StorageClearResult
		now = time.Now().UTC()
	)
	budget, cancel := context.WithTimeout(ctx, clearDeadlineBudget)
	defer cancel()
	for {
		if err := budget.Err(); err != nil || out.ReleasedCount >= clearTotalCap {
			break
		}
		rows, err := s.repo.listClearable(budget, userID, categories, clearBatchSize)
		if err != nil {
			// 不可清除的类别（422/11311）是业务错误，原样透传不包 500
			var be *errs.Error
			if errors.As(err, &be) {
				return out, err
			}
			return out, errs.ErrInternal.WithDetail("待清除文件查询失败: " + err.Error())
		}
		if len(rows) == 0 {
			break
		}
		batchStart := out.ReleasedCount
		for i := range rows {
			// 单行事务：锁行复核条件 → 删对象 → 锁下写标记 → 提交；复核不
			// 过（已被并发建档或清理）返回 false，跳过不删。先删后标的顺序
			// 是硬约束（与清理任务一致），删失败回滚，行回到可清除集合
			cleared, cerr := s.repo.clearOneTx(budget, userID, rows[i].ID, categories, now, s.removeObject)
			if cerr != nil {
				s.log.Warn().Err(cerr).Str("file_id", rows[i].ID).Msg("一键清除的单行事务失败，本轮跳过")
				continue
			}
			if !cleared {
				continue
			}
			out.ReleasedBytes += rows[i].SizeBytes
			out.ReleasedCount++
		}
		// 整批零进展说明对象删除持续失败（对象存储故障）：提前退出，不把
		// 软预算空转在注定失败的循环里；remaining 会如实报告剩余量
		if out.ReleasedCount == batchStart {
			s.log.Warn().Msg("一键清除整批无进展（对象删除或标记持续失败），提前收手")
			break
		}
		if len(rows) < clearBatchSize {
			break
		}
	}
	// 软预算耗尽时 budget 的 context 已取消，不能再拿它做最终计数：
	// 解除取消联动换短超时，remaining 无论如何都报给客户端
	cntCtx, cntCancel := context.WithTimeout(context.WithoutCancel(ctx), clearCountTimeout)
	defer cntCancel()
	remaining, err := s.repo.countClearable(cntCtx, userID, categories)
	if err != nil {
		var be *errs.Error
		if errors.As(err, &be) {
			return out, err
		}
		return out, errs.ErrInternal.WithDetail("剩余待清除数量查询失败: " + err.Error())
	}
	out.Remaining = remaining
	return out, nil
}
