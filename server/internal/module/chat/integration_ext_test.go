package chat

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 集成测试扩展（E1–E6、迁移 000008 与 F2 的真实库验证）。
// 环境变量与 integration_test.go 相同：AGENTMATE_TEST_PG_DSN 与
// AGENTMATE_TEST_REDIS_ADDR（可选 AGENTMATE_TEST_REDIS_PASSWORD/DB）。

// intNewSvc 按集成测试的库连接构造服务（无 Redis，同步通道走进程内；
// 渠道与模型用单元测试的假实现，不连真实模型服务）。
func intNewSvc(fx *intFixture) (*Repo, *Service) {
	repo := NewRepo(fx.db)
	_, ag, ch, fl, mq := defaultFakes()
	svc := NewService(repo, ag, ch, fl, NewEventHub(nil, zerolog.Nop()), nil, mq, nil, nil, zerolog.Nop(), nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) {
		return scriptNormal("集成回答"), nil
	}
	return repo, svc
}

// ---- 迁移 000008：up 与 down 都能在真实库执行，down 之后 up 可重跑 ----

func TestRealPGMigrationFoldersUpDown(t *testing.T) {
	fx := setupInt(t)

	// setupInt 已把迁移跑到最新（含 000009）：folders 表与列应存在
	if !fx.tableExists(t, "folders") {
		t.Fatal("迁移 up 之后 folders 表应存在")
	}
	if !fx.columnExists(t, "conversations", "folder_id") {
		t.Fatal("迁移 up 之后 conversations.folder_id 应存在")
	}
	if !fx.columnExists(t, "conversations", "variables") {
		t.Fatal("迁移 up 之后 conversations.variables 应存在")
	}
	var n int64
	fx.db.Raw(`SELECT COUNT(*) FROM pg_constraint WHERE conname = 'uq_folders_user_name'`).Scan(&n)
	if n != 1 {
		t.Fatalf("uq_folders_user_name 唯一约束应存在，得到 %d", n)
	}
	var idx int64
	fx.db.Raw(`SELECT COUNT(*) FROM pg_indexes WHERE indexname IN ('idx_folders_user', 'idx_conversations_user_folder')`).Scan(&idx)
	if idx != 2 {
		t.Fatalf("两个索引应存在，得到 %d", idx)
	}

	// migrations 包只暴露 Up（不在本次改动范围），这里直接构造迁移器回滚到
	// 固定版本 000007：000008（folders）与 000009（会话变量）的 down 都被执行到。
	// 不用 Steps(-1)，那会随「当前最新版本」漂移，新增迁移后回滚的就不是 000008 了。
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
	if err := m.Migrate(7); err != nil {
		t.Fatalf("回滚到 000007 失败: %v", err)
	}
	if fx.tableExists(t, "folders") {
		t.Fatal("回滚之后 folders 表应不存在")
	}
	if fx.columnExists(t, "conversations", "folder_id") {
		t.Fatal("回滚之后 conversations.folder_id 应不存在")
	}
	if fx.columnExists(t, "conversations", "variables") {
		t.Fatal("回滚之后 conversations.variables 应不存在")
	}

	// down 之后 up 可重跑，且重跑后表可用
	if err := m.Up(); err != nil {
		t.Fatalf("重跑迁移 up 失败: %v", err)
	}
	if !fx.tableExists(t, "folders") {
		t.Fatal("重跑 up 之后 folders 表应恢复")
	}
	if !fx.columnExists(t, "conversations", "variables") {
		t.Fatal("重跑 up 之后 conversations.variables 应恢复")
	}
	f := Folder{UserID: intUser, Name: "迁移验证"}
	if err := NewRepo(fx.db).CreateFolder(context.Background(), &f); err != nil {
		t.Fatalf("重跑 up 后写文件夹失败: %v", err)
	}
}

func (fx *intFixture) tableExists(t *testing.T, name string) bool {
	t.Helper()
	var n int64
	fx.db.Raw(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = ?`, name).Scan(&n)
	return n == 1
}

func (fx *intFixture) columnExists(t *testing.T, table, column string) bool {
	t.Helper()
	var n int64
	fx.db.Raw(`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = ? AND column_name = ?`, table, column).Scan(&n)
	return n == 1
}

// ---- E1：级联删除走真实 PG（递归 CTE + 最近消息时间刷新） ----

func TestRealPGDeleteMessageCascade(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo, svc := intNewSvc(fx)

	c := Conversation{UserID: intUser, AgentID: testAgentID, Title: "级联删除"}
	if err := repo.CreateConversation(ctx, &c); err != nil {
		t.Fatal(err)
	}
	u1 := Message{ConversationID: c.ID, UserID: intUser, Role: RoleUser, Content: "问"}
	a1 := Message{ConversationID: c.ID, UserID: intUser, Role: RoleAssistant, Content: "答", ParentMessageID: &u1.ID}
	a2 := Message{ConversationID: c.ID, UserID: intUser, Role: RoleAssistant, Content: "分支", ParentMessageID: &a1.ID}
	for _, m := range []*Message{&u1, &a1, &a2} {
		if err := repo.InsertMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.RateMessage(ctx, intUser, a1.ID, RatingDislike); err != nil {
		t.Fatal(err)
	}
	// 会话时间先刷到 a2 的创建时间（删除 a1 后应回退到 u1 的时间）
	if err := repo.TouchConversation(ctx, c.ID, a2.CreatedAt); err != nil {
		t.Fatal(err)
	}

	deleted, convID, err := repo.DeleteMessageCascade(ctx, intUser, a1.ID)
	if err != nil || !deleted || convID != c.ID {
		t.Fatalf("级联删除失败: deleted=%v conv=%s err=%v", deleted, convID, err)
	}
	var mn int64
	fx.db.Model(&Message{}).Where("id IN ?", []string{a1.ID, a2.ID}).Count(&mn)
	if mn != 0 {
		t.Fatal("消息与后代应一起删除")
	}
	if u1row, _ := repo.GetMessage(ctx, intUser, u1.ID); u1row == nil {
		t.Fatal("父消息不应被删除")
	}
	var fn int64
	fx.db.Model(&MessageFeedback{}).Where("message_id = ?", a1.ID).Count(&fn)
	if fn != 0 {
		t.Fatal("被删消息的反馈应连带删除")
	}
	row, _ := repo.GetConversation(ctx, intUser, c.ID)
	if row == nil || row.LastMessageAt == nil || row.LastMessageAt.Sub(u1.CreatedAt).Abs() > time.Millisecond {
		// PG TIMESTAMPTZ 只保留微秒，与内存里的纳秒级时间比较要留容差
		t.Fatalf("最近消息时间应回退到剩余最新消息: %+v", row.LastMessageAt)
	}

	// 全部删完：last_message_at 置 NULL
	if _, _, err := repo.DeleteMessageCascade(ctx, intUser, u1.ID); err != nil {
		t.Fatal(err)
	}
	row, _ = repo.GetConversation(ctx, intUser, c.ID)
	if row == nil || row.LastMessageAt != nil {
		t.Fatalf("没有消息时最近消息时间应为 NULL: %+v", row.LastMessageAt)
	}
}

// ---- E2：批量删除走真实 PG ----

func TestRealPGBatchDelete(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo, svc := intNewSvc(fx)

	mk := func(title string) Conversation {
		c := Conversation{UserID: intUser, AgentID: testAgentID, Title: title}
		if err := repo.CreateConversation(ctx, &c); err != nil {
			t.Fatal(err)
		}
		m := Message{ConversationID: c.ID, UserID: intUser, Role: RoleUser, Content: "x"}
		if err := repo.InsertMessage(ctx, &m); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c1 := mk("批量1")
	c2 := mk("批量2")

	out, err := svc.BatchDelete(ctx, intUser, BatchDeleteInput{IDs: []string{c1.ID, c2.ID, testID(9900)}})
	if err != nil {
		t.Fatalf("批量删除失败: %v", err)
	}
	if out.Deleted != 2 || out.Skipped != 1 {
		t.Fatalf("应 deleted=2 skipped=1，得到 %+v", out)
	}
	var cn int64
	fx.db.Model(&Conversation{}).Where("id IN ?", []string{c1.ID, c2.ID}).Count(&cn)
	if cn != 0 {
		t.Fatal("会话应已删除")
	}
	var mn int64
	fx.db.Model(&Message{}).Where("conversation_id IN ?", []string{c1.ID, c2.ID}).Count(&mn)
	if mn != 0 {
		t.Fatal("消息应连带删除")
	}
}

// ---- E3：文件夹走真实 PG（唯一约束、计数、列表过滤、删除广播） ----

func TestRealPGFolders(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo, svc := intNewSvc(fx)

	f1, err := svc.CreateFolder(ctx, intUser, "真实库文件夹")
	if err != nil {
		t.Fatalf("建文件夹失败: %v", err)
	}
	// 同名 → 409（服务层预查）
	if _, err := svc.CreateFolder(ctx, intUser, "真实库文件夹"); errs.From(err).Code != errFolderNameTaken.Code {
		t.Fatalf("同名应 409，得到 %v", err)
	}
	// 绕过服务层直接插：撞真实 (user_id, name) 唯一约束，应用层要能识别
	dup := Folder{UserID: intUser, Name: "真实库文件夹"}
	if err := repo.CreateFolder(ctx, &dup); err == nil {
		t.Fatal("直接插同名应触发唯一约束")
	} else if !isUniqueViolation(err) {
		t.Fatalf("应识别为唯一约束冲突: %v", err)
	}

	// 会话归入文件夹 + 计数
	c := Conversation{UserID: intUser, AgentID: testAgentID, Title: "夹内会话"}
	if err := repo.CreateConversation(ctx, &c); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, intUser, c.ID, UpdateRequest{FolderID: optStr(f1.ID)}); err != nil {
		t.Fatalf("归入文件夹失败: %v", err)
	}
	counts, err := repo.CountConversationsByFolder(ctx, intUser)
	if err != nil || counts[f1.ID] != 1 {
		t.Fatalf("计数不对: %+v %v", counts, err)
	}
	list, total, err := svc.List(ctx, intUser, ListQuery{FolderID: f1.ID, Page: 1, PageSize: 20})
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != c.ID || list[0].FolderID == nil || *list[0].FolderID != f1.ID {
		t.Fatalf("folder_id 过滤不对: total=%d %+v %v", total, list, err)
	}

	// 重命名 + 删除（会话移出、广播）
	if _, err := svc.RenameFolder(ctx, intUser, f1.ID, "改名夹"); err != nil {
		t.Fatalf("重命名失败: %v", err)
	}
	sub, err := svc.Events().Subscribe(ctx, intUser, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := svc.DeleteFolder(ctx, intUser, f1.ID); err != nil {
		t.Fatalf("删除文件夹失败: %v", err)
	}
	row, _ := repo.GetConversation(ctx, intUser, c.ID)
	if row == nil || row.FolderID != nil {
		t.Fatalf("删除文件夹后会话 folder_id 应为 NULL: %+v", row.FolderID)
	}
	select {
	case f := <-sub.C:
		if f.Type != "conversation.updated" {
			t.Fatalf("应广播 conversation.updated，得到 %s", f.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("删除文件夹后未收到会话更新事件")
	}
}

// ---- E5：编辑后重发走真实 PG（父节点落库为被编辑消息的父节点） ----

func TestRealPGE5EditResend(t *testing.T) {
	fx := setupInt(t)
	ctx := context.Background()
	repo, svc := intNewSvc(fx)

	c := Conversation{UserID: intUser, AgentID: testAgentID, Title: "编辑重发"}
	if err := repo.CreateConversation(ctx, &c); err != nil {
		t.Fatal(err)
	}
	// a0 → u1：编辑 u1，新消息应与 u1 同父（父为 a0）
	a0 := Message{ConversationID: c.ID, UserID: intUser, Role: RoleAssistant, Content: "上一轮"}
	if err := repo.InsertMessage(ctx, &a0); err != nil {
		t.Fatal(err)
	}
	u1 := Message{ConversationID: c.ID, UserID: intUser, Role: RoleUser, Content: "原问题", ParentMessageID: &a0.ID}
	if err := repo.InsertMessage(ctx, &u1); err != nil {
		t.Fatal(err)
	}

	// 直连 service（Sink 为空实现，只验证落库；后续生成失败不影响断言）
	in := SendInput{Content: "编辑版", EditOf: u1.ID}
	if err := svc.SendMessage(ctx, intUser, c.ID, in, "", sinkOK); err != nil {
		t.Fatalf("编辑重发失败: %v", err)
	}
	rows, _ := repo.ListMessagesAsc(ctx, c.ID)
	for i := range rows {
		m := rows[i]
		if m.Role == RoleUser && m.ID != u1.ID {
			if m.ParentMessageID == nil || *m.ParentMessageID != a0.ID {
				t.Fatalf("新消息应与被编辑消息同父 %s，得到 %v", a0.ID, m.ParentMessageID)
			}
			return
		}
	}
	t.Fatal("应找到新的用户消息")
}

// ---- F2：真实 Redis 下收到 message.done 时锁已释放、立刻再发不 409 ----

func TestRealRedisLockReleasedAtDone(t *testing.T) {
	fx := setupInt(t)
	conv := fx.intCreateConv(t)

	// 模型先发一段再挂起
	fx.model.block = true
	fx.model.release = make(chan struct{})
	fx.model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("第一段")}}

	req, _ := http.NewRequest(http.MethodPost, fx.srv.URL+"/api/v1/conversations/"+conv+"/messages",
		strings.NewReader(`{"content":"锁释放验证"}`))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(resp.Body)
	sawStart := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "event: message.start") {
			sawStart = true
		}
		if line == "" && sawStart {
			break
		}
	}
	if !sawStart {
		t.Fatal("应收到 message.start")
	}
	// 生成锁应写进 Redis
	waitFor(t, 2*time.Second, func() bool {
		v, err := fx.redis.Raw().Get(context.Background(), fx.redis.Key("chat:gen:"+conv)).Result()
		return err == nil && v != ""
	})

	// 放行模型并读完流直到 message.done
	fx.model.mu.Lock()
	close(fx.model.release)
	fx.model.mu.Unlock()
	sawDone := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			break
		}
		if strings.HasPrefix(line, "event: message.done") {
			sawDone = true
			break
		}
	}
	if !sawDone {
		t.Fatal("应收到 message.done")
	}
	// 收到 done 的那一刻 Redis 锁必须已释放（锁释放在 done 发布之前，读到无锁即通过）
	v, _ := fx.redis.Raw().Get(context.Background(), fx.redis.Key("chat:gen:"+conv)).Result()
	if v != "" {
		t.Fatalf("收到 message.done 时 Redis 锁应已释放，得到 %q", v)
	}

	// 立刻再发不被 409 拒绝（fx.model 已不挂起，请求会直接跑完）
	code, biz := fx.intPostJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"追问"}`, map[string]string{"Accept": "text/event-stream"})
	_ = biz
	if code == http.StatusConflict {
		t.Fatal("收到 done 后立刻再发不应 409")
	}
}
