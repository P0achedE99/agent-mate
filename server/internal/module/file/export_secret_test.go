package file

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type fakeFileUserDataRepo struct{}

func (fakeFileUserDataRepo) ListByUser(context.Context, string) ([]File, error) {
	return []File{{
		ID: "f-1", UserID: "u-1", ObjectKey: "uploads/2026/11/secret-object-key-xyz",
		FileName: "report.pdf", MimeType: "application/pdf", SizeBytes: 1024,
		Purpose: "document", CreatedAt: time.Now(),
	}}, nil
}

func (fakeFileUserDataRepo) DeleteAllByUser(context.Context, string) (int64, error) {
	return 0, nil
}

// TestFileExportStripsObjectKey（P2-K）：文件清单导出不包含对象存储内部
// 路径（object_key），只给文件名、大小与用途。
func TestFileExportStripsObjectKey(t *testing.T) {
	s := &service{userRepo: fakeFileUserDataRepo{}}
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	norm := strings.ReplaceAll(strings.ToLower(string(raw)), "_", "")
	for _, banned := range []string{"objectkey", "secret-object-key-xyz"} {
		if strings.Contains(norm, banned) {
			t.Fatalf("文件导出不应包含 %s：%s", banned, raw)
		}
	}
	if !strings.Contains(string(raw), "report.pdf") {
		t.Fatal("文件名应保留")
	}
}
