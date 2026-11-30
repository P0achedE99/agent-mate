// voicenote 模块的自我登记：挂 /api/v1/voice-notes*，登记每 10 秒一轮的
// 周期任务（领取待转写与待润色的速记来处理）。文件、语音识别渠道、对话
// 渠道三个跨模块依赖在本文件里适配成 voicenote 包声明的窄接口，voicenote
// 包自身不导入这些模块的具体类型；会议纪要（S17）的模型调用、限流计数与
// 待办创建也在本文件适配。另外还有一个并行任务在实现语音接口模块
// （internal/module/voice），本模块不依赖它，直接走识别网关。
package registry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/module/voicenote"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

func init() {
	Register(Definition{
		Name:  "voicenote",
		Order: 88, // 依赖渠道（20）与文件（30）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newVoiceNoteService(c)
			h := voicenote.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：每 10 秒一轮，领取待转写与待润色的速记来处理（含卡住
		// 领取的释放）。单轮可能串行转写多篇速记的多个段，超时给足余量；
		// 多实例互斥由 app.Job 的 Redis 锁保证，领取互斥由数据库的条件更新
		//（FOR UPDATE SKIP LOCKED）保证。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newVoiceNoteService(w.C())
			return []app.Job{
				{Name: "voicenote.pass", Every: 10 * time.Second, Timeout: 9 * time.Minute, Run: svc.RunPass},
			}
		},
	})
}

// newVoiceNoteService 构造速记模块服务并完成窄接口适配。providers 的
// service 无状态，按各注册文件的同一方式现场构造实例。
func newVoiceNoteService(c *app.Container) *voicenote.Service {
	prov := newProvidersService(c)
	svc := voicenote.NewService(
		voicenote.NewRepo(c.DB),
		voicenoteFileGateway{inner: file.NewService(c)},
		&voicenoteASRGateway{prov: prov, usage: c.Usage},
		voicenoteChatGateway{prov: prov},
		c.Logger,
	)
	// 会议纪要（S17）：模型调用、限流计数与待办创建都经窄接口注入，待办
	// 服务懒构造（进程内一次），与本文件里其他懒构造同一做法。
	svc.SetMinutesDeps(
		voicenoteChatGateway{prov: prov, scene: "minutes"},
		voicenoteHitCounter{inner: c.Redis},
		&voicenoteTodoCreator{c: c},
	)
	return svc
}

// ---- 文件网关适配 ----

// downloadURLTTL 是服务端下载音频的预签名有效期：签发后立即下载，一分钟够用
// （也是 Presign 允许的下限）。
const downloadURLTTL = time.Minute

// voicenoteFileGateway 把文件模块的 service 适配成 voicenote.FileGateway。
// 下载经预签名地址回源 MinIO：对象键不出文件模块，归属校验复用其 service。
type voicenoteFileGateway struct {
	inner file.Service
}

// Get 转发归属校验并取文件元数据（FileInfo 的窄投影）。
func (g voicenoteFileGateway) Get(ctx context.Context, userID, fileID string) (*voicenote.AudioFileMeta, error) {
	info, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return &voicenote.AudioFileMeta{
		ID:       info.ID,
		FileName: info.FileName,
		MimeType: info.MimeType,
		Purpose:  info.Purpose,
	}, nil
}

// Download 经预签名地址读回音频内容，限量读取防止异常大对象占满内存。
var voicenoteHTTPClient = &http.Client{Timeout: 2 * time.Minute}

func (g voicenoteFileGateway) Download(ctx context.Context, userID, fileID string) ([]byte, error) {
	acc, err := g.inner.Presign(ctx, userID, fileID, downloadURLTTL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, acc.URL, nil)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("音频下载请求构造失败: " + err.Error())
	}
	resp, err := voicenoteHTTPClient.Do(req)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("音频下载失败: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errs.ErrInternal.WithDetail("音频下载返回非 200 状态")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, voicenote.MaxSegmentAudioBytes+1))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("音频读取失败: " + err.Error())
	}
	if len(body) > voicenote.MaxSegmentAudioBytes {
		return nil, voicenote.ErrInvalidNote.WithUserMsg("单段音频超过 8 MiB 上限，无法识别")
	}
	return body, nil
}

// Presign 转发回听地址生成（有效期由模块按 0 传默认，音频 10 分钟）。
func (g voicenoteFileGateway) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error) {
	acc, err := g.inner.Presign(ctx, userID, fileID, expiresIn)
	if err != nil {
		return "", err
	}
	return acc.URL, nil
}

// Delete 转发文件删除（归属校验在文件模块内完成）。
func (g voicenoteFileGateway) Delete(ctx context.Context, userID, fileID string) error {
	return g.inner.Delete(ctx, userID, fileID)
}

// ---- 语音识别网关适配 ----

// voicenoteASRGateway 按用户解析默认的语音识别渠道并调识别网关。客户端自带
// 进程内限流（每账号最多 50 并发），必须按渠道缓存才能生效（与对话模块的
// 工具客户端同一做法：缓存键带密钥，渠道密钥轮换后自然失效）。
type voicenoteASRGateway struct {
	prov  *providers.Service
	usage *usagex.Recorder

	mu    sync.Mutex
	cache map[string]*deepseek.Client
}

// Recognize 实现 voicenote.ASRGateway。
func (g *voicenoteASRGateway) Recognize(ctx context.Context, userID string, seg voicenote.SpeechSegment) (string, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapASR)
	if err != nil {
		// 该能力还没有可用的服务渠道（providers 的哨兵不导出，经导出的判定
		// 函数识别）：映成模块的错误，转写按失败落库并提示用户去配置渠道
		if providers.IsNoProvider(err) {
			return "", voicenote.ErrNoASRChannel
		}
		return "", err
	}
	cli := g.clientFor(r)
	// 用量记录按用户归属：ctx 里带上用户 ID，观察者从这里取
	res, err := cli.RecognizeSpeech(ctxx.WithUserID(ctx, userID),
		deepseek.SpeechRequest{Audio: seg.Audio, Filename: seg.Filename})
	if err != nil {
		return "", err
	}
	return res.Text, nil
}

// clientFor 取按渠道缓存的识别客户端。
func (g *voicenoteASRGateway) clientFor(r *providers.Resolved) *deepseek.Client {
	ep := r.Endpoint()
	key := r.ID + "|" + ep.BaseURL + "|" + ep.APIKey
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cache == nil {
		g.cache = make(map[string]*deepseek.Client)
	}
	cli, ok := g.cache[key]
	if !ok {
		cli = deepseek.New(deepseek.Config{
			BaseURL:  ep.BaseURL,
			APIKey:   ep.APIKey,
			Observer: &voicenoteASRUsageBridge{rec: g.usage, providerID: r.ID},
		})
		g.cache[key] = cli
	}
	return cli
}

// voicenoteASRUsageBridge 把识别网关的用量记录接到 usagex 落库（语音按秒）。
// 上游上报的记录不带用户归属，用户 ID 从 context 补齐、渠道 ID 由桥接器自带；
// 挂观察者的调用路径失败不影响主流程（观察者必须快速返回，转投异步记录器）。
type voicenoteASRUsageBridge struct {
	rec        *usagex.Recorder
	providerID string
}

// OnUsage 实现 deepseek.UsageObserver。
func (b *voicenoteASRUsageBridge) OnUsage(ctx context.Context, r deepseek.UsageRecord) {
	if b.rec == nil {
		return
	}
	if r.UserID == "" {
		r.UserID, _ = ctxx.UserID(ctx)
	}
	if r.ProviderID == "" {
		r.ProviderID = b.providerID
	}
	b.rec.Record(ctx, usagex.Entry{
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

// ---- 对话网关适配（润色） ----

// voicenoteChatGateway 用用户的默认对话渠道与模型做非流式调用（选模型与
// 标题生成同口径：渠道里第一个具备对话能力的模型），用量按渠道的观察者落库。
// scene 是 ChatWithUsage 的输出规模场景标记：minutes（会议纪要）的 JSON
// 更长，给更大的输出上限。
type voicenoteChatGateway struct {
	prov  *providers.Service
	scene string
}

// Chat 实现 voicenote.ChatGateway。
func (g voicenoteChatGateway) Chat(ctx context.Context, userID, system, user string) (string, error) {
	out, _, err := g.chatOnce(ctx, userID, system, user, "")
	return out, err
}

// ChatWithUsage 实现 voicenote.MinutesGateway（会议纪要）：与润色同一解析
// 与调用路径，额外带回模型上报的令牌用量；用量已经过渠道的观察者落库
// （与润色同一条路径，不重复计费），这里只做给客户端的投影。
func (g voicenoteChatGateway) ChatWithUsage(ctx context.Context, userID, system, user string) (string, voicenote.TokenUsage, error) {
	return g.chatOnce(ctx, userID, system, user, g.scene)
}

// chatOnce 是润色与纪要生成共用的非流式调用：按用户解析默认对话渠道，取
// 渠道里第一个具备对话能力的模型（与标题生成同口径），限流选项可控制输出
// 规模。没有可用渠道（providers 的哨兵不导出，经导出的判定函数识别）与
// 渠道下没有对话模型都归成 ErrNoChatModel——用户视角是同一个问题（还没有
// 可用的对话模型）。
func (g voicenoteChatGateway) chatOnce(ctx context.Context, userID, system, user, scene string) (string, voicenote.TokenUsage, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapChat)
	if err != nil {
		if providers.IsNoProvider(err) {
			return "", voicenote.TokenUsage{}, voicenote.ErrNoChatModel
		}
		return "", voicenote.TokenUsage{}, err
	}
	modelID := firstCapabilityModel(r, providers.CapChat)
	if modelID == "" {
		return "", voicenote.TokenUsage{}, voicenote.ErrNoChatModel
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return "", voicenote.TokenUsage{}, errs.ErrInternal.WithDetail("对话模型网关构造失败: " + err.Error())
	}
	opts := llmtypes.RequestOptions{Model: modelID}
	if scene == "minutes" {
		// 会议纪要的输出含 4000 字摘要与最多 50 条事项的 JSON，限制输出规模
		// 防止失控长回答
		opts.MaxOutputTokens = voicenote.MinutesMaxTokensOut
	}
	reply, usage, err := ad.Chat(ctx, []llmtypes.Message{
		{Role: llmtypes.RoleSystem, Content: system},
		{Role: llmtypes.RoleUser, Content: user},
	}, opts)
	if err != nil {
		return "", voicenote.TokenUsage{}, err
	}
	if reply == nil {
		return "", voicenote.TokenUsage{}, errors.New("对话模型没有返回内容")
	}
	tu := voicenote.TokenUsage{}
	if usage != nil {
		tu = voicenote.TokenUsage{
			InputTokens:  usage.InputTokens,
			OutputTokens: usage.OutputTokens,
			TotalTokens:  usage.TotalTokens,
		}
	}
	return reply.Content, tu, nil
}

// ---- 会议纪要（S17）限流计数与待办创建的适配 ----

// voicenoteHitCounter 把 Redis 适配成 voicenote.HitCounter：INCR + 首次
// PEXPIRE（与 auth 的尝试限流同一脚本形状），原子计数防并发绕过。
// Redis 未接或故障时返回错误，由调用方放行并记日志（降级运行）。
type voicenoteHitCounter struct{ inner *redisx.Client }

// voicenoteHitScript 原子完成 INCR + 首次设置过期，返回计数。
var voicenoteHitScript = goredis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], tonumber(ARGV[1]))
end
return n
`)

// Increment 实现 voicenote.HitCounter。
func (c voicenoteHitCounter) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	if c.inner == nil {
		return 0, errors.New("Redis 未接线")
	}
	return voicenoteHitScript.Run(ctx, c.inner.Raw(), []string{c.inner.Key(key)},
		ttl.Milliseconds()).Int64()
}

// voicenoteTodoCreator 把待办模块的 service 适配成 voicenote.TodoCreator。
// 服务懒构造（进程内一次）：registry/todo.go 挂载的 Handler 与周期任务各自
// 现场构造实例，一致性由同一份数据库数据保证。来源记为 manual（纪要建
// 待办是用户在速记页确认发起的动作，不是智能体代劳）。
type voicenoteTodoCreator struct {
	c    *app.Container
	once sync.Once
	svc  *todo.Service
}

// service 懒构造待办服务（进程内一次）。
func (g *voicenoteTodoCreator) service() *todo.Service {
	g.once.Do(func() { g.svc = newTodoService(g.c) })
	return g.svc
}

// CreateTodo 实现 voicenote.TodoCreator：草稿字段换算成待办模块的创建请求
// （提醒时间缺席时由待办模块落成截止时间），字段校验沿用其现有规则。
func (g *voicenoteTodoCreator) CreateTodo(ctx context.Context, userID string, d voicenote.TodoDraft) (string, error) {
	dto, err := g.service().Create(ctx, userID, todo.TaskCreateRequest{
		Title: d.Title,
		Notes: d.Note,
		DueAt: d.DueAt,
	}, todo.SourceManual)
	if err != nil {
		return "", err
	}
	return dto.ID, nil
}

// 编译期断言：适配器实现各自的窄接口。
var (
	_ voicenote.FileGateway    = voicenoteFileGateway{}
	_ voicenote.ASRGateway     = (*voicenoteASRGateway)(nil)
	_ voicenote.ChatGateway    = voicenoteChatGateway{}
	_ voicenote.MinutesGateway = voicenoteChatGateway{}
	_ voicenote.HitCounter     = voicenoteHitCounter{}
	_ voicenote.TodoCreator    = (*voicenoteTodoCreator)(nil)
)

// ---- 对话工具的适配（主对话第二棒：voice_note_manage） ----

// voicenoteChatToolGateway 把速记模块的服务适配成 chat.VoiceNoteGateway：
// 对话里的 voice_note_manage 工具经它代用户创建文字速记（来源标 text、
// 记下来源会话）与查询最近的速记。服务懒构造（进程内一次）：本文件挂载
// 的 Handler 与周期任务各自现场构造实例，一致性由同一份数据库数据保证。
type voicenoteChatToolGateway struct {
	c    *app.Container
	once sync.Once
	svc  *voicenote.Service
}

// service 懒构造速记服务（进程内一次）。
func (g *voicenoteChatToolGateway) service() *voicenote.Service {
	g.once.Do(func() { g.svc = newVoiceNoteService(g.c) })
	return g.svc
}

// CreateFromText 实现 chat.VoiceNoteGateway：换算成速记模块的归一入参，
// 校验与默认命名都在速记模块完成。
func (g *voicenoteChatToolGateway) CreateFromText(ctx context.Context, userID string, in chat.VoiceNoteCreateInput) (chat.VoiceNoteView, error) {
	dto, err := g.service().CreateFromText(ctx, userID, voicenote.TextNoteInput{
		Title:                in.Title,
		Text:                 in.Text,
		Tags:                 in.Tags,
		SourceConversationID: in.SourceConversationID,
	})
	if err != nil {
		return chat.VoiceNoteView{}, err
	}
	return chat.VoiceNoteView{
		ID:        dto.ID,
		Title:     dto.Title,
		Text:      dto.Text,
		Tags:      dto.Tags,
		Source:    dto.Source,
		CreatedAt: dto.CreatedAt,
	}, nil
}

// List 实现 chat.VoiceNoteGateway：最近的速记（创建时间倒序，沿用速记模块
// 的现有排序），可按标签过滤。
func (g *voicenoteChatToolGateway) List(ctx context.Context, userID string, limit int, tag string) ([]chat.VoiceNoteView, int64, error) {
	list, total, err := g.service().List(ctx, userID, "", tag, "", 1, limit)
	if err != nil {
		return nil, 0, err
	}
	out := make([]chat.VoiceNoteView, 0, len(list))
	for _, dto := range list {
		out = append(out, chat.VoiceNoteView{
			ID:        dto.ID,
			Title:     dto.Title,
			Text:      dto.Text,
			Tags:      dto.Tags,
			Source:    dto.Source,
			CreatedAt: dto.CreatedAt,
		})
	}
	return out, total, nil
}

// 编译期断言：对话工具网关实现了 chat 声明的窄接口（断言本体在
// registry/chat.go，与接线放在一起）。
