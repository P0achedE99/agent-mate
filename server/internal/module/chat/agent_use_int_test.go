package chat

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// 集成测试：按智能体统计/强制清理会话与消息附件引用检查，走真实 PostgreSQL
// （jsonb 包含查询）与真实 Redis（同步事件广播）。
// 需要 AGENTMATE_TEST_PG_DSN 与 AGENTMATE_TEST_REDIS_ADDR，未设置则跳过。

func TestRealDeleteByAgentAndFileAttached(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo := NewRepo(fx.db)
	svc := fx.svc

	// 该智能体下当前用户的两个会话；一个带附件消息（fileID），一个带反馈
	fileID := testID(700)
	var convIDs []string
	for i, title := range []string{"按智能体删一", "按智能体删二"} {
		c := Conversation{UserID: intUser, AgentID: testAgentID, Title: title}
		if err := repo.CreateConversation(ctx, &c); err != nil {
			t.Fatal(err)
		}
		convIDs = append(convIDs, c.ID)
		m := Message{ConversationID: c.ID, UserID: intUser, Role: RoleAssistant,
			Content: "回答", Status: StatusCompleted}
		if i == 0 {
			// jsonb 附件快照：文件出现在附件里（引用检查要命中）
			m.Attachments = AttachmentList{{FileID: fileID, FileName: "a.png"}}
		}
		if err := repo.InsertMessage(ctx, &m); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := repo.UpsertFeedback(ctx, &MessageFeedback{
				MessageID: m.ID, UserID: intUser, Rating: RatingLike,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 对照组：其他智能体（同一用户）与其他用户（同一智能体）
	other := Conversation{UserID: intUser, AgentID: testID(88), Title: "对照一"}
	if err := repo.CreateConversation(ctx, &other); err != nil {
		t.Fatal(err)
	}
	others := Conversation{UserID: testOtherID, AgentID: testAgentID, Title: "对照二"}
	if err := repo.CreateConversation(ctx, &others); err != nil {
		t.Fatal(err)
	}

	// 附件引用检查：jsonb 包含按 user_id 命中，他人与未用文件不命中
	used, err := svc.FileAttached(ctx, intUser, fileID)
	if err != nil {
		t.Fatalf("附件引用查询失败: %v", err)
	}
	if !used {
		t.Fatal("文件应被该用户的消息附件引用")
	}
	if used, _ := svc.FileAttached(ctx, testOtherID, fileID); used {
		t.Fatal("其他用户不应命中附件引用")
	}
	if used, _ := svc.FileAttached(ctx, intUser, testID(701)); used {
		t.Fatal("不存在的文件不应命中附件引用")
	}

	// 按智能体统计：只算该用户该智能体的会话
	n, err := svc.CountConversationsByAgent(ctx, intUser, testAgentID)
	if err != nil {
		t.Fatalf("按智能体统计失败: %v", err)
	}
	if n != 2 {
		t.Fatalf("应统计到 2 个会话，得到 %d", n)
	}

	// 订阅同步通道（真实 Redis：Stream + Pub/Sub 转发）
	sub, err := svc.Events().Subscribe(ctx, intUser, "")
	if err != nil {
		t.Fatalf("订阅同步通道失败: %v", err)
	}
	defer sub.Close()

	deleted, generating, err := svc.DeleteByAgent(ctx, intUser, testAgentID)
	if err != nil {
		t.Fatalf("按智能体删除失败: %v", err)
	}
	if deleted != 2 || generating != 0 {
		t.Fatalf("应删除 2 个、跳过 0 个，得到 (%d, %d)", deleted, generating)
	}

	// 清理范围：会话、消息、反馈全部消失；对照组保留
	for _, id := range convIDs {
		var cn, mn, fn int64
		fx.db.Model(&Conversation{}).Where("id = ?", id).Count(&cn)
		fx.db.Model(&Message{}).Where("conversation_id = ?", id).Count(&mn)
		fx.db.Model(&MessageFeedback{}).Where(
			`message_id IN (SELECT id FROM messages WHERE conversation_id = ?)`, id).Count(&fn)
		if cn != 0 || mn != 0 || fn != 0 {
			t.Fatalf("会话 %s 应连同消息与反馈一起删除: conv=%d msg=%d fb=%d", id, cn, mn, fn)
		}
	}
	var cn int64
	fx.db.Model(&Conversation{}).Where("id IN ?", []string{other.ID, others.ID}).Count(&cn)
	if cn != 2 {
		t.Fatalf("对照组会话不应被删除，剩 %d", cn)
	}

	// 每个被删会话都广播了 conversation.updated（action=deleted）
	seen := map[string]string{}
	deadline := time.After(5 * time.Second)
	for len(seen) < 2 {
		select {
		case f := <-sub.C:
			if f.Type != "conversation.updated" {
				continue
			}
			// Data 的底层类型随 JSON 库版本不同，先归一再解析
			raw, merr := json.Marshal(f.Data)
			if merr != nil {
				t.Fatalf("事件归一失败: %v", merr)
			}
			var d struct {
				ConversationID string `json:"conversation_id"`
				Action         string `json:"action"`
			}
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatalf("事件解析失败: %v", err)
			}
			seen[d.ConversationID] = d.Action
		case <-deadline:
			t.Fatalf("应收到 2 条删除同步事件，只收到 %d 条", len(seen))
		}
	}
	for _, id := range convIDs {
		if seen[id] != "deleted" {
			t.Fatalf("会话 %s 的同步事件 action 应为 deleted，得到 %q", id, seen[id])
		}
	}
}
