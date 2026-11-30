package chat

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestSyncChannelOverHTTP 全链路同步通道测试：一个请求创建会话/发送消息，
// 订阅端（GET /events）收到 conversation.updated 与 message.created。
func TestSyncChannelOverHTTP(t *testing.T) {
	model := scriptNormal("同步回答")
	h := newStreamHarness(t, model)

	// 先建立订阅（进程内 hub，无 redis）
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/api/v1/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer unit-test-token")
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("订阅应 200，得到 %d", resp.StatusCode)
	}
	rd := bufio.NewReader(resp.Body)

	// 另一个请求：创建会话
	code, _, _ := h.postJSON(t, http.MethodPost, "/api/v1/conversations",
		`{"agent_id":"`+testAgentID+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("建会话应 201，得到 %d", code)
	}

	// 订阅端应收到 conversation.updated（action=created）
	f := readSyncEvent(t, rd)
	if f.Name != "conversation.updated" {
		t.Fatalf("应收到 conversation.updated，得到 %s", f.Name)
	}
	var convData struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal(f.Data, &convData); err != nil || convData.Action != "created" {
		t.Fatalf("conversation.updated 数据不对: %s", f.Data)
	}

	// 另一个请求：流式发送消息（读完整个流）
	conv := h.createConv(t)
	resp2, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"同步测试"}`, nil)
	stream.readUntil(t, "message.done")
	resp2.Body.Close()

	// 订阅端应收到 message.created（用户消息与助手消息各一条）；
	// 生成收尾还会广播 conversation.updated，跳过它继续等
	sawUser, sawAssistant := false, false
	deadline := time.After(5 * time.Second)
	for !sawUser || !sawAssistant {
		var f sseFrame
		done := make(chan struct{})
		go func() { f = readSyncEvent(t, rd); close(done) }()
		select {
		case <-done:
		case <-deadline:
			t.Fatalf("等待同步事件超时: user=%v asst=%v", sawUser, sawAssistant)
		}
		if f.Name == "conversation.updated" {
			continue
		}
		if f.Name != "message.created" {
			t.Fatalf("应收到 message.created，得到 %s", f.Name)
		}
		var md messageCreatedData
		if err := json.Unmarshal(f.Data, &md); err != nil {
			t.Fatalf("message.created 解析失败: %v", err)
		}
		switch md.Message.Role {
		case RoleUser:
			sawUser = true
		case RoleAssistant:
			sawAssistant = true
			if md.Message.Status != StatusCompleted || md.Message.Content != "同步回答" {
				t.Fatalf("助手消息快照不对: %+v", md.Message)
			}
		}
	}
	if !sawUser || !sawAssistant {
		t.Fatalf("应同时收到用户与助手两条 message.created: user=%v asst=%v", sawUser, sawAssistant)
	}

	// 事件都带 id 行（readSyncEvent 里已校验 ID > 0）
}

// readSyncEvent 从同步通道响应里读一帧（校验 id 行存在且为正整数）。
func readSyncEvent(t *testing.T, rd *bufio.Reader) sseFrame {
	t.Helper()
	f := sseFrame{}
	var event string
	var data strings.Builder
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("同步通道读取中断: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if event == "" {
				continue
			}
			f.Name = event
			f.Data = []byte(data.String())
			return f
		case strings.HasPrefix(line, "id: "):
			var id uint64
			if _, err := fmt.Sscanf(line[4:], "%d", &id); err != nil || id == 0 {
				t.Fatalf("同步事件应带正整数 id: %q", line)
			}
			f.ID = id
		case strings.HasPrefix(line, "event: "):
			event = line[7:]
		case strings.HasPrefix(line, "data: "):
			data.WriteString(line[6:])
		}
	}
}
