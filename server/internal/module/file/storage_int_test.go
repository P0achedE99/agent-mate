package file

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 存储额度、概览与一键清除的集成用例（需要真实 PG 与 MinIO，未设环境变量
// 时跳过，见 integration_test.go 的 setupIntegration）。覆盖：
//   - 额度余量口径：1KB 余量内的上传成功；挤占余量后再上传 413/11310；
//   - StorageOverview 的四类别归类（对话 / 语音 / 知识库 / 头像）与已用口径
//     （被清除的行不计入）；
//   - MarkPersistent / ReleasePersistent 的保留期翻转与过期文件的访问闸；
//   - 一键清除：硬删除对象 + 标记 expired_at、幂等（重复调用无操作）、
//     不可清除的类别 422。
func TestIntegrationStorageQuotaAndClear(t *testing.T) {
	env := setupIntegration(t)
	ctx := context.Background()
	t.Cleanup(func() { env.db.Where("user_id = ?", testUserA).Delete(&File{}) })

	// ---- 额度余量口径：注入几乎占满额度的大文件，1KB 余量内仍可上传 ----
	// 注入行是保留期内的对话文档（expires_at 有值），否则会被归进知识库类别
	inFuture := time.Now().UTC().Add(MediaRetention)
	big := &File{
		ID:        idgen.NewID(),
		UserID:    testUserA,
		ObjectKey: testUserA + "/document/quota-big.bin",
		FileName:  "quota-big.bin",
		MimeType:  "application/octet-stream",
		SizeBytes: StorageQuotaBytes - 1024, // 只留 1KB 余量
		Purpose:   "document",
		CreatedAt: time.Now().UTC(),
		ExpiresAt: &inFuture,
	}
	if err := env.db.Create(big).Error; err != nil {
		t.Fatalf("注入已用量失败: %v", err)
	}
	status, env2 := env.upload(t, env.tokA, "document", "余量内.txt",
		bytes.Repeat([]byte("a"), 500), "/api/v1/files")
	if status != http.StatusCreated || env2.Code != 0 {
		t.Fatalf("1KB 余量内的上传应 201/码0，得到 HTTP %d 码 %d（%s）", status, env2.Code, env2.Message)
	}

	// ---- 超额拒绝：把剩余 524 字节余量也占满（+1 超线），再上传应 413 ----
	over := &File{
		ID:        idgen.NewID(),
		UserID:    testUserA,
		ObjectKey: testUserA + "/document/quota-over.bin",
		FileName:  "quota-over.bin",
		MimeType:  "application/octet-stream",
		SizeBytes: 1024 - 500 + 1, // 已用恰超线 1 字节
		Purpose:   "document",
		CreatedAt: time.Now().UTC(),
		ExpiresAt: &inFuture,
	}
	if err := env.db.Create(over).Error; err != nil {
		t.Fatalf("注入超额用量失败: %v", err)
	}
	status, env2 = env.upload(t, env.tokA, "image", "big.png", pngBytes(t, 8, 8), "/api/v1/files")
	if status != http.StatusRequestEntityTooLarge || env2.Code != 11310 {
		t.Fatalf("超出 500MB 额度的上传应 413/11310，得到 HTTP %d 码 %d", status, env2.Code)
	}
	if !strings.Contains(env2.Message, "存储空间不足") {
		t.Fatalf("文案应说明存储空间不足: %s", env2.Message)
	}

	// ---- 概览与类别归类 ----
	mk := func(purpose, id string) {
		t.Helper()
		now := time.Now().UTC()
		f := &File{
			ID: id, UserID: testUserA, ObjectKey: testUserA + "/" + purpose + "/" + id,
			FileName: id + ".bin", MimeType: "application/octet-stream",
			SizeBytes: 100, Purpose: purpose, CreatedAt: now,
		}
		if purpose != "avatar" {
			tt := now.Add(MediaRetention)
			f.ExpiresAt = &tt
		}
		if err := env.db.Create(f).Error; err != nil {
			t.Fatalf("插入 %s 文件失败: %v", purpose, err)
		}
	}
	mk("image", "01960000-0000-7000-8000-000000000201")
	mk("audio", "01960000-0000-7000-8000-000000000202")
	mk("avatar", "01960000-0000-7000-8000-000000000203")
	kbDoc := "01960000-0000-7000-8000-000000000204"
	mk("document", kbDoc)
	// 知识库引用：清掉保留期（MarkPersistent 的落库效果）
	if err := env.svc.MarkPersistent(ctx, testUserA, kbDoc); err != nil {
		t.Fatalf("MarkPersistent 失败: %v", err)
	}
	// 对话文档（保留期内，没被知识库引用）：归对话类
	convDoc := "01960000-0000-7000-8000-000000000205"
	mk("document", convDoc)

	summary, err := env.svc.StorageOverview(ctx, testUserA)
	if err != nil {
		t.Fatalf("StorageOverview 失败: %v", err)
	}
	if summary.LimitBytes != StorageQuotaBytes {
		t.Fatalf("额度应为 500MB，得到 %d", summary.LimitBytes)
	}
	// 已用 = 注入两条（quota-1024 与 525）+ 余量内上传的 500 + 五条 mk 的 500
	if summary.UsedBytes != StorageQuotaBytes+1+5*100 {
		t.Fatalf("已用口径不符: %d", summary.UsedBytes)
	}
	if summary.Categories["voice"].Count != 1 || summary.Categories["avatar"].Count != 1 {
		t.Fatalf("语音 / 头像小计不符: %+v", summary.Categories)
	}
	if summary.Categories["knowledge_base"].Count != 1 {
		t.Fatalf("知识库小计应只含被引用的文档: %+v", summary.Categories)
	}
	// image + 对话文档两条 mk + 注入两条大文件 + 余量内上传的文档 = 5 件
	if summary.Categories["conversation"].Count != 5 {
		t.Fatalf("对话小计应为 5 件: %+v", summary.Categories)
	}

	// ---- 一键清除：硬删除对象 + 标记，幂等 ----
	res, err := env.svc.ClearStorageCategories(ctx, testUserA,
		[]string{StorageCategoryConversation, StorageCategoryVoice})
	if err != nil {
		t.Fatalf("一键清除失败: %v", err)
	}
	// 清除范围：image + audio + 对话文档 mk + 余量内文档 + 注入两条 = 6 件
	//（知识库文档与头像不动）；字节 = 3×100 + 500 + (quota-1024) + 525
	if res.ReleasedCount != 6 || res.ReleasedBytes != StorageQuotaBytes+301 || res.Remaining != 0 {
		t.Fatalf("清除结果不符: %+v", res)
	}
	after, err := env.svc.StorageOverview(ctx, testUserA)
	if err != nil {
		t.Fatalf("清除后再查概览失败: %v", err)
	}
	if after.Categories["conversation"].Count != 0 || after.Categories["voice"].Count != 0 {
		t.Fatalf("对话与语音清空后小计应为 0: %+v", after.Categories)
	}
	if after.Categories["knowledge_base"].Count != 1 || after.Categories["avatar"].Count != 1 {
		t.Fatalf("知识库与头像不应被清除: %+v", after.Categories)
	}
	// 重复调用幂等：无操作
	again, err := env.svc.ClearStorageCategories(ctx, testUserA, nil)
	if err != nil {
		t.Fatalf("重复调用一键清除失败: %v", err)
	}
	if again.ReleasedCount != 0 || again.Remaining != 0 {
		t.Fatalf("重复调用应无操作: %+v", again)
	}
	// 被清除的行保留（标记口径），消息占位与导出仍可见
	var marked int64
	if err := env.db.Model(&File{}).
		Where("user_id = ? AND expired_at IS NOT NULL", testUserA).Count(&marked).Error; err != nil {
		t.Fatal(err)
	}
	if marked != 6 {
		t.Fatalf("被清除的行应保留并标记，得到 %d", marked)
	}

	// ---- 不可清除的类别 422 ----
	if _, err := env.svc.ClearStorageCategories(ctx, testUserA,
		[]string{StorageCategoryKnowledgeBase}); err == nil {
		t.Fatal("清除知识库类别应被拒绝")
	} else if be := errs.From(err); be.HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("清除知识库类别应 422，得到 %v", err)
	}

	// ---- ReleasePersistent：保留期写回，过线的文档即刻不可访问 ----
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	if err := env.db.Model(&File{}).Where("id = ?", kbDoc).
		Update("created_at", old).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.svc.ReleasePersistent(ctx, testUserA, kbDoc); err != nil {
		t.Fatalf("ReleasePersistent 失败: %v", err)
	}
	var released File
	if err := env.db.Where("id = ?", kbDoc).First(&released).Error; err != nil {
		t.Fatal(err)
	}
	if released.ExpiresAt == nil {
		t.Fatal("撤销长期保留后 expires_at 应写回")
	}
	if _, err := env.svc.Get(ctx, testUserA, kbDoc); err == nil {
		t.Fatal("写回保留期后已过线的文档应被访问闸拦截")
	}
}
