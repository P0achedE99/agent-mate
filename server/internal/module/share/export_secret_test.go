package share

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

type fakeShareStore struct{ repo }

func (f fakeShareStore) ListForExport(context.Context, string) ([]Share, error) {
	now := time.Now()
	return []Share{{
		ID: "s-1", ConversationID: "c-1", UserID: "u-1",
		TokenHash: "6d3c9f...token-hash-hex-value-64-chars", CreatedAt: now,
	}}, nil
}

func (f fakeShareStore) DeleteAllByUser(context.Context, string) (int64, error) {
	return 0, nil
}

func (f fakeShareStore) RevokeAllForUser(context.Context, string, time.Time) (int64, error) {
	return 0, nil
}

// TestShareExportStripsToken（P2-K）：分享令牌只存哈希，导出连哈希都不给。
func TestShareExportStripsToken(t *testing.T) {
	s := NewService(fakeShareStore{}, nil, nil, nil, zerolog.Nop())
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	norm := strings.ReplaceAll(strings.ToLower(string(raw)), "_", "")
	for _, banned := range []string{"tokenhash", "6d3c9f", "token-hash-hex-value"} {
		if strings.Contains(norm, banned) {
			t.Fatalf("导出不应包含 %s：%s", banned, raw)
		}
	}
}
