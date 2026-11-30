package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// 过期文档附件进入模型上下文的处理：文档与语音进入 7 天保留期体系后，
// 已过期的文档不再注入正文、read_attachment 拒绝读取、工具装配与可读
// 清单都不再包含它们——模型收到的是「已过期」而不是「加载失败 / 无法解析」。

// TestExpiredDocInjectPlaceholder 已过期的 ready 文档注入「已过期」说明：
// 不注入正文与读取指引（占位行会引导模型去读一个读不到的文件）。
func TestExpiredDocInjectPlaceholder(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	att := Attachment{
		FileID: "01990000-0000-7000-8000-00000000e101", FileName: "报告.pdf",
		TextStatus: strPtr(TextStatusReady), ExpiresAt: &past,
	}
	plan := newAttachmentPlan()
	blocks := attachmentBlocksForRefs(plan, []Attachment{att}, true)
	if len(blocks) != 1 {
		t.Fatalf("应渲染一个注入块，得到 %d", len(blocks))
	}
	rendered := blocks[0].render(0)
	if !strings.Contains(rendered.Text, "已过期") {
		t.Fatalf("过期文档应注入「已过期」说明，得到 %s", rendered.Text)
	}
	if strings.Contains(rendered.Text, "read_attachment") {
		t.Fatal("过期文档不应引导模型调用读取工具")
	}

	// 未过期的同状态文档不受影响（对照组：渲染占位行或全文，与原口径一致）
	future := time.Now().Add(24 * time.Hour)
	alive := att
	alive.ExpiresAt = &future
	blocksAlive := attachmentBlocksForRefs(plan, []Attachment{alive}, true)
	if len(blocksAlive) != 1 {
		t.Fatalf("应渲染一个注入块，得到 %d", len(blocksAlive))
	}
	if renderedAlive := blocksAlive[0].render(0); strings.Contains(renderedAlive.Text, "已过期") {
		t.Fatalf("未过期的文档不应按过期渲染，得到 %s", renderedAlive.Text)
	}
}

// TestExpiredDocReadAttachmentRefused read_attachment 对过期文档按「已过期」
// 拒绝，即使提取缓存还在。
func TestExpiredDocReadAttachmentRefused(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	att := Attachment{
		FileID: "01990000-0000-7000-8000-00000000e102", FileName: "报告.pdf",
		TextStatus: strPtr(TextStatusReady), ExpiresAt: &past,
	}
	plan := newAttachmentPlan()
	plan.docs[att.FileID] = att
	svc := &Service{log: zerolog.Nop()}
	p := &genParams{userID: testUserID, attPlan: plan}
	_, err := svc.execReadAttachment(context.Background(), plan, newCitationPool(), p,
		json.RawMessage(`{"file_id":"01990000-0000-7000-8000-00000000e102"}`))
	if err == nil || !strings.Contains(err.Error(), "已过期") {
		t.Fatalf("过期文档的读取应按「已过期」拒绝，得到 %v", err)
	}
}

// TestAnyAttachmentReadySkipsExpired 工具装配判定不再被过期文档武装。
func TestAnyAttachmentReadySkipsExpired(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	expired := Attachment{FileID: "e1", TextStatus: strPtr(TextStatusReady), ExpiresAt: &past}
	if anyAttachmentReady([]Attachment{expired}) {
		t.Fatal("只有过期 ready 文档时不应判定装配读取工具")
	}
	future := time.Now().Add(24 * time.Hour)
	alive := Attachment{FileID: "e2", TextStatus: strPtr(TextStatusReady), ExpiresAt: &future}
	if !anyAttachmentReady([]Attachment{alive}) {
		t.Fatal("未过期的 ready 文档应判定装配读取工具")
	}
}

// TestBackfillDocExpiry 注入计划的保留期补齐：旧快照缺 expires_at 时按文件
// 网关补齐，过期补齐后注入按「已过期」处理；网关失败保持原样。
func TestBackfillDocExpiry(t *testing.T) {
	past := time.Now().Add(-2 * time.Hour)
	fl := &fakeFiles{files: map[string]FileMeta{
		"01990000-0000-7000-8000-00000000e103": {ID: "01990000-0000-7000-8000-00000000e103", Purpose: "document"},
	}}
	fl.expiryHook = func(fileID string) (FileExpiry, bool) {
		return FileExpiry{ExpiresAt: &past}, true
	}
	svc := &Service{files: fl, log: zerolog.Nop()}
	plan := newAttachmentPlan()
	plan.docs["01990000-0000-7000-8000-00000000e103"] =
		Attachment{FileID: "01990000-0000-7000-8000-00000000e103", TextStatus: strPtr(TextStatusReady)}
	svc.backfillDocExpiry(context.Background(), testUserID, plan)
	got := plan.docs["01990000-0000-7000-8000-00000000e103"]
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(past) {
		t.Fatalf("旧快照的保留期应被补齐为 %v，得到 %v", past, got.ExpiresAt)
	}
	if !attachmentExpired(got) {
		t.Fatal("补齐过线时刻后应判定为过期")
	}

	// 网关失败保持原样
	svcFail := &Service{files: &failingFiles{}, log: zerolog.Nop()}
	planFail := newAttachmentPlan()
	planFail.docs["01990000-0000-7000-8000-00000000e103"] =
		Attachment{FileID: "01990000-0000-7000-8000-00000000e103"}
	svcFail.backfillDocExpiry(context.Background(), testUserID, planFail)
	if planFail.docs["01990000-0000-7000-8000-00000000e103"].ExpiresAt != nil {
		t.Fatal("网关失败时应保持原样")
	}
}
