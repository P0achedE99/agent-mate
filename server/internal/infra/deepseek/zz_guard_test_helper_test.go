package deepseek

import (
	"os"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// TestMain 关闭出站校验：本包的测试上游是 httptest 的环回地址，
// 真实部署里不存在合法的环回渠道（netguard 自身的测试覆盖校验逻辑）。
func TestMain(m *testing.M) {
	netguard.DisableForTests()
	os.Exit(m.Run())
}
