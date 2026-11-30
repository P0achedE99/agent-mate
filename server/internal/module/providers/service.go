package providers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, p *Provider) error
	GetByID(ctx context.Context, userID, id string) (*Provider, error)
	List(ctx context.Context, userID string, offset, limit int) ([]Provider, int64, error)
	Save(ctx context.Context, p *Provider) error
	Delete(ctx context.Context, userID, id string) (bool, error)
	CountByUser(ctx context.Context, userID string) (int64, error)
	ExistsName(ctx context.Context, userID, name string) (bool, error)
	ClearDefaults(ctx context.Context, userID string) error
	SetDefaultFlag(ctx context.Context, userID, id string) error
	FindDefault(ctx context.Context, userID, capability string) (*Provider, error)
	FindNewestEnabled(ctx context.Context, userID, capability string) (*Provider, error)
	ListEnabledByIDs(ctx context.Context, providerType string, providerIDs []string) ([]Provider, error)
	WithTx(ctx context.Context, fn func(tx store) error) error
}

// ProbeRequest 是连通性探测的入参：model_id 之外再带能力级的渠道配置参数
// （tts 能力带上渠道配置的默认音色，探测实现可用它发一次最小合成调用）。
type ProbeRequest struct {
	ModelID     string
	SpeechVoice string // tts 能力：渠道级默认音色，可为空（未配置）
}

// Prober 按渠道类型与能力做连通性探测，由并行切片的能力网关按需注入。
// 为 nil 时（能力网关未接入），asr/tts/search/fetch/ocr/image_generation/
// video_generation 七种能力的测试回退为 GET {base_url}/models 验证地址与密钥。
type Prober interface {
	Probe(ctx context.Context, ep llm.Endpoint, capability string, req ProbeRequest) error
}

// AgentUsage 是本模块向智能体模块声明的能力（窄接口）：删除渠道前的引用
// 统计。实现由装配层注入，本模块不依赖智能体包的具体类型。
type AgentUsage interface {
	// CountByProvider 统计该用户模型配置引用此渠道的自建智能体数量。
	CountByProvider(ctx context.Context, userID, providerID string) (int64, error)
}

// Service 是服务渠道的业务逻辑。
type Service struct {
	st      store
	codec   *crypto.Codec
	usage   *usagex.Recorder
	logger  zerolog.Logger
	httpCli *http.Client // /models 探测用（netguard 受控、不跟随重定向）
	prober  Prober       // 可为空
	agents  AgentUsage   // 可为空：nil 时删除渠道不做引用检查（部分单测）
}

// NewService 构造服务。codec 为 nil 时（开发配置未填加密主密钥），
// 涉及密钥加解密的操作返回 errCodecMissing。
func NewService(st store, codec *crypto.Codec, usage *usagex.Recorder, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		codec:  codec,
		usage:  usage,
		logger: logger.With().Str("module", "providers").Logger(),
		// 探测客户端必须是安全客户端：探测的目标是用户自配的地址，若用默认
		// 客户端（跟随重定向、拨号无校验），用户可建一个回 302 的渠道，把
		// GET /models 打到内网/云元数据，靠四类响应文案当内网探测预言机。
		// NewSafeClient 拨号层解析一次、只拨校验过的 IP（覆盖解析后 IP 变化
		// 与重绑定），且不跟随重定向——3xx 原样返回，按「模型服务返回错误」
		// 分类（见 probeModelsEndpoint）。30 秒整体上限与原实现一致。
		httpCli: netguard.NewSafeClient(30*time.Second, true, netguard.DialHooks{}),
	}
}

// SetProber 注入能力探测实现（并行切片的能力网关就绪后由装配层调用）。
func (s *Service) SetProber(p Prober) { s.prober = p }

// SetAgentUsage 注入智能体引用统计的窄接口实现（装配层调用）。
// 未注入时删除渠道跳过引用检查（部分单测环境）。
func (s *Service) SetAgentUsage(a AgentUsage) { s.agents = a }

// ---- 面向 HTTP 的五个操作 ----

// List 返回当前用户自己的渠道分页列表（按创建时间倒序）。
// 全局渠道概念已移除：所有调用只解析用户自己的渠道。
func (s *Service) List(ctx context.Context, userID string, page, pageSize int) ([]ProviderDTO, int64, error) {
	rows, total, err := s.st.List(ctx, userID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询渠道列表失败: " + err.Error())
	}
	out := make([]ProviderDTO, 0, len(rows))
	for _, p := range rows {
		out = append(out, toDTO(p))
	}
	return out, total, nil
}

// Create 新建渠道：校验 → 加密密钥 → 落库。名称在用户内唯一。
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (ProviderDTO, error) {
	if err := validateType(req.Type); err != nil {
		return ProviderDTO{}, err
	}
	if err := validateCapabilities(req.Capabilities); err != nil {
		return ProviderDTO{}, err
	}
	if err := validateModels(req.Models); err != nil {
		return ProviderDTO{}, err
	}
	if err := validateSpeechVoice(req.SpeechVoice); err != nil {
		return ProviderDTO{}, err
	}
	if err := checkSpeechVoiceCapability(speechVoicePtr(req.SpeechVoice), req.Capabilities); err != nil {
		return ProviderDTO{}, err
	}
	if strings.TrimSpace(req.APIKey) == "" {
		return ProviderDTO{}, errInvalidProvider.WithUserMsg("api_key 不能为空").WithDetail("api_key 不能为空")
	}
	if conflict, err := s.st.ExistsName(ctx, userID, req.Name); err != nil {
		return ProviderDTO{}, errs.ErrInternal.WithDetail("检查渠道名称失败: " + err.Error())
	} else if conflict {
		return ProviderDTO{}, errNameConflict
	}
	if err := checkProviderURL(ctx, req.BaseURL); err != nil {
		return ProviderDTO{}, err
	}
	providerID := idgen.NewID()
	enc, masked, err := s.encryptKey(req.APIKey, providerID)
	if err != nil {
		return ProviderDTO{}, err
	}
	now := time.Now().UTC()
	p := Provider{
		ID:              providerID,
		UserID:          userIDPtr(userID),
		Name:            req.Name,
		Type:            req.Type,
		BaseURL:         normalizeBaseURL(req.BaseURL),
		APIKeyEncrypted: enc,
		APIKeyMasked:    masked,
		Capabilities:    CapabilityList(req.Capabilities),
		Models:          toModelRecords(req.Models),
		SpeechVoice:     speechVoicePtr(req.SpeechVoice),
		Status:          statusEnabled,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.st.Create(ctx, &p); err != nil {
		return ProviderDTO{}, errs.ErrInternal.WithDetail("写入渠道失败: " + err.Error())
	}
	return toDTO(p), nil
}

// Update 只更新出现的字段；APIKey 为空表示不改密钥。至少出现一项。
// status 是启停开关；is_default 为 true 时设为本人的默认渠道（每用户至多
// 一个默认，清除本人其它渠道的默认标记，不限能力）。
func (s *Service) Update(ctx context.Context, userID, id string, req UpdateRequest) (ProviderDTO, error) {
	if req.Name == nil && req.Type == nil && req.BaseURL == nil &&
		req.APIKey == "" && req.Capabilities == nil && req.Models == nil &&
		!req.SpeechVoice.Set && req.Status == nil && req.IsDefault == nil {
		return ProviderDTO{}, errInvalidProvider.WithDetail("至少要提供一个修改字段")
	}
	p, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return ProviderDTO{}, err
	}
	if req.Status != nil {
		if err := validateStatus(*req.Status); err != nil {
			return ProviderDTO{}, err
		}
	}
	if req.Name != nil && *req.Name != p.Name {
		if conflict, err := s.st.ExistsName(ctx, userID, *req.Name); err != nil {
			return ProviderDTO{}, errs.ErrInternal.WithDetail("检查渠道名称失败: " + err.Error())
		} else if conflict {
			return ProviderDTO{}, errNameConflict
		}
		p.Name = *req.Name
	}
	if req.Type != nil {
		if err := validateType(*req.Type); err != nil {
			return ProviderDTO{}, err
		}
		p.Type = *req.Type
	}
	if req.BaseURL != nil {
		base := normalizeBaseURL(*req.BaseURL)
		if err := checkProviderURL(ctx, base); err != nil {
			return ProviderDTO{}, err
		}
		p.BaseURL = base
	}
	if req.Capabilities != nil {
		if err := validateCapabilities(*req.Capabilities); err != nil {
			return ProviderDTO{}, err
		}
		p.Capabilities = CapabilityList(*req.Capabilities)
	}
	if req.Models != nil {
		if err := validateModels(*req.Models); err != nil {
			return ProviderDTO{}, err
		}
		p.Models = toModelRecords(*req.Models)
	}
	// 字段出现才更新；显式 null 表示清除默认音色，空串按契约不在枚举内
	if req.SpeechVoice.Set {
		if req.SpeechVoice.Null {
			p.SpeechVoice = nil
		} else {
			if err := validateSpeechVoiceUpdate(req.SpeechVoice.Value); err != nil {
				return ProviderDTO{}, err
			}
			p.SpeechVoice = speechVoicePtr(req.SpeechVoice.Value)
		}
	}
	if req.APIKey != "" {
		enc, masked, err := s.encryptKey(req.APIKey, p.ID)
		if err != nil {
			return ProviderDTO{}, err
		}
		p.APIKeyEncrypted = enc
		p.APIKeyMasked = masked
	}
	if req.Status != nil {
		p.Status = *req.Status
	}
	if req.IsDefault != nil && *req.IsDefault {
		// 清掉本人其它渠道的默认标记并置本渠道，与 SetDefault 同一个事务口径；
		// 放在全部字段校验之后执行，避免前面校验失败留下半截更新
		if err := s.st.WithTx(ctx, func(tx store) error {
			if err := tx.ClearDefaults(ctx, userID); err != nil {
				return err
			}
			return tx.SetDefaultFlag(ctx, userID, p.ID)
		}); err != nil {
			return ProviderDTO{}, errs.ErrInternal.WithDetail("设置默认渠道失败: " + err.Error())
		}
		p.IsDefault = true
	} else if req.IsDefault != nil && !*req.IsDefault {
		p.IsDefault = false
	}
	// 音色与能力的匹配看合并后的最终状态：新建时没配音色但这次更新后有了、
	// 这次把 tts 能力去掉而音色还在，都在这里拦下（422，要求一并清掉音色）
	if err := checkSpeechVoiceCapability(p.SpeechVoice, p.Capabilities); err != nil {
		return ProviderDTO{}, err
	}
	if err := s.st.Save(ctx, p); err != nil {
		return ProviderDTO{}, errs.ErrInternal.WithDetail("更新渠道失败: " + err.Error())
	}
	return toDTO(*p), nil
}

// Delete 删除渠道及其加密密钥。该用户有自建智能体的模型配置引用这个渠道时
// 返回 409（data 带 agent_count），不提供强制删除：引用要用户自己先改掉。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	p, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return err
	}
	if s.agents != nil {
		n, err := s.agents.CountByProvider(ctx, userID, p.ID)
		if err != nil {
			return errs.ErrInternal.WithDetail("统计引用渠道的智能体数失败: " + err.Error())
		}
		if n > 0 {
			return errProviderInUse(n)
		}
	}
	deleted, err := s.st.Delete(ctx, userID, p.ID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除渠道失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("渠道不存在")
	}
	return nil
}

// Test 对指定渠道的指定能力做一次最小调用，返回连通性结果。
// 上游失败不影响 HTTP 状态码，失败原因放进 error_message（中文，不带密钥）。
func (s *Service) Test(ctx context.Context, userID, id string, req TestRequest) (TestResultDTO, error) {
	p, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return TestResultDTO{}, err
	}
	if !hasCapability(p.Capabilities, req.Capability) {
		return TestResultDTO{}, errCapabilityMiss.WithDetail("渠道没有能力 " + req.Capability)
	}
	// 没指定模型就取该渠道下第一个具备这个能力的模型。语音、搜索、生图、生视频
	// 这类工具型渠道本来就没有模型列表，留空也要能测。
	modelID := req.ModelID
	if modelID == "" {
		modelID = firstModelWith(p.Models, req.Capability)
	} else if !hasModel(p.Models, modelID) {
		return TestResultDTO{}, errCapabilityMiss.WithDetail("模型 " + modelID + " 不在渠道的模型列表中")
	}
	// 对话、向量、重排序必须落到具体模型上才能发请求
	if modelID == "" && (req.Capability == CapChat || req.Capability == CapEmbedding || req.Capability == CapRerank) {
		return TestResultDTO{}, errCapabilityMiss.WithDetail("该渠道没有可用于 " + req.Capability + " 的模型，请先在渠道里添加模型")
	}
	// 连通性测试同样经 decryptKey：旧格式密文能解，顺带完成懒迁移
	key, err := s.decryptKey(ctx, p)
	if err != nil {
		return TestResultDTO{}, err
	}
	ep := llm.Endpoint{Type: p.Type, BaseURL: normalizeBaseURL(p.BaseURL), APIKey: key}

	// tts 能力的探测带上渠道配置的默认音色（未配置为空串），探测实现可用它
	// 验证一次最小合成调用
	start := time.Now()
	err = s.probe(ctx, p.ID, ep, req.Capability, ProbeRequest{
		ModelID:     modelID,
		SpeechVoice: derefSpeechVoice(p.SpeechVoice),
	})
	ms := time.Since(start).Milliseconds()
	if ms < 0 {
		ms = 0
	}

	result := TestResultDTO{
		Success:    err == nil,
		Capability: req.Capability,
		ModelID:    modelID,
		DurationMS: ms,
		TestedAt:   time.Now().UTC(),
	}
	if err != nil {
		msg := errs.From(err).UserMsg
		result.ErrorMessage = &msg
		s.logger.Warn().Str("provider_id", p.ID).Str("capability", req.Capability).
			Int64("duration_ms", ms).Msg("渠道连通性测试失败")
	}
	return result, nil
}

// probe 按能力分发最小调用：chat/embedding/rerank 走模型网关，
// 其余七种走 Prober（未注入时退化为 GET /models 验证地址与密钥）。
func (s *Service) probe(ctx context.Context, providerID string, ep llm.Endpoint, capability string, req ProbeRequest) error {
	switch capability {
	case CapChat, CapEmbedding, CapRerank:
		ad, err := llm.NewWithObserver(ep, s.Observe(providerID))
		if err != nil {
			return err
		}
		switch capability {
		case CapChat:
			_, _, err = ad.Chat(ctx,
				[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "你好"}},
				llmtypes.RequestOptions{Model: req.ModelID, MaxOutputTokens: 1})
			return err
		case CapEmbedding:
			if e, ok := ad.(llm.Embedder); ok {
				_, _, err = e.Embed(ctx, req.ModelID, []string{"测试"})
				return err
			}
			return errCapabilityMiss.WithDetail("该渠道类型不支持向量能力")
		default:
			if r, ok := ad.(llm.Reranker); ok {
				_, err = r.Rerank(ctx, req.ModelID, "测试查询", []string{"第一个短文档", "第二个短文档"}, 2)
				return err
			}
			return errCapabilityMiss.WithDetail("该渠道类型不支持重排序能力")
		}
	default:
		if s.prober != nil {
			return s.prober.Probe(ctx, ep, capability, req)
		}
		return s.probeModelsEndpoint(ctx, ep)
	}
}

// probeModelsEndpoint 请求 GET {base_url}/models：不花生成类调用的钱，
// 只验证地址可达且密钥有效。客户端是 netguard 安全客户端且不跟随重定向
// （见 NewService）：重定向、内网/环回/云元数据目标都到不了，3xx 与其他
// 非 200 一样落进 probeStatusErr 的兜底分支（「模型服务返回错误」），不给
// 攻击者把探测变成内网探针的空间。
func (s *Service) probeModelsEndpoint(ctx context.Context, ep llm.Endpoint) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ep.BaseURL, "/")+"/models", nil)
	if err != nil {
		return errInvalidProvider.WithUserMsg("接口地址不合法").WithDetail("接口地址不合法")
	}
	req.Header.Set("Authorization", "Bearer "+ep.APIKey)
	resp, err := s.httpCli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return errs.ErrServiceDirty.WithDetail("连通性测试被取消")
		}
		return errConnFailed.WithDetail("请求失败: " + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return probeStatusErr(resp.StatusCode, llm.UpstreamErrorText(body, ep.APIKey), len(bytes.TrimSpace(body)) == 0)
}

// probeStatusErr 把 /models 探测的状态码映射为业务错误。上游的状态码与
// 脱敏后的原文进对外说明（与网关同一口径），未脱敏前的状态值进细节日志。
// 响应体为空时原文没有内容可透出，按状态码给固定中文指引（有响应体时仍
// 透出脱敏原文，不改写上游的话）。
func probeStatusErr(status int, upstreamMsg string, emptyBody bool) error {
	detail := "探测接口返回 " + strconv.Itoa(status)
	if emptyBody {
		upstreamMsg = emptyBodyGuide(status)
	}
	if upstreamMsg == "" {
		upstreamMsg = "（无响应体）"
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return errUpstreamAuth.WithUserMsg(upstreamStatusText(status, upstreamMsg)).
			WithDetail(detail + ": " + upstreamMsg)
	case http.StatusTooManyRequests:
		return errUpstreamLimited.WithUserMsg(upstreamStatusText(status, upstreamMsg)).
			WithDetail(detail + ": " + upstreamMsg)
	default:
		return errUpstreamBad.WithUserMsg(upstreamStatusText(status, upstreamMsg)).
			WithDetail(detail + ": " + upstreamMsg)
	}
}

// upstreamStatusText 组装带上游状态码的用户说明（与 llm 网关同一格式）：
// 「模型服务返回 402：…」。探测路径的原文已由 llm.UpstreamErrorText 脱敏。
func upstreamStatusText(status int, maskedMsg string) string {
	return fmt.Sprintf("模型服务返回 %d：%s", status, maskedMsg)
}

// emptyBodyGuide 上游 401/403/404/429 且响应体为空时的固定中文指引：原先
// 透出「模型服务返回 401：（无响应体）」丢了「密钥无效或无权限」这层最
// 有用的信号；其余状态码没有把握的语义，保持「（无响应体）」原样。
func emptyBodyGuide(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "密钥无效或无权限"
	case http.StatusNotFound:
		return "接口地址或模型不存在"
	case http.StatusTooManyRequests:
		return "请求过于频繁或额度不足"
	default:
		return "（无响应体）"
	}
}

// 探测用的业务错误与网关共用同一套中文提示，错误码留在 errs 通用段。
var (
	errConnFailed         = errs.New(errs.CodeServiceDirty, http.StatusBadGateway, "无法连接模型服务，请检查网络与接口地址")
	errUpstreamAuth       = errs.New(errs.CodeForbidden, http.StatusForbidden, "渠道密钥无效或没有访问该模型的权限，请检查服务渠道配置")
	errUpstreamLimited    = errs.New(errs.CodeRateLimited, http.StatusTooManyRequests, "模型服务限流中，请稍后再试")
	errUpstreamBad        = errs.New(errs.CodeServiceDirty, http.StatusBadGateway, "模型服务返回错误，请稍后再试")
	errInvalidProviderURL = errs.New(errs.CodeInvalidParams, http.StatusUnprocessableEntity, "渠道地址不允许访问：必须是公网的 http(s) 地址")
)

// ---- 跨模块 service 接口（不暴露成 HTTP） ----

// ResolvedModel 是解析后的模型信息。
type ResolvedModel struct {
	ID           string
	Label        string
	Capabilities []string
}

// Resolved 是解密后的调用端点：APIKey 只在内存里传递，
// 调用方不得写日志、不得放进任何响应。
type Resolved struct {
	ID           string
	Name         string
	Type         string
	BaseURL      string
	APIKey       string
	Capabilities []string
	Models       []ResolvedModel
	// SpeechVoice 是该渠道配置的语音合成默认音色（空串表示未配置）：
	// 调用方在合成请求未指定音色时用它，仍未配置再回退内置缺省。
	SpeechVoice string
}

// Endpoint 换成模型网关的端点结构。
func (r *Resolved) Endpoint() llm.Endpoint {
	return llm.Endpoint{Type: r.Type, BaseURL: normalizeBaseURL(r.BaseURL), APIKey: r.APIKey}
}

// HasCapability 判断该渠道是否具备某能力。
func (r *Resolved) HasCapability(capability string) bool {
	return hasCapability(r.Capabilities, capability)
}

// HasModel 判断模型 ID 是否在渠道的模型列表中。
func (r *Resolved) HasModel(modelID string) bool {
	for _, m := range r.Models {
		if m.ID == modelID {
			return true
		}
	}
	return false
}

// ModelIDs 返回全部模型 ID。
func (r *Resolved) ModelIDs() []string {
	out := make([]string, 0, len(r.Models))
	for _, m := range r.Models {
		out = append(out, m.ID)
	}
	return out
}

// Resolve 返回指定渠道解密后的调用端点。属于本人的渠道任何状态都可解析
// （受理后的在途任务不受后续启停影响）。
func (s *Service) Resolve(ctx context.Context, userID, providerID string) (*Resolved, error) {
	p, err := s.mustGet(ctx, userID, providerID)
	if err != nil {
		return nil, err
	}
	key, err := s.decryptKey(ctx, p)
	if err != nil {
		return nil, err
	}
	return toResolved(p, key), nil
}

// ResolveDefault 返回该用户在某能力下的默认渠道，按序取第一个命中的：
// 1) 本人 is_default 且具备该能力的；2) 本人最新启用的。
// 全局兜底已整体移除：所有调用只解析当前用户自己的渠道，没有可用渠道时
// 返回 11205，由调用入口把「先去配置渠道」的提示带给用户。
func (s *Service) ResolveDefault(ctx context.Context, userID, capability string) (*Resolved, error) {
	p, err := s.st.FindDefault(ctx, userID, capability)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询默认渠道失败: " + err.Error())
	}
	if p == nil {
		p, err = s.st.FindNewestEnabled(ctx, userID, capability)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("查询能力渠道失败: " + err.Error())
		}
	}
	if p == nil {
		return nil, errNoProvider
	}
	key, err := s.decryptKey(ctx, p)
	if err != nil {
		return nil, err
	}
	return toResolved(p, key), nil
}

// SetDefault 把指定渠道设为该用户的默认渠道（每用户内唯一标记）。
func (s *Service) SetDefault(ctx context.Context, userID, providerID string) error {
	if _, err := s.mustGet(ctx, userID, providerID); err != nil {
		return err
	}
	return s.st.WithTx(ctx, func(tx store) error {
		if err := tx.ClearDefaults(ctx, userID); err != nil {
			return err
		}
		return tx.SetDefaultFlag(ctx, userID, providerID)
	})
}

// ResolveEnabled 按 ID 解析当前用户启用且具备指定能力的渠道（解密后的调用
// 端点）。不存在或已停用按 404 报错，不具备能力按 11202 报错——生图模块按
// 指定渠道提交时用它校验渠道资格；执行在途任务时不要用这个方法（受理后的
// 渠道变更不该影响已受理的任务，那种场景用 Resolve）。
func (s *Service) ResolveEnabled(ctx context.Context, userID, providerID, capability string) (*Resolved, error) {
	p, err := s.mustGet(ctx, userID, providerID)
	if err != nil {
		return nil, err
	}
	if p.Status != statusEnabled {
		return nil, errs.ErrNotFound.WithDetail("渠道已停用")
	}
	if !hasCapability(p.Capabilities, capability) {
		return nil, errCapabilityMiss.WithDetail("渠道不具备能力 " + capability)
	}
	key, err := s.decryptKey(ctx, p)
	if err != nil {
		return nil, err
	}
	return toResolved(p, key), nil
}

// Observe 返回接到 usagex 的用量观察者，记录会关联指定渠道。
// 用量记录从 ctx 取用户 ID，无用户上下文时不记录。
// 其他模块经 Resolve 拿到端点自行调网关时，也应挂上本观察者。
func (s *Service) Observe(providerID string) llm.Observer {
	if s.usage == nil {
		return nil
	}
	return &usageBridge{rec: s.usage, providerID: providerID}
}

// usageBridge 把网关的 CallRecord 换算成 usagex 条目落库。
type usageBridge struct {
	rec        *usagex.Recorder
	providerID string
}

// OnCall 实现 llm.Observer。记录只含用量与分类信息，无密钥无请求体。
func (b *usageBridge) OnCall(ctx context.Context, rec llm.CallRecord) {
	if b.rec == nil {
		return
	}
	userID, ok := ctxx.UserID(ctx)
	if !ok || userID == "" {
		return // 系统内部调用无用户归属，不记录
	}
	e := ToEntry(rec, userID, b.providerID)
	// 会话 ID 从运行 context 带过来（对话主链路在 runCtx 里放当前会话 ID，
	// 无头运行是它的归档会话 ID）；非对话场景没有，落空即「无会话」的
	// 既有口径——不改 token 计量与限流语义
	e.SessionID = ctxx.SessionID(ctx)
	b.rec.Record(ctx, e)
}

// ToEntry 把一次网关调用换算成用量条目（纯函数，单测直接覆盖）。
func ToEntry(rec llm.CallRecord, userID, providerID string) usagex.Entry {
	e := usagex.Entry{
		UserID:     userID,
		ProviderID: providerID,
		Model:      rec.Model,
		Quantity:   0,
		Unit:       usagex.UnitTokens,
	}
	switch rec.Kind {
	case llm.KindChat:
		e.BusinessType = usagex.BizChat
	case llm.KindEmbedding:
		e.BusinessType = usagex.BizEmbedding
	case llm.KindRerank:
		e.BusinessType = usagex.BizRerank
	default:
		e.BusinessType = usagex.BizChat
	}
	if rec.Usage != nil {
		e.InputTokens = int64(rec.Usage.InputTokens)
		e.OutputTokens = int64(rec.Usage.OutputTokens)
		e.Quantity = float64(rec.Usage.TotalTokens)
	} else if !rec.Success {
		// 失败调用记一次调用次数（单位 calls），便于对账上游异常
		e.Unit = usagex.UnitCalls
		e.Quantity = 1
	}
	return e
}

// ---- 内部工具 ----

// mustGet 取当前用户的渠道，不存在返回 404。
// 路径参数先校验 UUID 格式：不合法直接 404，不打到数据库
// （uuid 列收到非 UUID 值会在数据库层报语法错误，变成 500）。
// 别人的渠道与不存在一样返回 404——不让用户拿响应差异探测别人的渠道 ID。
func (s *Service) mustGet(ctx context.Context, userID, id string) (*Provider, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errs.ErrNotFound
	}
	p, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询渠道失败: " + err.Error())
	}
	if p == nil {
		return nil, errs.ErrNotFound.WithDetail("渠道不存在")
	}
	return p, nil
}

// encryptKey 加密密钥并生成掩码，用带关联数据的加密（AAD=渠道 ID），
// 防止密文在记录之间被调换后仍然可解。Codec 未配置时返回明确错误（500）。
func (s *Service) encryptKey(plain, providerID string) (enc, masked string, err error) {
	if s.codec == nil {
		return "", "", errCodecMissing
	}
	enc, err = s.codec.EncryptWithAAD(plain, providerID)
	if err != nil {
		return "", "", errs.ErrInternal.WithDetail("密钥加密失败")
	}
	return enc, MaskKey(plain), nil
}

// decryptKey 解密渠道密钥并顺带做旧格式懒迁移：新格式（带 AAD）直接解；
// 旧格式（无关联数据）解密成功后用新格式重加密并在事务里回写。
// 迁移失败不影响本次解密结果（只记日志，下次再试）。
func (s *Service) decryptKey(ctx context.Context, p *Provider) (string, error) {
	if s.codec == nil {
		return "", errCodecMissing
	}
	var key string
	if crypto.IsLegacyFormat(p.APIKeyEncrypted) {
		var err error
		if key, err = s.codec.Decrypt(p.APIKeyEncrypted); err != nil {
			return "", errs.ErrInternal.WithDetail("渠道密钥解密失败: " + err.Error())
		}
		enc, _, encErr := s.encryptKey(key, p.ID)
		if encErr == nil {
			// 先记住数据库里的旧密文：回写失败时内存对象必须恢复成它。
			// 这个对象随后若被保存（比如用户改了渠道的其它字段），写进库
			// 的密文一旦是空串，用户配置的 API Key 就永久丢失。
			legacy := p.APIKeyEncrypted
			p.APIKeyEncrypted = enc
			merr := s.st.WithTx(ctx, func(tx store) error {
				return tx.Save(ctx, p)
			})
			if merr != nil {
				// 日志只记渠道 ID 与错误，不落任何密钥或密文值
				s.logger.Warn().Err(merr).Str("provider_id", p.ID).Msg("渠道密钥旧格式重加密回写失败，保持旧格式")
				p.APIKeyEncrypted = legacy
			}
		}
		return key, nil
	}
	var err error
	if key, err = s.codec.DecryptWithAAD(p.APIKeyEncrypted, p.ID); err != nil {
		return "", errs.ErrInternal.WithDetail("渠道密钥解密失败: " + err.Error())
	}
	return key, nil
}

// hasCapability 判断能力数组是否包含某能力。
func hasCapability(caps []string, c string) bool {
	for _, v := range caps {
		if v == c {
			return true
		}
	}
	return false
}

// hasModel 判断模型列表是否包含某模型 ID。
func hasModel(models ModelList, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

// firstModelWith 按能力挑选规则选模型 ID，没有则返回空串。连通性测试的
// 自动选模型与各模块的运行时选择（registry 的 firstCapabilityModel）走
// 同一份规则（SelectCapabilityModel）：否则「测试通过的模型」和「实际用的
// 模型」可能不是一个。
func firstModelWith(models ModelList, capability string) string {
	return SelectCapabilityModel(toModelCaps(models), capability)
}

// toModelRecords 把 DTO 模型列表换成表内 jsonb 记录。
func toModelRecords(models []ModelDTO) ModelList {
	out := make(ModelList, 0, len(models))
	for _, m := range models {
		out = append(out, ModelRecord{ID: m.ModelID, Label: m.DisplayName, Capabilities: m.Capabilities})
	}
	return out
}

// toResolved 组装解析结果。
func toResolved(p *Provider, key string) *Resolved {
	models := make([]ResolvedModel, 0, len(p.Models))
	for _, m := range p.Models {
		models = append(models, ResolvedModel{ID: m.ID, Label: m.Label, Capabilities: m.Capabilities})
	}
	caps := make([]string, 0, len(p.Capabilities))
	caps = append(caps, p.Capabilities...)
	return &Resolved{
		ID:           p.ID,
		Name:         p.Name,
		Type:         p.Type,
		BaseURL:      p.BaseURL,
		APIKey:       key,
		Capabilities: caps,
		Models:       models,
		SpeechVoice:  derefSpeechVoice(p.SpeechVoice),
	}
}

// speechVoicePtr 把请求/配置里的音色转成表列的可空值：空串按未配置（NULL）。
func speechVoicePtr(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// derefSpeechVoice 取音色的非空值视图：nil（列 NULL，未配置）与空串都归一成
// 空串，供解析结果与探测入参使用。
func derefSpeechVoice(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// checkProviderURL 校验渠道地址：只允许指向公网的 http(s) 地址，拒绝
// 环回、内网、链路本地与云元数据（SSRF 防护）。域名解析不到（NXDOMAIN）
// 时放行——取舍依据：解析不出来的主机连不上的本就连不上，不构成可探测的
// SSRF 向量；而且这里的前置校验看到的解析结果可能过期，真正的防线在拨号
// 那一刻——所有网关客户端的 Transport 都经 netguard 拨号器（解析一次、
// 只拨校验过的 IP），解析结果变化与重绑定都拦得住。拒绝时只给固定的中文
// 说明，不回显解析细节。
func checkProviderURL(ctx context.Context, raw string) error {
	if err := netguard.Check(ctx, raw); err != nil {
		if errors.Is(err, netguard.ErrResolve) {
			// 解析不出来的域名（NXDOMAIN 等）放行：拨号层兜底（见上）
			return nil
		}
		return errInvalidProviderURL
	}
	return nil
}

// normalizeBaseURL 去掉尾部斜杠，保证与 "/chat/completions" 等路径拼接正确。
func normalizeBaseURL(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}

// ensure Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)

// ---- 用量对账的窄方法（仅供装配层注入 Worker 的对账任务，不暴露成 HTTP） ----

// providerTypeOpenAICompatible 是可对账的渠道类型：只有这类渠道走
// OpenAI 兼容网关指向中转站，才有消耗日志接口可探测。
const providerTypeOpenAICompatible = "openai_compatible"

// BillingChannel 是用量对账需要的渠道最小集：ID、类型、地址与解密后的
// 密钥。APIKey 只在内存里传给对账适配层，调用方不得写日志、不得放进
// 任何响应。
type BillingChannel struct {
	ID      string
	BaseURL string
	APIKey  string
	Type    string
}

// ListBillingChannels 按 ID 列表返回启用中的 openai_compatible 渠道（跨
// 用户：对账是 Worker 的全局周期任务，逐渠道拉取各自的消耗日志）。只解密
// 本轮有活动用量的渠道，缩小明文密钥在内存里的暴露面。密钥解密失败的渠道
// 跳过并记日志：一把 Key 坏了不该挡住其余渠道对账。
func (s *Service) ListBillingChannels(ctx context.Context, providerIDs []string) ([]BillingChannel, error) {
	if len(providerIDs) == 0 {
		return []BillingChannel{}, nil
	}
	rows, err := s.st.ListEnabledByIDs(ctx, providerTypeOpenAICompatible, providerIDs)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询对账渠道失败: " + err.Error())
	}
	out := make([]BillingChannel, 0, len(rows))
	for i := range rows {
		p := &rows[i]
		key, derr := s.decryptKey(ctx, p)
		if derr != nil {
			// 日志只记渠道 ID 与错误，不落任何密钥或密文值
			s.logger.Warn().Err(derr).Str("provider_id", p.ID).Msg("对账跳过密钥解密失败的渠道")
			continue
		}
		out = append(out, BillingChannel{ID: p.ID, BaseURL: p.BaseURL, APIKey: key, Type: p.Type})
	}
	return out, nil
}
