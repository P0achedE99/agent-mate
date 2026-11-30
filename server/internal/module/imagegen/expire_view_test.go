package imagegen

import (
	"context"
	"testing"
	"time"
)

// 任务视图的保留期投影（对话里的图片只保留 7 天）：未过期任务带地址与
// expires_at；已过期任务不让查询失败——expired 置 true、image_url 与
// expires_at 为 null。
func TestToDTOMediaExpiry(t *testing.T) {
	build := func(fs *fakeFiles) *Service {
		st := newFakeStore()
		svc := newTestService(st, okChannel(), fs, &fakeUsage{})
		fid := testFileID
		st.jobs[testJobID] = ImageJob{
			ID: testJobID, UserID: testUserID, Status: StatusSucceeded,
			Prompt: "画", Model: "m", Size: "auto", Quality: "auto", Background: "auto",
			ImageFileID: &fid, CreatedAt: fixedTime, UpdatedAt: fixedTime,
		}
		return svc
	}

	// 未过期：image_url 有值，expires_at 带文件的预计过期时刻
	fs := newFakeFiles()
	expiry := fixedTime.Add(7 * 24 * time.Hour)
	fs.presignExpiry = &expiry
	svc := build(fs)
	dto, err := svc.Get(context.Background(), testUserID, testJobID)
	if err != nil {
		t.Fatalf("查询不应失败: %v", err)
	}
	if dto.Expired {
		t.Fatal("未过期任务的 expired 应为 false")
	}
	if dto.ImageURL == nil || *dto.ImageURL != fs.presign+testFileID {
		t.Fatalf("image_url 应为预签名地址，得到 %v", dto.ImageURL)
	}
	if dto.ExpiresAt == nil || !dto.ExpiresAt.Equal(expiry) {
		t.Fatalf("expires_at 应为 %v，得到 %v", expiry, dto.ExpiresAt)
	}

	// 已过期：查询不失败，expired=true、image_url/expires_at 为 null
	gone := newFakeFiles()
	gone.presignGone = true
	dto, err = build(gone).Get(context.Background(), testUserID, testJobID)
	if err != nil {
		t.Fatalf("过期任务的查询不应失败: %v", err)
	}
	if !dto.Expired {
		t.Fatal("过期任务的 expired 应为 true")
	}
	if dto.ImageURL != nil || dto.ExpiresAt != nil {
		t.Fatalf("过期任务的 image_url/expires_at 应为 null，得到 %v/%v", dto.ImageURL, dto.ExpiresAt)
	}
}
