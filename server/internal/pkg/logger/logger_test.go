package logger

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestNewValid(t *testing.T) {
	for _, tc := range []struct {
		level, format string
		want          zerolog.Level
	}{
		{"debug", "json", zerolog.DebugLevel},
		{"info", "text", zerolog.InfoLevel},
		{"warn", "console", zerolog.WarnLevel},
		{"error", "json", zerolog.ErrorLevel},
		{"", "text", zerolog.InfoLevel},
	} {
		var buf bytes.Buffer
		l, err := newWriter(&buf, tc.level, tc.format)
		if err != nil {
			t.Fatalf("level=%q format=%q: 意外错误 %v", tc.level, tc.format, err)
		}
		if l.GetLevel() != tc.want {
			t.Fatalf("level=%q: 得到 %v，期望 %v", tc.level, l.GetLevel(), tc.want)
		}
	}
}

func TestNewInvalid(t *testing.T) {
	var buf bytes.Buffer
	if _, err := newWriter(&buf, "verbose", "json"); err == nil {
		t.Fatal("未知级别应返回错误")
	}
	if _, err := newWriter(&buf, "info", "xml"); err == nil {
		t.Fatal("未知格式应返回错误")
	}
}

func TestOutputFormats(t *testing.T) {
	var buf bytes.Buffer
	l, err := newWriter(&buf, "info", "json")
	if err != nil {
		t.Fatal(err)
	}
	l.Info().Msg("你好")
	if !strings.Contains(buf.String(), `"level":"info"`) || !strings.Contains(buf.String(), "你好") {
		t.Fatalf("json 输出不符合预期: %s", buf.String())
	}

	buf.Reset()
	l, err = newWriter(&buf, "info", "text")
	if err != nil {
		t.Fatal(err)
	}
	l.Info().Msg("你好")
	if strings.Contains(buf.String(), `"level"`) {
		t.Fatalf("text 输出不应是 json: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "你好") {
		t.Fatalf("text 输出缺消息: %s", buf.String())
	}
}

func TestLevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	l, err := newWriter(&buf, "warn", "json")
	if err != nil {
		t.Fatal(err)
	}
	l.Debug().Msg("调试")
	if buf.Len() != 0 {
		t.Fatalf("warn 级别不应输出 debug 日志: %s", buf.String())
	}
}
