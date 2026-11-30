package registry

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
)

// TestKnowledgeEventPublisherShape 发布器把文档进度包装成契约的
// knowledge_document.updated 事件：数据形状 {"document": <文档对象>}
// （契约 KnowledgeDocumentUpdatedEventData），内层字段与契约
// KnowledgeDocument 的 JSON 名一一对应。网站客户端按 data.document
// 解析，发布扁平对象会让它拿到 undefined 抛 TypeError 并断开整条
// 同步连接——这条用例钉住包装形状防止再漂移。
func TestKnowledgeEventPublisherShape(t *testing.T) {
	hub := &fakeNotifyHub{}
	pub := knowledgeEventPublisher{inner: hub}

	doc := knowledge.KnowledgeDocumentDTO{
		ID:              "01962000-0000-7000-8000-00000000000c",
		KnowledgeBaseID: "01962000-0000-7000-8000-00000000000d",
		Title:           "接入指南",
		SourceType:      "upload",
		SourceURL:       nil,
		FileID:          nil,
		Filename:        "guide.md",
		ContentType:     "text/markdown",
		SizeBytes:       1024,
		Kind:            "document",
		Status:          "processing",
		Stage:           strPtr("chunking"),
		Progress:        40,
		ErrorCode:       nil,
		ErrorMessage:    nil,
		OCRApplied:      false,
		PageCount:       1,
		ChunkCount:      0,
		TokenCount:      0,
		CharCount:       2048,
		Attempts:        1,
		CreatedAt:       time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC),
		UpdatedAt:       time.Date(2026, 11, 27, 12, 1, 0, 0, time.UTC),
		ProcessedAt:     nil,
	}
	if err := pub.PublishDocumentUpdated(context.Background(), "user-1", doc); err != nil {
		t.Fatal(err)
	}

	if len(hub.events) != 1 || hub.events[0] != "knowledge_document.updated" {
		t.Fatalf("事件名应为 knowledge_document.updated，got %v", hub.events)
	}
	if len(hub.userIDs) != 1 || hub.userIDs[0] != "user-1" {
		t.Fatalf("应发给文档所属用户：%v", hub.userIDs)
	}

	// 数据只有 document 一个键，内层字段覆盖契约 KnowledgeDocument 的全部必填项
	raw, err := json.Marshal(hub.datas[0])
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope) != 1 {
		t.Fatalf("事件数据应只有 document 一个键：%s", raw)
	}
	inner, ok := envelope["document"]
	if !ok {
		t.Fatalf("事件数据缺 document 键：%s", raw)
	}
	var obj map[string]any
	if err := json.Unmarshal(inner, &obj); err != nil {
		t.Fatal(err)
	}
	// 契约 required 列表：id, knowledge_base_id, title, source_type, filename,
	// content_type, size_bytes, kind, status, progress, ocr_applied, page_count,
	// chunk_count, token_count, char_count, attempts, created_at, updated_at
	for _, key := range []string{
		"id", "knowledge_base_id", "title", "source_type", "filename",
		"content_type", "size_bytes", "kind", "status", "progress",
		"ocr_applied", "page_count", "chunk_count", "token_count",
		"char_count", "attempts", "created_at", "updated_at",
	} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("文档对象缺契约必填字段 %s：%s", key, inner)
		}
	}
	if obj["id"] != doc.ID || obj["status"] != doc.Status {
		t.Fatalf("文档对象内容不对：%s", inner)
	}
	if obj["progress"] != float64(doc.Progress) {
		t.Fatalf("进度字段不对：%s", inner)
	}
}

// strPtr 是测试里造可空字符串字段的小工具。
func strPtr(s string) *string { return &s }
