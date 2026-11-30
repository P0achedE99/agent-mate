package registry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	neturl "net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/automation"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// automation_int_test.go：automation 模块的装配接线（wireAutomation）在
// 真实 PostgreSQL 上的端到端用例。适配器全部走真实服务（chat 共享实例、
// notify、todo、事件中枢；Redis 缺席时事件中枢退化为进程内投递），只有
// 模型渠道不存在——这正是要验证的失败路径：消费者把运行记为失败并带
// 中文说明，notify 动作照常落一条「运行失败」通知。设置两个环境变量才
// 执行（一次性容器，不要占用开发库的 5433 与共享 broker）：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55432/agentmate_t8_auto?sslmode=disable'
//	AGENTMATE_TEST_AMQP_URL='amqp://agentmate:***@127.0.0.1:5674/agentmate'
//	  go test ./internal/module/registry -run TestIntAutomationConsumer
func automationIntContainer(t *testing.T) *app.Container {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过自动化接线集成测试")
	}
	// RabbitMQ 用独立的环境变量开关：只设 PG DSN 时不得连共享的 broker
	amqpURL := os.Getenv("AGENTMATE_TEST_AMQP_URL")
	if amqpURL == "" {
		t.Skip("未设置 AGENTMATE_TEST_AMQP_URL，跳过需要 RabbitMQ 的自动化接线测试")
	}
	u, perr := neturl.Parse(amqpURL)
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
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	codec, cerr := crypto.NewCodec(key)
	if cerr != nil {
		t.Fatalf("构造测试 Codec 失败: %v", cerr)
	}
	// 真实 RabbitMQ：入队路径用真队列；结束后清空 agentmate.automation.run
	// 的四件套，不给别的用例留消息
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
	t.Cleanup(func() {
		purgeAutomationQueues(t, mqConn)
		_ = mqConn.Close()
	})
	return &app.Container{Logger: zerolog.Nop(), DB: db, Codec: codec, Cfg: &config.Config{}, MQ: mqConn}
}

// purgeAutomationQueues 清空自动化队列（只动 agentmate.automation.*）。
func purgeAutomationQueues(t *testing.T, conn *mqx.Conn) {
	t.Helper()
	ch, err := conn.Channel()
	if err != nil {
		return
	}
	defer ch.Close()
	for _, q := range []string{automation.RunQueue, automation.RunQueue + ".retry", automation.RunQueue + ".dlq"} {
		_, _ = ch.QueuePurge(q, false)
	}
}

// intPutAutomation 直接入库一条带 notify 动作的定时自动化（绕过创建接口，
// 智能体用内置通用助手，不依赖渠道配置）。
func intPutAutomation(t *testing.T, db *gorm.DB, userID string) *automation.Automation {
	t.Helper()
	a := &automation.Automation{
		ID:      idgen.NewID(),
		UserID:  userID,
		Name:    "int-" + idgen.NewID(),
		Enabled: true,
		AgentID: agents.BuiltinGeneralID,
		Prompt:  "写一份简报",
		Trigger: automation.TriggerColumn{Type: automation.TriggerSchedule, Cron: "0 9 * * *"},
		Actions: automation.ActionList{{Type: automation.ActionNotify}},
	}
	if err := db.Create(a).Error; err != nil {
		t.Fatalf("写入自动化失败: %v", err)
	}
	return a
}

func TestIntAutomationConsumerEndToEnd(t *testing.T) {
	c := automationIntContainer(t)
	db := c.DB
	ctx := context.Background()
	userID := idgen.NewID()

	// 与装配同一套接线（wireAutomation）：真实 chat / notify / todo / 事件中枢
	// 与真实队列
	svc := automation.NewService(automation.NewRepo(db), c.Codec, c.MQ, c.Logger)
	wireAutomation(c, svc)

	a := intPutAutomation(t, db, userID)
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM automation_runs WHERE automation_id = ?`, a.ID).Error
		_ = db.Exec(`DELETE FROM automations WHERE id = ?`, a.ID).Error
		_ = db.Exec(`DELETE FROM notifications WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM messages WHERE user_id = ?`, userID).Error
		_ = db.Exec(`DELETE FROM conversations WHERE user_id = ?`, userID).Error
	})

	// 入站：手动触发建 queued 记录并入队（消费者不发布消息，MQ 用 nil）
	runDTO, err := svc.RunNow(ctx, userID, a.ID)
	if err != nil {
		t.Fatalf("手动运行入队失败: %v", err)
	}
	var queued automation.AutomationRun
	if err := db.Where("id = ?", runDTO.ID).First(&queued).Error; err != nil {
		t.Fatalf("运行记录应已落库: %v", err)
	}
	if queued.Status != automation.RunStatusQueued {
		t.Fatalf("初始状态应为 queued，得到 %s", queued.Status)
	}

	// 消费：认领 → 无头运行（内置智能体 OK，但该用户没有对话渠道 → 失败收口）
	msg, _ := json.Marshal(automation.RunMessage{
		RunID:        runDTO.ID,
		AutomationID: a.ID,
		UserID:       userID,
		TriggerType:  automation.RunTriggerManual,
	})
	if err := svc.HandleRunDelivery(ctx, msg); err != nil {
		t.Fatalf("消费失败: %v", err)
	}

	var done automation.AutomationRun
	if err := db.Where("id = ?", runDTO.ID).First(&done).Error; err != nil {
		t.Fatalf("运行记录应存在: %v", err)
	}
	if done.Status != automation.RunStatusFailed {
		t.Fatalf("没有对话渠道应把运行记为 failed，得到 %s（err=%v）", done.Status, done.ErrorMessage)
	}
	if done.ErrorMessage == nil || !strings.Contains(*done.ErrorMessage, "渠道") {
		t.Fatalf("失败原因应是给用户看的中文说明: %v", done.ErrorMessage)
	}
	if done.StartedAt == nil || done.FinishedAt == nil || done.DurationMs == nil {
		t.Fatal("认领与结束时间应有值")
	}
	// 动作结果有记录（notify 未收到结果也算走了通知服务）
	if len(done.ActionResults) == 0 {
		t.Fatal("动作结果应有记录")
	}

	// notify 动作经真实通知服务落了一条「运行失败」通知，data 带关联 ID
	var notifications []map[string]any
	if err := db.Table("notifications").Where("user_id = ?", userID).Find(&notifications).Error; err != nil {
		t.Fatalf("查询通知失败: %v", err)
	}
	if len(notifications) != 1 {
		t.Fatalf("应落一条运行失败通知，得到 %d", len(notifications))
	}
	if notifications[0]["type"] != "automation_finished" {
		t.Fatalf("通知类型应为 automation_finished: %+v", notifications[0]["type"])
	}
	title, _ := notifications[0]["title"].(string)
	if !strings.HasSuffix(title, "运行失败") {
		t.Fatalf("通知标题应是「运行失败」结尾: %q", title)
	}
	var data map[string]any
	if raw, ok := notifications[0]["data"].(string); ok {
		_ = json.Unmarshal([]byte(raw), &data)
	} else if raw, ok := notifications[0]["data"].([]byte); ok {
		_ = json.Unmarshal(raw, &data)
	}
	if data["automation_id"] != a.ID || data["run_id"] != runDTO.ID {
		t.Fatalf("通知 data 应带 automation_id 与 run_id: %+v", data)
	}

	// 幂等：同一消息重复投递不再改写记录
	before := done.Status
	if err := svc.HandleRunDelivery(ctx, msg); err != nil {
		t.Fatalf("重复投递不应报错: %v", err)
	}
	var again automation.AutomationRun
	if err := db.Where("id = ?", runDTO.ID).First(&again).Error; err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	// 通知要重查：notifications 还是重复投递前查的旧切片，用它断言恒真
	var notificationsAfter []map[string]any
	if err := db.Table("notifications").Where("user_id = ?", userID).Find(&notificationsAfter).Error; err != nil {
		t.Fatalf("重查通知失败: %v", err)
	}
	if again.Status != before || len(notificationsAfter) != 1 {
		t.Fatalf("重复投递不得重复执行: %s %d", again.Status, len(notificationsAfter))
	}
}
