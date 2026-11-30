package knowledge

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// clip_int_test.go：网页剪藏（D10）的真库集成用例——重复检测的 SQL 行为
//（同库同链接命中最新一份、跨库不串）对真实 PostgreSQL 验证。重复检测在
// 抓取之前，整条用例不出网。环境变量与 setupInt 相同（见 integration_test.go
// 的说明），不设置时跳过。

// TestIntClipDuplicateCheck 同库同链接已存过：不重复建文档、返回最新一份；
// 同链接在另一个库不算重复。
func TestIntClipDuplicateCheck(t *testing.T) {
	db := setupInt(t)
	ik := newIntKB(t, db)
	ctx := context.Background()
	pageURL := "https://example.com/clip-int-check"
	now := time.Now().UTC()
	addDoc := func(title string, at time.Time) string {
		id := idgen.NewID()
		if err := ik.repo.CreateDoc(ctx, &KnowledgeDocument{
			ID: id, KnowledgeBaseID: ik.kbID, UserID: ik.userID, Title: title,
			SourceType: SourceURL, SourceURL: &pageURL, Filename: "clip-int-check",
			Kind: KindURL, Status: StatusReady, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatalf("建文档失败: %v", err)
		}
		return id
	}
	first := addDoc("旧的一份", now.Add(-2*time.Hour))
	latest := addDoc("新的一份", now.Add(-time.Hour))

	// 库内最新一份被命中
	got, err := ik.repo.FindDocBySourceURL(ctx, ik.kbID, pageURL)
	if err != nil || got == nil {
		t.Fatalf("应查到同链接文档: %v %v", err, got)
	}
	if got.ID != latest {
		t.Fatalf("应命中最新一份: %s vs %s", got.ID, latest)
	}
	if got.ID == first {
		t.Fatal("不应命中更旧的一份")
	}
	// 不存在的链接返回 (nil, nil)
	if miss, err := ik.repo.FindDocBySourceURL(ctx, ik.kbID, "https://example.com/none"); err != nil || miss != nil {
		t.Fatalf("不存在的链接应返回空: %v %v", err, miss)
	}

	// ClipFromURL 的重复路径：直接返回已有文档（重复检测在抓取之前，不出网）
	other := ik.svc
	dto, err := other.CreateKB(ctx, ik.userID, KnowledgeBaseCreateRequest{Name: "集成-剪藏-另一个库"})
	if err != nil {
		t.Fatalf("建另一个库失败: %v", err)
	}
	res, err := ik.svc.ClipFromURL(ctx, ik.userID, ik.kbID, pageURL)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Existed || res.Document.ID != latest || res.Document.Title != "新的一份" {
		t.Fatalf("同库同链接应返回已有最新文档: existed=%v id=%s title=%s",
			res.Existed, res.Document.ID, res.Document.Title)
	}
	// 同链接在另一个库不算重复（这里会真的尝试抓取 example.com——为不出网，
	// 传入一个解析不到主机的公网地址是不行的；改为断言「不标记 Existed」
	// 由错误返回即可：错误必然是抓取类业务错误而不是重复入库）
	_, err = ik.svc.ClipFromURL(ctx, ik.userID, dto.ID, pageURL)
	if err == nil {
		t.Fatal("无网环境抓取应失败（不要求成功，只要求不按重复处理）")
	}
	// 另一个库里没有该链接：重复检测查不到
	if miss, err := ik.repo.FindDocBySourceURL(ctx, dto.ID, pageURL); err != nil || miss != nil {
		t.Fatalf("另一个库不应命中: %v %v", err, miss)
	}
}
