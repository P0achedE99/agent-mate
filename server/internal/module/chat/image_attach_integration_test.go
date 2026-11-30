package chat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"bufio"
	"net/http/httptest"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/migrations"
	"github.com/gin-gonic/gin"
)

// P1-2 集成测试：带图发消息时，本轮的图片必须以内容块的形式发给模型。
// 经真实的文件模块（MinIO + files 表）走完 上传 → 预签名 → 下载 → data URI
// 全链路；模型用脚本化假实现捕获收到的请求上下文。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_chat?sslmode=disable' \
//	  go test ./internal/module/chat -run TestRealImageAttachmentReachesModel
//
// 依赖开发依赖栈的 MinIO（127.0.0.1:9100，桶 agentmate）。

// 1x1 像素的合法 PNG。
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func TestRealImageAttachmentReachesModel(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过图片附件集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	// 真实文件模块：MinIO（开发依赖栈）+ files 表
	cli, err := minio.New("127.0.0.1:9100", &minio.Options{
		Creds:  credentials.NewStaticV4("agentmate", "agentmatedev", ""),
		Secure: false,
	})
	if err != nil {
		t.Fatalf("构造 MinIO 客户端失败: %v", err)
	}
	container := &app.Container{
		DB:     db,
		OSS:    cli,
		Bucket: "agentmate",
		Cfg:    &config.Config{OSS: config.OSSConfig{Endpoint: "127.0.0.1:9100"}},
		Logger: zerolog.Nop(),
	}
	fileSvc := file.NewService(container)

	png, err := base64.StdEncoding.DecodeString(tinyPNG)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fi, err := fileSvc.SaveBytes(ctx, intUser, "image", "pixel.png", png)
	if err != nil {
		t.Fatalf("上传测试图片失败: %v", err)
	}
	t.Cleanup(func() { _ = fileSvc.Delete(context.Background(), intUser, fi.ID) })

	// 会话服务：文件网关接真实文件模块（归属校验、预签名都由它完成）
	gin.SetMode(gin.TestMode)
	_, ag, ch, _, mq := defaultFakes()
	hub := NewEventHub(nil, zerolog.Nop())
	model := &fakeModel{usage: llmTypesUsage(5, 5)}
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("看到图了吗")}}
	svc := NewService(NewRepo(db), ag, ch, fileChatGateway{inner: fileSvc}, hub, nil, mq, nil, nil, zerolog.Nop(), nil)
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	conv, err := svc.Create(ctx, intUser, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	engine := gin.New()
	if err := NewHandler(svc, intVerifier{}, zerolog.Nop()).Mount(engine.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(engine)
	t.Cleanup(ts.Close)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/conversations/"+conv.ID+"/messages",
		strings.NewReader(`{"content":"这张图上是什么","attachment_ids":["`+fi.ID+`"]}`))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer int-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	s := &sseStream{resp: resp, rd: bufio.NewReader(resp.Body)}
	s.readUntil(t, "message.done")

	// 模型收到的上下文：本轮用户消息必须带图片内容块（data URI）
	seen := model.lastSeenMsgs()
	if len(seen) == 0 {
		t.Fatal("模型应收到上下文")
	}
	last := seen[len(seen)-1]
	if last.Role != llmtypes.RoleUser {
		t.Fatalf("最后一条应是本轮用户消息: %+v", last.Role)
	}
	hasImage := false
	for _, b := range last.Blocks {
		if b.Type == llmtypes.BlockTypeImageURL && strings.HasPrefix(b.ImageURL.URL, "data:image/") {
			hasImage = true
		}
	}
	if !hasImage {
		b, _ := json.Marshal(last)
		t.Fatalf("本轮用户消息应带图片内容块: %s", b)
	}
	_ = http.StatusOK
}

// fileChatGateway 把真实文件模块的 service 适配成 chat.FileGateway
// （形状与 registry/chat.go 里的适配一致，供集成测试使用）。
type fileChatGateway struct{ inner file.Service }

func (g fileChatGateway) Get(ctx context.Context, userID, fileID string) (*FileMeta, error) {
	fi, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &FileMeta{ID: fi.ID, FileName: fi.FileName, MimeType: fi.MimeType,
		SizeBytes: fi.SizeBytes, Purpose: fi.Purpose}, nil
}

func (g fileChatGateway) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error) {
	info, err := g.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return "", err
	}
	return info.URL, nil
}

// ExpiryOf 实现 chat.FileGateway（形状与 registry/chat.go 的适配一致）。
func (g fileChatGateway) ExpiryOf(ctx context.Context, userID string, fileIDs []string) (map[string]FileExpiry, error) {
	m, err := g.inner.ExpiryOf(ctx, userID, fileIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]FileExpiry, len(m))
	for id, e := range m {
		out[id] = FileExpiry{ExpiresAt: e.ExpiresAt, ExpiredAt: e.ExpiredAt}
	}
	return out, nil
}
