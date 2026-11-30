package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
)

// 集成测试：强制删除智能体的完整清理范围与同步事件广播。
// 需要真实 PostgreSQL（AGENTMATE_TEST_PG_DSN_AGENTS，跑全量迁移），
// 会话数据用会话模块的真实仓储；事件中枢走进程内投递（不连 Redis）。

// chatAgentsStub 是 chat.AgentGateway 的测试桩：智能体画像只含 ID 与名称，
// 足够支撑建会话与摘要展示。
type chatAgentsStub struct{}

func (chatAgentsStub) Get(_ context.Context, _, agentID string) (*chat.AgentProfile, error) {
	return &chat.AgentProfile{ID: agentID, Name: "集成测试智能体"}, nil
}

func (chatAgentsStub) Brief(_ context.Context, agentID string) (chat.AgentBriefDTO, error) {
	return chat.AgentBriefDTO{ID: agentID, Name: "集成测试智能体"}, nil
}

// MemoryDisabledAgentIDs 测试桩恒返回空集：集成测试里的智能体都开着记忆。
func (chatAgentsStub) MemoryDisabledAgentIDs(context.Context) ([]string, error) {
	return nil, nil
}

// convUsageAdapter 是注册文件 conversationGateway 的测试内复制品：
// 把会话模块的 service 适配成本模块的 ConversationUsage 窄接口。
type convUsageAdapter struct{ inner *chat.Service }

func (a convUsageAdapter) CountConversations(ctx context.Context, userID, agentID string) (int64, error) {
	return a.inner.CountConversationsByAgent(ctx, userID, agentID)
}

func (a convUsageAdapter) DeleteConversations(ctx context.Context, userID, agentID string) (int64, int64, error) {
	return a.inner.DeleteByAgent(ctx, userID, agentID)
}

// cleanChatData 清掉测试用户在会话三张表里的数据（幂等准备）。
func cleanChatData(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustExec(t, db, `DELETE FROM message_feedback WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM messages WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
	mustExec(t, db, `DELETE FROM conversations WHERE user_id IN (?, ?)`, intUserIDA, intUserIDB)
}

// countOf 执行一条 COUNT 查询。
func countOf(t *testing.T, db *gorm.DB, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Raw(q, args...).Scan(&n).Error; err != nil {
		t.Fatalf("执行 %q 失败: %v", q, err)
	}
	return n
}

// errCodeOf 取错误响应包里的业务码。
func errCodeOf(env map[string]any) int {
	c, _ := env["code"].(float64)
	return int(c)
}

// TestRealForceDeleteAgentCleansConversations 主链路：
// 未带 force → 409 且 data.conversation_count 准确；force=true → 智能体连同
// 会话、消息、反馈全部删除，并对每个被删会话广播 conversation.updated
// （action=deleted）；他人与其他智能体的会话不受波及。
func TestRealForceDeleteAgentCleansConversations(t *testing.T) {
	e := newIntEnv(t)
	cleanChatData(t, e.db)
	r := e.mount(t, intUserIDA)
	ctx := context.Background()

	// 建渠道与自建智能体（HTTP 链路，与契约测试同口径）
	providerID := createChatProvider(t, e, intUserIDA, "强删渠道")
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/agents", agentPayload("强删目标", providerID))
	if code != http.StatusCreated {
		t.Fatalf("创建智能体应 201，得到 %d: %v", code, env)
	}
	agentID, _ := dataOf(t, env)["id"].(string)

	// 会话模块：真实仓储 + 进程内事件中枢（Redis 为 nil 只投递本进程）
	// MemoryRecall 传 nil：强制删除链路不触达记忆召回
	chatSvc := chat.NewService(chat.NewRepo(e.db), chatAgentsStub{}, nil, nil,
		chat.NewEventHub(nil, zerolog.Nop()), nil, nil, nil, nil, zerolog.Nop(), nil)
	e.svc.SetConversationUsage(convUsageAdapter{inner: chatSvc})

	// 该智能体下当前用户的两个会话，各带一条助手消息与一条点赞反馈
	convIDs := make([]string, 0, 2)
	for _, title := range []string{"强删会话一", "强删会话二"} {
		c, err := chatSvc.Create(ctx, intUserIDA, chat.CreateRequest{AgentID: agentID, Title: title})
		if err != nil {
			t.Fatalf("建会话失败: %v", err)
		}
		convIDs = append(convIDs, c.ID)
		if _, err := chatSvc.AppendMessages(ctx, intUserIDA, c.ID, []chat.AppendMessageInput{
			{Role: chat.RoleAssistant, Content: "回答"},
		}); err != nil {
			t.Fatalf("写入消息失败: %v", err)
		}
		if err := chat.NewRepo(e.db).UpsertFeedback(ctx, &chat.MessageFeedback{
			MessageID: firstMsgID(t, e.db, c.ID), UserID: intUserIDA, Rating: chat.RatingLike,
		}); err != nil {
			t.Fatalf("写入反馈失败: %v", err)
		}
	}
	// 对照组：其他智能体的会话（同一用户）与其他用户的会话（同一智能体）。
	// 对照智能体不带 model_config（默认空 provider_id），走 service 直建。
	otherAgent, err := e.svc.Create(ctx, intUserIDA, CreateRequest{Name: "对照智能体"})
	if err != nil {
		t.Fatalf("建对照智能体失败: %v", err)
	}
	keep1, err := chatSvc.Create(ctx, intUserIDA, chat.CreateRequest{AgentID: otherAgent.ID, Title: "对照一"})
	if err != nil {
		t.Fatalf("建对照会话失败: %v", err)
	}
	keep2, err := chatSvc.Create(ctx, intUserIDB, chat.CreateRequest{AgentID: agentID, Title: "对照二"})
	if err != nil {
		t.Fatalf("建他人会话失败: %v", err)
	}

	// 订阅当前用户同步通道（进程内投递）
	sub, err := chatSvc.Events().Subscribe(ctx, intUserIDA, "")
	if err != nil {
		t.Fatalf("订阅同步通道失败: %v", err)
	}
	defer sub.Close()

	// 未带 force：409 且 data.conversation_count == 2
	code, env = doJSON(t, r, http.MethodDelete, "/api/v1/agents/"+agentID, nil)
	if code != http.StatusConflict {
		t.Fatalf("未带 force 应 409，得到 %d: %v", code, env)
	}
	if errCodeOf(env) != 11408 {
		t.Fatalf("业务码应 11408: %v", env)
	}
	if msg, _ := env["message"].(string); !strings.Contains(msg, "2 个会话") {
		t.Fatalf("提示应含会话数: %q", msg)
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("409 的 data 应是对象: %v", env)
	}
	if n, _ := data["conversation_count"].(float64); n != 2 {
		t.Fatalf("conversation_count 应为 2，得到 %v", data["conversation_count"])
	}
	// 智能体未被删除
	if countOf(t, e.db, `SELECT COUNT(*) FROM agents WHERE id = ?`, agentID) != 1 {
		t.Fatal("未带 force 时智能体不应被删除")
	}

	// force=true：200，智能体与会话、消息、反馈全部删除
	code, env = doJSON(t, r, http.MethodDelete, "/api/v1/agents/"+agentID+"?force=true", nil)
	if code != http.StatusOK {
		t.Fatalf("force 删除应 200，得到 %d: %v", code, env)
	}
	if countOf(t, e.db, `SELECT COUNT(*) FROM agents WHERE id = ?`, agentID) != 0 {
		t.Fatal("智能体应已删除")
	}
	for _, id := range convIDs {
		if countOf(t, e.db, `SELECT COUNT(*) FROM conversations WHERE id = ?`, id) != 0 {
			t.Fatalf("会话 %s 应已删除", id)
		}
		if countOf(t, e.db, `SELECT COUNT(*) FROM messages WHERE conversation_id = ?`, id) != 0 {
			t.Fatalf("会话 %s 的消息应已删除", id)
		}
		if countOf(t, e.db,
			`SELECT COUNT(*) FROM message_feedback WHERE message_id IN (SELECT id FROM messages WHERE conversation_id = ?)`,
			id) != 0 {
			t.Fatalf("会话 %s 的反馈应已删除", id)
		}
	}
	// 对照组不受波及
	if countOf(t, e.db, `SELECT COUNT(*) FROM conversations WHERE id IN (?, ?)`, keep1.ID, keep2.ID) != 2 {
		t.Fatal("对照会话不应被删除")
	}
	if countOf(t, e.db, `SELECT COUNT(*) FROM agents WHERE id = ?`, otherAgent.ID) != 1 {
		t.Fatal("对照智能体不应被删除")
	}

	// 每个被删会话都广播了 conversation.updated（action=deleted）
	seen := map[string]string{}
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
		default:
			t.Fatalf("应收到 2 条删除同步事件，只收到 %d 条", len(seen))
		}
	}
	for _, id := range convIDs {
		if seen[id] != "deleted" {
			t.Fatalf("会话 %s 的同步事件 action 应为 deleted，得到 %q", id, seen[id])
		}
	}
}

// firstMsgID 取会话里第一条消息的 ID。
func firstMsgID(t *testing.T, db *gorm.DB, conversationID string) string {
	t.Helper()
	var id string
	if err := db.Raw(`SELECT id FROM messages WHERE conversation_id = ? ORDER BY id LIMIT 1`, conversationID).
		Scan(&id).Error; err != nil || id == "" {
		t.Fatalf("查询消息失败: %v", err)
	}
	return id
}
