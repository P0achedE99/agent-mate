// 主对话与主动消息的集成测试（T1 第一棒）：真实 PostgreSQL（全量迁移）+
// Redis。主对话的取或建（并发只建一个）、列表排序与保护、PostProactive 的
// 幂等 / 锁等待 / 同步事件、000044 的 up / down。环境变量与 setupInt 相同：
// AGENTMATE_TEST_PG_DSN + AGENTMATE_TEST_REDIS_ADDR。
package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// TestRealPGMainConversationLifecycle 主对话：并发取或建只建一个、列表排
// 第一、删除 / 归档 / 改名被拒（11522）、批量删除按跳过计、切换智能体放行。
func TestRealPGMainConversationLifecycle(t *testing.T) {
	fx := setupInt(t)
	fx.svc.SetMainAgents(fakeMainAgents{id: testAgentID})
	// 并发取或建：8 个并发请求只建一条主对话（部分唯一索引兜底）
	const rounds = 8
	ids := make([]string, rounds)
	var wg sync.WaitGroup
	for i := 0; i < rounds; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, fx.srv.URL+"/api/v1/conversations/main", nil)
			req.Header.Set("Authorization", "Bearer int-token")
			resp, err := fx.srv.Client().Do(req)
			if err != nil {
				t.Errorf("请求失败: %v", err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("取主对话应恒 200，得到 %d", resp.StatusCode)
				return
			}
			var env struct {
				Data ConversationDTO `json:"data"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
				t.Errorf("响应解析失败: %v", err)
				return
			}
			if !env.Data.IsMain || env.Data.Title != MainConversationTitle {
				t.Errorf("主对话字段不对: is_main=%v title=%q", env.Data.IsMain, env.Data.Title)
			}
			ids[i] = env.Data.ID
		}(i)
	}
	wg.Wait()
	main := ids[0]
	for _, id := range ids {
		if id != main {
			t.Fatalf("并发请求应拿到同一条主对话: %v", ids)
		}
	}
	var n int64
	fx.db.Raw(`SELECT COUNT(*) FROM conversations WHERE user_id = ? AND is_main`, intUser).Scan(&n)
	if n != 1 {
		t.Fatalf("主对话应只有一条，实际 %d 条", n)
	}

	// 列表：主对话恒排第一（建一个置顶的普通会话验证排序）
	other := fx.intCreateConv(t)
	fx.db.Exec(`UPDATE conversations SET pinned = TRUE WHERE id = ?`, other)
	req, _ := http.NewRequest(http.MethodGet, fx.srv.URL+"/api/v1/conversations", nil)
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var listEnv struct {
		Data struct {
			List []ConversationDTO `json:"list"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listEnv)
	resp.Body.Close()
	if len(listEnv.Data.List) < 2 || listEnv.Data.List[0].ID != main {
		t.Fatalf("主对话应排第一: %+v", listEnv.Data.List)
	}

	// 保护：改标题 / 归档 / 删除 422+11522，切换智能体 200
	if code, biz := fx.intPostJSON(t, http.MethodPatch, "/api/v1/conversations/"+main,
		`{"title":"换名字"}`, nil); code != 422 || biz != 11522 {
		t.Fatalf("改主对话标题应 422/11522，得到 %d/%d", code, biz)
	}
	if code, biz := fx.intPostJSON(t, http.MethodPatch, "/api/v1/conversations/"+main,
		`{"archived":true}`, nil); code != 422 || biz != 11522 {
		t.Fatalf("归档主对话应 422/11522，得到 %d/%d", code, biz)
	}
	if code, biz := fx.intPostJSON(t, http.MethodDelete, "/api/v1/conversations/"+main, "", nil); code != 422 || biz != 11522 {
		t.Fatalf("删除主对话应 422/11522，得到 %d/%d", code, biz)
	}
	// 批量删除：主对话按 skipped 计，普通会话删掉
	body := fmt.Sprintf(`{"ids":[%q,%q]}`, main, other)
	if code, biz := fx.intPostJSON(t, http.MethodPost, "/api/v1/conversations/batch-delete", body, nil); code != 200 || biz != 0 {
		t.Fatalf("批量删除应 200，得到 %d/%d", code, biz)
	}
	fx.db.Raw(`SELECT COUNT(*) FROM conversations WHERE id = ?`, main).Scan(&n)
	if n != 1 {
		t.Fatal("主对话不应被批量删除")
	}
	fx.db.Raw(`SELECT COUNT(*) FROM conversations WHERE id = ?`, other).Scan(&n)
	if n != 0 {
		t.Fatal("普通会话应被批量删除")
	}
	// 切换智能体放行
	if code, biz := fx.intPostJSON(t, http.MethodPatch, "/api/v1/conversations/"+main,
		fmt.Sprintf(`{"agent_id":%q}`, testID(8101)), nil); code != 200 || biz != 0 {
		t.Fatalf("切换主对话智能体应 200，得到 %d/%d", code, biz)
	}
}

// TestRealPGPostProactive 主动消息：幂等键生效、锁等待后照常插入、事件
// 发布、别人的会话写不进。
func TestRealPGPostProactive(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	conv := fx.intCreateConv(t)

	// 幂等：同键两次投递只落一条
	in := ProactiveInput{Origin: OriginReminder, Content: "⏰ 提醒：开会", Card: map[string]any{"type": "reminder", "task_id": "t9"}, DedupeKey: "reminder:t9:100"}
	first, err := fx.svc.PostProactive(ctx, intUser, conv, in)
	if err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	second, err := fx.svc.PostProactive(ctx, intUser, conv, in)
	if err != nil {
		t.Fatalf("重复投递失败: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("幂等键应返回首条: %s vs %s", first.ID, second.ID)
	}

	// 消息列表可见 origin 与 card
	req, _ := http.NewRequest(http.MethodGet, fx.srv.URL+"/api/v1/conversations/"+conv+"/messages", nil)
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Data struct {
			List []MessageDTO `json:"list"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if len(page.Data.List) != 1 || page.Data.List[0].Origin != OriginReminder || page.Data.List[0].Card["type"] != "reminder" {
		t.Fatalf("消息列表字段不对: %+v", page.Data.List)
	}

	// 锁等待：会话生成锁被占（模拟正在生成），缩短等待上限后照常插入，
	// 且不动别人的锁
	old := proactiveLockWait
	proactiveLockWait = 300 * time.Millisecond
	defer func() { proactiveLockWait = old }()
	lockKey := fx.redis.Key(genLockKey(conv))
	if !fx.redis.Raw().SetNX(ctx, lockKey, "held-by-test", time.Minute).Val() {
		t.Fatal("预置会话锁失败")
	}
	defer fx.redis.Raw().Del(ctx, lockKey)
	third, err := fx.svc.PostProactive(ctx, intUser, conv, ProactiveInput{Origin: OriginSystem, Content: "系统提示"})
	if err != nil {
		t.Fatalf("锁被占时投递应照常插入: %v", err)
	}
	if v := fx.redis.Raw().Get(ctx, lockKey).Val(); v != "held-by-test" {
		t.Fatalf("别人的锁值不应被改写: %q", v)
	}
	var n int64
	fx.db.Raw(`SELECT COUNT(*) FROM messages WHERE conversation_id = ?`, conv).Scan(&n)
	if n != 2 {
		t.Fatalf("锁被占时应照常插入第二条，实际 %d 条", n)
	}
	_ = third

	// 同步事件：订阅后投递，收到 message.appended
	sub, err := fx.svc.Events().Subscribe(ctx, intUser, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if _, err := fx.svc.PostProactive(ctx, intUser, conv, ProactiveInput{Origin: OriginAutomation, Content: "自动化结果", DedupeKey: "auto:1"}); err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	select {
	case f := <-sub.C:
		if f.Type != "message.appended" {
			t.Fatalf("应收到 message.appended，得到 %s", f.Type)
		}
		raw, ok := f.Data.(json.RawMessage)
		if !ok {
			raw, _ = json.Marshal(f.Data)
		}
		var data messageAppendedData
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatalf("事件载荷解析失败: %v", err)
		}
		if data.ConversationID != conv || data.Message.Origin != OriginAutomation {
			t.Fatalf("事件载荷不对: %+v", data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 message.appended 事件")
	}

	// 归属：别人的会话 404
	if _, err := fx.svc.PostProactive(ctx, intUser, "00000000-0000-7000-8000-00000000dead", in); err == nil {
		t.Fatal("别人的会话应写不进")
	}
}

// TestRealPGMessageOriginDefaults 普通对话消息的 origin 兜底为 chat，空
// 幂等键写 NULL（检查约束与部分唯一索引不踩）。
func TestRealPGMessageOriginDefaults(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	conv := fx.intCreateConv(t)
	repo := NewRepo(fx.db)
	user := Message{ConversationID: conv, UserID: intUser, Role: RoleUser, Content: "普通消息"}
	asst := Message{ConversationID: conv, UserID: intUser, Role: RoleAssistant, Status: StatusGenerating}
	if err := repo.InsertMessagePair(ctx, &user, &asst); err != nil {
		t.Fatalf("写入消息失败: %v", err)
	}
	var origin string
	var dedupe any
	fx.db.Raw(`SELECT origin, dedupe_key FROM messages WHERE id = ?`, user.ID).Row().Scan(&origin, &dedupe)
	if origin != OriginChat {
		t.Fatalf("普通消息 origin = %s, 期望 chat", origin)
	}
	if dedupe != nil {
		t.Fatalf("普通消息 dedupe_key = %v, 期望 NULL", dedupe)
	}
}

// TestRealPGMainConversationMigrationUpDown 000044 的 up / down 互逆：
// 先断言 up 后的列与索引，回滚到 000043 后逐项消失，再 up 恢复可用。
func TestRealPGMainConversationMigrationUpDown(t *testing.T) {
	fx := setupInt(t)
	// up 后的形状
	if !fx.columnExists(t, "conversations", "is_main") {
		t.Fatal("up 后 conversations.is_main 应存在")
	}
	for _, col := range []string{"origin", "card", "dedupe_key"} {
		if !fx.columnExists(t, "messages", col) {
			t.Fatalf("up 后 messages.%s 应存在", col)
		}
	}
	if !fx.columnExists(t, "tasks", "source_conversation_id") {
		t.Fatal("up 后 tasks.source_conversation_id 应存在")
	}
	if !fx.columnExists(t, "automations", "conversation_id") || !fx.columnExists(t, "automations", "deliver_to_conversation") {
		t.Fatal("up 后 automations 的两个预留列应存在")
	}
	var idx int64
	fx.db.Raw(`SELECT COUNT(*) FROM pg_indexes WHERE indexname IN
		('idx_conversations_user_main', 'idx_messages_conversation_dedupe',
		 'idx_tasks_source_conversation', 'idx_automations_deliver_conversation')`).Scan(&idx)
	if idx != 4 {
		t.Fatalf("000044 的四个索引应存在，得到 %d", idx)
	}
	var chk int64
	fx.db.Raw(`SELECT COUNT(*) FROM pg_constraint WHERE conname = 'ck_messages_origin'`).Scan(&chk)
	if chk != 1 {
		t.Fatalf("ck_messages_origin 检查约束应存在，得到 %d", chk)
	}

	sqlDB, err := fx.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	src, err := iofs.New(os.DirFS("../../../migrations"), ".")
	if err != nil {
		t.Fatal(err)
	}
	driver, err := migratepg.WithInstance(sqlDB, &migratepg.Config{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "postgres", driver)
	if err != nil {
		t.Fatal(err)
	}
	// down 到 000043：000044 的列与索引应全部消失
	if err := m.Migrate(43); err != nil {
		t.Fatalf("回滚到 000043 失败: %v", err)
	}
	if fx.columnExists(t, "conversations", "is_main") {
		t.Fatal("down 后 conversations.is_main 应不存在")
	}
	for _, col := range []string{"origin", "card", "dedupe_key"} {
		if fx.columnExists(t, "messages", col) {
			t.Fatalf("down 后 messages.%s 应不存在", col)
		}
	}
	if fx.columnExists(t, "tasks", "source_conversation_id") {
		t.Fatal("down 后 tasks.source_conversation_id 应不存在")
	}
	if fx.columnExists(t, "automations", "conversation_id") || fx.columnExists(t, "automations", "deliver_to_conversation") {
		t.Fatal("down 后 automations 的两个预留列应不存在")
	}
	fx.db.Raw(`SELECT COUNT(*) FROM pg_indexes WHERE indexname IN
		('idx_conversations_user_main', 'idx_messages_conversation_dedupe',
		 'idx_tasks_source_conversation', 'idx_automations_deliver_conversation')`).Scan(&idx)
	if idx != 0 {
		t.Fatalf("down 后 000044 的索引应消失，还剩 %d 个", idx)
	}

	// 再 up：恢复可用（重跑后列与索引都在，conversations 可正常写入）
	if err := m.Up(); err != nil {
		t.Fatalf("重跑 up 失败: %v", err)
	}
	if !fx.columnExists(t, "conversations", "is_main") {
		t.Fatal("重跑 up 后 is_main 应恢复")
	}
}
