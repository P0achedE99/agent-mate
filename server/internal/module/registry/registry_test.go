package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/gin-gonic/gin"
	amqp "github.com/rabbitmq/amqp091-go"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
)

// 本包的测试共享全局注册表。各业务模块的 init() 已经登记了真实模块，
// 所以每个测试开始前先清空，结束时再清一次，避免相互污染、也避免和真实模块重名。
func reset(t *testing.T) {
	app.ResetDefinitions()
	t.Cleanup(app.ResetDefinitions)
}

// fakeModule 是演示用的假业务模块：只记录自己被登记过。
type fakeModule struct {
	name    string
	mounted bool
}

func (f *fakeModule) Mount(_ *gin.RouterGroup) error {
	f.mounted = true
	return nil
}

func TestRegisterAndSort(t *testing.T) {
	reset(t)

	// 假名字统一带 demo- 前缀，不会和任何真实模块重名
	Register(app.Definition{Name: "demo-chat", Order: 10})
	Register(app.Definition{Name: "demo-auth", Order: 10})
	Register(app.Definition{Name: "demo-stats", Order: 2})

	defs := Definitions()
	if len(defs) != 3 {
		t.Fatalf("应登记 3 个模块，得到 %d", len(defs))
	}
	// Order 升序；同级按 Name 升序
	wantOrder := []string{"demo-stats", "demo-auth", "demo-chat"}
	for i, want := range wantOrder {
		if defs[i].Name != want {
			t.Fatalf("第 %d 个应为 %s，得到 %s", i, want, defs[i].Name)
		}
	}
}

func TestDefinitionsReturnsCopy(t *testing.T) {
	reset(t)

	Register(app.Definition{Name: "solo", Order: 1})
	defs := Definitions()
	defs[0].Name = "tampered"
	if Definitions()[0].Name != "solo" {
		t.Fatal("Definitions 应返回副本，外部修改不影响注册表")
	}
}

// 重复注册同名模块必须在启动期暴露，直接 panic。
func TestDuplicateNamePanics(t *testing.T) {
	reset(t)

	Register(app.Definition{Name: "dup", Order: 1})
	defer func() {
		if recover() == nil {
			t.Fatal("同名重复注册应 panic")
		}
	}()
	Register(app.Definition{Name: "dup", Order: 2})
}

// 用一个带全部三类钩子的假模块演示各业务模块 init() 里的登记写法，
// 并验证 Definition 的函数签名真实可用（这是后续模块要照抄的样板）。
func TestFakeModuleDefinition(t *testing.T) {
	reset(t)

	m := &fakeModule{name: "fake"}
	bootRan := false
	Register(app.Definition{
		Name:  "fake",
		Order: 1,
		Server: func(_ *app.App) ([]module.Module, error) {
			return []module.Module{m}, nil
		},
		Bootstrap: func(_ *app.App) []app.BootstrapStep {
			return []app.BootstrapStep{{
				Name: "fake_seed",
				Fn: func(_ context.Context) error {
					bootRan = true
					return nil
				},
			}}
		},
		Worker: func(_ *app.Worker) map[string]app.ConsumerFunc {
			return map[string]app.ConsumerFunc{
				"agentmate.fake": func(_ context.Context, _ amqp.Delivery) error { return errors.New("不应被调用") },
			}
		},
	})

	defs := Definitions()
	if len(defs) != 1 || defs[0].Name != "fake" {
		t.Fatalf("假模块应被登记: %+v", defs)
	}
	// 登记阶段只存钩子，不执行任何业务逻辑
	if bootRan {
		t.Fatal("登记阶段不应执行引导步骤")
	}
	if m.mounted {
		t.Fatal("登记阶段不应挂载模块")
	}
}
