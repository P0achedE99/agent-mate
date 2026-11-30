package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// 附件快照的保留期字段（对话里的图片和视频只保留 7 天）：
//   - 新快照恒带 expires_at / expired 两个键（契约 Attachment 必带）；
//   - 老快照（这两个键落地前写入的消息）反序列化后为 nil/false，回写时补齐
//     键而不改变语义；
//   - 回挂的生成文件把预计过期时刻写进快照（AttachGeneratedFile）。
func TestAttachmentSnapshotExpiryKeys(t *testing.T) {
	expiry := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	att := Attachment{
		FileID:    "01990000-0000-7000-8000-00000000d001",
		FileName:  "pic.png",
		ExpiresAt: &expiry,
	}
	raw, err := json.Marshal(att)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["expires_at"]; !ok {
		t.Fatal("快照应恒带 expires_at 键")
	}
	if _, ok := m["expired"]; !ok {
		t.Fatal("快照应恒带 expired 键")
	}
	if m["expired"] != false {
		t.Fatalf("新写入的快照 expired 应为 false，得到 %v", m["expired"])
	}

	// 老快照没有这两个键：反序列化不报错、值为零值
	var old Attachment
	if err := json.Unmarshal([]byte(
		`{"file_id":"01990000-0000-7000-8000-00000000d002","file_name":"old.png","mime_type":"image/png","size_bytes":3}`),
		&old); err != nil {
		t.Fatalf("老快照反序列化失败: %v", err)
	}
	if old.ExpiresAt != nil || old.Expired {
		t.Fatalf("老快照的 expires_at/expired 应为零值，得到 %v/%v", old.ExpiresAt, old.Expired)
	}
}

// TestAttachGeneratedFileWritesExpiry 回挂把生成文件的预计过期时刻写进附件
// 快照（走真实 JSONB 序列化回路，AttachmentList.Value → Scan）。
func TestAttachGeneratedFileWritesExpiry(t *testing.T) {
	expiry := time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)
	mime := "image/png"
	size := int64(3)
	src := AttachmentList{{
		FileID: "01990000-0000-7000-8000-00000000d003", FileName: "cover.png",
		MimeType: &mime, SizeBytes: &size,
	}}
	in := AttachGeneratedFileInput{
		File: GeneratedFileMeta{
			FileID: "01990000-0000-7000-8000-00000000d004", FileName: "gen.png",
			MimeType: "image/png", Size: 5, Purpose: "image", ExpiresAt: &expiry,
		},
	}
	// 与 AttachGeneratedFile 相同的快照构造路径（append + JSONB 往返）
	appended := append(AttachmentList(src), Attachment{
		FileID:    in.File.FileID,
		FileName:  in.File.FileName,
		MimeType:  &in.File.MimeType,
		SizeBytes: &in.File.Size,
		ExpiresAt: in.File.ExpiresAt,
	})
	raw, err := appended.Value()
	if err != nil {
		t.Fatalf("JSONB 序列化失败: %v", err)
	}
	var back AttachmentList
	if err := back.Scan(raw); err != nil {
		t.Fatalf("JSONB 反序列化失败: %v", err)
	}
	if len(back) != 2 {
		t.Fatalf("应有两个附件，得到 %d", len(back))
	}
	last := back[1]
	if last.ExpiresAt == nil || !last.ExpiresAt.Equal(expiry) {
		t.Fatalf("回挂快照的 expires_at 应为 %v，得到 %v", expiry, last.ExpiresAt)
	}
	if last.Expired {
		t.Fatal("回挂快照的 expired 应为 false")
	}
	// 既有附件（生成这两个键之前的）不被回挂改动
	if back[0].ExpiresAt != nil || back[0].Expired {
		t.Fatal("既有附件不应被改动")
	}
}

// TestNormalizeAttachments 消息输出投影的过期推导：过线即 true（与文件接口
// 的 410 时间口径一致）、未过期 false、旧快照（expires_at 为 nil）保持 false
// ——旧快照的补齐在 ListMessages 的 fillAttachmentExpiry，推导只看现有值；
// 推导在副本上改写，不污染入参。
func TestNormalizeAttachments(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(24 * time.Hour)
	mime := "image/png"
	docMime := "application/pdf"
	list := AttachmentList{
		{FileID: "a1", FileName: "过线.png", MimeType: &mime, ExpiresAt: &past},
		{FileID: "a2", FileName: "没过线.png", MimeType: &mime, ExpiresAt: &future},
		{FileID: "a3", FileName: "旧快照.png", MimeType: &mime},
		{FileID: "a4", FileName: "文档.pdf", MimeType: &docMime},
	}
	got := normalizeAttachments(list)
	if !got[0].Expired {
		t.Fatal("过线附件的 expired 应推导为 true")
	}
	if got[1].Expired || got[2].Expired || got[3].Expired {
		t.Fatalf("未过线 / 旧快照 / 文档附件的 expired 应为 false，得到 %v/%v/%v",
			got[1].Expired, got[2].Expired, got[3].Expired)
	}
	// 不污染入参（存储快照不随输出投影被改写）
	if list[0].Expired {
		t.Fatal("入参快照不应被改写")
	}
}

// TestFillAttachmentExpiry 批量补齐旧附件的 expires_at：图片与文档附件都按
// 网关返回填充（文档附件已进入 7 天保留期体系；知识库文档在网关侧返回
// null）；网关失败保持原样（消息列表绝不因补齐失败而失败）。
func TestFillAttachmentExpiry(t *testing.T) {
	expired := time.Now().Add(-2 * time.Hour)
	fl := &fakeFiles{files: map[string]FileMeta{
		"01990000-0000-7000-8000-0000000000f1": {ID: "01990000-0000-7000-8000-0000000000f1", Purpose: "image"},
		"01990000-0000-7000-8000-0000000000f2": {ID: "01990000-0000-7000-8000-0000000000f2", Purpose: "document"},
	}}
	fl.expiryHook = func(fileID string) (FileExpiry, bool) {
		if fileID == "01990000-0000-7000-8000-0000000000f1" {
			return FileExpiry{ExpiresAt: &expired}, true
		}
		return FileExpiry{}, false
	}
	svc := &Service{files: fl, log: zerolog.Nop()}

	img := "image/png"
	doc := "application/pdf"
	rows := []Message{{Attachments: AttachmentList{
		{FileID: "01990000-0000-7000-8000-0000000000f1", FileName: "旧图.png", MimeType: &img},
		{FileID: "01990000-0000-7000-8000-0000000000f2", FileName: "旧文档.pdf", MimeType: &doc},
	}}}
	svc.fillAttachmentExpiry(context.Background(), testUserID, rows)

	att := rows[0].Attachments
	if att[0].ExpiresAt == nil || !att[0].ExpiresAt.Equal(expired) {
		t.Fatalf("旧媒体附件应被补齐 expires_at=%v，得到 %v", expired, att[0].ExpiresAt)
	}
	if got := normalizeAttachments(att); !got[0].Expired {
		t.Fatal("补齐过线时刻后 expired 应推导为 true")
	}
	// 对话文档附件同样补齐（网关没给保留期信息的知识库文档保持 null）
	if att[1].ExpiresAt != nil {
		t.Fatalf("网关无保留期信息的附件应保持 null，得到 %v", att[1].ExpiresAt)
	}

	// 网关失败：保持原样
	svcFail := &Service{files: &failingFiles{}, log: zerolog.Nop()}
	rowsFail := []Message{{Attachments: AttachmentList{
		{FileID: "01990000-0000-7000-8000-0000000000f1", FileName: "旧图.png", MimeType: &img},
	}}}
	svcFail.fillAttachmentExpiry(context.Background(), testUserID, rowsFail)
	if rowsFail[0].Attachments[0].ExpiresAt != nil {
		t.Fatal("网关失败时应保持原样")
	}
}

// failingFiles 是 ExpiryOf 必失败的网关（模拟文件模块故障）。
type failingFiles struct {
	fakeFiles
}

func (f *failingFiles) ExpiryOf(context.Context, string, []string) (map[string]FileExpiry, error) {
	return nil, errors.New("文件模块故障")
}

// TestIntLegacyAttachmentExpiry 旧附件快照的保留期补齐（真库）：expires_at
// 字段上线前写入的消息快照没有该键，ListMessages 按文件模块批量补齐——
// 文件已过线的输出 expires_at 有值、expired 推导为 true；网关没有保留期
// 信息的附件（如知识库文档）保持 expires_at:null、expired:false。
// AGENTMATE_TEST_PG_DSN / AGENTMATE_TEST_REDIS_ADDR 未设置时跳过。
func TestIntLegacyAttachmentExpiry(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()

	imgMime := "image/png"
	docMime := "application/pdf"
	imgID := "01990000-0000-7000-8000-0000000000a01"
	docID := "01990000-0000-7000-8000-0000000000a02"
	// 文件模块已把这张图判为已过期（快照写入时没有 expires_at 键——上线前形状）
	past := time.Now().Add(-time.Hour)
	fl := &fakeFiles{files: map[string]FileMeta{
		imgID: {ID: imgID, FileName: "旧图.png", MimeType: imgMime, Purpose: "image"},
		docID: {ID: docID, FileName: "旧文档.pdf", MimeType: docMime, Purpose: "document"},
	}}
	fl.expiryHook = func(fileID string) (FileExpiry, bool) {
		if fileID == imgID {
			return FileExpiry{ExpiresAt: &past}, true
		}
		return FileExpiry{}, false
	}
	svc := NewService(NewRepo(fx.db), &fakeAgents{brief: AgentBriefDTO{ID: testAgentID, Name: "x"}},
		&fakeChannels{resolveOK: true}, fl,
		NewEventHub(fx.redis, zerolog.Nop()), nil, nil, nil, nil, zerolog.Nop(), nil)

	c, err := svc.Create(ctx, intUser, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	// 上线前形状的快照：只有 file_id / file_name / mime_type / size_bytes
	size := int64(3)
	m := Message{
		ConversationID: c.ID, UserID: intUser, Role: RoleUser, Content: "看这两份",
		Attachments: AttachmentList{
			{FileID: imgID, FileName: "旧图.png", MimeType: &imgMime, SizeBytes: &size},
			{FileID: docID, FileName: "旧文档.pdf", MimeType: &docMime, SizeBytes: &size},
		},
	}
	if err := svc.st.InsertMessage(ctx, &m); err != nil {
		t.Fatalf("插入旧快照消息失败: %v", err)
	}

	page, err := svc.ListMessages(ctx, intUser, c.ID, "", 10)
	if err != nil || len(page.List) != 1 {
		t.Fatalf("消息列表失败: %v", err)
	}
	atts := page.List[0].Attachments
	if len(atts) != 2 {
		t.Fatalf("应有 2 个附件，得到 %d", len(atts))
	}
	if atts[0].ExpiresAt == nil || !atts[0].ExpiresAt.Equal(past) {
		t.Fatalf("旧图片附件的 expires_at 应被补齐为 %v，得到 %v", past, atts[0].ExpiresAt)
	}
	if !atts[0].Expired {
		t.Fatal("已过线的旧图片附件应输出 expired: true")
	}
	if atts[1].ExpiresAt != nil || atts[1].Expired {
		t.Fatalf("文档附件应保持 expires_at:null、expired:false，得到 %v/%v",
			atts[1].ExpiresAt, atts[1].Expired)
	}
	// 存储快照不被补齐改写（下一次仍从文件模块现查）
	var stored Message
	if err := fx.db.Where("id = ?", m.ID).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Attachments[0].ExpiresAt != nil {
		t.Fatal("存储快照不应被读取路径改写")
	}
}
