package file

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 引用检查聚合（删除文件的 409 保护）单测：不连数据库，只测检查器的
// 汇总逻辑与错误映射。

// fakeChecker 是 ReferenceChecker 的假实现。
type fakeChecker struct {
	used bool
	err  error
}

func (f fakeChecker) Referenced(_ context.Context, _, _ string) (bool, error) {
	return f.used, f.err
}

func TestReferenceReasonsSingle(t *testing.T) {
	s := &service{checks: ReferenceCheckers{
		ReasonUserAvatar: fakeChecker{used: true},
	}}
	reasons, err := s.referenceReasons(context.Background(), "u", "f")
	if err != nil {
		t.Fatalf("检查失败: %v", err)
	}
	if len(reasons) != 1 || reasons[0] != ReasonUserAvatar {
		t.Fatalf("应只命中 user_avatar，得到 %v", reasons)
	}
}

func TestReferenceReasonsMultipleKeepsOrder(t *testing.T) {
	// 注入顺序故意打乱，验证输出按 ReferenceReasons 固定顺序
	s := &service{checks: ReferenceCheckers{
		ReasonMessageAttachment: fakeChecker{used: true},
		ReasonUserAvatar:        fakeChecker{used: true},
		ReasonAgentAvatar:       fakeChecker{used: true},
	}}
	reasons, err := s.referenceReasons(context.Background(), "u", "f")
	if err != nil {
		t.Fatalf("检查失败: %v", err)
	}
	want := []string{ReasonUserAvatar, ReasonAgentAvatar, ReasonMessageAttachment}
	if len(reasons) != len(want) {
		t.Fatalf("应命中全部 %d 个来源，得到 %v", len(want), reasons)
	}
	for i := range want {
		if reasons[i] != want[i] {
			t.Fatalf("顺序应与契约一致，得到 %v", reasons)
		}
	}
}

func TestReferenceReasonsUnreferenced(t *testing.T) {
	s := &service{checks: ReferenceCheckers{
		ReasonUserAvatar:        fakeChecker{},
		ReasonAgentAvatar:       fakeChecker{},
		ReasonMessageAttachment: fakeChecker{},
	}}
	reasons, err := s.referenceReasons(context.Background(), "u", "f")
	if err != nil {
		t.Fatalf("检查失败: %v", err)
	}
	if len(reasons) != 0 {
		t.Fatalf("未被引用时应返回空清单，得到 %v", reasons)
	}
}

// 检查器报错（基础设施故障）时整体失败：引用状态不明不能删文件。
func TestReferenceReasonsCheckerError(t *testing.T) {
	s := &service{checks: ReferenceCheckers{
		ReasonUserAvatar:  fakeChecker{},
		ReasonAgentAvatar: fakeChecker{err: errors.New("db down")},
	}}
	_, err := s.referenceReasons(context.Background(), "u", "f")
	if errs.From(err).Code != errs.CodeInternal {
		t.Fatalf("检查器故障应转内部错误，得到 %v", err)
	}
}

// 未装配检查器（部分单测环境）时跳过检查，保持可删除。
func TestReferenceReasonsNoCheckers(t *testing.T) {
	s := &service{}
	reasons, err := s.referenceReasons(context.Background(), "u", "f")
	if err != nil {
		t.Fatalf("无检查器时应直接通过: %v", err)
	}
	if len(reasons) != 0 {
		t.Fatalf("无检查器时应返回空清单，得到 %v", reasons)
	}
}

// 409 冲突错误的结构与码位（11308 落在文件模块号段）。
func TestConflictErrorShape(t *testing.T) {
	be := ErrFileInUse.WithData(FileInUseData{Reasons: []string{ReasonUserAvatar}})
	if be.Code != 11308 || be.HTTP != http.StatusConflict {
		t.Fatalf("应 409/11308，得到 %d/%d", be.Code, be.HTTP)
	}
	if be.UserMsg != "这个文件正在被使用，不能删除" {
		t.Fatalf("用户提示不对: %q", be.UserMsg)
	}
	data, ok := be.Payload().(FileInUseData)
	if !ok || len(data.Reasons) != 1 || data.Reasons[0] != ReasonUserAvatar {
		t.Fatalf("data 不对: %+v", be.Payload())
	}
	// WithData 返回副本：共享的哨兵错误不被污染
	if ErrFileInUse.Payload() != nil {
		t.Fatal("哨兵错误本身不应携带 data")
	}
}
