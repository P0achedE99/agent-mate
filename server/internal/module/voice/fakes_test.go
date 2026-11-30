package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// testKey 测试假密钥：只能用一眼可辨的假值，绝不能是真实密钥。
const testKey = "unit-test-secret"

// fakeResolver 按测试脚本返回渠道，脚本未设置时返回错误。
type fakeResolver struct {
	channel    ResolvedChannel
	err        error
	calls      atomic.Int32
	capability string
}

func (r *fakeResolver) ResolveDefault(_ context.Context, _ string, capability string) (ResolvedChannel, error) {
	r.calls.Add(1)
	r.capability = capability
	if r.err != nil {
		return ResolvedChannel{}, r.err
	}
	return r.channel, nil
}

// fakeUsageSink 收集用量记录供断言。
type fakeUsageSink struct {
	mu      sync.Mutex
	entries []usagex.Entry
}

func (s *fakeUsageSink) Record(_ context.Context, e usagex.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, e)
}

func (s *fakeUsageSink) all() []usagex.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]usagex.Entry(nil), s.entries...)
}

// stubVerifier 永远通过，身份固定为指定用户（与 memory 模块测试同款写法）。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID}, nil
}

// newTestService 构造带假渠道（指向 upstream 假上游）的服务。
func newTestService(resolver ChannelResolver, usage UsageSink) *Service {
	svc := NewService(resolver, usage, zerolog.Nop())
	svc.synthTimeout = 5 * time.Second // 防测试悬挂，单测按需调短
	// 网关默认拨号器拒绝回环地址（SSRF 防护），测试注入普通客户端
	svc.gwHTTP = &http.Client{}
	return svc
}

// newFakeASRServer 起本地假识别网关：校验路径与密钥后回 JSON。
// respStatus 非 2xx 时按该状态码回空体，用于模拟上游故障。
func newFakeASRServer(t *testing.T, respStatus int, respBody string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tools/asr" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(respStatus)
		_, _ = w.Write([]byte(respBody))
	}))
	t.Cleanup(h.Close)
	return h
}

// fakeTTSConn 假合成网关的会话句柄，测试按脚本驱动收发。
type fakeTTSConn struct {
	t      *testing.T
	conn   *websocket.Conn
	ctx    context.Context
	voice  string // 握手查询参数 voice_id
	format string // 握手查询参数 format
}

// readUntilFinishText 读消息直到 finish_text；文本段原样经 onText 回给脚本。
func (s *fakeTTSConn) readUntilFinishText(onText func(text string)) {
	for {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var txt struct {
			Event string `json:"event"`
			Text  string `json:"text"`
		}
		if json.Unmarshal(data, &txt) == nil && txt.Event == "text" {
			if onText != nil {
				onText(txt.Text)
			}
			continue
		}
		var fin struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(data, &fin) == nil && fin.Event == "finish_text" {
			return
		}
	}
}

func (s *fakeTTSConn) sendBinary(data []byte) {
	s.t.Helper()
	wctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if err := s.conn.Write(wctx, websocket.MessageBinary, data); err != nil {
		s.t.Errorf("假网关发送音频帧失败: %v", err)
	}
}

func (s *fakeTTSConn) sendFinishSuccess() {
	s.t.Helper()
	wctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if err := s.conn.Write(wctx, websocket.MessageText, []byte(`{"event":"finish","code":"success"}`)); err != nil {
		s.t.Errorf("假网关发送结束事件失败: %v", err)
	}
}

// newFakeTTSServer 起本地假合成网关：握手校验密钥与查询参数后，
// handle 在会话上按脚本收发。会话结束（含被取消）时回调 onClosed。
func newFakeTTSServer(t *testing.T, handle func(s *fakeTTSConn), onClosed func()) *httptest.Server {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tools/tts" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		fc := &fakeTTSConn{
			t:      t,
			conn:   conn,
			ctx:    r.Context(),
			voice:  r.URL.Query().Get("voice_id"),
			format: r.URL.Query().Get("format"),
		}
		handle(fc)
		if onClosed != nil {
			onClosed()
		}
	}))
	t.Cleanup(h.Close)
	return h
}

// mustOK 断言 err 为 nil，失败时终止测试。
func mustOK(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s不应报错: %v", what, err)
	}
}

// codeOf 取业务错误码，非业务错误返回 -1。
func codeOf(err error) int {
	if err == nil {
		return -1
	}
	return errs.From(err).Code
}

// ---- 测试音频构造 ----

// buildWAV 构造最小合法的 16 位 PCM WAV（16 kHz 单声道，指定秒数）。
func buildWAV(t *testing.T, seconds float64) []byte {
	t.Helper()
	const sampleRate = 16000
	dataLen := int(seconds * sampleRate * 2)
	buf := &bytes.Buffer{}
	buf.WriteString("RIFF")
	mustWrite(t, buf, uint32(36+dataLen)) // RIFF 大小 = 其后全部字节
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	mustWrite(t, buf, uint32(16))           // fmt 块大小
	mustWrite(t, buf, uint16(1))            // 线性 PCM
	mustWrite(t, buf, uint16(1))            // 单声道
	mustWrite(t, buf, uint32(sampleRate))   // 采样率
	mustWrite(t, buf, uint32(sampleRate*2)) // 字节率
	mustWrite(t, buf, uint16(2))            // 块对齐
	mustWrite(t, buf, uint16(16))           // 位深
	buf.WriteString("data")
	mustWrite(t, buf, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	return buf.Bytes()
}

// buildOggOpus 构造最小合法的 Ogg Opus（两页：OpusHead + 一个数据包），
// 第二页 granule 即总采样数。CRC 本模块不校验，填 0。
func buildOggOpus(t *testing.T, totalSamples int64, preSkip uint16) []byte {
	t.Helper()
	head := make([]byte, 19)
	copy(head, "OpusHead")
	head[8] = 1 // 版本
	head[9] = 1 // 声道数
	binary.LittleEndian.PutUint16(head[10:12], preSkip)
	binary.LittleEndian.PutUint32(head[12:16], 48000) // 输入采样率
	page1 := oggPage(t, 0, [][]byte{head})
	payload := bytes.Repeat([]byte{0xFC}, 32)
	page2 := oggPage(t, uint64(totalSamples), [][]byte{payload})
	return append(page1, page2...)
}

// oggPage 构造单页。
func oggPage(t *testing.T, granule uint64, packets [][]byte) []byte {
	t.Helper()
	var payload bytes.Buffer
	segTable := make([]byte, 0, 8)
	for _, p := range packets {
		for len(p) >= 255 {
			segTable = append(segTable, 255)
			payload.Write(p[:255])
			p = p[255:]
		}
		segTable = append(segTable, byte(len(p)))
		payload.Write(p)
	}
	buf := &bytes.Buffer{}
	buf.WriteString("OggS")
	buf.WriteByte(0) // 版本
	buf.WriteByte(0) // 页类型：普通页
	mustWrite(t, buf, granule)
	mustWrite(t, buf, uint32(1)) // 流序号
	mustWrite(t, buf, uint32(0)) // 页序号
	mustWrite(t, buf, uint32(0)) // CRC（不校验）
	buf.WriteByte(byte(len(segTable)))
	buf.Write(segTable)
	buf.Write(payload.Bytes())
	return buf.Bytes()
}

// mustWrite 向缓冲写一个值，失败即终止测试。
func mustWrite(t *testing.T, buf *bytes.Buffer, v any) {
	t.Helper()
	if err := binary.Write(buf, binary.LittleEndian, v); err != nil {
		t.Fatalf("构造测试数据失败: %v", err)
	}
}
