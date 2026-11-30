// agentmate-server 是接口服务入口：REST 与流式输出。
// 带 --migrate 时先执行数据库迁移再对外服务。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"

	// 各业务模块经 init() 在 registry 完成自我登记，装配时按 Order 顺序挂载
	_ "gitee.com/poached-egg666/agentmate/server/internal/module/registry"
)

func main() {
	migrate := flag.Bool("migrate", false, "启动前先执行数据库迁移（golang-migrate，幂等）")
	checkConfig := flag.Bool("check-config", false, "只加载并校验配置，打印配置来源摘要后退出（不连接任何依赖）")
	flag.Parse()

	// 配置路径相对当前工作目录写死；环境变量优先，config/config.yaml 兜底
	cfg, err := config.Load("config/config.yaml")
	if err != nil {
		fmt.Fprintln(os.Stderr, "启动失败:", err)
		os.Exit(1)
	}
	printConfigSource(cfg)

	// 部署时先检查：不装配、不连接依赖，配置合法即退出 0
	if *checkConfig {
		fmt.Println("配置检查通过")
		return
	}

	application, err := app.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "装配失败:", err)
		os.Exit(1)
	}
	defer application.Close()

	// 按模块注册表的顺序装配业务模块与引导步骤（模块不写死在这里）
	if err := app.BuildServer(application); err != nil {
		fmt.Fprintln(os.Stderr, "模块装配失败:", err)
		os.Exit(1)
	}

	if *migrate {
		if err := application.Migrate(); err != nil {
			fmt.Fprintln(os.Stderr, "迁移失败:", err)
			os.Exit(1)
		}
	}
	if err := application.RunBootstrap(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "首次启动引导失败:", err)
		os.Exit(1)
	}
	if err := application.Run(); err != nil {
		application.Logger.Error().Err(err).Msg("接口服务异常退出")
		os.Exit(1)
	}
}

// printConfigSource 打印配置来源摘要与环境变量来源字段名（只有字段名，绝无取值）。
func printConfigSource(cfg *config.Config) {
	fmt.Println(cfg.SourceSummary())
	if fields := cfg.EnvSourcedFields(); len(fields) > 0 {
		fmt.Println("取自环境变量：" + strings.Join(fields, "、"))
	}
}
