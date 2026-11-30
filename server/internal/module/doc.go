// Package module 存放业务模块。本切片只有模块规范，不放业务代码。
//
// 模块规范（新增业务模块必须遵守）：
//
//  1. 每个业务模块一个目录 internal/module/<name>/，固定包含四个文件：
//     - handler.go  Gin 路由与参数绑定，只做协议转换，不含业务逻辑
//     - service.go  业务逻辑
//     - repo.go     数据访问（GORM），其他模块不得直接访问
//     - model.go    表模型与传输对象（DTO）
//
//  2. 模块实现 Mount(r *gin.RouterGroup) 接口，把自己的路由挂到传入的组上；
//     由 app 统一挂到 /api/v1 下，模块不得自起 HTTP 服务。
//
//  3. 跨模块只能调用对方的 service 接口，禁止直接访问对方的 repo。
//     service 暴露为接口类型（在模块内定义），便于 mock 与替换。
//
//  4. 依赖一律用构造函数显式注入（NewXxx(repo, ...)），不用包级全局变量。
//     基础设施依赖经 (*app.App).C() / (*app.Worker).C() 拿 app.Container。
//
//  5. 表结构改动走 migrations/，编号由编排者分配，禁止 GORM AutoMigrate，
//     禁止在迁移里建跨模块外键。主键是 uuid 类型，值由应用层用
//     internal/pkg/idgen 的 NewID() 生成（uuid v7 字符串）。
//
// 模块注册机制（多个模块并行开发时的解耦方式）：
//
//   - cmd/*/main.go 与 internal/app 是固定装配点，模块永远不改它们。
//
//   - 每个模块在 internal/module/registry/<模块名>.go 里写一个 init()，
//     调用 registry.Register(app.Definition{...}) 完成自我登记：
//
//     type Definition struct {
//     Name      string                                        // 模块目录名
//     Order     int                                           // 装配与引导顺序，小的先执行
//     Server    func(a *app.App) ([]module.Module, error)     // 要挂载的模块，可为 nil
//     Bootstrap func(a *app.App) []app.BootstrapStep          // 幂等引导步骤，可为 nil
//     Worker    func(w *app.Worker) map[string]app.ConsumerFunc // 队列消费者，可为 nil
//     }
//
//   - 两个入口在装配时调用 app.BuildServer / app.BuildWorker，按
//     registry.Definitions()（Order、Name 升序）完成模块挂载、引导步骤与
//     消费者登记。之后新增模块只加自己的注册文件，不动任何现有文件。
//
//   - 引导步骤必须幂等：引导是否执行由 system_settings 的 bootstrap_done
//     标记控制，进程重启时步骤可能重复触发，步骤自己负责判断目标状态。
package module

import "github.com/gin-gonic/gin"

// Module 是业务模块挂载到路由的统一接口。
type Module interface {
	// Mount 把本模块的路由挂到传入的路由组（/api/v1）下。
	Mount(r *gin.RouterGroup) error
}
