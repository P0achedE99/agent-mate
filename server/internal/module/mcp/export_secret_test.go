package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func mcpPtr[T any](v T) *T { return &v }

type fakeMcpStore struct{ store }

func (f fakeMcpStore) ListForExport(context.Context, string) ([]McpServer, error) {
	enc := "encrypted-auth-header-ciphertext"
	return []McpServer{{
		ID: "m-1", UserID: "u-1", Name: "files", Transport: "http", URL: "https://mcp.example.com",
		AuthHeaderEncrypted: &enc, AuthHeaderMasked: mcpPtr("Bear****ab"),
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}}, nil
}

func (f fakeMcpStore) DeleteAllByUser(context.Context, string) (int64, error) {
	return 0, nil
}

// TestMcpExportStripsAuthHeader（P2-K）：真实导出器 + 带鉴权头密文的夹具。
func TestMcpExportStripsAuthHeader(t *testing.T) {
	s := NewService(fakeMcpStore{}, nil, zerolog.Nop())
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	norm := strings.ReplaceAll(strings.ToLower(string(raw)), "_", "")
	for _, banned := range []string{"authheaderencrypted", "encrypted-auth-header-ciphertext"} {
		if strings.Contains(norm, banned) {
			t.Fatalf("导出不应包含 %s：%s", banned, raw)
		}
	}
	if !strings.Contains(string(raw), "auth_header_masked") {
		t.Fatal("掩码应保留")
	}
}
