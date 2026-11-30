package idgen

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNewIDIsUUIDv7(t *testing.T) {
	for i := 0; i < 100; i++ {
		id := NewID()
		u, err := uuid.Parse(id)
		if err != nil {
			t.Fatalf("生成的 ID 不是合法 UUID: %s, %v", id, err)
		}
		if u.Version() != 7 {
			t.Fatalf("应是 v7，得到 v%d: %s", u.Version(), id)
		}
	}
}

func TestNewIDUnique(t *testing.T) {
	seen := make(map[string]struct{}, 1000)
	for i := 0; i < 1000; i++ {
		id := NewID()
		if _, dup := seen[id]; dup {
			t.Fatalf("ID 重复: %s", id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewIDMonotonic(t *testing.T) {
	// google/uuid 的 NewV7 在同一毫秒内通过序列位保证单调，顺序采样必须严格递增
	prev := NewID()
	for i := 0; i < 100; i++ {
		cur := NewID()
		if strings.Compare(prev, cur) >= 0 {
			t.Fatalf("v7 应单调递增: %s !< %s", prev, cur)
		}
		prev = cur
	}
}
