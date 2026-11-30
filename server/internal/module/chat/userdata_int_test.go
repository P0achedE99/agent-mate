package chat

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 集成测试（数据自主权）：需要真实 PostgreSQL（跑全量迁移）。设置
// AGENTMATE_TEST_PG_DSN 才会执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_chat?sslmode=disable' \
//	  go test ./internal/module/chat -run IntUserData
//
// 不连任何模型服务；网关用零值假实现（这条路径不会走到）。
func intUserDataDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过会话数据自主权集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	return db
}

// stubGatewayPack 组装 Service 需要的最小网关（导出 / 清空路径不会用到）。
func newIntChatService(db *gorm.DB) *Service {
	return NewService(NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
}

// TestIntUserDataClearExportPurge 清空对话 / 导出 / 注销清理的真库回归：
// 主对话与归档（无头）会话一并删除、导出含消息与分支、清理幂等。
func TestIntUserDataClearExportPurge(t *testing.T) {
	db := intUserDataDB(t)
	ctx := context.Background()
	svc := newIntChatService(db)
	userID := idgen.NewID()
	repo := NewRepo(db)

	// 主对话 + 归档的无头会话 + 普通会话，各带消息；普通会话里一条带父
	// 消息的分支消息
	now := time.Now().UTC()
	mk := func(title string, main, archived bool) *Conversation {
		c := &Conversation{ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
			Title: title, IsMain: main, Archived: archived, CreatedAt: now, UpdatedAt: now}
		if err := repo.CreateConversation(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	main := mk("主对话", true, false)
	archived := mk("无头会话", false, true)
	normal := mk("普通会话", false, false)
	root := &Message{ID: idgen.NewID(), ConversationID: normal.ID, UserID: userID, IsRoot: true,
		Role: "user", Content: "根消息", Status: "completed",
		ToolCalls: ToolCallRecords{}, Citations: CitationList{}, Attachments: AttachmentList{}, CreatedAt: now}
	if err := repo.InsertMessage(ctx, root); err != nil {
		t.Fatal(err)
	}
	branch := &Message{ID: idgen.NewID(), ConversationID: normal.ID, UserID: userID, IsRoot: false,
		ParentMessageID: &root.ID, Role: "user", Content: "分支消息", Status: "completed",
		ToolCalls: ToolCallRecords{}, Citations: CitationList{}, Attachments: AttachmentList{}, CreatedAt: now}
	if err := repo.InsertMessage(ctx, branch); err != nil {
		t.Fatal(err)
	}

	// 导出：3 个会话、消息带分支关系
	exported, err := svc.ExportUserData(ctx, userID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	threads := exported.([]exportedConversationThread)
	if len(threads) != 3 {
		t.Fatalf("应导出 3 个会话，got %d", len(threads))
	}
	byID := map[string][]exportedMessage{}
	for _, th := range threads {
		byID[th.Conversation.ID] = th.Messages
	}
	if len(byID[normal.ID]) != 2 || byID[normal.ID][1].ParentMessageID == nil {
		t.Fatalf("导出应含分支关系: %+v", byID[normal.ID])
	}

	// 清空：主对话与归档会话一并删除
	deleted, err := svc.ClearAllConversations(ctx, userID)
	if err != nil {
		t.Fatalf("清空失败: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("应删除 3 个会话，got %d", deleted)
	}
	var convCount, msgCount int64
	_ = db.WithContext(ctx).Model(&Conversation{}).Where("user_id = ?", userID).Count(&convCount)
	_ = db.WithContext(ctx).Model(&Message{}).Where("user_id = ?", userID).Count(&msgCount)
	if convCount != 0 || msgCount != 0 {
		t.Fatalf("清空后不应残留会话/消息: %d %d", convCount, msgCount)
	}

	// 注销清理幂等：再跑两遍不报错、无残留
	for i := 0; i < 2; i++ {
		if err := svc.PurgeUserData(ctx, userID); err != nil {
			t.Fatalf("清理应幂等: %v", err)
		}
	}
	_ = main
	_ = archived
}

// TestIntStopMarkerWatched（P2-5）：跨实例停止标记被生成运行侧读到——
// 注册一个在途生成（fake act），写入标记后 watchStopMarker 的轮询会关闭
// 它的停止通道（与本进程 StopGeneration 同一通道）。需要真实 Redis。
func TestIntStopMarkerWatched(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	redisAddr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if dsn == "" || redisAddr == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN/AGENTMATE_TEST_REDIS_ADDR，跳过停止标记集成测试")
	}
	db := intUserDataDB(t)
	var portNum int
	_, _ = fmt.Sscanf(redisAddr[strings.LastIndexByte(redisAddr, ':')+1:], "%d", &portNum)
	host := redisAddr[:strings.LastIndexByte(redisAddr, ':')]
	rdb, err := redisx.New(config.RedisConfig{Host: host, Port: portNum})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	defer func() { _ = rdb.Close() }()

	svc := newIntChatService(db)
	svc.redis = rdb
	convID := idgen.NewID()
	userID := idgen.NewID()
	act := &activeGen{conversationID: convID, stop: make(chan struct{})}
	if !svc.actives.register(act) {
		t.Fatal("登记在途生成失败")
	}
	t.Cleanup(func() { svc.actives.stopByConversation(convID) })

	// 写标记（模拟另一个实例的注销 / 清空流程）：先落一个会话行让
	// StopUserGenerations 能枚举到它，再调用生产入口
	now := time.Now().UTC()
	if err := NewRepo(db).CreateConversation(context.Background(), &Conversation{
		ID: convID, UserID: userID, AgentID: idgen.NewID(), Title: "stop-marker",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	if err := svc.StopUserGenerations(context.Background(), userID); err != nil {
		t.Fatalf("写停止标记失败: %v", err)
	}
	if !svc.stopMarked(context.Background(), convID) {
		t.Fatal("停止标记应已写入")
	}

	// watcher（runGeneration 启动的同一函数）轮询到标记 → 关闭停止通道
	svc.watchStopMarker(context.Background(), act, convID)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-act.stop:
			return // 停止通道已关闭：跨实例停止信号送达
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatal("15 秒内 watchStopMarker 未关闭停止通道")
}
