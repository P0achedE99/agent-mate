package database

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 出错与慢查询的日志不得携带参数值：断言输出里不含测试用的假值，
// 且包含脱敏后的 SQL、耗时、行数与错误类别。

func newCaptureLogger() (GormLogger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	log := zerolog.New(buf).With().Timestamp().Logger()
	return NewGormLogger(log).LogMode(gormlogger.Warn).(GormLogger), buf
}

func TestTraceErrorRedactsAndStructured(t *testing.T) {
	l, buf := newCaptureLogger()

	// SQL 文本里已经嵌了值（防御性脱敏场景）：假值必须被替换掉
	sql := "UPDATE users SET nickname = '机密昵称', age = 99 WHERE id = 42 AND email = 'a@b.com'"
	l.Trace(context.Background(), time.Now().Add(-10*time.Millisecond),
		func() (string, int64) { return sql, 3 },
		errors.New("ERROR: duplicate key value violates unique constraint (SQLSTATE 23505)"))

	out := buf.String()
	for _, secret := range []string{"机密昵称", "99", "a@b.com"} {
		if strings.Contains(out, secret) {
			t.Fatalf("输出不得包含参数值 %q: %s", secret, out)
		}
	}
	for _, want := range []string{`"rows":3`, `"error_class":"SQLSTATE 23505"`, "SQL 执行失败", "UPDATE users SET nickname = '?", "elapsed_ms"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %s: %s", want, out)
		}
	}
}

// record not found 不算错误，不输出。
func TestTraceRecordNotFoundQuiet(t *testing.T) {
	l, buf := newCaptureLogger()
	l.Trace(context.Background(), time.Now(),
		func() (string, int64) { return "SELECT * FROM users WHERE id = ?", 0 },
		gorm.ErrRecordNotFound)
	if buf.Len() != 0 {
		t.Fatalf("record not found 不应输出: %s", buf.String())
	}
}

// 慢查询：按 WARN 记脱敏 SQL 与耗时；正常查询不输出。
func TestTraceSlowAndNormal(t *testing.T) {
	l, buf := newCaptureLogger()
	l.Trace(context.Background(), time.Now().Add(-300*time.Millisecond),
		func() (string, int64) { return "SELECT * FROM messages WHERE conversation_id = '敏感会话'", 12 },
		nil)
	out := buf.String()
	if !strings.Contains(out, "慢查询") || !strings.Contains(out, `"rows":12`) {
		t.Fatalf("慢查询应输出: %s", out)
	}
	if strings.Contains(out, "敏感会话") {
		t.Fatalf("慢查询日志不得包含字面量值: %s", out)
	}

	buf.Reset()
	l.Trace(context.Background(), time.Now(),
		func() (string, int64) { return "SELECT 1", 1 }, nil)
	if buf.Len() != 0 {
		t.Fatalf("正常查询不应输出: %s", buf.String())
	}
}

// 脱敏函数本身：字符串与数字字面量替换成占位符，表名列名保留。
func TestRedactSQL(t *testing.T) {
	got := redactSQL("SELECT * FROM t WHERE a = 'it''s' AND b = 123 AND c LIKE '%x%' LIMIT 20")
	for _, secret := range []string{"it''s", "123", "%x%", "20"} {
		if strings.Contains(got, secret) {
			t.Fatalf("应脱敏 %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "SELECT * FROM t WHERE a = '? AND b = ? AND c LIKE '? LIMIT ?") {
		t.Fatalf("脱敏结果形状不对: %s", got)
	}
}

// 错误类别：无 SQLSTATE 时只留首段消息，不带数据详情。
func TestErrorClass(t *testing.T) {
	if got := errorClass(errors.New("pq: duplicate key (SQLSTATE 23505)")); got != "SQLSTATE 23505" {
		t.Fatalf("应提取 SQLSTATE: %q", got)
	}
	if got := errorClass(errors.New("some failure (key=a@b.com)")); strings.Contains(got, "a@b.com") {
		t.Fatalf("错误类别不得带数据值: %q", got)
	}
}
