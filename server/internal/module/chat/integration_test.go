package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（表见迁移 000007，跑全量迁移到最新）与 Redis。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 与 AGENTMATE_TEST_REDIS_ADDR 才会执行，
// 数据库用专用测试库 agentmate_test_chat，Redis 用 3 号库，key 前缀 chattest:。
// 例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_chat?sslmode=disable' \
//	AGENTMATE_TEST_REDIS_ADDR='127.0.0.1:6380' \
//	  go test ./internal/module/chat -run Real
//
// 不连任何真实模型服务，模型用脚本化假实现。

// intPrefix 是本模块集成测试的 Redis key 前缀（叠加在裸 key 之上）。
const intPrefix = "chattest:"

// intUser 是集成测试的固定用户 ID。
var intUser = "01961000-0000-7000-8000-00000000001c"

// intFixture 是集成测试的共享装置。
type intFixture struct {
	db    *gorm.DB
	redis *redisx.Client
	svc   *Service
	model *fakeModel
	srv   *httptest.Server
}

func setupInt(t *testing.T) *intFixture {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	redisAddr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if dsn == "" || redisAddr == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN/AGENTMATE_TEST_REDIS_ADDR，跳过会话集成测试")
	}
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

	redisPassword := os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD")
	redisDB := 3
	if raw := os.Getenv("AGENTMATE_TEST_REDIS_DB"); raw != "" {
		fmt.Sscanf(raw, "%d", &redisDB)
	}
	host, port, _ := strings.Cut(redisAddr, ":")
	rdb, err := redisx.New(config.RedisConfig{
		Host:      host,
		Port:      atoi(port),
		Password:  redisPassword,
		DB:        redisDB,
		KeyPrefix: intPrefix,
	})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	fx := &intFixture{db: db, redis: rdb}
	fx.reset(t)
	t.Cleanup(fx.cleanup)
	return fx
}

// reset 组装服务与路由（每个测试各自的假模型脚本）。
func (fx *intFixture) reset(t *testing.T) {
	t.Helper()
	fx.model = &fakeModel{usage: llmTypesUsage(5, 5)}
	fx.model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("集成回答")}}
	_, ag, ch, fl, mq := defaultFakes()
	hub := NewEventHub(fx.redis, zerolog.Nop())
	fx.svc = NewService(NewRepo(fx.db), ag, ch, fl, hub, fx.redis, mq, nil, nil, zerolog.Nop(), nil)
	fx.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return fx.model, nil }

	gin.SetMode(gin.TestMode)
	fx.srv = httptest.NewServer(NewHandler(fx.svc, intVerifier{}, zerolog.Nop()).mount())
	t.Cleanup(fx.srv.Close)
}

// mount 挂载路由。
func (h *Handler) mount() *gin.Engine {
	engine := gin.New()
	if err := h.Mount(engine.Group("/api/v1")); err != nil {
		panic(err)
	}
	return engine
}

// cleanup 清掉测试数据与 Redis key（幂等）。
func (fx *intFixture) cleanup() {
	ctx := context.Background()
	_ = fx.db.Exec(`DELETE FROM message_feedback WHERE user_id = ?`, intUser).Error
	_ = fx.db.Exec(`DELETE FROM messages WHERE user_id = ?`, intUser).Error
	_ = fx.db.Exec(`DELETE FROM conversations WHERE user_id = ?`, intUser).Error
	pattern := fx.redis.Key(intPrefix + "*")
	var cursor uint64
	for {
		keys, next, err := fx.redis.Raw().Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return
		}
		if len(keys) > 0 {
			_ = fx.redis.Raw().Del(ctx, keys...).Err()
		}
		cursor = next
		if cursor == 0 {
			return
		}
	}
}

// intVerifier 集成测试的登录校验器：永远通过，身份固定。
type intVerifier struct{}

func (intVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: intUser, DeviceID: "01961000-0000-7000-8000-00000000d001"}, nil
}

// intPostJSON 发普通 JSON 请求，返回 (HTTP 状态码, 业务码)。
func (fx *intFixture) intPostJSON(t *testing.T, method, path, body string, header map[string]string) (int, int) {
	t.Helper()
	req, err := http.NewRequest(method, fx.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer int-token")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var env struct {
		Code int `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return resp.StatusCode, env.Code
}

// intCreateConv 建会话。
func (fx *intFixture) intCreateConv(t *testing.T) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, fx.srv.URL+"/api/v1/conversations",
		strings.NewReader(fmt.Sprintf(`{"agent_id":%q,"title":"集成会话"}`, testAgentID)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("建会话应 201，得到 %d", resp.StatusCode)
	}
	var env struct {
		Data ConversationDTO `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return env.Data.ID
}

// intStream 发一个流式 POST 并返回响应与 SSE 读取器（header 由调用方补充）。
func (fx *intFixture) intStream(t *testing.T, path, body string, header map[string]string) (*http.Response, *sseStream) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fx.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer int-token")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("流式请求失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("流式请求应 200，得到 %d", resp.StatusCode)
	}
	return resp, &sseStream{resp: resp, rd: bufio.NewReader(resp.Body)}
}

// ---- 真实 PG：会话增删改查、消息游标分页、反馈 ----

func TestRealPGConversationCRUD(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo := NewRepo(fx.db)
	svc := NewService(repo, &fakeAgents{brief: AgentBriefDTO{ID: testAgentID, Name: "x"}},
		&fakeChannels{resolveOK: true}, &fakeFiles{files: map[string]FileMeta{}},
		NewEventHub(nil, zerolog.Nop()), nil, nil, nil, nil, zerolog.Nop(), nil)

	c, err := svc.Create(ctx, intUser, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	// 部分更新
	pinned := true
	if _, err := svc.Update(ctx, intUser, c.ID, UpdateRequest{Pinned: &pinned}); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	row, _ := repo.GetConversation(ctx, intUser, c.ID)
	if row == nil || !row.Pinned {
		t.Fatal("置顶应落库")
	}
	// 消息与游标分页
	var ids []string
	for i := 0; i < 3; i++ {
		m := Message{ConversationID: c.ID, UserID: intUser, Role: RoleUser, Content: "msg"}
		if err := repo.InsertMessage(ctx, &m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	page, err := svc.ListMessages(ctx, intUser, c.ID, "", 2)
	if err != nil || !page.HasMore || len(page.List) != 2 {
		t.Fatalf("游标分页不对: err=%v has_more=%v", err, page.HasMore)
	}
	if page.List[0].ID != ids[2] {
		t.Fatalf("应最新在前: %+v", page.List)
	}
	// 反馈 upsert 与撤销（反馈只能挂在助手消息上）
	asst := Message{ConversationID: c.ID, UserID: intUser, Role: RoleAssistant, Content: "答"}
	if err := repo.InsertMessage(ctx, &asst); err != nil {
		t.Fatal(err)
	}
	if err := svc.RateMessage(ctx, intUser, asst.ID, RatingLike); err != nil {
		t.Fatalf("反馈失败: %v", err)
	}
	var fb MessageFeedback
	if err := fx.db.Where("message_id = ?", asst.ID).First(&fb).Error; err != nil || fb.Rating != RatingLike {
		t.Fatalf("反馈未落库: %v", err)
	}
	if err := svc.RateMessage(ctx, intUser, asst.ID, RatingDislike); err != nil {
		t.Fatal(err)
	}
	if err := fx.db.Where("message_id = ?", asst.ID).First(&fb).Error; err != nil || fb.Rating != RatingDislike {
		t.Fatalf("改踩未更新: %v", err)
	}
	if err := svc.RateMessage(ctx, intUser, asst.ID, RatingNone); err != nil {
		t.Fatal(err)
	}
	var n int64
	fx.db.Model(&MessageFeedback{}).Where("message_id = ?", asst.ID).Count(&n)
	if n != 0 {
		t.Fatal("撤销应删行")
	}
	// 删除连带
	if err := svc.Delete(ctx, intUser, c.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	var mn int64
	fx.db.Model(&Message{}).Where("conversation_id = ?", c.ID).Count(&mn)
	if mn != 0 {
		t.Fatal("删除会话应连带删除消息")
	}
}

// ---- 真实 Redis：并发发送 409（分布式锁 + 进程内登记） ----

func TestRealRedisConcurrentSend409(t *testing.T) {
	fx := setupInt(t)
	conv := fx.intCreateConv(t)

	// 让模型挂起，第一个请求占住生成
	fx.model.block = true
	fx.model.release = make(chan struct{})
	fx.model.script = [][]llmtypes.StreamEvent{{}}

	req, _ := http.NewRequest(http.MethodPost, fx.srv.URL+"/api/v1/conversations/"+conv+"/messages",
		strings.NewReader(`{"content":"第一条"}`))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// 锁已在 Redis：确认存在
	lockVal, err := fx.redis.Raw().Get(context.Background(), fx.redis.Key("chat:gen:"+conv)).Result()
	if err != nil || lockVal == "" {
		t.Fatalf("生成锁应写进 Redis: %v", err)
	}

	// 第二个请求 → 409
	code, biz := fx.intPostJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"第二条"}`, map[string]string{"Accept": "text/event-stream"})
	if code != http.StatusConflict || biz != errGenerating.Code {
		t.Fatalf("并发第二个应 409/%d，得到 %d/%d", errGenerating.Code, code, biz)
	}
	// 停止并放行
	_, _ = fx.intPostJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`, nil)
	fx.model.mu.Lock()
	close(fx.model.release)
	fx.model.mu.Unlock()
}

// ---- 真实 Redis：断线续传从 Redis Stream 补发 ----

func TestRealRedisResumeFromStream(t *testing.T) {
	fx := setupInt(t)
	conv := fx.intCreateConv(t)

	// 模型先发一段再挂起
	fx.model.block = true
	fx.model.release = make(chan struct{})
	fx.model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("第一段")}}

	req, _ := http.NewRequest(http.MethodPost, fx.srv.URL+"/api/v1/conversations/"+conv+"/messages",
		strings.NewReader(`{"content":"续传"}`))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(resp.Body)
	var lastID uint64
	sawDelta := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "id: ") {
			fmt.Sscanf(line[4:], "%d", &lastID)
		}
		if strings.HasPrefix(line, "event: message.delta") {
			sawDelta = true
		}
		if line == "" && sawDelta {
			break // 读到第一段增量即断开
		}
	}
	resp.Body.Close()
	if lastID == 0 {
		t.Fatal("首连应至少收到一帧带 ID 的事件")
	}

	// 等 Redis Stream 里有事件
	waitFor(t, 2*time.Second, func() bool {
		rows, _ := fx.db.Raw(`SELECT id FROM messages WHERE conversation_id = ? AND role = ?`, conv, RoleAssistant).Rows()
		defer rows.Close()
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			n, _ := fx.redis.Raw().XLen(context.Background(), fx.redis.Key("chat:stream:"+id)).Result()
			if n > 0 {
				return true
			}
		}
		return false
	})

	// 放行模型，后台把生成走完
	fx.model.mu.Lock()
	close(fx.model.release)
	fx.model.mu.Unlock()

	// 重连，补发剩余事件直到 done
	req2, _ := http.NewRequest(http.MethodPost, fx.srv.URL+"/api/v1/conversations/"+conv+"/messages", strings.NewReader(""))
	req2.Header.Set("Accept", "text/event-stream")
	req2.Header.Set("Authorization", "Bearer int-token")
	req2.Header.Set("Last-Event-ID", fmt.Sprintf("%d", lastID))
	resp2, err := fx.srv.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	rd2 := bufio.NewReader(resp2.Body)
	sawDone := false
	ids := map[uint64]bool{}
	for {
		line, err := rd2.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "id: ") {
			var id uint64
			fmt.Sscanf(line[4:], "%d", &id)
			if id <= lastID {
				t.Fatalf("补发了已收过的事件: %d", id)
			}
			if ids[id] {
				t.Fatalf("补发事件重复: %d", id)
			}
			ids[id] = true
		}
		if strings.HasPrefix(line, "event: message.done") {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatal("续传应以 message.done 结束")
	}
	// 模型只调用一次：不重新生成
	waitFor(t, time.Second, func() bool { return fx.model.calls.Load() == 1 })
}

// TestRealRedisResumeAfterFinish 回归：回答已生成完、游标已到或超过流末尾时，
// 重连必须立即关流（不能挂在轮询里等不会到来的事件，安卓端读超时由此触发）。
func TestRealRedisResumeAfterFinish(t *testing.T) {
	fx := setupInt(t)
	conv := fx.intCreateConv(t)
	fx.model.script = [][]llmtypes.StreamEvent{{
		llmtypes.MessageStart("fake-chat-model"),
		llmtypes.ContentDelta("第一段"),
		llmtypes.ContentDelta("第二段"),
		llmtypes.FinishEvent(llmtypes.FinishStop, nil),
	}}

	// 第一次连接把整个流读完（含 message.done）
	resp, s1 := fx.intStream(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"读完"}`, nil)
	frames := s1.readUntil(t, "message.done")
	resp.Body.Close()
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("首连应以 message.done 结束: %+v", frames)
	}
	doneID := frames[len(frames)-1].ID
	prevID := frames[len(frames)-2].ID

	// 重连 A：游标=末尾前一帧 → 恰好补发一次 message.done 后关流
	respA, sA := fx.intStream(t, "/api/v1/conversations/"+conv+"/messages", "",
		map[string]string{"Last-Event-ID": fmt.Sprintf("%d", prevID)})
	replayed, closedA := readAllWithDeadline(t, sA, 5*time.Second)
	respA.Body.Close()
	if !closedA {
		t.Fatalf("补发完终止事件后应关流，5 秒内未结束: %+v", replayed)
	}
	doneCount := 0
	for _, f := range replayed {
		if f.ID <= prevID {
			t.Fatalf("补发了已收到的事件: %+v", f)
		}
		if f.Name == "message.done" {
			doneCount++
		}
	}
	if doneCount != 1 {
		t.Fatalf("应恰好补发一次 message.done，得到 %d 次: %+v", doneCount, replayed)
	}

	// 重连 B：游标=最后一个事件（客户端已读完）→ 立即关流，不重发 done
	respB, sB := fx.intStream(t, "/api/v1/conversations/"+conv+"/messages", "",
		map[string]string{"Last-Event-ID": fmt.Sprintf("%d", doneID)})
	gotB, closedB := readAllWithDeadline(t, sB, 5*time.Second)
	respB.Body.Close()
	if !closedB {
		t.Fatalf("游标在末尾时应立即关流，5 秒内未结束（续传挂起回归）: %+v", gotB)
	}
	for _, f := range gotB {
		if f.Name == "message.done" {
			t.Fatalf("客户端已读过终止事件时不应重发: %+v", f)
		}
	}

	// 重连 C：游标远超流末尾 → 立即关流
	respC, sC := fx.intStream(t, "/api/v1/conversations/"+conv+"/messages", "",
		map[string]string{"Last-Event-ID": fmt.Sprintf("%d", doneID+1000)})
	gotC, closedC := readAllWithDeadline(t, sC, 5*time.Second)
	respC.Body.Close()
	if !closedC {
		t.Fatalf("游标超出流末尾时应立即关流，5 秒内未结束: %+v", gotC)
	}
}

// ---- 真实 Redis：同步通道 Pub/Sub + Stream 补发 ----

func TestRealRedisSyncChannel(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	hub := NewEventHub(fx.redis, zerolog.Nop())
	defer hub.Close()

	// 先订阅，再发布两条事件（实时通道逐条送达）
	sub, err := hub.Subscribe(ctx, intUser, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Publish(ctx, intUser, "conversation.updated", conversationUpdatedData{ConversationID: testID(901), Action: "created"}); err != nil {
		t.Fatal(err)
	}
	var second SyncFrame
	select {
	case f := <-sub.C:
		second = f
	case <-time.After(2 * time.Second):
		t.Fatal("未收到事件")
	}
	_ = hub.Publish(ctx, intUser, "message.created", messageCreatedData{})
	var third SyncFrame
	select {
	case third = <-sub.C:
	case <-time.After(2 * time.Second):
		t.Fatal("未收到第二条")
	}
	if third.ID != second.ID+1 {
		t.Fatalf("事件 ID 应自增: %d -> %d", second.ID, third.ID)
	}
	sub.Close()

	// 模拟断线重连：从 Redis Stream 补发
	sub2, err := hub.Subscribe(ctx, intUser, fmt.Sprintf("%d", second.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer sub2.Close()
	var replayed SyncFrame
	select {
	case replayed = <-sub2.C:
	case <-time.After(2 * time.Second):
		t.Fatal("未收到补发事件")
	}
	if replayed.ID != third.ID || replayed.Type != third.Type {
		t.Fatalf("补发事件不对: %+v vs %+v", replayed, third)
	}
	// Redis Stream 确实保留着事件
	n, _ := fx.redis.Raw().XLen(ctx, fx.redis.Key("chat:sync:"+intUser)).Result()
	if n < 2 {
		t.Fatalf("Redis Stream 应保留事件，得到 %d 条", n)
	}
}

// ---- 真实 PG：标题条件更新（并发安全） ----

func TestRealPGTitleCAS(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo := NewRepo(fx.db)
	c := Conversation{UserID: intUser, AgentID: testAgentID, Title: DefaultTitle}
	if err := repo.CreateConversation(ctx, &c); err != nil {
		t.Fatal(err)
	}
	changed, err := repo.CASConversationTitle(ctx, c.ID, DefaultTitle, "自动标题")
	if err != nil || !changed {
		t.Fatalf("首次改名应成功: %v %v", changed, err)
	}
	// 旧值已不匹配时应失败——并发安全的关键
	changed2, err := repo.CASConversationTitle(ctx, c.ID, DefaultTitle, "又改")
	if err != nil || changed2 {
		t.Fatalf("默认值已不在时应失败: %v %v", changed2, err)
	}
}

// atoi 便捷转换（端口）。
func atoi(s string) int {
	var n int
	fmt.Sscanf(s, "%d", &n)
	return n
}
