package usagex

// 对账窄方法中不连库的部分的单测：cost_source 的写入推导、根地址哈希的
// 确定性。需要数据库的读写用例在 billing_int_test.go。

import "testing"

// TestToRowCostSource 写入推导：Cost>0 记自报（reported），否则保持未知
// （unknown）等对账回填。
func TestToRowCostSource(t *testing.T) {
	reported := toRow(Entry{UserID: testUserID, BusinessType: BizChat, Unit: UnitTokens, Cost: 0.5})
	if reported.CostSource != CostSourceReported {
		t.Fatalf("Cost>0 应记 reported，得到 %q", reported.CostSource)
	}
	unknown := toRow(Entry{UserID: testUserID, BusinessType: BizChat, Unit: UnitTokens})
	if unknown.CostSource != CostSourceUnknown {
		t.Fatalf("Cost=0 应记 unknown，得到 %q", unknown.CostSource)
	}
}

// TestBaseHashStable 根地址哈希：同一根地址恒定、不同根地址不同。
func TestBaseHashStable(t *testing.T) {
	a := BaseHash("https://api.foo.com")
	if a == "" || len(a) != 64 {
		t.Fatalf("哈希应是 64 位十六进制：%q", a)
	}
	if a != BaseHash("https://api.foo.com") {
		t.Fatal("同一根地址哈希应恒定")
	}
	if a == BaseHash("https://api.bar.com") {
		t.Fatal("不同根地址哈希应不同")
	}
}
