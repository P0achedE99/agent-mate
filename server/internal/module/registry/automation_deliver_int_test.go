package registry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/automation"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// automation_deliver_int_test.go：「自动化结果回到对话」（主对话第二棒）的
// 装配级端到端用例——真实 PostgreSQL + 真实 chat / notify / 事件中枢（经
// wireAutomation 接线），只有模型运行是假的（不连任何真实上游）。验证：
//
//	运行成功后结果以助手消息（origin=automation、卡片 automation_run、
//	幂等键 automation_run:<run_id>）落回来源会话，收件箱通知照常保留；
//	重复消费同一条运行消息不重复发消息；
//	来源会话删除后落到用户的主对话。
//
// 环境变量与 automation_int_test.go 相同（一次性容器，不要占用开发库的
// 5433 与共享 broker）：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_t8_auto?sslmode=disable'
//	AGENTMATE_TEST_AMQP_URL='amqp://agentmate:***@127.0.0.1:5674/agentmate'
//	  go test ./internal/module/registry -run TestIntAutomationDeliver
func TestIntAutomationDeliverToConversation(t *testing.T) {
	if os.Getenv("AGENTMATE_TEST_PG_DSN") == "" || os.Getenv("AGENTMATE_TEST_AMQP_URL") == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN/AGENTMATE_TEST_AMQP_URL，跳过自动化回对话集成测试")
	}
	c := deliverIntContainer(t)
	db := c.DB
	ctx := context.Background()
	userID := idgen.NewID()

	svc := automation.NewService(automation.NewRepo(db), c.Codec, c.MQ, c.Logger)
	wireAutomation(c, svc)
	// 运行器换成假实现：结果确定（成功 + 固定输出），与渠道配置无关
	svc.SetRunner(&deliverFakeRunner{})
	chatSvc := sharedChatService(c)

	src, err := chatSvc.Create(ctx, userID, chat.CreateRequest{AgentID: agents.BuiltinGeneralID, Title: "来源会话"})
	if err != nil {
		t.Fatalf("建来源会话失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM automation_runs WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM automations WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM notifications WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM messages WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM conversations WHERE user_id = ?`, userID).Error
	})

	// 从对话创建一次性自动化（结果固定回到来源会话）
	runAt := time.Now().UTC().Add(2 * time.Hour)
	dto, err := svc.CreateFromConversation(ctx, userID, automation.ChatCreateInput{
		Name:           "取快递-" + idgen.NewID(),
		Prompt:         "提醒用户去取快递",
		RunAt:          &runAt,
		AgentID:        agents.BuiltinGeneralID,
		ConversationID: src.ID,
	})
	if err != nil {
		t.Fatalf("对话创建自动化失败: %v", err)
	}
	if !dto.DeliverToConversation || dto.ConversationID == nil || *dto.ConversationID != src.ID {
		t.Fatalf("应固定回到来源会话: %+v", dto)
	}

	// 手动运行一次（绕过调度器，直接拿 run ID 消费）
	runDTO, err := svc.RunNow(ctx, userID, dto.ID)
	if err != nil {
		t.Fatalf("手动运行入队失败: %v", err)
	}
	msg, _ := json.Marshal(automation.RunMessage{
		RunID: runDTO.ID, AutomationID: dto.ID, UserID: userID,
		TriggerType: automation.RunTriggerManual,
	})
	if err := svc.HandleRunDelivery(ctx, msg); err != nil {
		t.Fatalf("消费失败: %v", err)
	}

	// 结果以助手消息落回来源会话：origin=automation、卡片 automation_run、幂等键
	nSource := countDeliverMessages(t, db, src.ID, "automation_run:"+runDTO.ID)
	if nSource != 1 {
		t.Fatalf("来源会话应恰好一条结果消息，得到 %d", nSource)
	}
	assertAutomationMessage(t, db, src.ID, runDTO.ID, "success")

	// 收件箱通知照常保留（两处都有）
	var notifications int64
	if err := db.Table("notifications").Where("user_id = ? AND type = 'automation_finished'", userID).
		Count(&notifications).Error; err != nil {
		t.Fatal(err)
	}
	if notifications != 1 {
		t.Fatalf("收件箱应有一条运行通知，得到 %d", notifications)
	}

	// 重复消费同一运行：不重复发消息（幂等键在会话内唯一）
	if err := svc.HandleRunDelivery(ctx, msg); err != nil {
		t.Fatalf("重复消费不应报错: %v", err)
	}
	nSource = countDeliverMessages(t, db, src.ID, "automation_run:"+runDTO.ID)
	if nSource != 1 {
		t.Fatalf("重复投递不得重复发: %d", nSource)
	}

	// 来源会话删除后：结果落到主对话
	if err := chatSvc.Delete(ctx, userID, src.ID); err != nil {
		t.Fatalf("删除来源会话失败: %v", err)
	}
	run2, err := svc.RunNow(ctx, userID, dto.ID)
	if err != nil {
		t.Fatalf("第二次手动运行失败: %v", err)
	}
	msg2, _ := json.Marshal(automation.RunMessage{
		RunID: run2.ID, AutomationID: dto.ID, UserID: userID,
		TriggerType: automation.RunTriggerManual,
	})
	if err := svc.HandleRunDelivery(ctx, msg2); err != nil {
		t.Fatalf("第二次消费失败: %v", err)
	}
	main, err := chatSvc.MainConversation(ctx, userID)
	if err != nil {
		t.Fatalf("取主对话失败: %v", err)
	}
	nMain := countDeliverMessages(t, db, main.ID, "automation_run:"+run2.ID)
	if nMain != 1 {
		t.Fatalf("来源会话删除后应落到主对话，得到 %d 条", nMain)
	}
}

// deliverIntContainer 与 automationIntContainer 同一套环境与接线，唯一差别
// 是 cleanup 不关闭数据库连接池与 RabbitMQ 连接：会话服务是进程级单例
// （sharedChatService 的 sync.Once），本用例是它在注册表集成测试里第一个
// 取用真实依赖的消费者——单例绑定的连接池与 MQ 生产者必须活到整个测试
// 二进制结束，否则 alphabetical 靠后、共用同一个单例的同类集成测试
// （TestIntAutomationConsumerEndToEnd 的无头运行经 chat 建归档会话）会拿
// 到已关闭的连接。测试结束进程即退出，不关闭无泄漏之虞。
func deliverIntContainer(t *testing.T) *app.Container {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过自动化接线集成测试")
	}
	amqpURL := os.Getenv("AGENTMATE_TEST_AMQP_URL")
	if amqpURL == "" {
		t.Skip("未设置 AGENTMATE_TEST_AMQP_URL，跳过需要 RabbitMQ 的自动化接线测试")
	}
	u, perr := url.Parse(amqpURL)
	if perr != nil || u.Host == "" {
		t.Fatalf("AGENTMATE_TEST_AMQP_URL 不是合法的 amqp 地址: %v", perr)
	}
	port := "5672"
	if p := u.Port(); p != "" {
		port = p
	}
	portNum, _ := strconv.Atoi(port)
	vhost := strings.TrimPrefix(u.Path, "/")
	pass, _ := u.User.Password()

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = sqlDB // 单例共用：不在 cleanup 关闭（见函数注释）
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	codec, cerr := crypto.NewCodec(key)
	if cerr != nil {
		t.Fatalf("构造测试 Codec 失败: %v", cerr)
	}
	mqConn, merr := mqx.New(config.RabbitMQConfig{
		Host: u.Hostname(), Port: portNum, User: u.User.Username(),
		Password: pass, VHost: vhost,
	}, zerolog.Nop())
	if merr != nil {
		t.Fatalf("连接测试 RabbitMQ 失败: %v", merr)
	}
	if err := mqConn.DeclareTopology(); err != nil {
		t.Fatalf("声明队列拓扑失败: %v", err)
	}
	t.Cleanup(func() { purgeAutomationQueues(t, mqConn) })
	return &app.Container{Logger: zerolog.Nop(), DB: db, Codec: codec, Cfg: &config.Config{}, MQ: mqConn}
}

// deliverFakeRunner 是 automation.Runner 的假实现：固定成功与输出。
type deliverFakeRunner struct{}

func (deliverFakeRunner) RunHeadless(context.Context, string, automation.RunInput) (automation.RunOutput, error) {
	return automation.RunOutput{
		ConversationID:     idgen.NewID(),
		AssistantMessageID: idgen.NewID(),
		Content:            "已提醒用户去取快递。",
		Status:             automation.RunOutcomeCompleted,
	}, nil
}

// countDeliverMessages 数某会话里带指定幂等键的消息条数。
func countDeliverMessages(t *testing.T, db *gorm.DB, conversationID, dedupeKey string) int64 {
	t.Helper()
	var n int64
	if err := db.Table("messages").
		Where("conversation_id = ? AND dedupe_key = ?", conversationID, dedupeKey).
		Count(&n).Error; err != nil {
		t.Fatalf("查询结果消息失败: %v", err)
	}
	return n
}

// assertAutomationMessage 断言来源会话里那条消息的形状（来源、卡片、角色）。
func assertAutomationMessage(t *testing.T, db *gorm.DB, conversationID, runID, status string) {
	t.Helper()
	var row struct {
		Role    string
		Origin  string
		Card    []byte
		Content string
	}
	if err := db.Table("messages").
		Where("conversation_id = ? AND dedupe_key = ?", conversationID, "automation_run:"+runID).
		Select("role, origin, card, content").
		Scan(&row).Error; err != nil {
		t.Fatalf("查询消息失败: %v", err)
	}
	if row.Role != "assistant" || row.Origin != "automation" {
		t.Fatalf("应是助手身份的自动化消息: role=%s origin=%s", row.Role, row.Origin)
	}
	if row.Content == "" {
		t.Fatal("正文应是运行输出")
	}
	var card struct {
		Type   string `json:"type"`
		RunID  string `json:"run_id"`
		Status string `json:"status"`
		AutoID string `json:"automation_id"`
		AutoNm string `json:"automation_name"`
	}
	if err := json.Unmarshal(row.Card, &card); err != nil {
		t.Fatalf("卡片应是合法 JSON: %v (%s)", err, string(row.Card))
	}
	if card.Type != "automation_run" || card.RunID != runID || card.Status != status {
		t.Fatalf("卡片字段不对: %+v", card)
	}
	if card.AutoID == "" || card.AutoNm == "" {
		t.Fatalf("卡片应带自动化标识: %+v", card)
	}
}
