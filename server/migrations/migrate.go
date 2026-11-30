// Package migrations 用 golang-migrate 加载嵌入的 SQL 迁移。
// SQL 文件经 embed.FS 打进二进制，部署物只有可执行文件本身。
package migrations

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

//go:embed *.up.sql *.down.sql
var fs embed.FS

// Up 把迁移执行到最新版本。无变更（ErrNoChange）视为成功。
// 复用传入的 *sql.DB（与 GORM 同一连接池），不再单独建连。
func Up(sqlDB *sql.DB) error {
	src, err := iofs.New(fs, ".")
	if err != nil {
		return fmt.Errorf("加载嵌入迁移失败: %w", err)
	}
	driver, err := postgres.WithInstance(sqlDB, &postgres.Config{})
	if err != nil {
		return fmt.Errorf("初始化迁移驱动失败: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "postgres", driver)
	if err != nil {
		return fmt.Errorf("初始化迁移器失败: %w", err)
	}
	defer func() { _ = src.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("迁移执行失败: %w", err)
	}
	return nil
}
