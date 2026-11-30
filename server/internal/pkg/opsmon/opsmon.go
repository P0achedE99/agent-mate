// Package opsmon 定义运行监控跨模块上报的统一形状：各业务模块只依赖这个包，
// 监控模块通过接口取数，彼此不碰对方的 repo。
package opsmon

import (
	"context"
	"time"
)

// 来源标识：Failure.Source 的取值。
const (
	SourceImageJob      = "image_job"
	SourceVideoJob      = "video_job"
	SourceAutomationRun = "automation_run"
	SourceAgentTask     = "agent_task"
	SourceChatMessage   = "chat_message"
	// 以下两个来自 Worker 进程运行时（周期任务失败 / 队列消费重试耗尽），
	// 不是用户数据，上报时 UserID 恒为空串。
	SourceWorkerJob     = "worker_job"
	SourceQueueConsumer = "queue_consumer"
)

// DefaultLimit 是 RecentFailures 的 limit 兜底值：调用方没有指定条数
// （limit <= 0）时按它取。PG 的 LIMIT 拒绝负数，0 条又会让监控页开出
// 空窗，统一折到这里，四个模块口径一致。
const DefaultLimit = 50

// Failure 是一条失败记录在运行监控页上的统一形状。
type Failure struct {
	Source       string    // 上面的 Source* 常量
	ID           string    // 失败记录的主键（字符串 UUID）
	Kind         string    // 给管理员看的类别名，中文，如「生图任务」
	UserID       string    // 归属用户 ID
	ErrorMessage string    // 失败原因，按字符（rune）截断到 300 个，没有则为空
	FailedAt     time.Time // 失败时间（取表里的完成 / 结束时间列）
}

// FailureReporter 由拥有失败表的模块的 service 实现。
type FailureReporter interface {
	// RecentFailures 返回自 since 起（含当刻）失败的记录，按失败时间倒序，
	// 最多 limit 条；limit <= 0 按 DefaultLimit 处理。
	RecentFailures(ctx context.Context, since time.Time, limit int) ([]Failure, error)
}

// GenerationStats 是本接口进程内进行中的对话生成的快照（单实例口径）。
type GenerationStats struct {
	InFlight        int
	OldestStartedAt *time.Time // 没有在途生成时为 nil
}

// GenerationStatser 由 chat 模块的 service 实现，供运行监控页展示
// 「进行中的对话生成」。
type GenerationStatser interface {
	GenerationStats() GenerationStats
}

// TruncateMessage 按 rune 把 s 截断到最多 n 个字符，供各模块在上报
// ErrorMessage 前统一收口；切在多字节字符中间会乱码，必须按字符切而不是
// 按字节切。n <= 0 返回空串。
func TruncateMessage(s string, n int) string {
	if n <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}
