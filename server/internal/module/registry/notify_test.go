package registry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
)

// fakeNotifyHub 是对话模块事件中枢的最小假实现：只记录 Publish 的入参。
type fakeNotifyHub struct {
	userIDs []string
	events  []string
	datas   []any
}

func (f *fakeNotifyHub) Publish(_ context.Context, userID, eventType string, data any) error {
	f.userIDs = append(f.userIDs, userID)
	f.events = append(f.events, eventType)
	f.datas = append(f.datas, data)
	return nil
}

func (f *fakeNotifyHub) Subscribe(context.Context, string, string) (*chat.EventSubscription, error) {
	return nil, nil
}

// 编译期断言：假中枢满足 chat.Events（适配器只依赖这个接口）。
var _ chat.Events = (*fakeNotifyHub)(nil)

// TestNotifyEventPublisherShape 发布器把通知包装成契约的
// notification.received 事件：数据形状 {"notification": <通知对象>}，
// 字段与 notify.NotificationDTO 的 JSON 标签一一对应（安卓解码器按
// notification.id/notification.title 取值，形状不兼容会静默丢事件）。
func TestNotifyEventPublisherShape(t *testing.T) {
	hub := &fakeNotifyHub{}
	pub := notifyEventPublisher{inner: hub}

	readAt := time.Date(2026, 11, 27, 12, 30, 0, 0, time.UTC)
	n := notify.NotificationDTO{
		ID:        "01962000-0000-7000-8000-00000000000a",
		Type:      notify.TypeReminderDue,
		Title:     "开会提醒",
		Body:      "15:00 三楼会议室",
		Data:      map[string]any{"reminder_id": "r-1"},
		ReadAt:    &readAt,
		CreatedAt: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC),
	}
	if err := pub.PublishNotificationReceived(context.Background(), "user-1", n); err != nil {
		t.Fatal(err)
	}

	if len(hub.events) != 1 || hub.events[0] != "notification.received" {
		t.Fatalf("事件名应为 notification.received，got %v", hub.events)
	}
	if len(hub.userIDs) != 1 || hub.userIDs[0] != "user-1" {
		t.Fatalf("应发给目标用户：%v", hub.userIDs)
	}

	// 数据只有 notification 一个键，内层字段与契约 Notification 一致
	raw, err := json.Marshal(hub.datas[0])
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope) != 1 {
		t.Fatalf("事件数据应只有 notification 一个键：%s", raw)
	}
	inner, ok := envelope["notification"]
	if !ok {
		t.Fatalf("事件数据缺 notification 键：%s", raw)
	}
	var obj map[string]any
	if err := json.Unmarshal(inner, &obj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "type", "title", "body", "data", "read_at", "created_at"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("通知对象缺字段 %s：%s", key, inner)
		}
	}
	if obj["id"] != n.ID || obj["title"] != n.Title || obj["type"] != string(notify.TypeReminderDue) {
		t.Fatalf("通知对象内容不对：%s", inner)
	}
}

// TestNotifyUnreadEventNullData 无附加数据时 data 输出 null 而不是缺键：
// 契约规定 data 字段恒存在（object 或 null）。
func TestNotifyUnreadEventNullData(t *testing.T) {
	hub := &fakeNotifyHub{}
	pub := notifyEventPublisher{inner: hub}
	n := notify.NotificationDTO{
		ID:        "01962000-0000-7000-8000-00000000000b",
		Type:      notify.TypeSystem,
		Title:     "系统通知",
		Body:      "",
		Data:      nil,
		CreatedAt: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC),
	}
	if err := pub.PublishNotificationReceived(context.Background(), "user-1", n); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hub.datas[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" || len(raw) == 0 {
		t.Fatal("事件数据不应为空")
	}
	if !strings.Contains(string(raw), `"data":null`) {
		t.Fatalf("无附加数据时 data 应为 null：%s", raw)
	}
}
