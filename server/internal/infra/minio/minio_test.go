package miniox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// s3Stub 是最小化的 S3 假服务：只实现探活与建桶路径上的动作
// （GetBucketLocation、HEAD 桶 = BucketExists、PUT 桶 = MakeBucket、
// GET 根 = ListBuckets）。签名不校验——单元测试只关心客户端调了哪个
// 端点、拿到什么状态码，这样才能验证探活不再依赖「列出所有桶」权限。
type s3Stub struct {
	headBucket  int // HEAD /<bucket> 的状态码
	putBucket   int // PUT /<bucket> 的状态码
	listBuckets int // GET /（列出所有桶）的状态码
	calls       map[string]int
}

func (s *s3Stub) serve(bucket string) *httptest.Server {
	s.calls = map[string]int{"head": 0, "put": 0, "list": 0}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// minio-go 的桶请求带尾斜杠、位置查询带参数，归一化后再分派
		path := strings.TrimSuffix(r.URL.Path, "/")
		w.Header().Set("Content-Type", "application/xml")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			s.calls["list"]++
			w.WriteHeader(s.listBuckets)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><ListAllMyBucketsResult/>`))
		case r.Method == http.MethodGet && path == "/"+bucket && strings.Contains(r.URL.RawQuery, "location"):
			// BucketExists 先问桶位置（GetBucketLocation）；答了它才会去 HeadBucket
			s.calls["location"]++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`))
		case r.Method == http.MethodHead && path == "/"+bucket:
			s.calls["head"]++
			w.WriteHeader(s.headBucket)
		case r.Method == http.MethodPut && path == "/"+bucket:
			s.calls["put"]++
			w.WriteHeader(s.putBucket)
		default:
			http.Error(w, "stub: unexpected request", http.StatusBadRequest)
		}
	}))
}

func stubCfg(ts *httptest.Server, bucket string) config.OSSConfig {
	return config.OSSConfig{
		Endpoint:  strings.TrimPrefix(ts.URL, "http://"),
		AccessKey: "unit-test-access",
		SecretKey: "unit-test-secret",
		Bucket:    bucket,
		UseSSL:    false,
	}
}

func stubClient(ts *httptest.Server) *minio.Client {
	client, err := minio.New(strings.TrimPrefix(ts.URL, "http://"), &minio.Options{})
	if err != nil {
		panic(err)
	}
	return client
}

// 探活只看配置里的那个桶：即使「列出所有桶」被拒绝（专用单桶密钥没有
// s3:ListAllMyBuckets 权限），New 也必须成功，且全程不打 ListBuckets。
func TestNewProbeWorksWithSingleBucketKey(t *testing.T) {
	const bucket = "agentmate"
	stub := &s3Stub{headBucket: http.StatusOK, putBucket: http.StatusForbidden, listBuckets: http.StatusForbidden}
	ts := stub.serve(bucket)
	defer ts.Close()

	client, err := New(stubCfg(ts, bucket), zerolog.Nop())
	if err != nil {
		t.Fatalf("单桶专用密钥应能通过探活启动: %v", err)
	}
	if client == nil {
		t.Fatal("探活通过应返回客户端实例")
	}
	if stub.calls["list"] != 0 {
		t.Fatalf("探活不应调用 ListBuckets，实际调了 %d 次", stub.calls["list"])
	}
	if stub.calls["head"] == 0 {
		t.Fatal("探活应对配置的桶做 HeadBucket")
	}
}

// 桶探测拿到的是其他错误（如 500）时必须让启动失败，不能吞掉。
func TestNewFailsWhenBucketProbeErrors(t *testing.T) {
	const bucket = "agentmate"
	stub := &s3Stub{headBucket: http.StatusInternalServerError, putBucket: http.StatusOK, listBuckets: http.StatusOK}
	ts := stub.serve(bucket)
	defer ts.Close()

	if _, err := New(stubCfg(ts, bucket), zerolog.Nop()); err == nil {
		t.Fatal("桶探测报错时 New 应返回错误")
	}
}

// 桶不存在且密钥有权建桶：创建成功。
func TestEnsureBucketCreatesWhenPermitted(t *testing.T) {
	const bucket = "agentmate"
	stub := &s3Stub{headBucket: http.StatusNotFound, putBucket: http.StatusOK, listBuckets: http.StatusOK}
	ts := stub.serve(bucket)
	defer ts.Close()

	if err := EnsureBucket(context.Background(), stubClient(ts), bucket, zerolog.Nop()); err != nil {
		t.Fatalf("有权建桶时应创建成功: %v", err)
	}
	if stub.calls["put"] == 0 {
		t.Fatal("应发起建桶请求")
	}
}

// 桶不存在且密钥无权建桶：错误信息必须指路管理员，只带桶名，不带密钥。
func TestEnsureBucketDeniedCreationGuidesAdmin(t *testing.T) {
	const bucket = "agentmate"
	stub := &s3Stub{headBucket: http.StatusNotFound, putBucket: http.StatusForbidden, listBuckets: http.StatusOK}
	ts := stub.serve(bucket)
	defer ts.Close()

	err := EnsureBucket(context.Background(), stubClient(ts), bucket, zerolog.Nop())
	if err == nil {
		t.Fatal("无权建桶时应返回错误")
	}
	msg := err.Error()
	// 桶名嵌在「桶 <名> 不存在」里，中间短语按固定口径断言
	for _, want := range []string{"不存在，且当前密钥无权创建", "请先用管理员建桶", bucket} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误信息应包含 %q，实际: %s", want, msg)
		}
	}
	// 密钥纪律：报错绝不携带密钥值
	if strings.Contains(msg, "unit-test-secret") || strings.Contains(msg, "unit-test-access") {
		t.Errorf("错误信息不得包含密钥值: %s", msg)
	}
}

// 建桶请求因其他原因失败（如 500）：走通用报错，不冒充「无权创建」。
func TestEnsureBucketOtherCreateErrorWrapped(t *testing.T) {
	const bucket = "agentmate"
	stub := &s3Stub{headBucket: http.StatusNotFound, putBucket: http.StatusInternalServerError, listBuckets: http.StatusOK}
	ts := stub.serve(bucket)
	defer ts.Close()

	err := EnsureBucket(context.Background(), stubClient(ts), bucket, zerolog.Nop())
	if err == nil {
		t.Fatal("建桶失败应返回错误")
	}
	if strings.Contains(err.Error(), "无权创建") {
		t.Errorf("非拒绝类失败不应报成无权创建: %s", err.Error())
	}
	if !strings.Contains(err.Error(), bucket) {
		t.Errorf("错误信息应带桶名: %s", err.Error())
	}
}

// 桶已存在：幂等返回 nil，不发建桶请求。
func TestEnsureBucketExistsNoCreateAttempt(t *testing.T) {
	const bucket = "agentmate"
	stub := &s3Stub{headBucket: http.StatusOK, putBucket: http.StatusInternalServerError, listBuckets: http.StatusOK}
	ts := stub.serve(bucket)
	defer ts.Close()

	if err := EnsureBucket(context.Background(), stubClient(ts), bucket, zerolog.Nop()); err != nil {
		t.Fatalf("桶已存在时应直接通过: %v", err)
	}
	if stub.calls["put"] != 0 {
		t.Fatalf("桶已存在不应发起建桶请求，实际 %d 次", stub.calls["put"])
	}
}

// 健康检查：桶可达通过、探测报错返回错误。
func TestHealthCheckBucketProbe(t *testing.T) {
	const bucket = "agentmate"
	for _, tc := range []struct {
		name    string
		head    int
		wantErr bool
	}{
		{"桶可达", http.StatusOK, false},
		{"探测报错", http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &s3Stub{headBucket: tc.head, putBucket: http.StatusOK, listBuckets: http.StatusOK}
			ts := stub.serve(bucket)
			defer ts.Close()

			err := HealthCheck(context.Background(), stubClient(ts), bucket)
			if (err != nil) != tc.wantErr {
				t.Fatalf("HealthCheck 期望报错=%v，实际: %v", tc.wantErr, err)
			}
		})
	}
}
