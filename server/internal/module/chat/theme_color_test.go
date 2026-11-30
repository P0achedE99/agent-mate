package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// 智能体摘要的主题色（契约 AgentBrief.theme_color）透传单测：会话的创建 /
// 详情 / 列表 / 修改响应与 conversation.updated 同步事件里，agent.theme_color
// 与智能体模块给的摘要一致；智能体查不到的兜底摘要里为 null（JSON 键存在、
// 值为 null，不是空串）。

func TestConversationAgentThemeColorPassthrough(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	theme := "#fdd450"
	ag.brief.ThemeColor = &theme
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	// 创建响应
	c, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("新建会话失败: %v", err)
	}
	if c.Agent.ID != testAgentID || c.Agent.ThemeColor == nil || *c.Agent.ThemeColor != theme {
		t.Fatalf("创建响应的 agent.theme_color 应为 %s，得到 %v", theme, c.Agent.ThemeColor)
	}
	raw, err := json.Marshal(c.Agent)
	if err != nil {
		t.Fatalf("摘要序列化失败: %v", err)
	}
	if !strings.Contains(string(raw), `"theme_color":"#fdd450"`) {
		t.Fatalf("创建响应 JSON 应带 theme_color 字符串值，得到 %s", raw)
	}

	// 详情
	got, err := svc.Get(ctx, testUserID, c.ID)
	if err != nil {
		t.Fatalf("查询详情失败: %v", err)
	}
	if got.Agent.ThemeColor == nil || *got.Agent.ThemeColor != theme {
		t.Fatalf("详情的 agent.theme_color 应为 %s，得到 %v", theme, got.Agent.ThemeColor)
	}

	// 列表
	list, _, err := svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询列表失败: %v", err)
	}
	found := false
	for _, item := range list {
		if item.ID == c.ID {
			found = true
			if item.Agent.ThemeColor == nil || *item.Agent.ThemeColor != theme {
				t.Fatalf("列表项的 agent.theme_color 应为 %s，得到 %v", theme, item.Agent.ThemeColor)
			}
		}
	}
	if !found {
		t.Fatalf("列表里应包含会话 %s", c.ID)
	}

	// 修改响应（同步事件走同一份 DTO）
	pinned := true
	up, err := svc.Update(ctx, testUserID, c.ID, UpdateRequest{Pinned: &pinned})
	if err != nil {
		t.Fatalf("修改会话失败: %v", err)
	}
	if up.Agent.ThemeColor == nil || *up.Agent.ThemeColor != theme {
		t.Fatalf("修改响应的 agent.theme_color 应为 %s，得到 %v", theme, up.Agent.ThemeColor)
	}
}

// 智能体查不到（比如已被删除）时回退成只含 ID 的兜底摘要：theme_color
// 为 null，会话接口不因此失败。
func TestConversationAgentThemeColorFallbackNull(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	c, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("新建会话失败: %v", err)
	}
	svc.agents = &fakeAgents{briefErr: errors.New("智能体不存在")}

	got, err := svc.Get(ctx, testUserID, c.ID)
	if err != nil {
		t.Fatalf("查询详情失败: %v", err)
	}
	if got.Agent.ID != testAgentID || got.Agent.ThemeColor != nil {
		t.Fatalf("兜底摘要应只含 ID、theme_color 为 null: %+v", got.Agent)
	}
	raw, err := json.Marshal(got.Agent)
	if err != nil {
		t.Fatalf("摘要序列化失败: %v", err)
	}
	if !strings.Contains(string(raw), `"theme_color":null`) {
		t.Fatalf("兜底摘要 JSON 的 theme_color 应为 null，得到 %s", raw)
	}

	list, _, err := svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询列表失败: %v", err)
	}
	for _, item := range list {
		if item.ID == c.ID && item.Agent.ThemeColor != nil {
			t.Fatalf("列表兜底摘要的 theme_color 应为 null，得到 %v", *item.Agent.ThemeColor)
		}
	}
}

// conversation.updated 同步事件携带的会话里也带 agent.theme_color（其他
// 设备的侧栏靠它渲染主题色描边）。
func TestConversationUpdatedEventCarriesAgentThemeColor(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	theme := "#8b5cf6"
	ag.brief.ThemeColor = &theme
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	c, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("新建会话失败: %v", err)
	}
	sub, err := svc.Events().Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatalf("订阅同步通道失败: %v", err)
	}
	defer sub.Close()

	pinned := true
	if _, err := svc.Update(ctx, testUserID, c.ID, UpdateRequest{Pinned: &pinned}); err != nil {
		t.Fatalf("修改会话失败: %v", err)
	}

	for {
		select {
		case f := <-sub.C:
			if f.Type != "conversation.updated" {
				continue
			}
			// Data 的底层类型随 JSON 库版本不同（[]byte / jsontext.Value），
			// 先过一次 Marshal 归一，不依赖具体类型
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
			if d.Conversation.Agent.ThemeColor == nil || *d.Conversation.Agent.ThemeColor != theme {
				t.Fatalf("同步事件里的 agent.theme_color 应为 %s，得到 %v", theme, d.Conversation.Agent.ThemeColor)
			}
			return
		default:
			t.Fatal("应收到 conversation.updated 同步事件")
		}
	}
}
