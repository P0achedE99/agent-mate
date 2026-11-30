package deepseek

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeTTSConn 假 TTS 服务端的会话句柄，测试用它按脚本驱动收发。
type fakeTTSConn struct {
	t     *testing.T
	conn  *websocket.Conn
	ctx   context.Context
	mu    sync.Mutex
	texts []string // 收到的文本段
}

func (s *fakeTTSConn) sendText(payload string) {
	s.t.Helper()
	wctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	if err := s.conn.Write(wctx, websocket.MessageText, []byte(payload)); err != nil {
		s.t.Errorf("假服务端发送文本失败: %v", err)
	}
}

func (s *fakeTTSConn) sendBinary(data []byte) {
	s.t.Helper()
	wctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	if err := s.conn.Write(wctx, websocket.MessageBinary, data); err != nil {
		s.t.Errorf("假服务端发送音频帧失败: %v", err)
	}
}

// sendFinish 下发结束事件（结束事件是文本消息，音频帧是二进制消息）。
func (s *fakeTTSConn) sendFinish(code, msg string) {
	s.t.Helper()
	data, err := json.Marshal(ttsFinishEvent{Event: "finish", Code: code, Message: msg})
	if err != nil {
		s.t.Fatalf("构造结束事件失败: %v", err)
	}
	s.sendText(string(data))
}

// ping 发标准 ping 帧并等 pong：客户端库在读循环中自动回 pong，超时即失败。
// 注意 coder/websocket 没有后台读循环，pong 只在有人调用 Read 时才被处理，
// 所以先起一个临时读协程再发 ping；协程只可能读到客户端的关闭帧，不影响断言。
func (s *fakeTTSConn) ping() {
	s.t.Helper()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, _, err := s.conn.Read(s.ctx); err != nil {
				return
			}
		}
	}()
	pctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	if err := s.conn.Ping(pctx); err != nil {
		s.t.Errorf("客户端未自动回 pong: %v", err)
	}
}

// readUntilFinishText 读消息直到 finish_text；文本段记录到 texts。
func (s *fakeTTSConn) readUntilFinishText() {
	for {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			return // 客户端关闭或测试结束
		}
		if typ != websocket.MessageText {
			continue
		}
		var txt ttsTextEvent
		if json.Unmarshal(data, &txt) == nil && txt.Event == "text" {
			s.mu.Lock()
			s.texts = append(s.texts, txt.Text)
			s.mu.Unlock()
			continue
		}
		var fin ttsFinishEvent
		if json.Unmarshal(data, &fin) == nil && fin.Event == "finish_text" {
			return
		}
	}
}

func (s *fakeTTSConn) receivedTexts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.texts...)
}

// newTTSServer 起本地假 TTS 服务端。handle 在握手成功后按测试脚本驱动会话。
func newTTSServer(t *testing.T, handle func(s *fakeTTSConn)) *httptest.Server {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tools/tts" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer unit-test-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		if q.Get("voice_id") == "" || q.Get("format") == "" {
			http.Error(w, "missing query", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		handle(&fakeTTSConn{t: t, conn: conn, ctx: r.Context()})
	}))
	t.Cleanup(h.Close)
	return h
}

// streamCollect 收集音频帧的回调闭包，并发安全。
type streamCollect struct {
	mu     sync.Mutex
	frames []StreamFrame
}

func (sc *streamCollect) onAudio(f StreamFrame) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.frames = append(sc.frames, f)
}

func (sc *streamCollect) all() []StreamFrame {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return append([]StreamFrame(nil), sc.frames...)
}

func TestStreamSpeechHappyPath(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText()
		s.sendBinary([]byte("frame-1"))
		s.sendBinary([]byte("frame-2"))
		s.sendFinish("success", "")
	})

	sc := &streamCollect{}
	c := newTestClient(h)
	textCh := make(chan string, 2)
	textCh <- "第一段"
	textCh <- "第二段"
	close(textCh)

	err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, sc.onAudio)
	if err != nil {
		t.Fatalf("正常合成不应报错: %v", err)
	}
	frames := sc.all()
	if len(frames) != 2 || string(frames[0].Data) != "frame-1" || string(frames[1].Data) != "frame-2" {
		t.Fatalf("音频帧收集错误: %+v", frames)
	}
}

func TestStreamSpeechUsage(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText()
		s.sendBinary([]byte("a"))
		s.sendFinish("success", "")
	})
	rec := &recorder{}
	c := newTestClient(h)
	c.observer = rec

	textCh := make(chan string, 1)
	textCh <- "你好abc" // 2+2+3 = 7
	close(textCh)
	if err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {}); err != nil {
		t.Fatalf("正常合成不应报错: %v", err)
	}
	recs := rec.all()
	if len(recs) != 1 || recs[0].BusinessType != BizTTS || recs[0].Quantity != 7 || recs[0].Unit != UnitChars {
		t.Fatalf("用量应按计费字符上报: %+v", recs)
	}
}

func TestStreamSpeechSegmentsAndParams(t *testing.T) {
	var mu sync.Mutex
	var texts []string
	h := newTTSServer(t, func(s *fakeTTSConn) {
		// 逐段读完再收尾
		for {
			typ, data, err := s.conn.Read(s.ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			var txt ttsTextEvent
			if json.Unmarshal(data, &txt) == nil && txt.Event == "text" {
				mu.Lock()
				texts = append(texts, txt.Text)
				mu.Unlock()
				continue
			}
			var fin ttsFinishEvent
			if json.Unmarshal(data, &fin) == nil && fin.Event == "finish_text" {
				break
			}
		}
		s.sendBinary([]byte("x"))
		s.sendFinish("success", "")
	})

	sc := &streamCollect{}
	c := newTestClient(h)
	textCh := make(chan string, 2)
	textCh <- "甲"
	textCh <- "乙"
	close(textCh)
	if err := c.StreamSpeech(context.Background(), StreamOptions{Voice: VoiceTide, Format: AudioOpus}, textCh, sc.onAudio); err != nil {
		t.Fatalf("合成不应报错: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(texts) != 2 || texts[0] != "甲" || texts[1] != "乙" {
		t.Fatalf("分段时间未按序到达: %v", texts)
	}
	if len(sc.all()) != 1 {
		t.Fatalf("音频帧缺失: %+v", sc.all())
	}
}

func TestStreamSpeechPingPong(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText()
		s.ping() // 服务端 ping，等客户端库自动回 pong
		s.sendBinary([]byte("after-ping"))
		s.sendFinish("success", "")
	})

	sc := &streamCollect{}
	c := newTestClient(h)
	textCh := make(chan string, 1)
	textCh <- "文本"
	close(textCh)
	if err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, sc.onAudio); err != nil {
		t.Fatalf("ping/pong 后合成应正常: %v", err)
	}
	if len(sc.all()) != 1 || string(sc.all()[0].Data) != "after-ping" {
		t.Fatalf("ping 后的音频帧缺失: %+v", sc.all())
	}
}

func TestStreamSpeechFinishCodes(t *testing.T) {
	cases := []struct {
		code string
		cat  Category
	}{
		{"invalid_input", CategoryInvalidParams},
		{"content_filter", CategoryModerated},
		{"input_timeout", CategoryTimeout},
		{"service_error", CategoryUpstream},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			h := newTTSServer(t, func(s *fakeTTSConn) {
				s.readUntilFinishText()
				s.sendFinish(tc.code, "出错了")
			})
			c := newTestClient(h)
			textCh := make(chan string, 1)
			textCh <- "文本"
			close(textCh)
			err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {})
			if categoryOf(err) != tc.cat {
				t.Fatalf("code=%s 应归类 %v: %v", tc.code, tc.cat, err)
			}
		})
	}
}

func TestStreamSpeechIdleTimeout(t *testing.T) {
	// 空闲超时的语义：60 秒收不到文本，服务端以 input_timeout 结束会话。
	// 测试不等真实 60 秒：文本到达后服务端立即下发 input_timeout，
	// 验证客户端把它归类为超时错误。
	h := newTTSServer(t, func(s *fakeTTSConn) {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			var txt ttsTextEvent
			_ = json.Unmarshal(data, &txt)
			if txt.Event == "text" && txt.Text != "" {
				s.sendFinish("input_timeout", "60 秒内没有收到文字")
			}
		}
	})
	c := newTestClient(h)
	textCh := make(chan string, 1)
	textCh <- "只发一段"
	close(textCh)
	err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {})
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("空闲超时应归类 timeout: %v", err)
	}
}

func TestStreamSpeechClientCancel(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) {
		// 不下发 finish，等客户端取消把连接拉倒
		for {
			if _, _, err := s.conn.Read(s.ctx); err != nil {
				return
			}
		}
	})
	c := newTestClient(h)
	// 缓冲 1 保证启动前的那次发送不阻塞；永不关闭，验证取消后写协程也退出
	textCh := make(chan string, 1)
	textCh <- "慢慢读"
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()
	err := c.StreamSpeech(ctx, StreamOptions{}, textCh, func(StreamFrame) {})
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("客户端取消应归类 timeout: %v", err)
	}
}

func TestStreamSpeechServerDrop(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) {
		// 读到第一段后直接断开，不下发 finish
		if _, _, err := s.conn.Read(s.ctx); err == nil {
			s.conn.CloseNow()
		}
		// 保持读到连接彻底断开再退出 handler
		for {
			if _, _, err := s.conn.Read(s.ctx); err != nil {
				return
			}
		}
	})
	c := newTestClient(h)
	textCh := make(chan string, 1)
	textCh <- "文本"
	close(textCh)
	err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {})
	if categoryOf(err) != CategoryUpstream {
		t.Fatalf("上游断开应归类 upstream: %v", err)
	}
}

func TestStreamSpeechOverLimit(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText() // 客户端会提前取消会话，这里读到关闭即退出
	})
	c := newTestClient(h)
	textCh := make(chan string, 1)
	textCh <- strings.Repeat("汉", 5001) // 10002 计费字符，超过 1 万
	close(textCh)
	err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {})
	if categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("超计费字符上限应归类参数不合法: %v", err)
	}
}

func TestStreamSpeechInvalidParams(t *testing.T) {
	c := New(Config{APIKey: "unit-test-secret"})
	if err := c.StreamSpeech(context.Background(), StreamOptions{}, nil, nil); categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("nil 回调应归类参数不合法: %v", err)
	}
	if err := c.StreamSpeech(context.Background(), StreamOptions{Format: AudioWAV}, nil, func(StreamFrame) {}); categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("整段格式不能用于流式: %v", err)
	}
	// 缺密钥：握手前拦截
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("缺密钥不应发起连接")
	}))
	defer h.Close()
	c2 := New(Config{BaseURL: h.URL})
	textCh := make(chan string, 1)
	close(textCh)
	if err := c2.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {}); categoryOf(err) != CategoryConfig {
		t.Fatalf("缺密钥应归类配置错误: %v", err)
	}
}

func TestStreamSpeechHandshakeUnauthorized(t *testing.T) {
	h := newTTSServer(t, func(s *fakeTTSConn) { s.readUntilFinishText() })
	// 用错误密钥握手，上游以 401 拒绝升级
	c := New(Config{BaseURL: h.URL, APIKey: "wrong-key", HTTPClient: h.Client()})
	c.retryBaseDelay = time.Millisecond
	textCh := make(chan string, 1)
	close(textCh)
	err := c.StreamSpeech(context.Background(), StreamOptions{}, textCh, func(StreamFrame) {})
	if categoryOf(err) != CategoryUpstream {
		t.Fatalf("握手被拒应归类上游故障: %v", err)
	}
}
