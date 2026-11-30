package chat

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// attach_test.go：生成结果回挂（AttachGeneratedFile）的用例——附件落库、
// message.updated 事件、幂等与各类静默分支。走假仓储与进程内事件中枢
//（redis 为 nil，只走本地投递），不连数据库。

// attachFixture 组装服务并落一条会话与一条助手消息（模拟一次已完成的回答）。
func attachFixture(t *testing.T) (*Service, *fakeStore, string, string) {
	t.Helper()
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	convID, msgID := testID(301), testID(302)
	if err := st.CreateConversation(context.Background(), &Conversation{
		ID: convID, UserID: testUserID, AgentID: testAgentID,
		Title: "回挂测试", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertMessage(context.Background(), &Message{
		ID: msgID, ConversationID: convID, UserID: testUserID,
		Role: RoleAssistant, Content: "回答正文", Status: StatusCompleted,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	return svc, st, convID, msgID
}

// subscribeFrames 订阅该用户的同步事件，返回读帧的辅助函数。
func subscribeFrames(t *testing.T, svc *Service) func() []SyncFrame {
	t.Helper()
	sub, err := svc.Events().Subscribe(context.Background(), testUserID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	return func() []SyncFrame {
		var out []SyncFrame
		for {
			select {
			case f := <-sub.C:
				out = append(out, f)
			case <-time.After(150 * time.Millisecond):
				return out
			}
		}
	}
}

// TestAttachGeneratedFileAppendsAndPublishes 回挂成功：附件进消息快照，
// message.updated 带整条消息广播给在线设备。
func TestAttachGeneratedFileAppendsAndPublishes(t *testing.T) {
	svc, st, convID, msgID := attachFixture(t)
	read := subscribeFrames(t, svc)
	fileID := testID(305)

	err := svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: msgID,
		File: GeneratedFileMeta{FileID: fileID, FileName: "generated_x.mp4", MimeType: "video/mp4", Size: 3 << 20, Purpose: "video"},
	})
	if err != nil {
		t.Fatalf("回挂不应失败: %v", err)
	}
	m, err := st.GetMessage(context.Background(), testUserID, msgID)
	if err != nil || m == nil {
		t.Fatalf("消息应存在: %v", err)
	}
	if len(m.Attachments) != 1 {
		t.Fatalf("应追加 1 个附件: %+v", m.Attachments)
	}
	att := m.Attachments[0]
	if att.FileID != fileID || att.FileName != "generated_x.mp4" ||
		att.MimeType == nil || *att.MimeType != "video/mp4" || att.SizeBytes == nil || *att.SizeBytes != 3<<20 {
		t.Fatalf("附件快照不对: %+v", att)
	}

	frames := read()
	if len(frames) != 1 {
		t.Fatalf("应恰好广播一条事件: %d", len(frames))
	}
	if frames[0].Type != "message.updated" {
		t.Fatalf("事件类型应为 message.updated: %q", frames[0].Type)
	}
	raw, merr := json.Marshal(frames[0].Data)
	if merr != nil {
		t.Fatal(merr)
	}
	var d struct {
		ConversationID string `json:"conversation_id"`
		Message        struct {
			ID             string `json:"id"`
			Role           string `json:"role"`
			NumAttachments int    `json:"-"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("事件载荷应可解析: %v", err)
	}
	if d.ConversationID != convID || d.Message.ID != msgID || d.Message.Role != RoleAssistant {
		t.Fatalf("事件载荷不对: %s", raw)
	}
	var withAtt struct {
		Message struct {
			Attachments []struct {
				FileID string `json:"file_id"`
			} `json:"attachments"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &withAtt); err != nil {
		t.Fatal(err)
	}
	if len(withAtt.Message.Attachments) != 1 || withAtt.Message.Attachments[0].FileID != fileID {
		t.Fatalf("事件里的消息应带新附件: %s", raw)
	}
}

// TestAttachGeneratedFileIdempotent 同一文件不重复挂：第二次调用不改快照、
// 不再广播。
func TestAttachGeneratedFileIdempotent(t *testing.T) {
	svc, st, convID, msgID := attachFixture(t)
	read := subscribeFrames(t, svc)
	fileID := testID(305)
	in := AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: msgID,
		File: GeneratedFileMeta{FileID: fileID, FileName: "generated_a.png", MimeType: "image/png", Size: 4096, Purpose: "image"},
	}
	if err := svc.AttachGeneratedFile(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if err := svc.AttachGeneratedFile(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	m, _ := st.GetMessage(context.Background(), testUserID, msgID)
	if len(m.Attachments) != 1 {
		t.Fatalf("同一文件不应重复追加: %+v", m.Attachments)
	}
	frames := read()
	if len(frames) != 1 {
		t.Fatalf("重复回挂不应重复广播，得到 %d 条", len(frames))
	}
}

// TestAttachGeneratedFileSilentCases 静默分支：消息不存在、消息不属于该用户
// （别人的消息挂不上）、消息不在指定会话里、目标是用户消息、会话 ID 不合法——
// 全部返回 nil 且不改快照、不发事件。
func TestAttachGeneratedFileSilentCases(t *testing.T) {
	svc, st, convID, msgID := attachFixture(t)
	read := subscribeFrames(t, svc)

	// 消息不存在
	err := svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: testID(399),
		File: GeneratedFileMeta{FileID: testID(306)},
	})
	if err != nil {
		t.Fatalf("消息不存在应静默: %v", err)
	}
	// 别人的消息挂不上：换用户 ID 查不到消息
	err = svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testOtherID, ConversationID: convID, MessageID: msgID,
		File: GeneratedFileMeta{FileID: testID(306)},
	})
	if err != nil {
		t.Fatalf("别人的消息应静默拒绝: %v", err)
	}
	// 消息不在指定会话里
	err = svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: testID(309), MessageID: msgID,
		File: GeneratedFileMeta{FileID: testID(306)},
	})
	if err != nil {
		t.Fatalf("会话对不上应静默: %v", err)
	}
	// 目标是用户消息：不是助手消息，静默
	if err := st.InsertMessage(context.Background(), &Message{
		ID: testID(310), ConversationID: convID, UserID: testUserID,
		Role: RoleUser, Content: "帮我生成", Status: StatusCompleted,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	err = svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: testID(310),
		File: GeneratedFileMeta{FileID: testID(306)},
	})
	if err != nil {
		t.Fatalf("用户消息应静默拒绝: %v", err)
	}
	// 缺文件 ID：静默
	err = svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: msgID,
		File: GeneratedFileMeta{},
	})
	if err != nil {
		t.Fatalf("缺文件 ID 应静默: %v", err)
	}

	// 快照未被改动、事件未发
	m, _ := st.GetMessage(context.Background(), testUserID, msgID)
	if len(m.Attachments) != 0 {
		t.Fatalf("静默分支不应写附件: %+v", m.Attachments)
	}
	if frames := read(); len(frames) != 0 {
		t.Fatalf("静默分支不应发事件: %d", len(frames))
	}
}

// TestAttachGeneratedFileWithoutEventsHub 事件中枢缺席（发布能力不可用）时
// 回挂照常落库：推送是通知语义，不能反过来挡住持久化（离线设备靠补拉兜底）。
func TestAttachGeneratedFileWithoutEventsHub(t *testing.T) {
	svc, st, convID, msgID := attachFixture(t)
	svc.events = nil // 等价于「发布必失败」的降级形态

	err := svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: msgID,
		File: GeneratedFileMeta{FileID: testID(305), FileName: "generated_b.mp4", MimeType: "video/mp4", Size: 1 << 20, Purpose: "video"},
	})
	if err != nil {
		t.Fatalf("中枢缺席不应让回挂失败: %v", err)
	}
	m, _ := st.GetMessage(context.Background(), testUserID, msgID)
	if len(m.Attachments) != 1 || m.Attachments[0].FileID != testID(305) {
		t.Fatalf("附件应已落库: %+v", m.Attachments)
	}
}

// TestAttachGeneratedFileAppendsAlongsideExisting 已有附件（等待窗口内挂上的
// 生成图）时追加而不是覆盖：回挂是「追加到现有附件之后」。
func TestAttachGeneratedFileAppendsAlongsideExisting(t *testing.T) {
	svc, st, convID, msgID := attachFixture(t)
	existing := Attachment{FileID: testID(306), FileName: "generated_in_window.png"}
	if err := st.UpdateMessage(context.Background(), msgID, map[string]any{
		"attachments": AttachmentList{existing},
	}); err != nil {
		t.Fatal(err)
	}
	err := svc.AttachGeneratedFile(context.Background(), AttachGeneratedFileInput{
		UserID: testUserID, ConversationID: convID, MessageID: msgID,
		File: GeneratedFileMeta{FileID: testID(305), FileName: "generated_late.mp4", MimeType: "video/mp4", Size: 2048, Purpose: "video"},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := st.GetMessage(context.Background(), testUserID, msgID)
	if len(m.Attachments) != 2 || m.Attachments[0].FileID != testID(306) || m.Attachments[1].FileID != testID(305) {
		t.Fatalf("应在既有附件之后追加: %+v", m.Attachments)
	}
}

// 编译期防漂移：message.updated 的载荷形状必须与 message.appended 一致
// （conversation_id + message），这里用一次序列化钉住键名。
func TestMessageUpdatedDataShape(t *testing.T) {
	b, err := json.Marshal(messageUpdatedData{
		ConversationID: testID(301),
		Message:        MessageDTO{ID: testID(302), Role: RoleAssistant},
	})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["conversation_id"]; !ok {
		t.Fatal("载荷缺 conversation_id")
	}
	if _, ok := keys["message"]; !ok {
		t.Fatal("载荷缺 message")
	}
	if len(keys) != 2 {
		t.Fatalf("载荷不应有别的键: %v", keys)
	}
}
