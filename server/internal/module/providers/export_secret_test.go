package providers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func provPtr[T any](v T) *T { return &v }

type fakeProvStore struct{ store }

func (f fakeProvStore) ListForExport(context.Context, string) ([]Provider, error) {
	return []Provider{{
		ID: "p-1", UserID: userIDPtr("u-1"), Name: "openai 中转", Type: "openai_compatible",
		BaseURL:         "https://api.example.com/v1",
		APIKeyEncrypted: "encrypted-provider-key-ciphertext",
		APIKeyMasked:    "sk****cd",
		Models:          ModelList{{ID: "gpt-4o", Capabilities: []string{"chat"}}},
		CreatedAt:       time.Now(), UpdatedAt: time.Now(),
	}}, nil
}

func (f fakeProvStore) DeleteAllByUser(context.Context, string) (int64, error) {
	return 0, nil
}

// TestProvidersExportStripsAPIKey（P2-K）：真实导出器 + 带 API Key 密文夹具。
func TestProvidersExportStripsAPIKey(t *testing.T) {
	s := NewService(fakeProvStore{}, nil, nil, zerolog.Nop())
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	norm := strings.ReplaceAll(strings.ToLower(string(raw)), "_", "")
	for _, banned := range []string{"apikeyencrypted", "encrypted-provider-key-ciphertext"} {
		if strings.Contains(norm, banned) {
			t.Fatalf("导出不应包含 %s：%s", banned, raw)
		}
	}
	if !strings.Contains(string(raw), "api_key_masked") {
		t.Fatal("掩码应保留")
	}
}
