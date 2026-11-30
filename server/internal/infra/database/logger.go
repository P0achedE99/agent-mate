package database

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/rs/zerolog"
	gormlogger "gorm.io/gorm/logger"
)

// slowQueryThreshold 是慢查询的判定线：超过后按 WARN 输出。
const slowQueryThreshold = 200 * time.Millisecond

// 字面量脱敏的正则：字符串字面量（含 ” 转义）与数字字面量整体替换成 ?。
// GORM 的 Trace 拿到的是带占位符的 SQL（参数本来就不交给日志器），这里
// 再做一层兜底，避免 SQL 文本里嵌着的常量值（LIKE 模式、默认值等）外泄。
var (
	strLiteralRe = regexp.MustCompile(`'(?:[^']|'')*'`)
	numLiteralRe = regexp.MustCompile(`\b\d+(\.\d+)?\b`)
	// sqlStateRe 从数据库错误里提取状态码做「错误类别」：错误消息的其余
	// 部分可能带数据值（如唯一冲突的 Key (email)=(...)），不能进日志。
	sqlStateRe = regexp.MustCompile(`SQLSTATE \w{5}`)
)

// redactSQL 把 SQL 文本里的字面量替换成占位符。
func redactSQL(sql string) string {
	out := strLiteralRe.ReplaceAllString(sql, `'?`)
	out = numLiteralRe.ReplaceAllString(out, `?`)
	return out
}

// errorClass 提取数据库错误的类别：优先 SQLSTATE 码，否则只留首段消息
// （截到第一个左括号前），避免错误详情里的数据值进日志。
func errorClass(err error) string {
	if err == nil {
		return ""
	}
	if m := sqlStateRe.FindString(err.Error()); m != "" {
		return m
	}
	msg := err.Error()
	for i := 0; i < len(msg); i++ {
		if msg[i] == '(' || msg[i] == ':' {
			return msg[:i]
		}
	}
	if len(msg) > 120 {
		return msg[:120]
	}
	return msg
}

// GormLogger 是 GORM 的自定义日志器：参数一律不输出（不接收也不展开），
// 只记耗时、影响行数、错误类别与脱敏后的 SQL 文本，走 zerolog 结构化日志。
type GormLogger struct {
	log zerolog.Logger
}

// NewGormLogger 构造自定义 GORM 日志器。
func NewGormLogger(log zerolog.Logger) gormlogger.Interface {
	return GormLogger{log: log.With().Str("pkg", "gorm").Logger()}
}

// LogMode 实现 gormlogger.Interface。级别由本日志器按事件性质决定
// （错误 ERROR、慢查询 WARN、其余 TRACE 级丢弃），传入的级别不影响。
func (l GormLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }

// Info、Warn、Error 实现 gormlogger.Interface：GORM 内部的 Printf 风格
// 消息可能带格式化参数（含数据值），一律不输出。
func (GormLogger) Info(context.Context, string, ...any)  {}
func (GormLogger) Warn(context.Context, string, ...any)  {}
func (GormLogger) Error(context.Context, string, ...any) {}

// Trace 实现 gormlogger.Interface。fc 只提供脱敏后的 SQL 与影响行数
// （参数在传入前就被丢弃，本日志器拿不到也绝不展开）：出错与慢查询只记
// 脱敏 SQL、耗时、行数与错误类别，其余查询不记。
func (l GormLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	elapsed := time.Since(begin)
	if err != nil && !errors.Is(err, gormlogger.ErrRecordNotFound) {
		sql, rows := fc()
		l.log.Error().
			Str("sql", redactSQL(sql)).
			Int64("rows", rows).
			Float64("elapsed_ms", float64(elapsed.Microseconds())/1000).
			Str("error_class", errorClass(err)).
			Msg("SQL 执行失败")
		return
	}
	if elapsed > slowQueryThreshold {
		sql, rows := fc()
		l.log.Warn().
			Str("sql", redactSQL(sql)).
			Int64("rows", rows).
			Float64("elapsed_ms", float64(elapsed.Microseconds())/1000).
			Msg("慢查询")
	}
	// 正常查询不输出：访问日志已有请求维度，SQL 全量打点只会制造噪音
}
