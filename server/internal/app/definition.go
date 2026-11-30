package app

import (
	"fmt"
	"sort"
	"sync"

	"gitee.com/poached-egg666/agentmate/server/internal/module"
)

// Definition 描述一个业务模块的装配信息，由模块在自己的
// internal/module/registry/<模块名>.go 的 init() 里经 registry.Register 登记。
// 字段均可为 nil：不做 HTTP 的模块不用 Server，没有引导逻辑的不用 Bootstrap，
// 不消费队列的不用 Worker。
//
// 设计说明：Definition 定义在 app 包而由 registry 包以类型别名暴露，
// 因为字段签名引用 *App/*Worker，若反向引用 registry 会造成 app↔registry 的导入环。
type Definition struct {
	// Name 模块名，与目录名一致，用于日志与报错定位。
	Name string
	// Order 引导/装配步骤的执行顺序，小的先执行；同级按 Name 升序。
	Order int

	// Server 返回本模块要挂到 /api/v1 的模块实例。可为 nil。
	Server func(a *App) ([]module.Module, error)
	// Bootstrap 返回首次启动引导步骤。可为 nil；步骤必须幂等，
	// 因为引导在 system_settings 没有 bootstrap_done 标记时每次进程启动都可能执行。
	Bootstrap func(a *App) []BootstrapStep
	// Worker 返回队列名到消费函数的映射。可为 nil。
	Worker func(w *Worker) map[string]ConsumerFunc
	// Jobs 返回本模块的周期任务列表（见 app.Job）。可为 nil；
	// 按 Definitions() 的顺序收集，任务名全局唯一，重名在启动时报错。
	Jobs func(w *Worker) []Job
}

// definitions 是全局注册表。init 注册模式必然引入包级状态；
// 只允许经 registry.Register（即 RegisterDefinition）在进程启动早期写入，
// BuildServer/BuildWorker 读取，此后不再变更。
var (
	defMu       sync.RWMutex
	definitions []Definition
)

// RegisterDefinition 登记一个模块定义。同名的重复注册视为程序错误，直接 panic，
// 让装配错误在启动时暴露而不是悄悄吞掉。
func RegisterDefinition(d Definition) {
	defMu.Lock()
	defer defMu.Unlock()
	for _, existing := range definitions {
		if existing.Name == d.Name {
			panic(fmt.Sprintf("模块 %s 重复注册", d.Name))
		}
	}
	definitions = append(definitions, d)
}

// Definitions 返回全部已登记的模块定义，Order 升序、Name 升序。
// 返回切片的副本，调用方修改不影响注册表。
func Definitions() []Definition {
	defMu.RLock()
	out := make([]Definition, len(definitions))
	copy(out, definitions)
	defMu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ResetDefinitions 清空注册表。仅供测试隔离使用，生产代码不得调用。
func ResetDefinitions() {
	defMu.Lock()
	definitions = nil
	defMu.Unlock()
}

// BuildServer 按 Definitions() 的顺序完成接口服务的模块装配：
// 登记 module.Module、登记引导步骤。在 app.New 之后、Run 之前调用一次；
// 之后新增模块只改模块自己的注册文件，不再动这里和 main.go。
func BuildServer(a *App) error {
	for _, d := range Definitions() {
		if d.Server != nil {
			ms, err := d.Server(a)
			if err != nil {
				return fmt.Errorf("模块 %s 装配失败: %w", d.Name, err)
			}
			for _, m := range ms {
				a.RegisterModule(m)
			}
		}
		if d.Bootstrap != nil {
			for _, s := range d.Bootstrap(a) {
				a.RegisterBootstrapStep(s.Name, s.Fn)
			}
		}
	}
	return nil
}

// BuildWorker 按 Definitions() 的顺序完成 Worker 的消费者与周期任务登记
// （先各模块的队列消费者，再各模块的周期任务；同模块内保持返回顺序）。
// 在 app.NewWorker 之后、Run 之前调用一次；周期任务重名时返回错误。
func BuildWorker(w *Worker) error {
	for _, d := range Definitions() {
		if d.Worker != nil {
			for queue, fn := range d.Worker(w) {
				w.RegisterConsumer(queue, fn)
			}
		}
		if d.Jobs != nil {
			for _, j := range d.Jobs(w) {
				if err := w.RegisterJob(j); err != nil {
					return fmt.Errorf("登记周期任务失败: %w", err)
				}
			}
		}
	}
	return nil
}
