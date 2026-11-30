package voice

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userCtx 带用户归属的测试 context：用量桥接从 context 取用户 ID。
func userCtx() context.Context {
	return ctxx.WithUserID(context.Background(), "user-1")
}

func TestTranscribeHappyPath(t *testing.T) {
	var hits atomic.Int32
	body := `{"request_id":"req-1","text":"你好世界","duration_ms":1500}`
	srv := newFakeASRServer(t, http.StatusOK, body, &hits)
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	sink := &fakeUsageSink{}
	svc := newTestService(resolver, sink)

	out, err := svc.Transcribe(userCtx(), "user-1", buildWAV(t, 1), "zh")
	mustOK(t, err, "识别")
	if hits.Load() != 1 {
		t.Fatalf("上游应被调用 1 次，得到 %d", hits.Load())
	}
	if out.Text != "你好世界" {
		t.Fatalf("识别文本错误: %q", out.Text)
	}
	if out.DurationMS == nil || *out.DurationMS != 1500 {
		t.Fatalf("时长应为 1500: %+v", out.DurationMS)
	}
	if out.Language != nil {
		t.Fatalf("上游不回传语种，language 应为 null: %v", *out.Language)
	}
	if resolver.capability != "asr" {
		t.Fatalf("应按 asr 能力解析渠道，得到 %q", resolver.capability)
	}

	// 用量按秒计量且带用户与渠道归属
	entries := sink.all()
	if len(entries) != 1 {
		t.Fatalf("应记录 1 条用量，得到 %d", len(entries))
	}
	e := entries[0]
	if e.UserID != "user-1" || e.ProviderID != "prov-1" {
		t.Fatalf("用量归属错误: %+v", e)
	}
	if e.BusinessType != usagex.BizASR || e.Unit != usagex.UnitSeconds {
		t.Fatalf("识别应按秒计量: %+v", e)
	}
	if e.Quantity != 1.5 {
		t.Fatalf("用量应为 1.5 秒，得到 %v", e.Quantity)
	}
}

func TestTranscribeNoChannel(t *testing.T) {
	var hits atomic.Int32
	_ = newFakeASRServer(t, http.StatusOK, `{}`, &hits) // 挂一个上游，断言它不会被调用
	resolver := &fakeResolver{err: errors.New("没有任何渠道")}
	svc := newTestService(resolver, &fakeUsageSink{})

	_, err := svc.Transcribe(userCtx(), "user-1", buildWAV(t, 1), "")
	if codeOf(err) != 13203 || errsHTTP(err) != http.StatusUnprocessableEntity {
		t.Fatalf("无识别渠道应返回 422/13203，得到 %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("无渠道时不应请求上游")
	}
	if !strings.Contains(errs.From(err).UserMsg, "语音识别") {
		t.Fatalf("对外说明应指出需要语音识别能力: %s", errs.From(err).UserMsg)
	}
}

func TestTranscribeInvalidAudioNotSentUpstream(t *testing.T) {
	var hits atomic.Int32
	srv := newFakeASRServer(t, http.StatusOK, `{}`, &hits)
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	svc := newTestService(resolver, &fakeUsageSink{})

	_, err := svc.Transcribe(userCtx(), "user-1", []byte("随便一段不是音频的内容"), "")
	if codeOf(err) != 13200 {
		t.Fatalf("非音频内容应返回业务码 13200，得到 %v", err)
	}
	if hits.Load() != 0 || resolver.calls.Load() != 0 {
		t.Fatal("格式不合法时不应解析渠道也不应请求上游")
	}
}

func TestTranscribeInvalidLanguage(t *testing.T) {
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "p", BaseURL: "http://unused", APIKey: testKey}}
	svc := newTestService(resolver, &fakeUsageSink{})
	_, err := svc.Transcribe(userCtx(), "user-1", buildWAV(t, 1), "jp")
	if codeOf(err) != 13208 {
		t.Fatalf("language 不合法应返回 13208，得到 %v", err)
	}
}

func TestTranscribeUpstreamFailureMapped(t *testing.T) {
	var hits atomic.Int32
	// 上游拒绝密钥：网关映射成鉴权类业务错误（11707/401）透传
	srv := newFakeASRServer(t, http.StatusUnauthorized, `{"error":{"message":"bad key"}}`, &hits)
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	svc := newTestService(resolver, &fakeUsageSink{})

	_, err := svc.Transcribe(userCtx(), "user-1", buildWAV(t, 1), "")
	var de *deepseek.Error
	if !errors.As(err, &de) || de.Category != deepseek.CategoryAuth {
		t.Fatalf("上游 401 应映射为鉴权类网关错误，得到 %v", err)
	}
	if !strings.Contains(errs.From(err).UserMsg, "密钥") {
		t.Fatalf("上游错误应映射成中文说明: %s", errs.From(err).UserMsg)
	}
}

func TestSynthesizeHappyPath(t *testing.T) {
	var sawVoice, sawFormat atomic.Value
	sawVoice.Store("")
	sawFormat.Store("")

	delivered := make(chan string, 2)
	srv := newFakeTTSServer(t, func(s *fakeTTSConn) {
		sawVoice.Store(s.voice)
		sawFormat.Store(s.format)
		s.readUntilFinishText(nil)
		s.sendBinary([]byte("F1"))
		waitDelivered(t, delivered, "F1")
		s.sendBinary([]byte("F2"))
		waitDelivered(t, delivered, "F2")
		s.sendFinishSuccess()
	}, nil)

	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	sink := &fakeUsageSink{}
	svc := newTestService(resolver, sink)

	var got []string
	err := svc.Synthesize(userCtx(), "user-1", SpeechRequest{
		Text:   "你好abc", // 计费 7 字符：汉字算 2
		Voice:  "tide",
		Format: "pcm",
	}, func(data []byte) error {
		got = append(got, string(data))
		delivered <- string(data)
		return nil
	})
	mustOK(t, err, "合成")
	if len(got) != 2 || got[0] != "F1" || got[1] != "F2" {
		t.Fatalf("音频帧应逐帧按序送达: %v", got)
	}
	if resolver.capability != "tts" {
		t.Fatalf("应按 tts 能力解析渠道，得到 %q", resolver.capability)
	}
	if sawVoice.Load() != "tide" || sawFormat.Load() != "pcm" {
		t.Fatalf("音色与格式应透传给上游: voice=%v format=%v", sawVoice.Load(), sawFormat.Load())
	}

	// 帧逐帧送达（而非攒完再发）已由服务端等待 delivered 信号验证：
	// F2 只在 F1 被消费方收到之后才发送。

	entries := sink.all()
	if len(entries) != 1 {
		t.Fatalf("应记录 1 条用量，得到 %d", len(entries))
	}
	e := entries[0]
	if e.UserID != "user-1" || e.ProviderID != "prov-1" {
		t.Fatalf("用量归属错误: %+v", e)
	}
	if e.BusinessType != usagex.BizTTS || e.Unit != usagex.UnitChars {
		t.Fatalf("合成应按字符计量: %+v", e)
	}
	if e.Quantity != 7 {
		t.Fatalf("计费字符应为 7（汉字算 2），得到 %v", e.Quantity)
	}
}

func TestSynthesizeConcurrencyLimit(t *testing.T) {
	gate := make(chan struct{})
	var conns atomic.Int32
	srv := newFakeTTSServer(t, func(s *fakeTTSConn) {
		conns.Add(1)
		s.readUntilFinishText(nil)
		<-gate // 卡住会话，保证前三个调用持续占用并发槽
		s.sendBinary([]byte("x"))
		s.sendFinishSuccess()
	}, nil)

	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	svc := newTestService(resolver, &fakeUsageSink{})

	run := func() <-chan error {
		ch := make(chan error, 1)
		go func() {
			ch <- svc.Synthesize(userCtx(), "user-1", SpeechRequest{Text: "文本"}, func([]byte) error { return nil })
		}()
		return ch
	}
	results := []<-chan error{run(), run(), run()}
	waitConns(t, &conns, 3)

	// 第四个并发：槽位已满，直接 429，不打上游
	fourth := run()
	select {
	case err := <-fourth:
		if codeOf(err) != errs.CodeRateLimited {
			t.Fatalf("超出并发上限应返回既有限流错误包（业务码 10006），得到 %v", err)
		}
		if errsHTTP(err) != http.StatusTooManyRequests {
			t.Fatalf("应返回 429，得到 %d", errsHTTP(err))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("第四个并发应立刻被拒绝")
	}
	if n := conns.Load(); n != 3 {
		t.Fatalf("被拒绝的调用不应建立上游会话，连接数 %d", n)
	}

	close(gate)
	for i, ch := range results {
		select {
		case err := <-ch:
			mustOK(t, err, "第"+string(rune('A'+i))+"个并发合成")
		case <-time.After(3 * time.Second):
			t.Fatal("并发合成未在期限内完成")
		}
	}

	// 结束后槽位释放：再来一个应成功
	small := newFakeTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText(nil)
		s.sendFinishSuccess()
	}, nil)
	resolver.channel = ResolvedChannel{ID: "prov-1", BaseURL: small.URL, APIKey: testKey}
	mustOK(t, svc.Synthesize(userCtx(), "user-1", SpeechRequest{Text: "再来"}, func([]byte) error { return nil }), "释放后的合成")
}

func TestSynthesizeCancelOnFrameError(t *testing.T) {
	var disconnected atomic.Int32
	closed := make(chan struct{})
	srv := newFakeTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText(nil)
		s.sendBinary([]byte("tick"))
		// 持续读到连接断开：验证客户端一侧出错后上游会话被取消
		for {
			if _, _, err := s.conn.Read(s.ctx); err != nil {
				disconnected.Store(1)
				return
			}
		}
	}, func() { close(closed) })

	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	svc := newTestService(resolver, &fakeUsageSink{})

	sentinel := errors.New("客户端写失败")
	first := true
	err := svc.Synthesize(userCtx(), "user-1", SpeechRequest{Text: "文本"}, func([]byte) error {
		if first {
			first = false
			return sentinel
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("帧写出失败应原样返回该错误，得到 %v", err)
	}
	waitFlag(t, &disconnected, "上游会话应被取消（连接关闭）")

	// 槽位已释放：新调用能正常占用
	small := newFakeTTSServer(t, func(s *fakeTTSConn) {
		s.readUntilFinishText(nil)
		s.sendFinishSuccess()
	}, nil)
	resolver.channel = ResolvedChannel{ID: "prov-1", BaseURL: small.URL, APIKey: testKey}
	mustOK(t, svc.Synthesize(userCtx(), "user-1", SpeechRequest{Text: "再来"}, func([]byte) error { return nil }), "取消后的新合成")
}

func TestSynthesizeTotalTimeout(t *testing.T) {
	srv := newFakeTTSServer(t, func(s *fakeTTSConn) {
		// 收到文本后不发任何帧也不结束，等客户端超时拉倒会话
		s.readUntilFinishText(nil)
		for {
			if _, _, err := s.conn.Read(s.ctx); err != nil {
				return
			}
		}
	}, nil)
	resolver := &fakeResolver{channel: ResolvedChannel{ID: "prov-1", BaseURL: srv.URL, APIKey: testKey}}
	svc := newTestService(resolver, &fakeUsageSink{})
	svc.synthTimeout = 80 * time.Millisecond

	start := time.Now()
	err := svc.Synthesize(userCtx(), "user-1", SpeechRequest{Text: "慢慢合成"}, func([]byte) error { return nil })
	if err == nil {
		t.Fatal("超时应返回错误")
	}
	if errsHTTP(err) != http.StatusGatewayTimeout {
		t.Fatalf("总超时应映射 504，得到 %d (%v)", errsHTTP(err), err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("超时未在期限内生效")
	}
}

func TestValidateSpeechRequest(t *testing.T) {
	ok := []SpeechRequest{
		{Text: "一"},
		{Text: strings.Repeat("字", 5000)},
		{Text: "你好", Voice: "tide", Format: "pcm"},
	}
	for _, req := range ok {
		if err := validateSpeechRequest(req); err != nil {
			t.Fatalf("合法入参不应被拒: %+v → %v", req, err)
		}
	}
	bad := []struct {
		req  SpeechRequest
		want int
	}{
		{SpeechRequest{Text: ""}, 13205},
		{SpeechRequest{Text: strings.Repeat("字", 5001)}, 13205},
		{SpeechRequest{Text: "hi", Voice: "echo"}, 13206},
		{SpeechRequest{Text: "hi", Format: "mp3"}, 13207},
	}
	for _, tc := range bad {
		if err := validateSpeechRequest(tc.req); codeOf(err) != tc.want {
			t.Fatalf("应返回业务码 %d，得到 %v", tc.want, err)
		}
	}
	def := SpeechRequest{}
	if def.Voice != "" {
		t.Fatal("voice 缺省应为空串（未指定）")
	}
	if def.ResolvedFormat() != "opus" {
		t.Fatal("format 缺省应为 opus")
	}
}

func TestEffectiveVoice(t *testing.T) {
	cases := []struct {
		name         string
		requested    string
		channelVoice string
		want         string
	}{
		{"请求指定优先于渠道默认", "tide", "stella", "tide"},
		{"请求指定且渠道未配置", "stella", "", "stella"},
		{"未指定时用渠道默认音色", "", "tide", "tide"},
		{"都未指定时回退内置缺省", "", "", "stella"},
	}
	for _, tc := range cases {
		if got := effectiveVoice(tc.requested, tc.channelVoice); got != tc.want {
			t.Fatalf("%s: effectiveVoice(%q, %q) = %q, 期待 %q", tc.name, tc.requested, tc.channelVoice, got, tc.want)
		}
	}
}

// TestSynthesizeChannelDefaultVoice 未指定音色时用渠道配置的默认音色；
// 渠道也没配置时用 stella；请求显式指定时请求优先。
func TestSynthesizeChannelDefaultVoice(t *testing.T) {
	run := func(t *testing.T, requested, channelVoice string) string {
		t.Helper()
		var sawVoice atomic.Value
		sawVoice.Store("")
		srv := newFakeTTSServer(t, func(s *fakeTTSConn) {
			sawVoice.Store(s.voice)
			s.readUntilFinishText(nil)
			s.sendFinishSuccess()
		}, nil)
		resolver := &fakeResolver{channel: ResolvedChannel{
			ID: "prov-1", BaseURL: srv.URL, APIKey: testKey, SpeechVoice: channelVoice,
		}}
		svc := newTestService(resolver, &fakeUsageSink{})

		mustOK(t, svc.Synthesize(userCtx(), "user-1", SpeechRequest{
			Text:  "你好",
			Voice: requested,
		}, func([]byte) error { return nil }), "合成")
		return sawVoice.Load().(string)
	}

	if got := run(t, "", "tide"); got != "tide" {
		t.Fatalf("未指定音色应使用渠道默认 tide，得到 %q", got)
	}
	if got := run(t, "", ""); got != "stella" {
		t.Fatalf("渠道未配置音色应回退内置缺省 stella，得到 %q", got)
	}
	if got := run(t, "tide", "stella"); got != "tide" {
		t.Fatalf("请求显式指定音色应优先于渠道默认，得到 %q", got)
	}
	if got := run(t, "stella", "tide"); got != "stella" {
		t.Fatalf("显式指定 stella 不应被渠道默认覆盖，得到 %q", got)
	}
}

// waitDelivered 等待消费方确认收到某帧。
func waitDelivered(t *testing.T, delivered <-chan string, want string) {
	t.Helper()
	select {
	case got := <-delivered:
		if got != want {
			t.Fatalf("帧送达顺序错误：期待 %s，得到 %s", want, got)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("帧 %s 未在期限内送达", want)
	}
}

// waitConns 等待假网关的连接数达到 n。
func waitConns(t *testing.T, conns *atomic.Int32, n int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conns.Load() >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("上游连接数未达到 %d（当前 %d）", n, conns.Load())
}

// waitFlag 等待标志位被置位。
func waitFlag(t *testing.T, flag *atomic.Int32, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if flag.Load() == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(what)
}
