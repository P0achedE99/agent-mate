package tool

import (
	"testing"

	"github.com/rs/zerolog"
)

// newNopLogger 测试用的空日志器。
func newNopLogger(t *testing.T) zerolog.Logger {
	t.Helper()
	return zerolog.Nop()
}
