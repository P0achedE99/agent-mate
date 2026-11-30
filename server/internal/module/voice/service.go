package voice

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 渠道能力取值与 providers 模块的契约值一致；为守住模块边界
// （跨模块只经 service 窄接口），本包自带常量而不是引用对方包。
const (
	capASR = "asr"
	capTTS = "tts"
)

// 合成的运行限制。文字上限来自接口契约；并发与超时是本模块对单用户的
// 自我保护（上游账号级并发 50 由网关自己管，这里管的是单用户公平性）。
const (
	maxTextRunes            = 5000 // 契约：text 1–5000 字
	synthConcurrencyPerUser = 3    // 每个用户同时进行的合成上限，超出 429
	defaultSynthTimeout     = 120 * time.Second
)

// ResolvedChannel 是解析后的渠道调用要素。APIKey 只进网关客户端，
// 不落日志、不进任何响应。SpeechVoice 是该渠道配置的语音合成默认音色
// （空串表示未配置，合成时回退内置缺省 stella）。
type ResolvedChannel struct {
	ID          string
	BaseURL     string
	APIKey      string
	SpeechVoice string
}

// ChannelResolver 是本模块向渠道模块声明的窄接口：按能力取该用户的
// 默认渠道（is_default 优先，其次最新启用的）。实现由装配层适配 providers。
type ChannelResolver interface {
	ResolveDefault(ctx context.Context, userID, capability string) (ResolvedChannel, error)
}

// UsageSink 是用量记录的窄接口（*usagex.Recorder 满足），独立出来
// 便于单测注入假实现验证计量。
type UsageSink interface {
	Record(ctx context.Context, e usagex.Entry)
}

// Service 是语音模块的业务逻辑。
type Service struct {
	resolver ChannelResolver
	usage    UsageSink
	logger   zerolog.Logger

	// cliMu/cliCache 按渠道缓存网关客户端：客户端自带进程内并发限流，
	// 每次新建会让限流失效（渠道密钥轮换后缓存键变化自然失效）。
	cliMu    sync.Mutex
	cliCache map[string]*deepseek.Client

	// synMu/synSlots 是按用户的合成并发槽；槽位 chan 常驻（每个用户一个，
	// 数量级是活跃用户数），避免反复建删。
	synMu    sync.Mutex
	synSlots map[string]chan struct{}

	// synthTimeout 独立成字段：单测把它调短验证总超时路径。
	synthTimeout time.Duration

	// gwHTTP 是传给网关客户端的 HTTP 客户端；生产路径保持 nil（网关用
	// 自带的默认实现）。测试指向假上游的 httptest 服务器——网关默认
	// 拨号器带 SSRF 防护会拒绝回环地址，测试必须注入普通客户端绕开。
	gwHTTP *http.Client
}

// NewService 构造服务。
func NewService(resolver ChannelResolver, usage UsageSink, logger zerolog.Logger) *Service {
	return &Service{
		resolver:     resolver,
		usage:        usage,
		logger:       logger.With().Str("module", "voice").Logger(),
		cliCache:     make(map[string]*deepseek.Client),
		synSlots:     make(map[string]chan struct{}),
		synthTimeout: defaultSynthTimeout,
	}
}

// Transcribe 识别一段录音。音频先经本模块嗅探与时长预检，再整段上传
// 识别网关（上游接口不支持流式）；上传文件名按嗅探结果取规范名，不用
// 客户端声明的扩展名。language 参数仅做契约校验：上游自动检测语种且
// 不回传，透传无意义。
func (s *Service) Transcribe(ctx context.Context, userID string, audio []byte, language string) (*Transcription, error) {
	if err := validateLanguage(language); err != nil {
		return nil, err
	}
	kind, err := checkAudio(audio)
	if err != nil {
		return nil, err
	}
	res, err := s.resolver.ResolveDefault(ctx, userID, capASR)
	if err != nil {
		// 用户侧只关心「缺渠道」，解析失败的原始原因进日志
		s.logResolveFail(userID, capASR, err)
		return nil, errNoASRChannel
	}
	result, err := s.clientFor(res).RecognizeSpeech(ctx, deepseek.SpeechRequest{
		Audio:    audio,
		Filename: kind.canonicalFilename(),
	})
	if err != nil {
		s.logUpstreamFail(res.ID, capASR, err)
		return nil, err
	}
	out := &Transcription{Text: result.Text}
	if result.DurationMS > 0 {
		ms := result.DurationMS
		out.DurationMS = &ms
	}
	return out, nil
}

// Synthesize 流式合成音频：每帧到达即经 onFrame 写出，不攒完再发。
// onFrame 返回错误（典型是给客户端写失败）会立刻取消上游会话并原样返回
// 该错误。并发上限按用户计，超出返回既有限流错误包；单次合成有总超时。
func (s *Service) Synthesize(ctx context.Context, userID string, req SpeechRequest, onFrame func(data []byte) error) error {
	if err := validateSpeechRequest(req); err != nil {
		return err
	}
	release, ok := s.acquireSynth(userID)
	if !ok {
		return errs.ErrRateLimited.WithDetail("该用户并发合成超过上限 " + strconv.Itoa(synthConcurrencyPerUser))
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, s.synthTimeout)
	defer cancel()

	res, err := s.resolver.ResolveDefault(ctx, userID, capTTS)
	if err != nil {
		s.logResolveFail(userID, capTTS, err)
		return errNoTTSChannel
	}

	// 文本只有一段（按句切分的「边生成边朗读」是后续任务）；缓冲 1 让写协程
	// 送出文本后不阻塞在没被消费的发送上，close 立刻触发 finish_text
	textCh := make(chan string, 1)
	textCh <- req.Text
	close(textCh)

	// 帧写出失败时拉倒会话：读循环还堵在 conn.Read 上，靠取消把它唤醒
	var frameErr error
	err = s.clientFor(res).StreamSpeech(ctx, deepseek.StreamOptions{
		Voice:  effectiveVoice(req.Voice, res.SpeechVoice),
		Format: deepseek.AudioFormat(req.ResolvedFormat()),
	}, textCh, func(f deepseek.StreamFrame) {
		if frameErr != nil {
			return // 客户端已断开，后续帧直接丢弃，等取消收尾
		}
		if ferr := onFrame(f.Data); ferr != nil {
			frameErr = ferr
			cancel()
		}
	})
	if frameErr != nil {
		return frameErr
	}
	if err != nil {
		s.logUpstreamFail(res.ID, capTTS, err)
	}
	return err
}

// acquireSynth 尝试占用该用户的一个合成槽位；占满返回 false。
// 返回的释放函数只应被调用一次。
func (s *Service) acquireSynth(userID string) (func(), bool) {
	s.synMu.Lock()
	defer s.synMu.Unlock()
	slots, ok := s.synSlots[userID]
	if !ok {
		slots = make(chan struct{}, synthConcurrencyPerUser)
		s.synSlots[userID] = slots
	}
	select {
	case slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slots }) }, true
	default:
		return nil, false
	}
}

// clientFor 取按渠道缓存的网关客户端，挂上补齐用户归属的用量观察者。
func (s *Service) clientFor(res ResolvedChannel) *deepseek.Client {
	key := res.ID + "|" + res.BaseURL + "|" + res.APIKey
	s.cliMu.Lock()
	defer s.cliMu.Unlock()
	if s.cliCache == nil {
		s.cliCache = make(map[string]*deepseek.Client)
	}
	if cli, ok := s.cliCache[key]; ok {
		return cli
	}
	cli := deepseek.New(deepseek.Config{
		BaseURL:    res.BaseURL,
		APIKey:     res.APIKey,
		Observer:   &usageBridge{sink: s.usage, providerID: res.ID},
		HTTPClient: s.gwHTTP,
	})
	s.cliCache[key] = cli
	return cli
}

// usageBridge 把网关的用量记录接到 usagex：识别按时长（秒）、合成按计费
// 字符（汉字算 2，网关已处理）都由网关换算好，这里只补用户与渠道归属。
// 计量失败不影响主流程（Record 永不阻塞，坏记录由 usagex 入库前丢弃）。
type usageBridge struct {
	sink       UsageSink
	providerID string
}

// OnUsage 实现 deepseek.UsageObserver，必须快速返回。
func (b *usageBridge) OnUsage(ctx context.Context, r deepseek.UsageRecord) {
	if b.sink == nil {
		return
	}
	if r.UserID == "" {
		r.UserID, _ = ctxx.UserID(ctx)
	}
	if r.ProviderID == "" {
		r.ProviderID = b.providerID
	}
	b.sink.Record(ctx, usagex.Entry{
		UserID:       r.UserID,
		ProviderID:   r.ProviderID,
		BusinessType: usagex.BusinessType(r.BusinessType),
		Quantity:     r.Quantity,
		Unit:         usagex.Unit(r.Unit),
		Cost:         r.Cost,
		RequestID:    r.RequestID,
		SessionID:    r.SessionID,
	})
}

// validateLanguage 校验语种取值：契约三个取值加缺省。
func validateLanguage(language string) error {
	switch language {
	case "", "zh", "en", "auto":
		return nil
	default:
		return errInvalidLanguage
	}
}

// logResolveFail 记渠道解析失败。原始错误可能含渠道配置细节，只进日志。
func (s *Service) logResolveFail(userID, capability string, err error) {
	s.logger.Warn().
		Str("user_id", userID).
		Str("capability", capability).
		Str("detail", errs.From(err).Detail()).
		Msg("语音渠道解析失败")
}

// logUpstreamFail 记上游调用失败：带网关错误类别与底层原因（Detail），
// 用户看到的只有网关映射好的中文说明。
func (s *Service) logUpstreamFail(providerID, capability string, err error) {
	entry := s.logger.Warn().
		Str("provider_id", providerID).
		Str("capability", capability)
	var de *deepseek.Error
	if errors.As(err, &de) {
		entry = entry.Str("category", de.Category.String())
	}
	entry.Str("detail", errs.From(err).Detail()).Msg("语音上游调用失败")
}
