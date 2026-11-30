package file

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/jwtx"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（含 pgvector 的开发依赖栈镜像）与 MinIO。
// 设置以下环境变量后才会执行，例如：
//
//	AGENTMATE_FILE_TEST_PG_DSN='postgres://agentmate:agentmate_dev@127.0.0.1:5433/agentmate_test_file?sslmode=disable'
//	AGENTMATE_FILE_TEST_MINIO_ENDPOINT='127.0.0.1:9100'
//	go test ./internal/module/file -run Integration
//
// 数据库用专用的 agentmate_test_file（与开发库隔离），不连开发库。
// MinIO 对象键由模块规范定死为 <用户ID>/<用途>/<文件ID>.<扩展名>，
// 测试用专属的固定测试用户 UUID，所有对象都落在这两个前缀之下，
// 测试结束时按前缀清空，保证不留垃圾、也不碰其他用户的对象。
const (
	envPGDSN = "AGENTMATE_FILE_TEST_PG_DSN"
	envMinIO = "AGENTMATE_FILE_TEST_MINIO_ENDPOINT"

	// 本机开发依赖栈的固定账号（与 deploy/devdeps.compose.yml 一致），
	// 仅用于连本地测试 MinIO，不是任何真实密钥
	testMinIOAK = "agentmate"
	testMinIOSK = "agentmatedev"

	testBucket    = "agentmate"
	testUserA     = "01960000-0000-7000-8000-0000000001f1"
	testUserB     = "01960000-0000-7000-8000-0000000001f2"
	testDeviceA   = "01960000-0000-7000-8000-0000000001f3"
	testDeviceB   = "01960000-0000-7000-8000-0000000001f4"
	testJWTSecret = "unit-test-secret-not-a-real-key-32"
)

// envelope 统一响应壳（与 resp.Envelope 对应）。
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// fileJSON 契约 File schema 对应的响应数据形状。
type fileJSON struct {
	ID        string    `json:"id"`
	FileName  string    `json:"file_name"`
	MimeType  string    `json:"mime_type"`
	SizeBytes int64     `json:"size_bytes"`
	Purpose   string    `json:"purpose"`
	CreatedAt time.Time `json:"created_at"`
}

// urlJSON 契约 FileAccessUrl 对应的响应数据形状。
type urlJSON struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

type testEnv struct {
	db     *gorm.DB
	oss    *minio.Client
	svc    Service
	server *httptest.Server
	tokA   string
	tokB   string
}

// setupIntegration 搭建真实依赖的进程内服务；未设环境变量时返回 false 跳过。
func setupIntegration(t *testing.T) *testEnv {
	t.Helper()
	dsn := os.Getenv(envPGDSN)
	ep := os.Getenv(envMinIO)
	if dsn == "" || ep == "" {
		t.Skipf("未设置 %s 与 %s，跳过文件模块集成测试", envPGDSN, envMinIO)
	}

	// 先跑迁移（含 devices、files 表），再经 GORM 连接
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移执行失败: %v", err)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	oss, err := minio.New(ep, &minio.Options{
		Creds: credentials.NewStaticV4(testMinIOAK, testMinIOSK, ""),
	})
	if err != nil {
		t.Fatalf("MinIO 客户端构造失败: %v", err)
	}
	ctx := context.Background()
	if ok, err := oss.BucketExists(ctx, testBucket); err != nil || !ok {
		if err := oss.MakeBucket(ctx, testBucket, minio.MakeBucketOptions{}); err != nil {
			t.Fatalf("确认/创建桶 %s 失败: %v（MinIO 地址 %s）", testBucket, err, ep)
		}
	}

	cfg := &config.Config{OSS: config.OSSConfig{
		Endpoint:  ep,
		AccessKey: testMinIOAK,
		SecretKey: testMinIOSK,
		Bucket:    testBucket,
		// 外部地址跟随环境变量里的地址：换一个端口起的一次性 MinIO 也能跑全量
		ExternalEndpoint: "http://" + ep,
	}}
	container := &app.Container{
		Logger: zerolog.Nop(),
		DB:     db,
		OSS:    oss,
		Bucket: testBucket,
		Cfg:    cfg,
	}

	// 进程内挂载：与 app 装配一致的中间件链（请求 ID）+ 模块路由
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.MaxMultipartMemory = 8 << 20
	engine.Use(func(c *gin.Context) {
		rid := c.GetHeader("X-Request-Id")
		if rid == "" {
			rid = "test-request-id"
		}
		c.Header("X-Request-Id", rid)
		c.Next()
	})

	svc := NewServiceWithChecks(container, intCheckers(db))
	mgr := jwtx.NewManager(testJWTSecret, 15*time.Minute, 30*24*time.Hour)
	verifier := authmw.NewDBVerifier(mgr, db)
	handler := NewHandler(svc, verifier, zerolog.Nop())
	api := engine.Group("/api/v1")
	if err := handler.Mount(api); err != nil {
		t.Fatalf("挂载路由失败: %v", err)
	}

	// 幂等准备两台测试设备（DBVerifier 需要设备未吊销未过期）
	db.Exec(`DELETE FROM devices WHERE user_id IN (?, ?)`, testUserA, testUserB)
	db.Exec(`DELETE FROM files WHERE user_id IN (?, ?)`, testUserA, testUserB)
	insDev := func(id, userID string) {
		if err := db.Exec(
			`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, now())`,
			id, userID, "集成测试设备", "web", "hash-"+id[len(id)-4:], time.Now().UTC().Add(time.Hour),
		).Error; err != nil {
			t.Fatalf("插入测试设备失败: %v", err)
		}
	}
	insDev(testDeviceA, testUserA)
	insDev(testDeviceB, testUserB)

	tokA, _, err := mgr.IssueAccess(testUserA, testDeviceA)
	if err != nil {
		t.Fatalf("签发测试令牌失败: %v", err)
	}
	tokB, _, _ := mgr.IssueAccess(testUserB, testDeviceB)

	e := &testEnv{db: db, oss: oss, svc: svc, tokA: tokA, tokB: tokB}
	e.server = httptest.NewServer(engine)
	t.Cleanup(func() {
		e.server.Close()
		e.cleanupObjects(ctx, t)
		db.Exec(`DELETE FROM devices WHERE user_id IN (?, ?)`, testUserA, testUserB)
		db.Exec(`DELETE FROM files WHERE user_id IN (?, ?)`, testUserA, testUserB)
	})
	return e
}

// cleanupObjects 按 testUserA/B 前缀清空本次测试产生的全部对象。
func (e *testEnv) cleanupObjects(ctx context.Context, t *testing.T) {
	t.Helper()
	for _, prefix := range []string{testUserA + "/", testUserB + "/"} {
		objects := e.oss.ListObjects(ctx, testBucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true})
		for obj := range objects {
			if err := e.oss.RemoveObject(ctx, testBucket, obj.Key, minio.RemoveObjectOptions{}); err != nil {
				t.Logf("清理对象 %s 失败: %v", obj.Key, err)
			}
		}
	}
}

// upload 用 multipart 发一次上传请求，返回状态码与响应壳。
func (e *testEnv) upload(t *testing.T, token, purpose, fileName string, content []byte, path string) (int, envelope) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if purpose != "\x00skip" {
		if err := mw.WriteField("purpose", purpose); err != nil {
			t.Fatalf("写 purpose 失败: %v", err)
		}
	}
	part, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("建 file 字段失败: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("写文件内容失败: %v", err)
	}
	mw.Close()
	return e.do(t, token, http.MethodPost, path, &body, mw.FormDataContentType())
}

// do 发 JSON/表单请求并解析统一响应壳。
func (e *testEnv) do(t *testing.T, token, method, path string, body io.Reader, contentType string) (int, envelope) {
	t.Helper()
	req, err := http.NewRequest(method, e.server.URL+path, body)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("请求 %s %s 失败: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("响应不是合法 JSON（%s %s，HTTP %d）: %v", method, path, res.StatusCode, err)
	}
	return res.StatusCode, env
}

// pngBytes 用标准库编码一张真实 PNG。
func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

// wavBytes 拼一个最小 WAV 头（内容嗅探 audio/wave）。
func wavBytes() []byte {
	return []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00" +
		"\x22\x56\x00\x00\x10\xb1\x02\x00\x04\x00\x10\x00data\x00\x00\x00\x00")
}

func (e *testEnv) mustUploadOK(t *testing.T, token, purpose, fileName string, content []byte) fileJSON {
	t.Helper()
	status, env := e.upload(t, token, purpose, fileName, content, "/api/v1/files")
	if status != http.StatusCreated || env.Code != 0 {
		t.Fatalf("上传 %s 应 201/码0，得到 HTTP %d 码 %d（%s）", fileName, status, env.Code, env.Message)
	}
	var f fileJSON
	if err := json.Unmarshal(env.Data, &f); err != nil {
		t.Fatalf("data 不是 File 形状: %v", err)
	}
	return f
}

// ─── 主流程：上传 → 取地址 → 用地址取回内容 → 删除后取不到 ───

func TestIntegrationLifecycle(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	pic := pngBytes(t, 4, 3)
	f := e.mustUploadOK(t, e.tokA, "image", "pic.png", pic)
	if f.ID == "" || f.MimeType != "image/png" || f.SizeBytes != int64(len(pic)) || f.Purpose != "image" {
		t.Fatalf("元数据不对: %+v", f)
	}
	if f.CreatedAt.IsZero() {
		t.Fatal("created_at 应有值")
	}

	// 取地址：图片缺省 1 小时
	status, env := e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+f.ID+"/url", nil, "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("取地址应 200/码0，得到 HTTP %d 码 %d（%s）", status, env.Code, env.Message)
	}
	var u urlJSON
	if err := json.Unmarshal(env.Data, &u); err != nil {
		t.Fatalf("data 不是 FileAccessUrl 形状: %v", err)
	}
	if u.URL == "" {
		t.Fatal("url 不应为空")
	}
	if ttl := time.Until(u.ExpiresAt); ttl < 50*time.Minute || ttl > time.Hour+time.Minute {
		t.Fatalf("图片地址有效期应约 1 小时，得到 %v", ttl)
	}

	// 用预签名地址直接 GET 取回内容（无鉴权头）
	res, err := http.Get(u.URL)
	if err != nil {
		t.Fatalf("预签名地址请求失败: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("预签名地址应可下载，得到 HTTP %d", res.StatusCode)
	}
	got, _ := io.ReadAll(res.Body)
	if !bytes.Equal(got, pic) {
		t.Fatalf("取回内容不一致: 期望 %d 字节，得到 %d 字节", len(pic), len(got))
	}

	// 非图片用途缺省 10 分钟
	txt := e.mustUploadOK(t, e.tokA, "document", "note.txt", []byte("hello file"))
	_, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+txt.ID+"/url",
		strings.NewReader(`{"expires_in": 300}`), "application/json")
	if env.Code != 0 {
		t.Fatalf("带 expires_in 取地址应成功，得到 %d（%s）", env.Code, env.Message)
	}
	var u2 urlJSON
	_ = json.Unmarshal(env.Data, &u2)
	if ttl := time.Until(u2.ExpiresAt); ttl > 5*time.Minute+time.Minute {
		t.Fatalf("expires_in=300 应生效约 5 分钟，得到 %v", ttl)
	}

	// 删除：先删元数据再删对象
	status, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("删除应 200/码0，得到 HTTP %d 码 %d（%s）", status, env.Code, env.Message)
	}
	if string(env.Data) != "null" {
		t.Fatalf("删除响应 data 应为 null，得到 %s", string(env.Data))
	}
	// 对象应已不存在
	_, err = e.oss.StatObject(ctx, testBucket, testUserA+"/image/"+f.ID+".png", minio.StatObjectOptions{})
	if err == nil {
		t.Fatal("删除后 MinIO 对象应已不存在")
	}
	// 元数据应查不到：再取地址 404
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+f.ID+"/url", nil, "")
	if status != http.StatusNotFound || env.Code != 10004 {
		t.Fatalf("删除后取地址应 404/码10004，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 再删同 ID 也 404
	status, _ = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
	if status != http.StatusNotFound {
		t.Fatalf("重复删除应 404，得到 HTTP %d", status)
	}
}

// ─── 所有权：不能访问别人的文件 ───

func TestIntegrationOwnership(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	pic := pngBytes(t, 2, 2)
	f := e.mustUploadOK(t, e.tokA, "image", "mine.png", pic)

	// B 取 A 的文件地址 → 404
	status, env := e.do(t, e.tokB, http.MethodPost, "/api/v1/files/"+f.ID+"/url", nil, "")
	if status != http.StatusNotFound || env.Code != 10004 {
		t.Fatalf("他人取地址应 404/码10004，得到 HTTP %d 码 %d", status, env.Code)
	}
	// B 删 A 的文件 → 404
	status, env = e.do(t, e.tokB, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
	if status != http.StatusNotFound || env.Code != 10004 {
		t.Fatalf("他人删除应 404/码10004，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 文件仍在：A 自己还能取到地址并下载
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+f.ID+"/url", nil, "")
	if status != http.StatusOK {
		t.Fatalf("本人取地址应成功，得到 HTTP %d（%s）", status, env.Message)
	}
	var u urlJSON
	_ = json.Unmarshal(env.Data, &u)
	res, err := http.Get(u.URL)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("本人应仍能下载: %v HTTP %v", err, res)
	}
	res.Body.Close()
	// B 上传自己的文件不受影响
	e.mustUploadOK(t, e.tokB, "image", "theirs.png", pic)
	_ = ctx
}

// ─── 非法上传拒绝：非法用途、伪装、超限、缺字段、未登录 ───

func TestIntegrationRejects(t *testing.T) {
	e := setupIntegration(t)

	// video 用途只留给服务端生成的成片（SaveBytes），对外上传拒绝 → 422 码 11305
	status, env := e.upload(t, e.tokA, "video", "a.mp4", []byte("x"), "/api/v1/files")
	if status != http.StatusUnprocessableEntity || env.Code != 11305 {
		t.Fatalf("video 用途上传应 422/码11305，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 伪装：.png 扩展名内容是文本 → 400 码 11302
	status, env = e.upload(t, e.tokA, "image", "evil.png", []byte("<html>not a png</html>"), "/api/v1/files")
	if status != http.StatusBadRequest || env.Code != 11302 {
		t.Fatalf("伪装文件应 400/码11302，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 超限：avatar 上限 2MB → 400 码 11300
	oversize := make([]byte, 2<<20+1)
	for i := range oversize {
		oversize[i] = byte(i%251) + 1 // 伪随机二进制，嗅探保持 octet-stream 也无妨，先过大小关
	}
	oversize[0] = 0x89
	copy(oversize[1:], "\x50NG\r\n\x1a\n") // PNG 魔数，确保过了嗅探关后在大小关被拒
	status, env = e.upload(t, e.tokA, "avatar", "big.png", oversize, "/api/v1/files")
	if status != http.StatusBadRequest || env.Code != 11300 {
		t.Fatalf("超限文件应 400/码11300，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 扩展名不在用途范围 → 400 码 11301
	status, env = e.upload(t, e.tokA, "image", "a.pdf", []byte("%PDF-1.4"), "/api/v1/files")
	if status != http.StatusBadRequest || env.Code != 11301 {
		t.Fatalf("越权扩展名应 400/码11301，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 缺 purpose 字段 → 422 码 11305
	status, env = e.upload(t, e.tokA, "\x00skip", "a.png", pngBytes(t, 2, 2), "/api/v1/files")
	if status != http.StatusUnprocessableEntity || env.Code != 11305 {
		t.Fatalf("缺 purpose 应 422/码11305，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 未登录 → 401 码 10002
	status, env = e.upload(t, "", "image", "a.png", pngBytes(t, 2, 2), "/api/v1/files")
	if status != http.StatusUnauthorized || env.Code != 10002 {
		t.Fatalf("未登录应 401/码10002，得到 HTTP %d 码 %d", status, env.Code)
	}
	// file ID 非 UUID → 404 码 10004
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/not-a-uuid/url", nil, "")
	if status != http.StatusNotFound || env.Code != 10004 {
		t.Fatalf("非法 file ID 应 404/码10004，得到 HTTP %d 码 %d", status, env.Code)
	}
	// expires_in 越界 → 422 码 11306
	f := e.mustUploadOK(t, e.tokA, "image", "ok.png", pngBytes(t, 2, 2))
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+f.ID+"/url",
		strings.NewReader(`{"expires_in": 30}`), "application/json")
	if status != http.StatusUnprocessableEntity || env.Code != 11306 {
		t.Fatalf("expires_in=30 应 422/码11306，得到 HTTP %d 码 %d", status, env.Code)
	}
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+f.ID+"/url",
		strings.NewReader(`{"expires_in": 90000}`), "application/json")
	if status != http.StatusUnprocessableEntity || env.Code != 11306 {
		t.Fatalf("expires_in=90000 应 422/码11306，得到 HTTP %d 码 %d", status, env.Code)
	}
	// 请求体不是 JSON → 422 码 11307
	status, env = e.do(t, e.tokA, http.MethodPost, "/api/v1/files/"+f.ID+"/url",
		strings.NewReader("not json"), "application/json")
	if status != http.StatusUnprocessableEntity || env.Code != 11307 {
		t.Fatalf("坏请求体应 422/码11307，得到 HTTP %d 码 %d", status, env.Code)
	}
}

// ─── SaveBytes（供其他模块落盘用）───

func TestIntegrationSaveBytes(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	pic := pngBytes(t, 6, 4)
	info, err := e.svc.SaveBytes(ctx, testUserA, "image", "gen.png", pic)
	if err != nil {
		t.Fatalf("SaveBytes 应成功: %v", err)
	}
	if info.MimeType != "image/png" || info.Width == nil || *info.Width != 6 || info.Height == nil || *info.Height != 4 {
		t.Fatalf("SaveBytes 图片元数据不对: %+v", info)
	}
	// 对象确实在 MinIO
	if _, err := e.oss.StatObject(ctx, testBucket, testUserA+"/image/"+info.ID+".png", minio.StatObjectOptions{}); err != nil {
		t.Fatalf("SaveBytes 对象应存在: %v", err)
	}
	// 音频
	wav := wavBytes()
	ainfo, err := e.svc.SaveBytes(ctx, testUserA, "audio", "tts.wav", wav)
	if err != nil {
		t.Fatalf("SaveBytes 音频应成功: %v", err)
	}
	if ainfo.MimeType != "audio/wav" || ainfo.Width != nil {
		t.Fatalf("音频元数据不对: %+v", ainfo)
	}
	// 非法用途与伪装同样拒绝
	if _, err := e.svc.SaveBytes(ctx, testUserA, "avatar", "x.gif", wav); err == nil {
		t.Fatal("avatar 收 gif 应拒绝")
	}
}

// ─── 40MB 大文件上传的内存验证 ───
// 方法：客户端用管道流式生成 40MB（不整块驻留内存），服务端进程内接收；
// 前后各 GC 后对比 HeapAlloc，若服务实现把文件整个读进内存，
// 堆增长会逼近文件大小（40MB），流式实现应远低于此。

const largeFileSize = 40 << 20

// repeatReader 循环输出 pattern 直到写满 limit 字节（不整体持有内容）。
type repeatReader struct {
	pattern []byte
	remain  int64
	off     int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.remain <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remain {
		n = int(r.remain)
	}
	filled := 0
	for filled < n {
		filled += copy(p[filled:], r.pattern[r.off:])
		r.off = (r.off + filled) % len(r.pattern)
	}
	r.remain -= int64(n)
	return n, nil
}

func heapAfterGC() uint64 {
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// MaxBytesReader 的进程内请求体上限（64MB）：超过即 400/11300 且说明带
// 上限值。流式生成报文，不在内存里整块持有。
func TestIntegrationUploadBodyLimit(t *testing.T) {
	e := setupIntegration(t)

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		var werr error
		defer func() {
			mw.Close()
			if cerr := pw.CloseWithError(werr); cerr != nil {
				t.Logf("关闭管道失败: %v", cerr)
			}
		}()
		if werr = mw.WriteField("purpose", "document"); werr != nil {
			return
		}
		part, cerr := mw.CreateFormFile("file", "big.txt")
		if cerr != nil {
			werr = cerr
			return
		}
		_, werr = io.Copy(part, &repeatReader{pattern: []byte("overflow payload. "), remain: uploadBodyLimit + 1024})
	}()

	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/api/v1/files", pr)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.tokA)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var env envelope
	_ = json.Unmarshal(raw, &env)
	if res.StatusCode != http.StatusBadRequest || env.Code != 11300 {
		t.Fatalf("超过请求体上限应 400/码11300，得到 HTTP %d 码 %d（%s）", res.StatusCode, env.Code, env.Message)
	}
	if !strings.Contains(env.Message, "64") {
		t.Fatalf("超限说明应带上限值 64MB: %q", env.Message)
	}
}

func TestIntegrationLargeFileMemory(t *testing.T) {
	e := setupIntegration(t)

	// 文本模式重复块，保证嗅探为 text/plain（document 用途允许）
	pattern := bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog. "), 1024)

	before := heapAfterGC()

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		var werr error
		defer func() {
			mw.Close()
			if cerr := pw.CloseWithError(werr); cerr != nil {
				t.Logf("关闭管道失败: %v", cerr)
			}
		}()
		if werr = mw.WriteField("purpose", "document"); werr != nil {
			return
		}
		part, cerr := mw.CreateFormFile("file", "big.txt")
		if cerr != nil {
			werr = cerr
			return
		}
		if _, cerr = io.Copy(part, &repeatReader{pattern: pattern, remain: largeFileSize}); cerr != nil {
			werr = cerr
		}
	}()

	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/api/v1/files", pr)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.tokA)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("大文件上传失败: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("大文件上传应 201，得到 HTTP %d: %s", res.StatusCode, string(raw))
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Code != 0 {
		t.Fatalf("大文件上传响应不对: %v %s", err, string(raw))
	}
	var f fileJSON
	_ = json.Unmarshal(env.Data, &f)
	if f.SizeBytes != largeFileSize {
		t.Fatalf("落库大小应为 %d，得到 %d", largeFileSize, f.SizeBytes)
	}

	after := heapAfterGC()
	var delta int64
	if after >= before {
		delta = int64(after - before)
	} else {
		delta = -int64(before - after)
	}
	t.Logf("40MB 上传前后堆增长: %d bytes（%.1f MB）", delta, float64(delta)/1024/1024)
	// 流式实现的上限：给 GC 波动与 8MB multipart 内存缓冲留余量
	if delta > 24<<20 {
		t.Fatalf("堆增长 %d 字节（%.1f MB）超过 24MB，疑似整读内存", delta, float64(delta)/1024/1024)
	}

	// 清理该大对象
	_, _ = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
}
