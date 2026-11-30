// Package monitor 是运行监控的业务模块：聚合五个分区（依赖健康、Worker
// 心跳、队列积压、在途对话生成、最近失败）给管理员的 GET /api/v1/admin/monitor。
// 分区之间互相独立：任何分区失败都不影响其它分区，整体仍返回 200。
package monitor

import (
	"time"
)

// 快照里的状态取值（契约 AdminMonitorSnapshot 同款）。
const (
	// 依赖健康分区的状态。
	StatusServicesOK       = "ok"
	StatusServicesDegraded = "degraded"
	StatusServicesError    = "error"
	// Worker 心跳分区的状态。
	StatusWorkerOK   = "ok"
	StatusWorkerDown = "down"
	StatusWorkerErr  = "error"
	// 队列分区的状态。
	StatusQueuesOK      = "ok"
	StatusQueuesPartial = "partial"
	StatusQueuesError   = "error"
	// 失败记录分区的状态。
	StatusFailuresOK      = "ok"
	StatusFailuresPartial = "partial"
	StatusFailuresError   = "error"
	// 在途生成只有取到 / 取不到两种。
	StatusGenerationsOK    = "ok"
	StatusGenerationsError = "error"
)

// Snapshot 是一次运行监控快照（契约 AdminMonitorSnapshot）。五个分区
// 互相独立，分区级失败见各自的 status 与 error。
type Snapshot struct {
	CollectedAt    time.Time      `json:"collected_at"`
	Version        string         `json:"version"`
	Services       ServicesDTO    `json:"services"`
	Worker         WorkerDTO      `json:"worker"`
	Queues         QueuesDTO      `json:"queues"`
	Generations    GenerationsDTO `json:"generations"`
	RecentFailures FailuresDTO    `json:"recent_failures"`

	// generationsErr 暂存在途生成分区失败的原因（契约无该分区的 error
	// 字段，不能序列化给前端），采集结束后补记日志用。
	generationsErr string
}

// ServicesDTO 是四个依赖（数据库 / Redis / 消息队列 / 对象存储）的探测结果。
// Error 无 omitempty：分区级失败说明为空时必须输出 null（契约）。
type ServicesDTO struct {
	Status string        `json:"status"`
	Error  *string       `json:"error"`
	Items  []ServiceItem `json:"items"`
}

// ServiceItem 是单个依赖的探测结果。
type ServiceItem struct {
	Name      string `json:"name"`
	Healthy   bool   `json:"healthy"`
	LatencyMS int64  `json:"latency_ms"`
	Message   string `json:"message"`
}

// WorkerDTO 是 Worker 进程的心跳概览。
type WorkerDTO struct {
	Status      string           `json:"status"`
	Error       *string          `json:"error"`
	StaleAfterS int              `json:"stale_after_s"`
	Instances   []WorkerInstance `json:"instances"`
}

// WorkerInstance 是一个仍在心跳期内的 Worker 实例。
type WorkerInstance struct {
	InstanceID      string    `json:"instance_id"`
	Hostname        string    `json:"hostname"`
	PID             int       `json:"pid"`
	StartedAt       time.Time `json:"started_at"`
	LastHeartbeatAt time.Time `json:"last_heartbeat_at"`
	Version         string    `json:"version"`
}

// QueuesDTO 是全部业务队列的积压概览。
type QueuesDTO struct {
	Status string      `json:"status"`
	Error  *string     `json:"error"`
	Items  []QueueItem `json:"items"`
}

// QueueItem 是单个业务队列的积压情况。
type QueueItem struct {
	Name          string  `json:"name"`
	MessagesReady int     `json:"messages_ready"`
	Consumers     int     `json:"consumers"`
	Retry         int     `json:"retry"`
	Dead          int     `json:"dead"`
	Missing       bool    `json:"missing"`
	Error         *string `json:"error"`
}

// GenerationsDTO 是本接口进程内进行中的对话生成统计（单实例口径）。
// 契约没有分区级 error 字段：取不到时只体现在 status 上，原因进日志。
type GenerationsDTO struct {
	Status          string     `json:"status"`
	InFlight        int        `json:"in_flight"`
	OldestStartedAt *time.Time `json:"oldest_started_at"`
	Scope           string     `json:"scope"`
}

// FailuresDTO 是最近失败记录分区。
type FailuresDTO struct {
	Status      string        `json:"status"`
	Error       *string       `json:"error"`
	WindowHours int           `json:"window_hours"`
	Items       []FailureItem `json:"items"`
}

// FailureItem 是一条失败记录。UserID / UserLabel 可空（归属或标签取不到
// 时为 null），无 omitempty：契约要求可空字段输出 null 而不是省略键。
type FailureItem struct {
	Source       string    `json:"source"`
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	UserID       *string   `json:"user_id"`
	UserLabel    *string   `json:"user_label"`
	ErrorMessage string    `json:"error_message"`
	FailedAt     time.Time `json:"failed_at"`
}
