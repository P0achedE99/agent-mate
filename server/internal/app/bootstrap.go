package app

import (
	"context"
	"fmt"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// settingBootstrapDone 记录「首次启动引导已经跑过」，只作信息标记。
// 它不用来决定是否跳过引导：跳过与否看每个步骤自己的完成标记。
const settingBootstrapDone = "bootstrap_done"

// settingStepPrefix 是单个引导步骤完成标记的键前缀，完整的键是「前缀 + 步骤名」。
// 每个步骤各记各的：后来版本新增的步骤（比如新模块带来的预置数据）不会被
// 早先写下的整体标记挡住。
const settingStepPrefix = "bootstrap_step:"

// BootstrapStep 是一次首次启动引导步骤。Fn 必须幂等：失败的步骤会在
// 下次启动时重跑，步骤自己也要能判断目标状态是否已经达成。
type BootstrapStep struct {
	Name string
	Fn   func(context.Context) error
}

// RegisterBootstrapStep 注册一个首次启动引导步骤，按注册顺序执行。
// 业务模块的引导步骤经 module registry 的 Definition.Bootstrap 登记，
// 不直接调用本方法。
func (a *App) RegisterBootstrapStep(name string, fn func(context.Context) error) {
	a.bootstrapSteps = append(a.bootstrapSteps, BootstrapStep{Name: name, Fn: fn})
}

// RunBootstrap 依次执行还没有完成标记的引导步骤，每个步骤成功后立刻写自己的标记。
// 某个步骤失败时立即返回，已完成的步骤不会重跑，下次启动从失败的步骤继续。
func (a *App) RunBootstrap(ctx context.Context) error {
	for _, s := range a.bootstrapSteps {
		key := settingStepPrefix + s.Name
		done, err := a.settingExists(ctx, key)
		if err != nil {
			return fmt.Errorf("读取引导步骤 %s 的标记失败: %w", s.Name, err)
		}
		if done {
			a.Logger.Debug().Msgf("引导步骤 %s 已完成，跳过", s.Name)
			continue
		}
		a.Logger.Info().Msgf("开始执行引导步骤 %s", s.Name)
		if err := s.Fn(ctx); err != nil {
			return fmt.Errorf("引导步骤 %s 失败: %w", s.Name, err)
		}
		if err := a.setSetting(ctx, key, "true"); err != nil {
			return fmt.Errorf("写入引导步骤 %s 的完成标记失败: %w", s.Name, err)
		}
		a.Logger.Info().Msgf("引导步骤 %s 完成", s.Name)
	}
	if err := a.setSetting(ctx, settingBootstrapDone, "true"); err != nil {
		return fmt.Errorf("写入引导标记失败: %w", err)
	}
	return nil
}

// settingExists 查询 system_settings 里是否存在某键。
func (a *App) settingExists(ctx context.Context, key string) (bool, error) {
	var exists bool
	row := a.DB.WithContext(ctx).
		Raw(`SELECT EXISTS(SELECT 1 FROM system_settings WHERE key = ?)`, key).Row()
	if err := row.Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// setSetting 写入（或更新）一个设置项，value 为 JSON 值。
func (a *App) setSetting(ctx context.Context, key, value string) error {
	return a.DB.WithContext(ctx).Exec(
		`INSERT INTO system_settings (key, value) VALUES (?, ?::jsonb)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		key, value).Error
}

// Migrate 执行数据库迁移到最新版本（幂等）。system_settings 由 000001_init 创建。
func (a *App) Migrate() error {
	sqlDB, err := a.DB.DB()
	if err != nil {
		return fmt.Errorf("获取数据库连接失败: %w", err)
	}
	a.Logger.Info().Msg("开始执行数据库迁移")
	if err := migrations.Up(sqlDB); err != nil {
		return err
	}
	a.Logger.Info().Msg("数据库迁移完成")
	return nil
}
