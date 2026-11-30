package chat

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 生成结果回挂（异步回挂）的集成测试：AttachGeneratedFile 对真实 PostgreSQL
// 走「读消息 → 校验 → 合并 attachments jsonb → 写回 → 广播 message.updated」
// 全链路。事件中枢用进程内实现（nil redis），不依赖 Redis；模型与渠道用假实现，
// 不出网、不产生费用。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55463/postgres?sslmode=disable' \
//	  go test ./internal/module/chat -run TestRealAttachGeneratedFile
func TestRealAttachGeneratedFile(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过生成结果回挂集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	_, ag, ch, _, mq := defaultFakes()
	svc := NewService(NewRepo(db), ag, ch, &fakeFiles{files: map[string]FileMeta{}},
		NewEventHub(nil, zerolog.Nop()), nil, mq, nil, nil, zerolog.Nop(), nil)
	ctx := context.Background()

	conv, err := svc.Create(ctx, intUser, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	// 测试数据用完即删：同一测试库还有按智能体精确统计会话数的用例，
	// 不能留下多余的会话
	t.Cleanup(func() {
		_ = svc.Delete(context.Background(), intUser, conv.ID)
	})
	// 落一条已完成的助手消息（模拟一次已经收尾的回答）
	msgID := idgen.NewID()
	if err := svc.st.InsertMessage(ctx, &Message{
		ID: msgID, ConversationID: conv.ID, UserID: intUser,
		Role: RoleAssistant, Content: "视频生成中，请稍候", Status: StatusCompleted,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("落助手消息失败: %v", err)
	}

	sub, err := svc.Events().Subscribe(ctx, intUser, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)

	fileID := idgen.NewID()
	in := AttachGeneratedFileInput{
		UserID: intUser, ConversationID: conv.ID, MessageID: msgID,
		File: GeneratedFileMeta{FileID: fileID, FileName: "generated_unit.mp4",
			MimeType: "video/mp4", Size: 3 << 20, Purpose: "video"},
	}
	if err := svc.AttachGeneratedFile(ctx, in); err != nil {
		t.Fatalf("回挂不应失败: %v", err)
	}
	// 幂等：同一文件再挂一次不重复
	if err := svc.AttachGeneratedFile(ctx, in); err != nil {
		t.Fatalf("重复回挂应静默成功: %v", err)
	}

	m, err := svc.st.GetMessage(ctx, intUser, msgID)
	if err != nil || m == nil {
		t.Fatalf("消息应存在: %v", err)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].FileID != fileID ||
		m.Attachments[0].MimeType == nil || *m.Attachments[0].MimeType != "video/mp4" {
		t.Fatalf("attachments jsonb 应恰好含一个视频附件: %+v", m.Attachments)
	}

	// message.updated 恰好一条（重复回挂不重复广播）
	var frames []SyncFrame
	deadline := time.After(2 * time.Second)
collect:
	for {
		select {
		case f := <-sub.C:
			frames = append(frames, f)
		case <-deadline:
			break collect
		}
	}
	if len(frames) != 1 || frames[0].Type != "message.updated" {
		t.Fatalf("应恰好广播一条 message.updated，得到 %+v", frames)
	}
	raw, _ := json.Marshal(frames[0].Data)
	var d struct {
		ConversationID string `json:"conversation_id"`
		Message        struct {
			ID          string `json:"id"`
			Attachments []struct {
				FileID string `json:"file_id"`
			} `json:"attachments"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if d.ConversationID != conv.ID || d.Message.ID != msgID ||
		len(d.Message.Attachments) != 1 || d.Message.Attachments[0].FileID != fileID {
		t.Fatalf("事件载荷不对: %s", raw)
	}

	// 消息不存在时静默：任务先于消息落库完成 / 消息被删的场景
	if err := svc.AttachGeneratedFile(ctx, AttachGeneratedFileInput{
		UserID: intUser, ConversationID: conv.ID, MessageID: idgen.NewID(),
		File: GeneratedFileMeta{FileID: fileID},
	}); err != nil {
		t.Fatalf("消息不存在应静默返回 nil: %v", err)
	}
}
