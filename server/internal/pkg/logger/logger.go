// Package logger 是 zerolog 的薄封装：按配置选择输出格式与级别。
package logger

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rs/zerolog"
)

// ParseLevel 把配置里的级别字符串转成 zerolog 级别，未知级别返回错误。
func ParseLevel(level string) (zerolog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "trace":
		return zerolog.TraceLevel, nil
	case "debug":
		return zerolog.DebugLevel, nil
	case "info", "":
		return zerolog.InfoLevel, nil
	case "warn", "warning":
		return zerolog.WarnLevel, nil
	case "error":
		return zerolog.ErrorLevel, nil
	default:
		return zerolog.NoLevel, fmt.Errorf("日志级别 %q 不合法，可选 trace/debug/info/warn/error", level)
	}
}

// New 按配置构造全局使用的 logger。format 支持 json 与 text 两种。
func New(level, format string) (zerolog.Logger, error) {
	return newWriter(os.Stderr, level, format)
}

// newWriter 便于测试：输出目标可替换。
func newWriter(w io.Writer, level, format string) (zerolog.Logger, error) {
	lv, err := ParseLevel(level)
	if err != nil {
		return zerolog.Nop(), err
	}
	// 毫秒精度 RFC3339，标准库里没有这个常量，用格式串表达
	const timeFormatMilli = "2006-01-02T15:04:05.000Z07:00"
	zerolog.TimeFieldFormat = timeFormatMilli
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		return zerolog.New(w).Level(lv).With().Timestamp().Logger(), nil
	case "text", "console", "":
		output := zerolog.ConsoleWriter{Out: w, TimeFormat: timeFormatMilli}
		return zerolog.New(output).Level(lv).With().Timestamp().Logger(), nil
	default:
		return zerolog.Nop(), fmt.Errorf("日志格式 %q 不合法，可选 json/text", format)
	}
}
