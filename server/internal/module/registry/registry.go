// Package registry 是业务模块的注册入口。
//
// 规范（给后续每个业务模块）：
//
//  1. 模块不修改 cmd/*/main.go、internal/app，也不改别人的注册文件。
//  2. 在本包放一个 <模块名>.go，写一个 init() 调用 Register 登记
//     app.Definition：Name 用模块目录名；Order 决定装配与引导顺序（小的先执行）；
//     Server 返回要挂载的模块（可为 nil）；Bootstrap 返回幂等的引导步骤（可为 nil）；
//     Worker 返回队列名到消费函数的映射（可为 nil）；
//     Jobs 返回本模块的周期任务列表（可为 nil，任务名全局唯一）。
//  3. 依赖经 (*app.App).C() / (*app.Worker).C() 拿 app.Container，
//     跨模块协作只走对方的 service 接口。
//
// Definition 以类型别名指向 app.Definition：字段签名引用 *app.App/*app.Worker，
// 定义放 app 包是为避免 app↔registry 导入环，本包保持薄门面。
package registry

import (
	"gitee.com/poached-egg666/agentmate/server/internal/app"
)

// Definition 是业务模块的装配定义，即 app.Definition。
type Definition = app.Definition

// Register 登记一个业务模块定义。各模块在 init() 里调用；
// 同名重复注册会 panic（启动期暴露装配错误）。
func Register(d Definition) {
	app.RegisterDefinition(d)
}

// Definitions 返回全部已登记的定义，Order 升序、Name 升序。
// app.BuildServer / app.BuildWorker 按这个顺序完成装配。
func Definitions() []Definition {
	return app.Definitions()
}
