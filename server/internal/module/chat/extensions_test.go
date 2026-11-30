package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- E1：删除消息及其全部后代 ----

func TestE1DeleteMessageCascade(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	conv := h.createConv(t)

	// 树：u1 → a1 → a2（a2 是 a1 的后代，应连带删除）；a1 上有一条反馈
	u1 := Message{ID: testID(3300), ConversationID: conv, Role: RoleUser, Content: "问", UserID: testUserID, Status: StatusCompleted}
	a1 := Message{ID: testID(3301), ConversationID: conv, Role: RoleAssistant, Content: "答", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtr(u1.ID)}
	a2 := Message{ID: testID(3302), ConversationID: conv, Role: RoleAssistant, Content: "答的分支", UserID: testUserID, Status: StatusCompleted, ParentMessageID: strPtr(a1.ID)}
	for _, m := range []*Message{&u1, &a1, &a2} {
		if err := h.store.InsertMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.svc.RateMessage(ctx, testUserID, a1.ID, RatingLike); err != nil {
		t.Fatal(err)
	}

	if err := h.svc.DeleteMessage(ctx, testUserID, a1.ID); err != nil {
		t.Fatalf("删除消息失败: %v", err)
	}
	if h.store.msg(a1.ID) != nil || h.store.msg(a2.ID) != nil {
		t.Fatal("消息与后代应一起删除")
	}
	if h.store.msg(u1.ID) == nil {
		t.Fatal("父消息不应被删除")
	}
	if _, ok := h.store.feedbacks[a1.ID]; ok {
		t.Fatal("被删消息的反馈应连带删除")
	}
	// 会话最近消息时间刷新为剩余消息的最大创建时间（u1 的）
	c := h.store.conv(conv)
	if c.LastMessageAt == nil || !c.LastMessageAt.Equal(u1.CreatedAt) {
		t.Fatalf("会话最近消息时间应刷新为剩余最新消息: %+v", c.LastMessageAt)
	}

	// 删到只剩 0 条：last_message_at 置空
	if err := h.svc.DeleteMessage(ctx, testUserID, u1.ID); err != nil {
		t.Fatal(err)
	}
	if h.store.conv(conv).LastMessageAt != nil {
		t.Fatal("没有消息了最近消息时间应为空")
	}
}

func TestE1DeleteMessageFailPaths(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(1, 1), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	h := newStreamHarness(t, model)
	ctx := context.Background()
	conv := h.createConv(t)

	u1 := Message{ID: testID(3310), ConversationID: conv, Role: RoleUser, Content: "问", UserID: testUserID, Status: StatusCompleted}
	if err := h.store.InsertMessage(ctx, &u1); err != nil {
		t.Fatal(err)
	}
	// 不存在 → 404
	if err := h.svc.DeleteMessage(ctx, testUserID, testID(3311)); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("不存在的消息应 404，得到 %v", err)
	}
	// 非法 ID → 404
	if err := h.svc.DeleteMessage(ctx, testUserID, "not-a-uuid"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("非法 ID 应 404，得到 %v", err)
	}
	// 他人消息 → 404
	if err := h.svc.DeleteMessage(ctx, testOtherID, u1.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人消息应 404，得到 %v", err)
	}

	// 会话正在生成 → 409
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"生成中"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.start")
	u2 := Message{ID: testID(3312), ConversationID: conv, Role: RoleUser, Content: "另一条", UserID: testUserID, Status: StatusCompleted}
	if err := h.store.InsertMessage(ctx, &u2); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.DeleteMessage(ctx, testUserID, u2.ID); errs.From(err).HTTP != http.StatusConflict {
		t.Fatalf("生成中删除消息应 409，得到 %v", err)
	}
	// HTTP 层：200 空响应
	_, _, _ = h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`)
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
	waitFor(t, time.Second, func() bool { return !h.svc.actives.has(conv) })
	code, biz, _ := h.postJSON(t, http.MethodDelete, "/api/v1/messages/"+u2.ID, "")
	if code != http.StatusOK || biz != 0 {
		t.Fatalf("删除消息应 200/code=0，得到 %d/%d", code, biz)
	}
	if h.store.msg(u2.ID) != nil {
		t.Fatal("删除后消息应不存在")
	}
}

// ---- E2：批量删除会话 ----

func TestE2BatchDelete(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	c1 := h.createConv(t)
	c4 := h.createConv(t)

	// 别人的会话
	c2 := Conversation{ID: testID(3401), UserID: testOtherID, AgentID: testAgentID, Title: "别人的", CreatedAt: time.Now().UTC()}
	_ = h.store.CreateConversation(ctx, &c2)

	// 正在生成的会话
	model := &fakeModel{usage: llmTypesUsage(1, 1), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+c4+"/messages", `{"content":"生成中"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.start")

	// 不存在的会话
	missing := testID(3402)

	out, err := h.svc.BatchDelete(ctx, testUserID, BatchDeleteInput{IDs: []string{c1, c2.ID, c4, missing, c1}})
	if err != nil {
		t.Fatalf("批量删除失败: %v", err)
	}
	if out.Deleted != 1 || out.Skipped != 3 {
		t.Fatalf("应 deleted=1 skipped=3（他人/生成中/不存在），得到 %+v", out)
	}
	if h.store.conv(c1) != nil {
		t.Fatal("c1 应已删除")
	}
	if h.store.conv(c2.ID) == nil || h.store.conv(c4) == nil {
		t.Fatal("他人会话与生成中的会话不应被删除")
	}

	// 放行生成后重试：c4 可删
	_, _, _ = h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+c4+"/stop", `{}`)
	model.mu.Lock()
	close(model.release)
	model.mu.Unlock()
	waitFor(t, time.Second, func() bool { return !h.svc.actives.has(c4) })
	out2, err := h.svc.BatchDelete(ctx, testUserID, BatchDeleteInput{IDs: []string{c4}})
	if err != nil || out2.Deleted != 1 || out2.Skipped != 0 {
		t.Fatalf("生成结束后批量删除应成功: %+v %v", out2, err)
	}
}

func TestE2BatchDeleteValidation(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	// 空数组 → 422
	if _, err := h.svc.BatchDelete(ctx, testUserID, BatchDeleteInput{IDs: []string{}}); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("空 ids 应 422，得到 %v", err)
	}
	// 超过 50 个 → 422
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = testID(3500 + i)
	}
	if _, err := h.svc.BatchDelete(ctx, testUserID, BatchDeleteInput{IDs: ids}); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("超过 50 个应 422，得到 %v", err)
	}
}

// ---- E3：文件夹 ----

func TestE3FolderCRUD(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()

	// 新建 → 201 语义
	f1, err := h.svc.CreateFolder(ctx, testUserID, "工作")
	if err != nil {
		t.Fatalf("新建文件夹失败: %v", err)
	}
	if f1.Name != "工作" || f1.ConversationCount != 0 {
		t.Fatalf("新建结果不对: %+v", f1)
	}
	// 同名 → 409
	if _, err := h.svc.CreateFolder(ctx, testUserID, "工作"); errs.From(err).Code != errFolderNameTaken.Code {
		t.Fatalf("同名文件夹应 409/%d，得到 %v", errFolderNameTaken.Code, err)
	}
	// 不同用户同名允许
	if _, err := h.svc.CreateFolder(ctx, testOtherID, "工作"); err != nil {
		t.Fatalf("其他用户同名应允许: %v", err)
	}
	// 非法名称 → 422
	if _, err := h.svc.CreateFolder(ctx, testUserID, "  "); errs.From(err).Code != errInvalidFolder.Code {
		t.Fatalf("空名称应 422，得到 %v", err)
	}
	if _, err := h.svc.CreateFolder(ctx, testUserID, strings.Repeat("长", 51)); errs.From(err).Code != errInvalidFolder.Code {
		t.Fatalf("超过 50 字应 422，得到 %v", err)
	}

	// 列表按创建时间正序 + 会话计数（只算未归档）
	f2, _ := h.svc.CreateFolder(ctx, testUserID, "生活")
	c1 := h.createConv(t)
	if _, err := h.svc.Update(ctx, testUserID, c1, UpdateRequest{FolderID: optStr(f1.ID)}); err != nil {
		t.Fatalf("会话归入文件夹失败: %v", err)
	}
	archived := true
	c2 := h.createConv(t)
	if _, err := h.svc.Update(ctx, testUserID, c2, UpdateRequest{Archived: &archived, FolderID: optStr(f1.ID)}); err != nil {
		t.Fatalf("归档会话归入文件夹失败: %v", err)
	}
	list, err := h.svc.ListFolders(ctx, testUserID)
	if err != nil || len(list) != 2 || list[0].ID != f1.ID || list[1].ID != f2.ID {
		t.Fatalf("文件夹列表应按创建时间正序: %+v %v", list, err)
	}
	if list[0].ConversationCount != 1 {
		t.Fatalf("conversation_count 只算未归档会话，应为 1，得到 %d", list[0].ConversationCount)
	}

	// 重命名：改成同名 → 409；保留原名 → 允许
	if _, err := h.svc.RenameFolder(ctx, testUserID, f1.ID, "生活"); errs.From(err).Code != errFolderNameTaken.Code {
		t.Fatalf("改成同名应 409，得到 %v", err)
	}
	if _, err := h.svc.RenameFolder(ctx, testUserID, f1.ID, "工作"); err != nil {
		t.Fatalf("保留原名应允许: %v", err)
	}
	up, err := h.svc.RenameFolder(ctx, testUserID, f1.ID, "工作文档")
	if err != nil || up.Name != "工作文档" {
		t.Fatalf("重命名失败: %+v %v", up, err)
	}
	// 他人文件夹改名 → 404
	if _, err := h.svc.RenameFolder(ctx, testOtherID, f1.ID, "x"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人文件夹应 404，得到 %v", err)
	}

	// 删除：会话移出文件夹但不删除，并广播 conversation.updated
	sub, err := h.svc.Events().Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := h.svc.DeleteFolder(ctx, testUserID, f1.ID); err != nil {
		t.Fatalf("删除文件夹失败: %v", err)
	}
	if h.store.conv(c1).FolderID != nil {
		t.Fatal("删除文件夹后会话的 folder_id 应置空")
	}
	if h.store.conv(c1) == nil {
		t.Fatal("删除文件夹不应删除会话")
	}
	select {
	case f := <-sub.C:
		if f.Type != "conversation.updated" {
			t.Fatalf("应广播 conversation.updated，得到 %s", f.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("删除文件夹后未收到会话更新事件")
	}
	// 再删 → 404
	if err := h.svc.DeleteFolder(ctx, testUserID, f1.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("重复删除应 404，得到 %v", err)
	}
}

func TestE3FolderLimit100(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	for i := 0; i < maxFolders; i++ {
		if _, err := h.svc.CreateFolder(ctx, testUserID, "文件夹"+time.Now().Format("150405")+fixedWidth(i)); err != nil {
			t.Fatalf("第 %d 个文件夹创建失败: %v", i+1, err)
		}
	}
	if _, err := h.svc.CreateFolder(ctx, testUserID, "超出"); errs.From(err).Code != errFolderLimit.Code {
		t.Fatalf("超过 100 个应 422/%d，得到 %v", errFolderLimit.Code, err)
	}
}

// fixedWidth 把序号格式化成固定宽度，保证 100 个名字互不相同。
func fixedWidth(i int) string {
	s := "000" // 简单补齐
	out := s + string(rune('a'+i/26)) + string(rune('a'+i%26))
	return out
}

// optStr 构造「提供了值」的二重指针（测试辅助）。
func optStr(v string) **string {
	s := v
	ps := &s
	return &ps
}

// optNil 构造「显式 null」的二重指针（测试辅助）。
func optNil() **string {
	var s *string
	return &s
}

func TestE3ConversationFolderAssignment(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	f := Folder{UserID: testUserID, Name: "归档夹"}
	if err := h.store.CreateFolder(ctx, &f); err != nil {
		t.Fatal(err)
	}
	c := h.createConv(t)

	// 归入文件夹
	up, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{FolderID: optStr(f.ID)})
	if err != nil || up.FolderID == nil || *up.FolderID != f.ID {
		t.Fatalf("folder_id 应更新: %+v %v", up.FolderID, err)
	}
	// 列表按 folder_id 过滤
	list, total, err := h.svc.List(ctx, testUserID, ListQuery{FolderID: f.ID, Page: 1, PageSize: 20})
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != c {
		t.Fatalf("folder_id 过滤不对: total=%d %+v %v", total, list, err)
	}
	// 显式 null 移出文件夹
	up2, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{FolderID: optNil()})
	if err != nil || up2.FolderID != nil {
		t.Fatalf("null 应移出文件夹: %+v %v", up2.FolderID, err)
	}
	// 不存在的文件夹 → 404
	if _, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{FolderID: optStr(testID(3600))}); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("文件夹不存在应 404，得到 %v", err)
	}
	// 非法 uuid → 404
	if _, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{FolderID: optStr("not-a-uuid")}); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("非法 folder_id 应 404，得到 %v", err)
	}
}

// ---- E4：会话内切换智能体 ----

func TestE4SwitchAgent(t *testing.T) {
	newAgentID := testID(3700)
	ag := &fakeAgents{
		profile: AgentProfile{ID: newAgentID, Name: "新助手", Temperature: 0.7, TopP: 1, MaxOutputTokens: 1024},
		brief:   AgentBriefDTO{ID: newAgentID, Name: "新助手"},
	}
	model := scriptNormal("x")
	h := newStreamHarnessWithAgents(t, model, ag)
	ctx := context.Background()
	c := h.createConv(t)

	// 切换成功：agent_id 与 agent 摘要随之更新
	up, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{AgentID: &newAgentID})
	if err != nil {
		t.Fatalf("切换智能体失败: %v", err)
	}
	if up.AgentID != newAgentID || up.Agent.ID != newAgentID || up.Agent.Name != "新助手" {
		t.Fatalf("切换结果不对: %+v", up)
	}

	// 智能体不存在 → 404
	ag.getErr = errs.ErrNotFound
	if _, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{AgentID: strPtr(testID(3701))}); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("不存在的智能体应 404，得到 %v", err)
	}
	ag.getErr = nil

	// 生成中 → 409
	blockModel := &fakeModel{usage: llmTypesUsage(1, 1), block: true, release: make(chan struct{})}
	blockModel.script = [][]llmtypes.StreamEvent{{{}}}
	h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return blockModel, nil }
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+c+"/messages", `{"content":"生成中"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.start")
	if _, err := h.svc.Update(ctx, testUserID, c, UpdateRequest{AgentID: &newAgentID}); errs.From(err).HTTP != http.StatusConflict {
		t.Fatalf("生成中切换应 409，得到 %v", err)
	}
	_, _, _ = h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+c+"/stop", `{}`)
	blockModel.mu.Lock()
	close(blockModel.release)
	blockModel.mu.Unlock()
}

// ---- E5：编辑后重发 ----

// presetEditScene 预置两种编辑场景的公共部分：返回根场景（u1 无父）。
func presetMessages(t *testing.T, h *streamHarness, conv string, parentOfU1 *string, atts AttachmentList) (u1, a1 Message) {
	t.Helper()
	ctx := context.Background()
	u1 = Message{ID: testID(3800), ConversationID: conv, UserID: testUserID, Role: RoleUser, Content: "原问题", Status: StatusCompleted, Attachments: atts, CreatedAt: time.Now().UTC()}
	if parentOfU1 != nil {
		u0 := Message{ID: testID(3799), ConversationID: conv, UserID: testUserID, Role: RoleAssistant, Content: "前答", Status: StatusCompleted}
		if err := h.store.InsertMessage(ctx, &u0); err != nil {
			t.Fatal(err)
		}
		u1.ParentMessageID = parentOfU1
	}
	a1 = Message{ID: testID(3801), ConversationID: conv, UserID: testUserID, Role: RoleAssistant, Content: "原回答", Status: StatusCompleted, ParentMessageID: strPtr(u1.ID), CreatedAt: u1.CreatedAt}
	if err := h.store.InsertMessage(ctx, &u1); err != nil {
		t.Fatal(err)
	}
	if err := h.store.InsertMessage(ctx, &a1); err != nil {
		t.Fatal(err)
	}
	return u1, a1
}

func TestE5EditResendRootMessage(t *testing.T) {
	att := Attachment{FileID: testID(3810), FileName: "截图.png"}
	attID := att.FileID
	model := scriptNormal("新回答")
	h := newStreamHarness(t, model)
	h.svc.files = &fakeFiles{files: map[string]FileMeta{attID: {ID: attID, FileName: att.FileName, Purpose: "image", SizeBytes: 100, MimeType: "image/png"}}}
	conv := h.createConv(t)
	u1, _ := presetMessages(t, h, conv, nil, AttachmentList{att})

	// 编辑首条消息（无父）：不带附件 → 沿用被编辑消息的附件快照
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"改过的问题","edit_of":"`+u1.ID+`"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	// 新用户消息的父节点与被编辑消息一致（都为空）
	rows, _, err := h.store.ListMessagesDesc(context.Background(), conv, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	var newUser *Message
	for i := range rows {
		if rows[i].Role == RoleUser && rows[i].ID != u1.ID {
			newUser = &rows[i]
		}
	}
	if newUser == nil {
		t.Fatal("新的用户消息应已落库")
	}
	if newUser.ParentMessageID != nil {
		t.Fatalf("编辑首条消息后新消息也应无父节点，得到 %v", *newUser.ParentMessageID)
	}
	if len(newUser.Attachments) != 1 || newUser.Attachments[0].FileID != attID {
		t.Fatalf("未带附件时应沿用被编辑消息的附件快照: %+v", newUser.Attachments)
	}
	// 上下文从零开始：不包含旧分支的问答
	waitFor(t, time.Second, func() bool { return model.calls.Load() > 0 })
	for _, m := range model.lastSeenMsgs() {
		if m.Role == llmRoleAssistant() || strings.Contains(m.Content, "原问题") || strings.Contains(m.Content, "原回答") {
			t.Fatalf("编辑首条重发的上下文不应包含旧分支内容: %+v", m)
		}
	}
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("编辑重发应正常结束: %+v", frames)
	}
}

func TestE5EditResendSiblingBranch(t *testing.T) {
	model := scriptNormal("新回答")
	h := newStreamHarness(t, model)
	conv := h.createConv(t)
	// a0 → u1 → a1：编辑 u1，新消息应成为 u1 的兄弟（父同为 a0）
	u1, _ := presetMessages(t, h, conv, strPtr(testID(3798)), nil)
	// 手动把父 ID 固定为 3798 对应的消息
	a0 := Message{ID: testID(3798), ConversationID: conv, UserID: testUserID, Role: RoleAssistant, Content: "上一轮", Status: StatusCompleted}
	if err := h.store.InsertMessage(context.Background(), &a0); err != nil {
		t.Fatal(err)
	}

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"编辑版","edit_of":"`+u1.ID+`"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")

	rows, _, err := h.store.ListMessagesDesc(context.Background(), conv, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		m := rows[i]
		if m.Role == RoleUser && m.ID != u1.ID && m.ID != testID(3799) {
			if m.ParentMessageID == nil || *m.ParentMessageID != a0.ID {
				t.Fatalf("新消息应与被编辑消息同父 %s，得到 %v", a0.ID, m.ParentMessageID)
			}
			return
		}
	}
	t.Fatal("应找到新的用户消息")
}

func TestE5EditResendValidation(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	conv := h.createConv(t)
	otherConv := h.createConv(t)
	u1, a1 := presetMessages(t, h, conv, nil, nil)

	// edit_of 与 parent_message_id 互斥 → 422
	code, biz, _ := h.postJSONWith(t, http.MethodPost, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","edit_of":"`+u1.ID+`","parent_message_id":"`+a1.ID+`"}`, map[string]string{"Accept": "text/event-stream"})
	if code != http.StatusUnprocessableEntity || biz != errEditConflict.Code {
		t.Fatalf("同时传 edit_of 与 parent_message_id 应 422/%d，得到 %d/%d", errEditConflict.Code, code, biz)
	}
	// 编辑助手消息 → 404
	code, _, _ = h.postJSONWith(t, http.MethodPost, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","edit_of":"`+a1.ID+`"}`, map[string]string{"Accept": "text/event-stream"})
	if code != http.StatusNotFound {
		t.Fatalf("编辑助手消息应 404，得到 %d", code)
	}
	// 编辑其他会话的消息 → 404
	code, _, _ = h.postJSONWith(t, http.MethodPost, "/api/v1/conversations/"+otherConv+"/messages",
		`{"content":"x","edit_of":"`+u1.ID+`"}`, map[string]string{"Accept": "text/event-stream"})
	if code != http.StatusNotFound {
		t.Fatalf("跨会话编辑应 404，得到 %d", code)
	}
}

func TestE5EditResendAttachmentOverride(t *testing.T) {
	att := Attachment{FileID: testID(3820), FileName: "旧图.png"}
	oldID := att.FileID
	newID := testID(3821)
	model := scriptNormal("x")
	h := newStreamHarness(t, model)
	h.svc.files = &fakeFiles{files: map[string]FileMeta{
		oldID: {ID: oldID, FileName: "旧图.png", Purpose: "image", SizeBytes: 100, MimeType: "image/png"},
		newID: {ID: newID, FileName: "新图.png", Purpose: "image", SizeBytes: 100, MimeType: "image/png"},
	}}
	conv := h.createConv(t)
	u1, _ := presetMessages(t, h, conv, nil, AttachmentList{att})

	// 带新的 attachment_ids → 用新的
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"编辑版","edit_of":"`+u1.ID+`","attachment_ids":["`+newID+`"]}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")
	rows, _, _ := h.store.ListMessagesDesc(context.Background(), conv, "", 20)
	for i := range rows {
		m := rows[i]
		if m.Role == RoleUser && m.ID != u1.ID && m.ID != testID(3799) {
			if len(m.Attachments) != 1 || m.Attachments[0].FileID != newID {
				t.Fatalf("带了附件时应使用新附件: %+v", m.Attachments)
			}
			return
		}
	}
	t.Fatal("应找到新的用户消息")
}

// ---- E6：消息上的反馈状态 ----

func TestE6RatingInMessageList(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	conv := h.createConv(t)
	u1 := Message{ID: testID(3900), ConversationID: conv, UserID: testUserID, Role: RoleUser, Content: "问", Status: StatusCompleted}
	a1 := Message{ID: testID(3901), ConversationID: conv, UserID: testUserID, Role: RoleAssistant, Content: "答1", Status: StatusCompleted, ParentMessageID: strPtr(u1.ID)}
	a2 := Message{ID: testID(3902), ConversationID: conv, UserID: testUserID, Role: RoleAssistant, Content: "答2", Status: StatusCompleted, ParentMessageID: strPtr(u1.ID)}
	for _, m := range []*Message{&u1, &a1, &a2} {
		if err := h.store.InsertMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.svc.RateMessage(ctx, testUserID, a1.ID, RatingLike); err != nil {
		t.Fatal(err)
	}
	page, err := h.svc.ListMessages(ctx, testUserID, conv, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	ratings := map[string]string{}
	for _, m := range page.List {
		ratings[m.ID] = m.Rating
	}
	if ratings[a1.ID] != RatingLike {
		t.Fatalf("被赞消息应返回 like，得到 %q", ratings[a1.ID])
	}
	if ratings[a2.ID] != RatingNone || ratings[u1.ID] != RatingNone {
		t.Fatalf("未反馈与用户消息应为 none: %+v", ratings)
	}
}

func TestE6RatingInMessageCreatedEvent(t *testing.T) {
	model := scriptNormal("同步回答")
	h := newStreamHarness(t, model)
	ctx := context.Background()
	conv := h.createConv(t)

	sub, err := h.svc.Events().Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"问题"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")

	// 同步通道的 message.created 都带 rating（新消息恒为 none）
	saw := 0
	for {
		select {
		case f := <-sub.C:
			if f.Type != "message.created" {
				continue
			}
			var d struct {
				Message MessageDTO `json:"message"`
			}
			// Data 的底层类型随 JSON 库版本不同（[]byte / jsontext.Value），
			// 先过一次 Marshal 归一，不依赖具体类型
			raw, merr := json.Marshal(f.Data)
			if merr != nil {
				t.Fatalf("message.created 归一失败: %v", merr)
			}
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatalf("message.created 解析失败: %v", err)
			}
			if d.Message.Rating != RatingNone {
				t.Fatalf("message.created 的 rating 应为 none，得到 %q", d.Message.Rating)
			}
			saw++
		case <-time.After(time.Second):
			if saw == 0 {
				t.Fatal("未收到 message.created 事件")
			}
			return
		}
	}
}

// TestParseFolderIDField 直接验证三态换算（配合走真实绑定的 HTTP 用例）。
func TestParseFolderIDField(t *testing.T) {
	if v, err := parseFolderIDField(nil); err != nil || v != nil {
		t.Fatalf("字段缺失应换算为 nil（不改）: %v %v", v, err)
	}
	v, err := parseFolderIDField(json.RawMessage("null"))
	if err != nil || v == nil || *v != nil {
		t.Fatalf("显式 null 应换算为指向 nil 的二重指针（移出）: %v %v", v, err)
	}
	v, err = parseFolderIDField(json.RawMessage(`"` + testID(9901) + `"`))
	if err != nil || v == nil || *v == nil || **v != testID(9901) {
		t.Fatalf("合法值应换算为指向字符串的二重指针: %v %v", v, err)
	}
	if _, err := parseFolderIDField(json.RawMessage("123")); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("数字值应按参数不合法处理: %v", err)
	}
}

// TestE3FolderIDJSONBinding 走真实 JSON 请求体绑定（httptest + Gin
// ShouldBindJSON）验证 folder_id 三种形态。修复前 **string 区分不出
// 「缺失」与「null」，显式 null 会被误判为 422。
func TestE3FolderIDJSONBinding(t *testing.T) {
	h := newStreamHarness(t, scriptNormal("x"))
	ctx := context.Background()
	f := Folder{UserID: testUserID, Name: "绑定夹"}
	if err := h.store.CreateFolder(ctx, &f); err != nil {
		t.Fatal(err)
	}
	c := h.createConv(t)

	// 1. 显式 null：200 且移出文件夹（修复点：之前返回 422）
	code, biz, _ := h.postJSON(t, http.MethodPatch, "/api/v1/conversations/"+c, `{"folder_id": null}`)
	if code != http.StatusOK || biz != 0 {
		t.Fatalf("folder_id 显式 null 应 200，得到 %d/%d", code, biz)
	}
	if got := h.store.conv(c); got.FolderID != nil {
		t.Fatalf("显式 null 应移出文件夹，得到 %v", *got.FolderID)
	}

	// 2. 合法 uuid：移入文件夹
	code, biz, _ = h.postJSON(t, http.MethodPatch, "/api/v1/conversations/"+c, `{"folder_id":"`+f.ID+`"}`)
	if code != http.StatusOK || biz != 0 {
		t.Fatalf("folder_id 合法 uuid 应 200，得到 %d/%d", code, biz)
	}
	if got := h.store.conv(c); got.FolderID == nil || *got.FolderID != f.ID {
		t.Fatalf("合法 uuid 应移入文件夹，得到 %v", got.FolderID)
	}

	// 3. 缺失：不改文件夹归属，其余字段照常更新
	code, biz, _ = h.postJSON(t, http.MethodPatch, "/api/v1/conversations/"+c, `{"title":"改名"}`)
	if code != http.StatusOK || biz != 0 {
		t.Fatalf("缺失 folder_id 应 200，得到 %d/%d", code, biz)
	}
	got := h.store.conv(c)
	if got.FolderID == nil || *got.FolderID != f.ID {
		t.Fatal("缺失 folder_id 不应改动文件夹归属")
	}
	if got.Title != "改名" {
		t.Fatalf("缺失 folder_id 时其余字段应照常更新，得到 %q", got.Title)
	}

	// 4. 值不是字符串：422
	code, _, _ = h.postJSON(t, http.MethodPatch, "/api/v1/conversations/"+c, `{"folder_id": 123}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("folder_id 为数字应 422，得到 %d", code)
	}
	// 5. 非法 uuid 字符串：404（service 层存在性/归属校验）
	code, _, _ = h.postJSON(t, http.MethodPatch, "/api/v1/conversations/"+c, `{"folder_id":"not-a-uuid"}`)
	if code != http.StatusNotFound {
		t.Fatalf("folder_id 非法 uuid 应 404，得到 %d", code)
	}
}
