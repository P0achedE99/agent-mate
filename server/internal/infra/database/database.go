// Package database 负责连接 PostgreSQL（GORM + pgx）并提供健康检查。
package database

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// Open 建立连接并设置连接池。密码经 DSN 传入，不落日志。
// SQL 日志走脱敏的自定义日志器（见 logger.go），参数一律不输出。
func Open(cfg config.DatabaseConfig) (*gorm.DB, error) {
	return OpenWithLogger(cfg, defaultLogger())
}

// OpenWithLogger 同 Open，但由调用方提供日志器（装配层注入进程日志器，
// 让 SQL 日志与进程其余日志同格式、同输出）。供接口服务与 Worker 使用；
// cmd 等简单入口仍可用 Open（默认标准错误日志器）。
func OpenWithLogger(cfg config.DatabaseConfig, log zerolog.Logger) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(cfg.DSN()), &gorm.Config{
		// 本项目用 golang-migrate 管理表结构，禁用 AutoMigrate 防止两套机制打架
		DisableAutomaticPing: true,
		Logger:               NewGormLogger(log),
	})
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL 连接失败: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("获取底层 sql.DB 失败: %w", err)
	}
	if cfg.MaxOpenConns > 0 {
		sqlDB.SetMaxOpenConns(cfg.MaxOpenConns)
	}
	if cfg.MaxIdleConns > 0 {
		sqlDB.SetMaxIdleConns(cfg.MaxIdleConns)
	}
	if cfg.ConnMaxLifetime.D() > 0 {
		sqlDB.SetConnMaxLifetime(cfg.ConnMaxLifetime.D())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("PostgreSQL ping 失败: %w", err)
	}
	return db, nil
}

// defaultLogger 是 Open 的兜底日志器（标准错误，结构化格式）。
func defaultLogger() zerolog.Logger {
	return zerolog.New(os.Stderr).With().Timestamp().Logger()
}

// HealthCheck 用一次 SELECT 检查数据库可用性，2 秒超时。
func HealthCheck(ctx context.Context, db *gorm.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		return fmt.Errorf("数据库 ping 失败: %w", err)
	}
	return nil
}

// Close 关闭连接池。
func Close(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
