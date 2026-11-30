package knowledge

import (
	"context"
	"testing"
)

// 汇合接线（接线点 2）的单测：CanAccessAll 批量校验是给智能体模块的
// KnowledgeAccessBatch 适配用的，语义必须与逐个 CanAccess 一致。
func TestCanAccessAll(t *testing.T) {
	st := newFakeStore()
	// 建库要解析向量模型（维度探测），挂上假渠道；CanAccessAll 本身不碰模型
	models := defaultModels()
	svc := newTestService(st, nil, nil, models, nil, nil, nil, nil, nil, nil)
	ctx := context.Background()

	mine := newPrivateKB(t, svc, "user-a")
	shared, err := svc.CreateKB(ctx, "user-b", KnowledgeBaseCreateRequest{
		Name:       "共享库",
		Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	other := newPrivateKB(t, svc, "user-b") // user-a 不可访问

	// 全部可访问（自己的 + 共享的）
	ok, err := svc.CanAccessAll(ctx, "user-a", []string{mine.ID, shared.ID})
	if err != nil || !ok {
		t.Fatalf("自己的库加共享库应全部可访问: %v %v", ok, err)
	}
	// 混入不可访问的：整体为 false
	ok, err = svc.CanAccessAll(ctx, "user-a", []string{mine.ID, other.ID})
	if err != nil || ok {
		t.Fatalf("混入他人私有库应返回 false: %v %v", ok, err)
	}
	// 空列表恒为 true（没有要校验的东西）
	if ok, err = svc.CanAccessAll(ctx, "user-a", nil); err != nil || !ok {
		t.Fatalf("空列表应返回 true: %v %v", ok, err)
	}
	// 非法 UUID 按不可访问算（与逐个 CanAccess 的 false 口径一致）
	ok, err = svc.CanAccessAll(ctx, "user-a", []string{mine.ID, "not-a-uuid"})
	if err != nil || ok {
		t.Fatalf("非法 UUID 应返回 false: %v %v", ok, err)
	}
	// 大小写与花括号写法规范化后不应误判：同一库的两种写法仍可访问
	upper := "{" + upperCaseKBID(mine.ID) + "}"
	ok, err = svc.CanAccessAll(ctx, "user-a", []string{mine.ID, upper})
	if err != nil || !ok {
		t.Fatalf("同一库的等价写法不应导致误判: %v %v", ok, err)
	}
}

// upperCaseKBID 把 UUID 换成大写（uuid.Parse 放行大写写法，规范化后等价）。
func upperCaseKBID(id string) string {
	out := []rune(id)
	for i, r := range out {
		if r >= 'a' && r <= 'f' {
			out[i] = r - 'a' + 'A'
		}
	}
	return string(out)
}
