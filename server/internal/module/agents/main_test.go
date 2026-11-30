package agents

import (
	"os"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// TestMain 关闭 netguard 的全局出站校验（与 providers 测试同一机制）：
// 本包的集成夹具会建测试渠道（agents-int-test.example.com 不解析，
// httptest 场景则是环回地址），都不是真实渠道；SSRF 校验本身由
// netguard 包测试与 providers 的直连用例覆盖。
// 生产代码没有任何路径能关闭该防护（DisableForTests 仅在测试文件可见）。
func TestMain(m *testing.M) {
	netguard.DisableForTests()
	os.Exit(m.Run())
}
