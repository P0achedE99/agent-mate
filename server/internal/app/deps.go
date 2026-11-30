// Package app 负责进程装配：读配置、连依赖、装配路由、优雅退出。
// server 与 worker 两个进程共用同一套依赖装配逻辑。
package app

import (
	"context"
	"fmt"
	"sync"

	"github.com/minio/minio-go/v7"
	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/database"
	miniox "gitee.com/poached-egg666/agentmate/server/internal/infra/minio"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
)

// deps 是两个进程共享的外部依赖集合。
type deps struct {
	Logger    zerolog.Logger
	DB        *gorm.DB
	Redis     *redisx.Client
	MQ        *mqx.Conn
	OSS       *minio.Client
	Bucket    string        // MinIO 桶名，健康检查与后续文件模块共用
	Codec     *crypto.Codec // 生产模式必有；开发模式配置占位时为 nil
	Usage     *usagex.Recorder
	JWT       *jwtx.Manager // 访问/刷新令牌的签发与解析
	container *Container
}

// Container 是业务模块可获取的依赖集合，经 (*App).C() / (*Worker).C() 获取。
// 模块之间不直接共享 repo，跨模块协作只走 service 接口；
// 这里只放基础设施与配置，不放大任何模块的内部类型。
type Container struct {
	Logger zerolog.Logger
	DB     *gorm.DB
	Redis  *redisx.Client
	MQ     *mqx.Conn
	OSS    *minio.Client
	Bucket string        // MinIO 桶名
	Codec  *crypto.Codec // 用户密钥加密；开发模式配置占位时为 nil，使用前需判断
	Cfg    *config.Config
	Usage  *usagex.Recorder // 用量记录器，异步批量写入 usage_logs
	JWT    *jwtx.Manager    // 令牌签发/解析，模块保护自己的路由时配合 authmw 使用
}

// C 返回模块可用的依赖容器。
func (a *App) C() *Container { return a.deps.container }

// C 返回模块可用的依赖容器。
func (w *Worker) C() *Container { return w.deps.container }

// buildDeps 按序连接各依赖，任一失败即返回错误并回收已建立的连接。
func buildDeps(cfg *config.Config, logger zerolog.Logger) (*deps, error) {
	d := &deps{Logger: logger, Bucket: cfg.OSS.Bucket}

	// 令牌管理器：密钥与有效期都来自配置，校验已保证非空、生产模式长度达标
	d.JWT = jwtx.NewManager(cfg.JWT.SecretKey, cfg.JWT.AccessTokenTTL.D(), cfg.JWT.RefreshTokenTTL.D())

	db, err := database.OpenWithLogger(cfg.Database, logger)
	if err != nil {
		return nil, err
	}
	d.DB = db

	// 用量记录器：构造即可用，进程退出时在 close 里排空
	d.Usage = usagex.NewRecorder(db, logger)

	rdb, err := redisx.New(cfg.Redis)
	if err != nil {
		d.close()
		return nil, err
	}
	d.Redis = rdb

	mqConn, err := mqx.New(cfg.RabbitMQ, logger)
	if err != nil {
		d.close()
		return nil, err
	}
	d.MQ = mqConn

	oss, err := miniox.New(cfg.OSS, logger)
	if err != nil {
		d.close()
		return nil, err
	}
	d.OSS = oss
	if err := miniox.EnsureBucket(context.Background(), oss, cfg.OSS.Bucket, logger); err != nil {
		d.close()
		return nil, err
	}

	// 加密主密钥：生产模式校验已保证可解析；开发模式是占位值时跳过并提示
	if codec, err := crypto.NewCodec(cfg.Security.EncryptKey); err == nil {
		d.Codec = codec
	} else if cfg.Deployment.Production {
		d.close()
		return nil, fmt.Errorf("加密主密钥不可用: %w", err)
	} else {
		logger.Warn().Msg("security.encrypt_key 是模板占位值，密钥加密功能在本进程不可用（仅开发环境允许）")
	}

	d.container = &Container{
		Logger: d.Logger,
		DB:     d.DB,
		Redis:  d.Redis,
		MQ:     d.MQ,
		OSS:    d.OSS,
		Bucket: d.Bucket,
		Codec:  d.Codec,
		Cfg:    cfg,
		Usage:  d.Usage,
		JWT:    d.JWT,
	}
	return d, nil
}

// close 逆序释放依赖。用量记录器先于数据库关闭，让它把缓冲里的
// 剩余记录排空写完（进程退出时尽量写完的最后机会）。
func (d *deps) close() {
	if d.MQ != nil {
		_ = d.MQ.Close()
	}
	if d.Redis != nil {
		_ = d.Redis.Close()
	}
	if d.Usage != nil {
		d.Usage.Close()
	}
	if d.DB != nil {
		_ = database.Close(d.DB)
	}
}

// HealthStatus 单个依赖的健康状况，healthz 响应的数据项。
type HealthStatus struct {
	Healthy bool   `json:"healthy"`
	Message string `json:"message,omitempty"`
}

// gatherHealth 并行检查各依赖，返回名称到健康状况的映射。
func (d *deps) gatherHealth(ctx context.Context) map[string]HealthStatus {
	out := map[string]HealthStatus{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	check := func(name string, fn func(context.Context) error) {
		defer wg.Done()
		err := fn(ctx)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			out[name] = HealthStatus{Healthy: false, Message: err.Error()}
		} else {
			out[name] = HealthStatus{Healthy: true}
		}
	}
	wg.Add(4)
	go check("database", func(ctx context.Context) error { return database.HealthCheck(ctx, d.DB) })
	go check("redis", func(ctx context.Context) error { return d.Redis.HealthCheck(ctx) })
	go check("rabbitmq", func(ctx context.Context) error { return d.MQ.HealthCheck(ctx) })
	go check("minio", func(ctx context.Context) error {
		return miniox.HealthCheck(ctx, d.OSS, d.Bucket)
	})
	wg.Wait()
	return out
}
