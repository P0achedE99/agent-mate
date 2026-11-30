package voicenote

import (
	"net/http"
	"strings"
	"testing"
)

// text_note_test.go：文字速记（迁移 000053，主对话第二棒）的创建用例——
// 与「转写完成」等价的状态落库（ready、无段、时长 0、transcribed_at=创建
// 时间）、来源标 text、可带标签、正文与标题校验；列表 / 详情的 DTO 带 source。

// TestCreateFromText 创建：状态与「转写完成」等价，来源标 text，来源会话
// 记录在行上（不进 DTO），标题缺省按当天命名。
func TestCreateFromText(t *testing.T) {
	f := newFixture(nil, nil)
	uid := "user-a"

	dto, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{
		Text:                 "和供应商对了一下交期，周五前要给答复",
		Tags:                 []string{"工作", "重要"},
		SourceConversationID: "01970000-0000-7000-8000-00000000c001",
	})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto.Status != StatusReady {
		t.Fatalf("文字速记应创建即就绪: %s", dto.Status)
	}
	if dto.Source != SourceText {
		t.Fatalf("来源应为 text: %s", dto.Source)
	}
	if dto.SegmentCount != 0 || dto.DurationMS != 0 {
		t.Fatalf("无录音段、时长 0: %+v", dto)
	}
	if dto.Text != "和供应商对了一下交期，周五前要给答复" {
		t.Fatalf("正文应原样落库: %q", dto.Text)
	}
	if len(dto.Tags) != 2 || dto.Tags[0] != "工作" {
		t.Fatalf("标签应保留: %+v", dto.Tags)
	}
	if dto.TranscribedAt == nil || !dto.TranscribedAt.Equal(fixedTime) {
		t.Fatalf("transcribed_at 应为创建时间: %+v", dto.TranscribedAt)
	}
	if len(dto.AudioURLs) != 0 {
		t.Fatalf("文字速记没有回听地址: %+v", dto.AudioURLs)
	}
	// 来源会话在行上（DTO 不外发），无段
	stored := f.st.notes[dto.ID]
	if stored.SourceConversationID == nil || *stored.SourceConversationID != "01970000-0000-7000-8000-00000000c001" {
		t.Fatalf("来源会话应落库: %+v", stored.SourceConversationID)
	}
	if len(f.st.segs[dto.ID]) != 0 {
		t.Fatalf("文字速记不应有分段: %+v", f.st.segs[dto.ID])
	}
	// 标题缺省命名
	if !strings.HasPrefix(dto.Title, "速记 ") {
		t.Fatalf("缺省标题应按日期命名: %q", dto.Title)
	}

	// 列表与详情都带 source
	got, err := f.svc.Get(ctx(), uid, dto.ID)
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	if got.Source != SourceText {
		t.Fatalf("详情应带 source: %+v", got)
	}
	list, _, err := f.svc.List(ctx(), uid, "", "", "", 1, 10)
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	if len(list) != 1 || list[0].Source != SourceText {
		t.Fatalf("列表应带 source: %+v", list)
	}
}

// TestCreateFromTextValidation 校验：正文空 / 超长 13307，标题超长与标签
// 不合法 13301；参数不合法不触达存储。
func TestCreateFromTextValidation(t *testing.T) {
	f := newFixture(nil, nil)
	uid := "user-a"

	// 空正文与全空白正文
	if _, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{Text: ""}); codeOf(err) != 13307 {
		t.Fatalf("空正文应 13307: %v", err)
	}
	if _, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{Text: "   "}); codeOf(err) != 13307 {
		t.Fatalf("空白正文应 13307: %v", err)
	}
	// 超 4000 字
	if _, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{Text: strings.Repeat("长", 4001)}); codeOf(err) != 13307 {
		t.Fatalf("超长正文应 13307: %v", err)
	}
	// 标题超长
	if _, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{Title: strings.Repeat("题", 201), Text: "x"}); codeOf(err) != 13301 {
		t.Fatalf("标题超长应 13301: %v", err)
	}
	// 标签不合法
	if _, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{Text: "x", Tags: []string{strings.Repeat("签", 31)}}); codeOf(err) != 13301 {
		t.Fatalf("标签超长应 13301: %v", err)
	}
	if len(f.st.notes) != 0 {
		t.Fatalf("参数不合法不应落库: %d", len(f.st.notes))
	}

	// 边界：恰好 4000 字可以创建
	dto, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{Text: strings.Repeat("字", 4000)})
	if err != nil {
		t.Fatalf("恰好 4000 字应能创建: %v", err)
	}
	if dto.ID == "" {
		t.Fatal("应返回创建结果")
	}
}

// TestCreateFromTextMinutesReady 文字速记与录音速记在「交给助手」与
// 「生成会议纪要」的前置条件上一致（就绪 + 有正文即可）。
func TestCreateFromTextMinutesReady(t *testing.T) {
	f := newFixture(nil, nil)
	uid := "user-a"
	dto, err := f.svc.CreateFromText(ctx(), uid, TextNoteInput{
		Text:  "周一例会：张三跟进度，李四对预算，下周出结论",
		Title: "例会记录",
	})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	// 润色可提交（ready 即满足前置条件）
	refined, err := f.svc.Refine(ctx(), uid, dto.ID, RefineRequest{})
	if err != nil {
		t.Fatalf("文字速记应能交给助手: %v", err)
	}
	if refined.RefineStatus != RefinePending {
		t.Fatalf("润色应进入待处理: %s", refined.RefineStatus)
	}
}

// ---- HTTP 层：路由挂载、201、13307 与 source 字段 ----

// TestHandlerCreateFromText from-text 接口：201 + data.source=text；空白或
// 超长正文 422/13307；路由不被 /voice-notes/:noteId 吞掉。
func TestHandlerCreateFromText(t *testing.T) {
	r, _ := newHandlerFixture(t)

	code, env := doJSON(t, r, http.MethodPost, "/api/v1/voice-notes/from-text",
		`{"text":"粘贴的一段会议记录","tags":["会议"]}`)
	if code != http.StatusCreated {
		t.Fatalf("from-text 应 201，got %d: %v", code, env)
	}
	if int(env["code"].(float64)) != 0 {
		t.Fatalf("业务码应为 0: %v", env)
	}
	data := env["data"].(map[string]any)
	if data["status"] != StatusReady {
		t.Fatalf("应创建即就绪: %v", data["status"])
	}
	if data["source"] != SourceText {
		t.Fatalf("应带 source=text: %v", data["source"])
	}

	// 空白正文 → 422/13307
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/voice-notes/from-text", `{"text":"   "}`)
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 13307 {
		t.Fatalf("空白正文应 422/13307: %d %v", code, env)
	}

	// 缺 body → 同口径 13307
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/voice-notes/from-text", `{}`)
	if code != http.StatusUnprocessableEntity || int(env["code"].(float64)) != 13307 {
		t.Fatalf("缺 text 应 422/13307: %d %v", code, env)
	}
}
