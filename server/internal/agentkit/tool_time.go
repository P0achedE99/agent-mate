package agentkit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 内嵌时区数据库：Windows 与精简容器里没有系统 tz 数据库，
// 不内嵌的话 time.LoadLocation 对 "Asia/Shanghai" 之类会直接失败。
import _ "time/tzdata"

// defaultTimezone 是时间工具的默认时区。
const defaultTimezone = "Asia/Shanghai"

type timeTool struct{}

// NewTimeTool 构造内置的 get_current_time 工具。
func NewTimeTool() Tool { return &timeTool{} }

func (t *timeTool) Name() string { return "get_current_time" }

func (t *timeTool) Description() string {
	return "获取当前时间。当用户询问现在几点、今天日期、星期几等与当前时间有关的问题时使用。" +
		"可选参数 timezone 是 IANA 时区名（例如 Asia/Shanghai），默认为 Asia/Shanghai。"
}

func (t *timeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"timezone":{"type":"string","description":"IANA 时区名，例如 Asia/Shanghai、America/New_York"}}}`)
}

func (t *timeTool) Sensitive() bool { return false }

func (t *timeTool) Execute(_ context.Context, args json.RawMessage) (ToolResult, error) {
	var a struct {
		TimeZone string `json:"timezone"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return ToolResult{}, fmt.Errorf("参数解析失败：参数需要是 JSON 对象，timezone 是可选的字符串")
		}
	}
	tz := strings.TrimSpace(a.TimeZone)
	if tz == "" {
		tz = defaultTimezone
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return ToolResult{}, fmt.Errorf("时区“%s”无法识别，请提供 IANA 时区名，例如 Asia/Shanghai", tz)
	}
	now := time.Now().In(loc)
	part := chineseDaypart(now)
	content := fmt.Sprintf("当前时间：%s\n星期：%s\n时段：%s", now.Format(time.RFC3339), chineseWeekday(now.Weekday()), part)
	summary := fmt.Sprintf("%s（%s，%s）", now.Format("2006-01-02 15:04"), chineseWeekday(now.Weekday()), part)
	return ToolResult{Content: content, Summary: summary}, nil
}

func chineseWeekday(w time.Weekday) string {
	names := [7]string{"星期日", "星期一", "星期二", "星期三", "星期四", "星期五", "星期六"}
	return names[int(w)]
}

func chineseDaypart(t time.Time) string {
	if t.Hour() < 12 {
		return "上午"
	}
	return "下午"
}
