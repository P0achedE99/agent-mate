// agentmate-worker 是异步任务消费入口：消费 RabbitMQ，
// 承担文档摄取、自动化执行、子 agent 任务、记忆整理、通知推送、用量入账。
// 在 18091 端口提供 /healthz。
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"

	// 各业务模块经 init() 在 registry 完成自我登记，装配时按 Order 顺序登记消费者
	_ "gitee.com/poached-egg666/agentmate/server/internal/module/registry"
)

func main() {
	checkConfig := flag.Bool("check-config", false, "只加载并校验配置，打印配置来源摘要后退出（不连接任何依赖）")
	flag.Parse() // 与 server 保持一致的命令行风格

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

	worker, err := app.NewWorker(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "装配失败:", err)
		os.Exit(1)
	}
	defer worker.Close()

	// 按模块注册表的顺序登记队列消费者（模块不写死在这里）
	if err := app.BuildWorker(worker); err != nil {
		fmt.Fprintln(os.Stderr, "模块装配失败:", err)
		os.Exit(1)
	}

	if err := worker.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "Worker 异常退出:", err)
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
