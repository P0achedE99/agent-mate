// syssettings_wiring_test.go 验证系统设置模块的装配：注册表里 syssettings
// 排在 providers 之前、共享实例恒为同一份。（渠道开关的键映射用例已随
// 全局渠道功能移除。）
package registry

import (
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
)

// initialDefinitions 在 TestMain 里快照 init() 登记的真实模块清单：本包的
// reset 类测试会清空全局注册表且无法恢复（init 只跑一次），顺序断言改读
// 快照，不依赖测试执行顺序。
var initialDefinitions []app.Definition

// TestMain 是本包的测试入口：先快照真实登记再跑用例。
func TestMain(m *testing.M) {
	initialDefinitions = Definitions()
	os.Exit(m.Run())
}

// TestSyssettingsRegisteredBeforeProviders 注册表完整性：syssettings 已登记、
// providers 已登记、且 syssettings 的装配顺序在 providers 之前。
func TestSyssettingsRegisteredBeforeProviders(t *testing.T) {
	var sysIdx, provIdx = -1, -1
	for i, d := range initialDefinitions {
		switch d.Name {
		case "syssettings":
			sysIdx = i
		case "providers":
			provIdx = i
		}
	}
	if sysIdx < 0 {
		t.Fatal("syssettings 模块应已登记")
	}
	if provIdx < 0 {
		t.Fatal("providers 模块应已登记")
	}
	if sysIdx >= provIdx {
		t.Fatalf("syssettings(Order 15) 应排在 providers(Order 20) 之前: %d >= %d", sysIdx, provIdx)
	}
}

// TestSharedSyssettingsServiceSameInstance 共享实例：同容器多次取用恒为同一
// 份（sync.Once），缓存才真正共享。容器给一个未连接的 gorm.DB——构造只存
// 指针不查询，不会因无库失败；也不能传 nil DB，否则 Once 会把带 nil DB 的
// 实例钉进进程级共享位，同包后面的真库用例一旦取用就会踩空。
func TestSharedSyssettingsServiceSameInstance(t *testing.T) {
	c := &app.Container{DB: &gorm.DB{}, Logger: zerolog.Nop()}
	a := sharedSyssettingsService(c)
	b := sharedSyssettingsService(c)
	if a == nil || a != b {
		t.Fatal("共享实例应为同一份")
	}
}
