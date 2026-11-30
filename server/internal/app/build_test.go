package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	amqp "github.com/rabbitmq/amqp091-go"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
)

// fakeModule 是装配测试用的假业务模块：只记录自己是否被登记待挂载。
type fakeModule struct {
	name    string
	mounted bool
}

func (f *fakeModule) Mount(_ *gin.RouterGroup) error {
	f.mounted = true
	return nil
}

// BuildServer 按注册顺序装配假模块：登记模块与引导步骤。
func TestBuildServerAssemblesFakeModule(t *testing.T) {
	ResetDefinitions()
	t.Cleanup(ResetDefinitions)

	m := &fakeModule{name: "fake"}
	stepRan := false
	RegisterDefinition(Definition{
		Name:  "fake",
		Order: 1,
		Server: func(_ *App) ([]module.Module, error) {
			return []module.Module{m}, nil
		},
		Bootstrap: func(_ *App) []BootstrapStep {
			return []BootstrapStep{{
				Name: "fake_seed",
				Fn: func(_ context.Context) error {
					stepRan = true
					return nil
				},
			}}
		},
	})

	a := &App{deps: &deps{}}
	if err := BuildServer(a); err != nil {
		t.Fatalf("BuildServer 失败: %v", err)
	}
	if len(a.modules) != 1 || a.modules[0] != m {
		t.Fatalf("假模块应被登记: %+v", a.modules)
	}
	// 登记不等于挂载：Mount 发生在 Run 时
	if m.mounted {
		t.Fatal("BuildServer 只登记，不应提前挂载")
	}
	// 引导步骤已登记且可独立执行
	if len(a.bootstrapSteps) != 1 || a.bootstrapSteps[0].Name != "fake_seed" {
		t.Fatalf("引导步骤应被登记: %+v", a.bootstrapSteps)
	}
	if err := a.bootstrapSteps[0].Fn(context.Background()); err != nil {
		t.Fatalf("引导步骤执行失败: %v", err)
	}
	if !stepRan {
		t.Fatal("引导步骤函数应被执行")
	}
}

// Server 钩子报错时，BuildServer 返回带模块名的错误。
func TestBuildServerHookError(t *testing.T) {
	ResetDefinitions()
	t.Cleanup(ResetDefinitions)

	RegisterDefinition(Definition{
		Name:  "broken",
		Order: 1,
		Server: func(_ *App) ([]module.Module, error) {
			return nil, errors.New("依赖缺失")
		},
	})
	a := &App{deps: &deps{}}
	err := BuildServer(a)
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("错误应包含模块名: %v", err)
	}
}

// BuildWorker 登记队列消费函数，且可独立调用。
func TestBuildWorkerRegistersFakeConsumer(t *testing.T) {
	ResetDefinitions()
	t.Cleanup(ResetDefinitions)

	called := false
	RegisterDefinition(Definition{
		Name:  "fake",
		Order: 1,
		Worker: func(_ *Worker) map[string]ConsumerFunc {
			return map[string]ConsumerFunc{
				"agentmate.fake": func(_ context.Context, _ amqp.Delivery) error {
					called = true
					return nil
				},
			}
		},
	})

	w := &Worker{deps: &deps{}, consumers: make(map[string]ConsumerFunc)}
	if err := BuildWorker(w); err != nil {
		t.Fatalf("BuildWorker 失败: %v", err)
	}
	fn, ok := w.consumers["agentmate.fake"]
	if !ok || fn == nil {
		t.Fatal("消费函数应被登记")
	}
	if err := fn(context.Background(), amqp.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("登记的应是同一函数")
	}
}

// 消费并发数：按 worker.queue_concurrency 取值，未配置或非法时默认 1。
func TestQueueConcurrency(t *testing.T) {
	w := &Worker{deps: &deps{}, Cfg: &config.Config{}}
	w.Cfg.Worker.QueueConcurrency = map[string]int{"agentmate.title": 3, "agentmate.summary": 0}
	if got := w.concurrency("agentmate.title"); got != 3 {
		t.Fatalf("配置并发应为 3，得到 %d", got)
	}
	if got := w.concurrency("agentmate.summary"); got != 1 {
		t.Fatalf("非法配置应回落为 1，得到 %d", got)
	}
	if got := w.concurrency("agentmate.memory"); got != 1 {
		t.Fatalf("未配置默认应为 1，得到 %d", got)
	}
}

// x-death 计数只统计本队列的条目：重试队列轮转写的条目不混入。
func TestDeathCount(t *testing.T) {
	if got := deathCount(nil, "agentmate.memory"); got != 0 {
		t.Fatalf("无 x-death 头应为 0，得到 %d", got)
	}
	headers := amqp.Table{
		"x-death": []any{
			amqp.Table{"queue": "agentmate.memory", "count": int64(2)},
			amqp.Table{"queue": "agentmate.memory.retry", "count": int64(9)},
		},
	}
	if got := deathCount(headers, "agentmate.memory"); got != 2 {
		t.Fatalf("应只统计本队列条目，得到 %d", got)
	}
	if got := deathCount(headers, "agentmate.title"); got != 0 {
		t.Fatalf("其他队列应计为 0，得到 %d", got)
	}
	bad := amqp.Table{"x-death": "not-a-list"}
	if got := deathCount(bad, "agentmate.memory"); got != 0 {
		t.Fatalf("畸形头应计为 0，得到 %d", got)
	}
}
