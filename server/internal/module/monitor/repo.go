package monitor

import (
	"context"
	"time"

	"github.com/minio/minio-go/v7"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/database"
	miniox "gitee.com/poached-egg666/agentmate/server/internal/infra/minio"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/workerbeat"
)

// workerbeatStaleAfterS 返回心跳过期的秒数阈值（契约 stale_after_s）：
// 直接取 workerbeat.TTL 换算，两处口径天然一致（心跳包自己定义判死标准）。
func workerbeatStaleAfterS() int { return int(workerbeat.TTL / time.Second) }

// repo.go 是监控模块的取数适配层：把 infra 各包的原始客户端（经 Container
// 注入）适配成 service 依赖的窄接口，让单测可以用假实现替换任何一项取数。

// HealthProber 是单个依赖的健康探测入口（infra 各包 HealthCheck 的同形
// 签名）。*redisx.Client 与 *mqx.Conn 自带同名方法，可直接作为实现注入。
type HealthProber interface {
	HealthCheck(ctx context.Context) error
}

// QueueStatSource 提供全部业务队列的积压统计（*mqx.Conn 直接实现）。
type QueueStatSource interface {
	QueueStats(ctx context.Context) []mqx.QueueStat
}

// WorkerListSource 提供仍在心跳期内的 Worker 实例清单。
type WorkerListSource interface {
	List(ctx context.Context) ([]workerbeat.Instance, error)
}

// NewDBProber 把数据库健康探测适配成 HealthProber（infra 的 HealthCheck
// 是包级函数，签名多一个 *gorm.DB 参数，这里收进来）。db 为 nil（裸容器
// 测试环境）时返回 nil 接口：分区按「未接线」呈现，而不是把空指针 panic
// 交给分区兜底伪装成「探测失败」。
func NewDBProber(db *gorm.DB) HealthProber {
	if db == nil {
		return nil
	}
	return dbProber{db: db}
}

// NewOSSProber 把对象存储健康探测适配成 HealthProber（探测需要桶名）。
// cli 为 nil 时返回 nil 接口，理由同 NewDBProber。
func NewOSSProber(cli *minio.Client, bucket string) HealthProber {
	if cli == nil {
		return nil
	}
	return ossProber{cli: cli, bucket: bucket}
}

// NewWorkerSource 把 Worker 心跳读取适配成 WorkerListSource（workerbeat.List
// 是包级函数，需要 Redis 客户端，这里收进来）。rdb 为 nil 时 List 自身
// 返回中文错误（workerbeat 的契约），保留该口径让分区显示「心跳读不到」。
func NewWorkerSource(rdb *redisx.Client) WorkerListSource {
	return workerSource{rdb: rdb}
}

// dbProber 数据库探测适配器。
type dbProber struct{ db *gorm.DB }

// HealthCheck 实现 HealthProber。
func (p dbProber) HealthCheck(ctx context.Context) error { return database.HealthCheck(ctx, p.db) }

// ossProber 对象存储探测适配器。
type ossProber struct {
	cli    *minio.Client
	bucket string
}

// HealthCheck 实现 HealthProber。
func (p ossProber) HealthCheck(ctx context.Context) error {
	return miniox.HealthCheck(ctx, p.cli, p.bucket)
}

// workerSource Worker 心跳读取适配器。
type workerSource struct{ rdb *redisx.Client }

// List 实现 WorkerListSource。
func (s workerSource) List(ctx context.Context) ([]workerbeat.Instance, error) {
	return workerbeat.List(ctx, s.rdb)
}
