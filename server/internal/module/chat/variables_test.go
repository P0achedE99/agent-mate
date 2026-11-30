package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- renderSystemPrompt：占位符替换 ----

func TestRenderSystemPrompt(t *testing.T) {
	vars := map[string]string{"目标语言": "英语", "topic": "天气"}
	cases := []struct {
		name   string
		prompt string
		want   string
	}{
		{"无占位符原样返回", "普通提示词", "普通提示词"},
		{"填了", "请把 {{topic}} 的内容翻译成{{目标语言}}。", "请把 天气 的内容翻译成英语。"},
		{"没填替换为空串", "{{topic}} 与 {{missing}}", "天气 与 "},
		{"值里含花括号不再展开", "关于 {{target}}", "关于 {{目标语言}}"}, // vars["target"] = "{{目标语言}}"
		{"非法片段原样保留", "写 {{a b}} 看看", "写 {{a b}} 看看"},
		{"没有闭合原样保留", "开头 {{oops", "开头 {{oops"},
		{"相邻占位符", "{{topic}}{{目标语言}}", "天气英语"},
	}
	vars["target"] = "{{目标语言}}" // 值里含占位符形状的文本
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderSystemPrompt(tc.prompt, vars); got != tc.want {
				t.Fatalf("得到 %q，期望 %q", got, tc.want)
			}
		})
	}
	// 变量映射为 nil 时全部替换成空串
	if got := renderSystemPrompt("{{a}}{{b}}", nil); got != "" {
		t.Fatalf("nil 变量应全部替换为空串: %q", got)
	}
}

func TestValidVariableName(t *testing.T) {
	ok := []string{"a", "topic", "目标语言", "lang_en_1", strings.Repeat("变", 32)}
	for _, n := range ok {
		if !validVariableName(n) {
			t.Fatalf("%q 应合法", n)
		}
	}
	bad := []string{"", strings.Repeat("变", 33), "a b", "a+b", "a.b", "{{x}}"}
	for _, n := range bad {
		if validVariableName(n) {
			t.Fatalf("%q 应非法", n)
		}
	}
}

// ---- filterConversationVariables：按智能体变量过滤 ----

func TestFilterConversationVariables(t *testing.T) {
	agentVars := []string{"目标语言", "topic"}
	in := map[string]string{"目标语言": "英语", "topic": "天气", "ghost": "忽略"}

	out, err := filterConversationVariables(agentVars, in)
	if err != nil {
		t.Fatalf("过滤不应报错: %v", err)
	}
	if len(out) != 2 || out["目标语言"] != "英语" || out["topic"] != "天气" {
		t.Fatalf("智能体没有的变量名应被忽略: %v", out)
	}

	// 值超过 500 字 → 422
	long := strings.Repeat("长", maxVariableValueRunes+1)
	_, err = filterConversationVariables(agentVars, map[string]string{"topic": long})
	if err == nil {
		t.Fatal("超长值应 422")
	}
	if be := errs.From(err); be.HTTP != 422 {
		t.Fatalf("应映射为 422: %v", err)
	}
	// 500 字恰好合法
	out, err = filterConversationVariables(agentVars, map[string]string{"topic": strings.Repeat("长", maxVariableValueRunes)})
	if err != nil || len(out) != 1 {
		t.Fatalf("500 字应合法: %v %v", out, err)
	}

	// 智能体没有变量：请求值整体忽略，返回空映射
	out, err = filterConversationVariables(nil, in)
	if err != nil || len(out) != 0 {
		t.Fatalf("无变量智能体应得到空映射: %v %v", out, err)
	}
	// 空请求得到空映射（整体替换为 {}）
	out, err = filterConversationVariables(agentVars, nil)
	if err != nil || out == nil || len(out) != 0 {
		t.Fatalf("空请求应得到非 nil 空映射: %v %v", out, err)
	}
}

// ---- VarMap 的落库形状 ----

func TestVarMapValueScan(t *testing.T) {
	var nilMap VarMap
	v, err := nilMap.Value()
	if err != nil || v != "{}" {
		t.Fatalf("nil 映射应写成 {}，得到 %v %v", v, err)
	}
	m := VarMap{"目标语言": "英语"}
	v, err = m.Value()
	if err != nil || v != `{"目标语言":"英语"}` {
		t.Fatalf("映射序列化不符: %v %v", v, err)
	}
	var back VarMap
	if err := back.Scan("{}"); err != nil || len(back) != 0 {
		t.Fatalf("扫描 {} 应得到空映射: %v %v", back, err)
	}
	if err := back.Scan(nil); err != nil || back == nil {
		t.Fatalf("扫描 NULL 应得到空映射: %v %v", back, err)
	}
	if err := back.Scan(`not-json`); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

// ---- 会话创建与修改的 variables ----

func varsTestService(t *testing.T) (*Service, *fakeStore, *fakeAgents) {
	t.Helper()
	st := newFakeStore()
	ag := &fakeAgents{
		profile: AgentProfile{ID: testAgentID, Name: "变量助手", SystemPrompt: "讲讲 {{topic}}。",
			Temperature: 0.7, TopP: 1, MaxOutputTokens: 1024,
			Variables: []string{"topic", "目标语言"}},
		brief:       AgentBriefDTO{ID: testAgentID, Name: "变量助手", Variables: []string{"topic", "目标语言"}},
		briefByID:   map[string]AgentBriefDTO{},
		profileByID: map[string]AgentProfile{},
	}
	// 第二个智能体：无变量声明
	otherID := testID(22)
	ag.briefByID[otherID] = AgentBriefDTO{ID: otherID, Name: "无变量助手", Variables: nil}
	ag.profileByID[otherID] = AgentProfile{ID: otherID, Name: "无变量助手"}
	svc := NewService(st, ag, &fakeChannels{resolveOK: true}, newFakeFiles(), NewEventHub(nil, zerolog.Nop()), nil,
		&fakeMQ{published: map[string][][]byte{}}, nil, nil, zerolog.Nop(), nil)
	return svc, st, ag
}

// newFakeFiles 是不带文件的假文件网关（变量测试用不到文件）。
func newFakeFiles() *fakeFiles {
	return &fakeFiles{files: map[string]FileMeta{}}
}

func TestCreateConversationVariables(t *testing.T) {
	svc, st, _ := varsTestService(t)
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserID, CreateRequest{
		AgentID:   testAgentID,
		Variables: map[string]string{"topic": "天气", "ghost": "忽略"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dto.Variables) != 1 || dto.Variables["topic"] != "天气" {
		t.Fatalf("创建应只保留智能体声明的变量: %v", dto.Variables)
	}
	if stored := st.conv(dto.ID); stored == nil || len(stored.Variables) != 1 {
		t.Fatalf("变量应落库: %+v", st.conv(dto.ID))
	}

	// 智能体没有变量：请求值整体忽略
	dto2, err := svc.Create(ctx, testUserID, CreateRequest{
		AgentID:   testID(22),
		Variables: map[string]string{"topic": "天气"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if dto2.Variables == nil || len(dto2.Variables) != 0 {
		t.Fatalf("无变量智能体的会话 variables 应为 {}: %v", dto2.Variables)
	}
}

func TestUpdateConversationVariablesSemantics(t *testing.T) {
	svc, st, _ := varsTestService(t)
	ctx := context.Background()
	conv, err := svc.Create(ctx, testUserID, CreateRequest{
		AgentID:   testAgentID,
		Variables: map[string]string{"topic": "天气", "目标语言": "英语"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 没传（nil）：保留原值
	empty := map[string]string{}
	_, err = svc.Update(ctx, testUserID, conv.ID, UpdateRequest{Title: strPtrOf("改名")})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.conv(conv.ID); len(got.Variables) != 2 {
		t.Fatalf("没传 variables 不应修改: %+v", got.Variables)
	}

	// 传空对象：整体替换为 {}
	dto, err := svc.Update(ctx, testUserID, conv.ID, UpdateRequest{Variables: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if len(dto.Variables) != 0 {
		t.Fatalf("传空对象应清空: %v", dto.Variables)
	}

	// 传对象：整体替换（旧键不残留）
	newVars := map[string]string{"topic": "咖啡"}
	dto, err = svc.Update(ctx, testUserID, conv.ID, UpdateRequest{Variables: &newVars})
	if err != nil {
		t.Fatal(err)
	}
	if len(dto.Variables) != 1 || dto.Variables["topic"] != "咖啡" {
		t.Fatalf("整体替换结果不对: %v", dto.Variables)
	}
	if got := st.conv(conv.ID); len(got.Variables) != 1 {
		t.Fatalf("落库应整体替换: %+v", got.Variables)
	}

	// 超长值 → 422（当前智能体仍声明了 topic）
	long := strings.Repeat("长", maxVariableValueRunes+1)
	bad := map[string]string{"topic": long}
	if _, err = svc.Update(ctx, testUserID, conv.ID, UpdateRequest{Variables: &bad}); err == nil {
		t.Fatal("超长值应 422")
	}

	// 切换智能体时按新智能体的变量过滤（无变量智能体 → 清空）
	_, err = svc.Update(ctx, testUserID, conv.ID, UpdateRequest{
		AgentID:   strPtrOf(testID(22)),
		Variables: &newVars,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.conv(conv.ID); len(got.Variables) != 0 {
		t.Fatalf("切换到无变量智能体后应清空: %+v", got.Variables)
	}
}

func strPtrOf(s string) *string { return &s }

// ---- 生成时的替换 ----

func TestBuildContextRendersVariables(t *testing.T) {
	svc, st, ag := varsTestService(t)
	ctx := context.Background()
	conv, err := svc.Create(ctx, testUserID, CreateRequest{
		AgentID:   testAgentID,
		Variables: map[string]string{"topic": "天气"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if conv.Variables["topic"] != "天气" {
		t.Fatalf("创建后变量应落库: %v", conv.Variables)
	}
	_ = st

	p := genParams{
		userID:         testUserID,
		conversationID: conv.ID,
		agent:          &ag.profile,
		variables:      map[string]string(conv.Variables),
	}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) == 0 || msgs[0].Role != llmtypes.RoleSystem {
		t.Fatalf("上下文应以系统消息开始: %+v", msgs)
	}
	// 占位符被替换为会话值，不保留花括号
	if strings.Contains(msgs[0].Content, "{{") {
		t.Fatalf("系统提示词不应残留占位符: %s", msgs[0].Content)
	}
	if !strings.Contains(msgs[0].Content, "讲讲 天气。") {
		t.Fatalf("占位符应替换为会话值: %s", msgs[0].Content)
	}
}

// ---- HTTP 层的三态解析 ----

func TestParseVariablesField(t *testing.T) {
	// 缺失与显式 null 都按未提供处理
	if m, err := parseVariablesField(nil); err != nil || m != nil {
		t.Fatalf("缺失应得到 nil: %v %v", m, err)
	}
	if m, err := parseVariablesField(json.RawMessage("null")); err != nil || m != nil {
		t.Fatalf("显式 null 应得到 nil: %v %v", m, err)
	}
	m, err := parseVariablesField(json.RawMessage(`{"a":"b"}`))
	if err != nil || len(m) != 1 || m["a"] != "b" {
		t.Fatalf("对象应得到映射: %v %v", m, err)
	}
	m, err = parseVariablesField(json.RawMessage(`{}`))
	if err != nil || m == nil || len(m) != 0 {
		t.Fatalf("空对象应得到空映射: %v %v", m, err)
	}
	for _, bad := range []json.RawMessage{json.RawMessage(`[1]`), json.RawMessage(`"x"`), json.RawMessage(`{"a":1}`)} {
		if _, err := parseVariablesField(bad); err == nil {
			t.Fatalf("非映射 %s 应报错", bad)
		}
	}
}

func TestParseVariablesPatch(t *testing.T) {
	// 未提供 / null → nil（不修改）
	if p, err := parseVariablesPatch(nil); err != nil || p != nil {
		t.Fatalf("缺失应得到 nil: %v %v", p, err)
	}
	if p, err := parseVariablesPatch(json.RawMessage("null")); err != nil || p != nil {
		t.Fatalf("显式 null 应得到 nil: %v %v", p, err)
	}
	// 空对象 → 非 nil（整体替换为空）
	p, err := parseVariablesPatch(json.RawMessage(`{}`))
	if err != nil || p == nil || len(*p) != 0 {
		t.Fatalf("空对象应得到非 nil 指针: %v %v", p, err)
	}
	// 有值 → 非 nil
	p, err = parseVariablesPatch(json.RawMessage(`{"a":"b"}`))
	if err != nil || p == nil || (*p)["a"] != "b" {
		t.Fatalf("对象应得到映射指针: %v %v", p, err)
	}
}

// ---- 工具装配：get_weather ----

func TestBuildToolsWeather(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)

	// 未勾选：不装配天气工具
	tools := svc.buildTools(context.Background(), &genParams{agent: &AgentProfile{EnabledTools: []string{agentToolWebSearch, agentToolTime}}})
	for _, tl := range tools {
		if tl.Name() == agentToolWeather {
			t.Fatal("未勾选 get_weather 不应装配天气工具")
		}
	}

	// 勾选：装配的是 get_weather（恒定装配的历史问答隐式工具除外）
	tools = explicitToolsOf(svc.buildTools(context.Background(), &genParams{agent: &AgentProfile{EnabledTools: []string{agentToolWeather}}}))
	n := 0
	for _, tl := range tools {
		if tl.Name() != agentToolWeather {
			t.Fatalf("勾选 get_weather 时不应装配其他工具: %s", tl.Name())
		}
		n++
	}
	if n != 1 {
		t.Fatalf("勾选后应装配一个天气工具，得到 %d", n)
	}
	// 装配的是 agentkit 的天气工具（描述可执行）
	if !strings.Contains(tools[0].Description(), "查询某个城市当前的天气和今明两天的预报") {
		t.Fatalf("装配的工具描述不对: %s", tools[0].Description())
	}
	// 完全不勾选：没有勾选类工具（恒定装配的历史问答隐式工具除外）
	if tools := explicitToolsOf(svc.buildTools(context.Background(), &genParams{agent: &AgentProfile{}})); len(tools) != 0 {
		t.Fatalf("不勾选任何工具时不应装配: %v", tools)
	}
}
