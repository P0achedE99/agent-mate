package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func ptr[T any](v T) *T { return &v }

type fakeToolStore struct{ store }

func (f fakeToolStore) ListForExport(context.Context, string) ([]Tool, error) {
	enc := "encrypted-api-key-ciphertext"
	staticKey := "STATIC-THIRD-PARTY-CREDENTIAL-VALUE"
	return []Tool{{
		ID: "t-1", UserID: "u-1", Name: "weather", DisplayName: "天气", Kind: "http",
		APIKeyEncrypted: &enc, APIKeyMasked: ptr("sk****ab"),
		Definition: ToolDefinition{
			BaseURL: "https://api.weather.example",
			Method:  "GET",
			Path:    "/v1/weather",
			Headers: []KVPair{{Name: "X-API-Key", Value: staticKey}, {Name: "Accept", Value: "application/json"}},
			Query:   []KVPair{{Name: "apikey", Value: staticKey}, {Name: "city", Value: "北京"}},
		},
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}}, nil
}

func (f fakeToolStore) DeleteAllByUser(context.Context, string) (int64, error) {
	return 0, nil
}

func TestToolExportStripsAPIKey(t *testing.T) {
	s := NewService(fakeToolStore{}, nil, zerolog.Nop())
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	norm := strings.ReplaceAll(strings.ToLower(string(raw)), "_", "")
	for _, banned := range []string{"apikeyencrypted", "encrypted-api-key-ciphertext", "static-third-party-credential-value"} {
		if strings.Contains(norm, banned) {
			t.Fatalf("导出不应包含 %s：%s", banned, raw)
		}
	}
	// 疑似凭据的静态值被「已省略」占位，键名与非敏感值照常
	if !strings.Contains(string(raw), "已省略") {
		t.Fatal("疑似凭据的静态值应被占位")
	}
	if !strings.Contains(string(raw), "application/json") || !strings.Contains(string(raw), "北京") {
		t.Fatal("非敏感静态值应照常导出")
	}
	if !strings.Contains(string(raw), "api_key_masked") {
		t.Fatal("掩码应保留")
	}
}
