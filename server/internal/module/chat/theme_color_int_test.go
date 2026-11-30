package chat

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 会话里智能体摘要主题色的集成测试：agents 表的 theme_color（真实列）经
// 智能体模块的 Brief → 接线换算 → 会话响应与同步事件全链路带出。摘要从
// agents 模块的 service 取（跨模块边界），不在本模块里 join agents 表。
// 事件中枢用进程内实现（nil redis），不依赖 Redis。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_test_theme?sslmode=disable' \
//	  go test ./internal/module/chat -run TestRealConversationBriefThemeColor
func TestRealConversationBriefThemeColor(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过会话摘要主题色集成测试")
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

	// 造一行自建智能体（主题色是设置头像时服务端提取后落库的值，这里直接
	// 以落库后的形状布置）
	agentID := idgen.NewID()
	if err := db.Exec(`INSERT INTO agents
		(id, user_id, name, theme_color, created_at, updated_at)
		VALUES (?, ?, ?, ?, now(), now())`,
		agentID, intUser, "主题色智能体", "#fdd450").Error; err != nil {
		t.Fatalf("插智能体失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agents WHERE id = ?`, agentID).Error
	})

	_, ag, ch, _, mq := defaultFakes()
	gw := &themeRealAgentsGateway{
		fakeAgents: ag,
		svc:        agents.NewService(agents.NewRepo(db), nil, nil, zerolog.Nop()),
	}
	svc := NewService(NewRepo(db), gw, ch, &fakeFiles{files: map[string]FileMeta{}},
		NewEventHub(nil, zerolog.Nop()), nil, mq, nil, nil, zerolog.Nop(), nil)
	ctx := context.Background()

	// 创建会话：响应里的摘要带主题色
	conv, err := svc.Create(ctx, intUser, CreateRequest{AgentID: agentID})
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	t.Cleanup(func() {
		_ = svc.Delete(context.Background(), intUser, conv.ID)
	})
	if conv.Agent.ID != agentID || conv.Agent.ThemeColor == nil || *conv.Agent.ThemeColor != "#fdd450" {
		t.Fatalf("创建响应的 agent.theme_color 应为 #fdd450，得到 %v", conv.Agent.ThemeColor)
	}

	// 会话详情
	got, err := svc.Get(ctx, intUser, conv.ID)
	if err != nil {
		t.Fatalf("查会话详情失败: %v", err)
	}
	if got.Agent.ThemeColor == nil || *got.Agent.ThemeColor != "#fdd450" {
		t.Fatalf("详情的 agent.theme_color 应为 #fdd450，得到 %v", got.Agent.ThemeColor)
	}

	// 会话列表
	list, _, err := svc.List(ctx, intUser, ListQuery{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查会话列表失败: %v", err)
	}
	seen := false
	for _, item := range list {
		if item.ID == conv.ID {
			seen = true
			if item.Agent.ThemeColor == nil || *item.Agent.ThemeColor != "#fdd450" {
				t.Fatalf("列表项的 agent.theme_color 应为 #fdd450，得到 %v", item.Agent.ThemeColor)
			}
		}
	}
	if !seen {
		t.Fatalf("列表里应包含会话 %s", conv.ID)
	}

	// 同步事件（进程内中枢）：conversation.updated 携带的会话带主题色
	sub, err := svc.Events().Subscribe(ctx, intUser, "")
	if err != nil {
		t.Fatalf("订阅同步通道失败: %v", err)
	}
	defer sub.Close()
	pinned := true
	if _, err := svc.Update(ctx, intUser, conv.ID, UpdateRequest{Pinned: &pinned}); err != nil {
		t.Fatalf("改会话失败: %v", err)
	}
waitEvent:
	for {
		select {
		case f := <-sub.C:
			if f.Type != "conversation.updated" {
				continue
			}
			rawData, merr := json.Marshal(f.Data)
			if merr != nil {
				t.Fatalf("conversation.updated 归一失败: %v", merr)
			}
			var d conversationUpdatedData
			if err := json.Unmarshal(rawData, &d); err != nil {
				t.Fatalf("conversation.updated 解析失败: %v", err)
			}
			if d.Conversation == nil {
				t.Fatal("updated 事件应携带变更后的会话")
			}
			if d.Conversation.Agent.ThemeColor == nil || *d.Conversation.Agent.ThemeColor != "#fdd450" {
				t.Fatalf("同步事件里的 agent.theme_color 应为 #fdd450，得到 %v", d.Conversation.Agent.ThemeColor)
			}
			break waitEvent
		default:
			t.Fatal("应收到 conversation.updated 同步事件")
		}
	}
	// 清头像后服务端把主题色置空（模拟落库后的形状）：摘要里为 null
	if err := db.Exec(`UPDATE agents SET theme_color = NULL WHERE id = ?`, agentID).Error; err != nil {
		t.Fatalf("置空主题色失败: %v", err)
	}
	got2, err := svc.Get(ctx, intUser, conv.ID)
	if err != nil {
		t.Fatalf("置空后查详情失败: %v", err)
	}
	if got2.Agent.ThemeColor != nil {
		t.Fatalf("置空后详情的 agent.theme_color 应为 null，得到 %v", *got2.Agent.ThemeColor)
	}
	raw, err := json.Marshal(got2.Agent)
	if err != nil {
		t.Fatalf("摘要序列化失败: %v", err)
	}
	if !strings.Contains(string(raw), `"theme_color":null`) {
		t.Fatalf("置空后摘要 JSON 的 theme_color 应为 null，得到 %s", raw)
	}
}

// themeRealAgentsGateway 用真实智能体模块的服务充当 Brief 网关：接线层
// （internal/module/registry）在生产里按同样的字段换算；Get 与记忆排除
// 沿用假实现（本测试只关心摘要里的主题色来自 agents 表）。
type themeRealAgentsGateway struct {
	*fakeAgents
	svc *agents.Service
}

func (g *themeRealAgentsGateway) Brief(ctx context.Context, agentID string) (AgentBriefDTO, error) {
	b, err := g.svc.Brief(ctx, agentID)
	if err != nil {
		return AgentBriefDTO{}, err
	}
	return AgentBriefDTO{
		ID:           b.ID,
		Name:         b.Name,
		AvatarFileID: b.AvatarFileID,
		AvatarURL:    b.AvatarURL,
		ThemeColor:   b.ThemeColor,
		Variables:    b.Variables,
	}, nil
}
