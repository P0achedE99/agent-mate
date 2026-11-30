// knowledge 模块的自我登记：挂 /api/v1/knowledge-bases*，登记
// agentmate.ingest 队列的文档摄取消费者与一个周期回收任务（到期重试、
// 漏发布兜底与卡住处理回收）。渠道、文件、会话、智能体四个跨模块依赖在本
// 文件里适配成本模块声明的窄接口，knowledge 包自身不导入这些模块的具体
// 类型。AgentMountGateway（智能体挂载网关）也在这里接线：删除知识库的
// 409 保护与级联取消挂载落在智能体侧的 repo，knowledge 只见接口；放在
// 本文件而不是 registry/agents.go，是因为注入点是本文件的
// newKnowledgeService 构造函数（NewService 的第 9 个参数），只有这里能
// 在构造时把网关递进去。
package registry

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/docparse"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
)

func init() {
	Register(Definition{
		Name:  "knowledge",
		Order: 70, // 依赖渠道（20）、文件（30）、智能体（40）、会话（50）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newKnowledgeService(c)
			h := knowledge.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		Worker: func(w *app.Worker) map[string]app.ConsumerFunc {
			c := w.C()
			svc := newKnowledgeService(c)
			return map[string]app.ConsumerFunc{
				knowledge.IngestQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandleIngestTask(ctx, d.Body)
				},
			}
		},
		// 周期任务：每 3 分钟回收一次——到期重试与漏发布的 pending 重新排队、
		// 卡在 processing 超过 15 分钟的文档回收。互斥由 app.Job 的 Redis 锁
		// 保证；间隔短于最短重试间隔（1 分钟粒度足够），不做补跑（漏掉的
		// 一轮由下一轮覆盖，任务本身就是兜底性质的扫描）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newKnowledgeService(w.C())
			return []app.Job{
				{Name: "knowledge.requeue", Every: 3 * time.Minute, Timeout: time.Minute, Run: svc.RunRequeuePass},
			}
		},
	})
}

// newKnowledgeService 构造知识库模块服务并完成窄接口适配。providers 的
// service 无状态，按各注册文件的同一方式现场构造实例；智能体挂载网关懒
// 解析共享实例（与共享智能体实例互为依赖，见 kbMountGateway）。
func newKnowledgeService(c *app.Container) *knowledge.Service {
	prov := newProvidersService(c)
	return knowledge.NewService(
		knowledge.NewRepo(c.DB),
		knowledgeFileGateway{inner: file.NewService(c)},
		knowledgeObjectStore{cli: c.OSS, bucket: c.Bucket},
		knowledgeModelGateway{prov: prov, log: c.Logger.With().Str("module", "knowledge_model_gateway").Logger()},
		knowledgeFetchGateway{prov: prov, usage: c.Usage},
		knowledgeOCRGateway{prov: prov, usage: c.Usage},
		docparseSourceParser{}, // 真实多格式解析器（pdf/docx/xlsx/pptx/txt/md/html/csv）
		knowledgeEventPublisher{inner: sharedChatService(c).Events()},
		&kbMountGateway{c: c}, // AgentMountGateway：删除保护与级联取消挂载
		knowledgeMQPublisher{inner: c.MQ},
		c.Logger,
	)
}

// 编译期断言：两个适配器满足 knowledge 声明的窄接口。
var (
	_ knowledge.SourceParser      = docparseSourceParser{}
	_ knowledge.AgentMountGateway = (*kbMountGateway)(nil)
)

// docparseSourceParser 把 infra/docparse 的多格式解析器适配成
// knowledge.SourceParser。两边对文档类型的命名一一对应（pdf|docx|xlsx|
// pptx|txt|md|html|csv），无需映射表。没有抓取渠道的 url 来源文档由
// knowledge/ingest.go 直连抓取后按内容类型（txt/md/csv/html）送进本适配器，
// 摄取时也不会出现 KindURL；走抓取渠道的 url 来源拿到的是 Markdown 正文，
// 不经过解析器。
type docparseSourceParser struct{}

// Extract 实现 knowledge.SourceParser。docparse 的三类失败全部换成知识库的
// 422 业务错误（同为 12100 码、不同 UserMsg，摄取侧按哨兵精确区分）：不支持的
// 类型保持与内置解析器同一失败归类（摄取流水线靠它转成永久失败）；损坏与
// 超限以前原样透传内部错误、预览接口会落成 500，现在给出中文说明。
func (docparseSourceParser) Extract(ctx context.Context, kind string, r io.ReaderAt, size int64) (*knowledge.ParsedSource, error) {
	doc, err := docparse.Extract(ctx, docparse.Kind(kind), r, size)
	if err != nil {
		switch {
		case errors.Is(err, docparse.ErrUnsupportedKind):
			return nil, knowledge.ErrUnsupportedFormat.WithDetail("解析器不支持类型 " + kind)
		case errors.Is(err, docparse.ErrCorrupted):
			return nil, knowledge.ErrParseCorrupted.WithDetail("解析器判定文件损坏: " + err.Error())
		case errors.Is(err, docparse.ErrTooLarge):
			return nil, knowledge.ErrParseTooLarge.WithDetail("超过解析上限: " + err.Error())
		default:
			return nil, err
		}
	}
	pages := make([]knowledge.ParsedPage, 0, len(doc.Pages))
	for _, p := range doc.Pages {
		pages = append(pages, knowledge.ParsedPage{Number: p.Number, Text: p.Text})
	}
	return &knowledge.ParsedSource{
		Pages:      pages,
		CharCount:  doc.CharCount,
		Suspicious: doc.Suspicious(),
		Warnings:   doc.Warnings,
	}, nil
}

// kbMountGateway 把智能体模块的 service 适配成 knowledge.AgentMountGateway：
// 删除知识库前的挂载统计与级联取消挂载。查询与写入都落在智能体模块自己的
// repo（knowledge_base_ids 是智能体表的 jsonb 列），跨模块不直接碰对方的表。
// 智能体实例懒解析：共享智能体实例的知识库网关又指回本知识库服务，两边
// 互为依赖，构造期直接取会在 sync.Once 里重入死锁。
type kbMountGateway struct {
	c     *app.Container
	once  sync.Once
	inner *agents.Service
}

// service 懒解析共享智能体实例（进程内一次）。
func (g *kbMountGateway) service() *agents.Service {
	g.once.Do(func() { g.inner = sharedAgentsService(g.c) })
	return g.inner
}

// CountMountingAgents 统计挂载了该知识库的智能体数量（跨用户：共享库可以
// 被任何用户挂载，保护与级联都要覆盖到他们，见 agents.Repo.CountKBMounts）。
func (g *kbMountGateway) CountMountingAgents(ctx context.Context, knowledgeBaseID string) (int64, error) {
	return g.service().CountMountingAgents(ctx, knowledgeBaseID)
}

// UnmountFromAgents 把该知识库从所有挂载它的智能体上移除，返回受影响数量。
func (g *kbMountGateway) UnmountFromAgents(ctx context.Context, knowledgeBaseID string) (int64, error) {
	return g.service().UnmountFromAgents(ctx, knowledgeBaseID)
}

// knowledgeFileGateway 把文件模块的文档源能力适配成 knowledge.FileSource
// （归属与用途校验由文件模块完成）。除了只读元数据，还带着「长期保留」
// 开关：文档入库标记源文件不过期（MarkPersistent），移除 / 换源 / 删除时
// 写回保留期（ReleasePersistent）——文件模块自己不知道知识库的引用关系，
// 引用变化由知识库侧驱动。
type knowledgeFileGateway struct{ inner file.Service }

// GetDocumentFile 转发文件元数据与对象键（经 DocumentSource 窄接口，归属与
// 用途校验在文件模块内完成）。
func (g knowledgeFileGateway) GetDocumentFile(ctx context.Context, userID, fileID string) (knowledge.DocumentFileMeta, error) {
	m, err := file.AsDocumentSource(g.inner).GetDocumentFile(ctx, userID, fileID)
	if err != nil {
		return knowledge.DocumentFileMeta{}, err
	}
	return knowledge.DocumentFileMeta{
		ID:        m.ID,
		ObjectKey: m.ObjectKey,
		FileName:  m.FileName,
		MimeType:  m.MimeType,
		SizeBytes: m.SizeBytes,
		Purpose:   m.Purpose,
	}, nil
}

// MarkPersistent 转发「标记长期保留」（清除源文件的 7 天保留期）。
func (g knowledgeFileGateway) MarkPersistent(ctx context.Context, userID, fileID string) error {
	return g.inner.MarkPersistent(ctx, userID, fileID)
}

// ReleasePersistent 转发「撤销长期保留」（写回 7 天保留期，已过线的即刻过期）。
func (g knowledgeFileGateway) ReleasePersistent(ctx context.Context, userID, fileID string) error {
	return g.inner.ReleasePersistent(ctx, userID, fileID)
}

// knowledgeObjectStore 把 MinIO 客户端适配成 knowledge.ObjectStore。
type knowledgeObjectStore struct {
	cli    *minio.Client
	bucket string
}

// GetObject 读取对象内容并写入 w，返回实际字节数。
func (o knowledgeObjectStore) GetObject(ctx context.Context, key string, w io.Writer) (int64, error) {
	obj, err := o.cli.GetObject(ctx, o.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return 0, err
	}
	defer obj.Close()
	return io.Copy(w, obj)
}

// knowledgeModelGateway 把渠道模块的 service 适配成 knowledge.EmbedModelGateway：
// 向量与重排序按用户解析渠道并构造带用量观察者的模型实例。带 logger：
// 重排序歧义选择要记 Warn（见 RerankerFor）。
type knowledgeModelGateway struct {
	prov *providers.Service
	log  zerolog.Logger
}

// EmbedderFor 返回该用户的默认向量渠道、渠道 ID 与按能力挑选规则选出的
// 向量模型。
func (g knowledgeModelGateway) EmbedderFor(ctx context.Context, userID string) (llm.Embedder, string, string, error) {
	ad, providerID, modelID, _, err := g.capabilityModel(ctx, userID, providers.CapEmbedding, "", "")
	if err != nil {
		return nil, "", "", err
	}
	e, ok := ad.(llm.Embedder)
	if !ok {
		return nil, "", "", knowledge.ErrChannelNoEmbed.WithDetail("该渠道类型不支持向量能力")
	}
	return e, providerID, modelID, nil
}

// EmbedderForModel 按显式指定的渠道与模型返回向量实现（渠道须属于该用户
// 且模型具备向量能力）。
func (g knowledgeModelGateway) EmbedderForModel(ctx context.Context, userID, providerID, modelID string) (llm.Embedder, error) {
	ad, _, _, _, err := g.capabilityModel(ctx, userID, providers.CapEmbedding, providerID, modelID)
	if err != nil {
		return nil, err
	}
	e, ok := ad.(llm.Embedder)
	if !ok {
		return nil, knowledge.ErrChannelNoEmbed.WithDetail("该渠道类型不支持向量能力")
	}
	return e, nil
}

// RerankerFor 返回该用户的重排序渠道实现、渠道 ID 与选中的模型 ID。
// 渠道 ID 随模型一起带回：检索侧重排调用失败时要把「哪个渠道的哪个模型
// 失败了」记进日志（不带回就只剩业务码，无法定位渠道）。
func (g knowledgeModelGateway) RerankerFor(ctx context.Context, userID string) (llm.Reranker, string, string, error) {
	ad, providerID, modelID, modelCaps, err := g.capabilityModel(ctx, userID, providers.CapRerank, "", "")
	if err != nil {
		return nil, "", "", err
	}
	// 歧义选择告警：选中的模型同时具备向量能力，多半是预置渠道把渠道能力
	// 复制给了每个模型所致——能跑但上游会报错或浪费调用，提示用户给模型
	// 单独标注能力。
	if hasString(modelCaps, providers.CapEmbedding) {
		g.log.Warn().Str("provider_id", providerID).Str("model_id", modelID).
			Msg("重排序能力选中了同时具备向量能力的模型，建议在渠道里给模型单独标注能力")
	}
	r, ok := ad.(llm.Reranker)
	if !ok {
		return nil, "", "", knowledge.ErrChannelNoEmbed.WithDetail("该渠道类型不支持重排序能力")
	}
	return r, providerID, modelID, nil
}

// capabilityModel 解析某能力的渠道并构造带观察者的模型网关：显式给了
// providerID 时按指定渠道解析（模型必须在渠道列表里），否则取用户默认
// 渠道；模型缺省时按能力挑选规则选一个。选中模型的能力清单一并返回，
// 供调用方做歧义告警，不重复解析渠道。
func (g knowledgeModelGateway) capabilityModel(ctx context.Context, userID, capability, providerID, modelID string) (llm.Adapter, string, string, []string, error) {
	var (
		r   *providers.Resolved
		err error
	)
	if providerID != "" {
		r, err = g.prov.Resolve(ctx, userID, providerID)
	} else {
		r, err = g.prov.ResolveDefault(ctx, userID, capability)
	}
	if err != nil {
		return nil, "", "", nil, err
	}
	if modelID == "" {
		modelID = firstCapabilityModel(r, capability)
		if modelID == "" {
			return nil, "", "", nil, knowledge.ErrChannelNoEmbed.WithDetail("渠道下没有具备 " + capability + " 能力的模型")
		}
	} else if !r.HasModel(modelID) {
		return nil, "", "", nil, knowledge.ErrChannelNoEmbed.WithDetail("模型不在渠道的模型列表中")
	}
	var modelCaps []string
	for _, m := range r.Models {
		if m.ID == modelID {
			modelCaps = m.Capabilities
			break
		}
	}
	ad, err := llm.NewWithObserver(r.Endpoint(), g.prov.Observe(r.ID))
	if err != nil {
		return nil, "", "", nil, err
	}
	return ad, r.ID, modelID, modelCaps, nil
}

// hasString 判断字符串切片是否包含某个值。
func hasString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// knowledgeFetchGateway 把渠道模块的抓取渠道适配成 knowledge.WebFetchGateway
// （底层是 DeepSeek 工具网关的网页抓取）。
type knowledgeFetchGateway struct {
	prov  *providers.Service
	usage *usagex.Recorder
}

// HasFetchChannel 判断该用户是否配置了具备抓取能力的渠道。
func (g knowledgeFetchGateway) HasFetchChannel(ctx context.Context, userID string) bool {
	_, err := g.prov.ResolveDefault(ctx, userID, providers.CapFetch)
	return err == nil
}

// FetchPage 抓取网页正文（Markdown）。仅在 HasFetchChannel 为真时调用。
func (g knowledgeFetchGateway) FetchPage(ctx context.Context, userID, pageURL string) (string, string, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapFetch)
	if err != nil {
		return "", "", err
	}
	cli := deepseek.New(deepseek.Config{
		BaseURL:  r.BaseURL,
		APIKey:   r.APIKey,
		Observer: &deepseekUsageBridge{rec: g.usage, providerID: r.ID},
	})
	res, err := cli.Fetch(ctx, deepseek.FetchRequest{URL: pageURL})
	if err != nil {
		return "", "", err
	}
	return res.Title, res.Content, nil
}

// knowledgeOCRGateway 把渠道模块的 OCR 渠道适配成 knowledge.OCRGateway
// （底层是 DeepSeek 工具网关的文档识别）。
type knowledgeOCRGateway struct {
	prov  *providers.Service
	usage *usagex.Recorder
}

// HasOCRChannel 判断该用户是否配置了具备 OCR 能力的渠道。
func (g knowledgeOCRGateway) HasOCRChannel(ctx context.Context, userID string) bool {
	_, err := g.prov.ResolveDefault(ctx, userID, providers.CapOCR)
	return err == nil
}

// RecognizerFor 返回该用户的 OCR 实现。仅在 HasOCRChannel 为真时调用。
func (g knowledgeOCRGateway) RecognizerFor(ctx context.Context, userID string) (knowledge.Recognizer, error) {
	r, err := g.prov.ResolveDefault(ctx, userID, providers.CapOCR)
	if err != nil {
		return nil, err
	}
	cli := deepseek.New(deepseek.Config{
		BaseURL:  r.BaseURL,
		APIKey:   r.APIKey,
		Observer: &deepseekUsageBridge{rec: g.usage, providerID: r.ID},
	})
	return knowledgeRecognizer{cli: cli}, nil
}

// knowledgeRecognizer 把 DeepSeek 的文档识别适配成 knowledge.Recognizer：
// 页号从上游的 0 起下标换算成 1 起页码。
type knowledgeRecognizer struct {
	cli *deepseek.Client
}

// Recognize 识别整个文档，按页返回文字。
func (r knowledgeRecognizer) Recognize(ctx context.Context, filename string, data []byte) ([]knowledge.OCRPage, error) {
	res, err := r.cli.RecognizeDocument(ctx, deepseek.DocumentRequest{
		File:     data,
		Filename: filename,
		Purpose:  deepseek.PurposeTextRecognition,
	})
	if err != nil {
		return nil, err
	}
	out := make([]knowledge.OCRPage, 0, len(res.Pages))
	for _, p := range res.Pages {
		out = append(out, knowledge.OCRPage{Number: p.Index + 1, Text: p.Text})
	}
	return out, nil
}

// knowledgeEventPublisher 把会话模块的同步通道适配成 knowledge.EventPublisher
// （文档状态与进度事件 knowledge_document.updated 走同一通道下发）。
type knowledgeEventPublisher struct {
	inner chatEvents
}

// chatEvents 是会话模块同步通道的最小形状（chat.Service.Events() 的返回值），
// 用接口别名避免在本文件硬依赖 chat 包的完整类型。
type chatEvents interface {
	Publish(ctx context.Context, userID, eventType string, data any) error
}

// PublishDocumentUpdated 实现 knowledge.EventPublisher：按契约
// KnowledgeDocumentUpdatedEventData 包成 {"document": <文档对象>} 发布。
// 客户端按 data.document 解析，发扁平对象会拿到 undefined 抛 TypeError。
func (p knowledgeEventPublisher) PublishDocumentUpdated(ctx context.Context, userID string, doc knowledge.KnowledgeDocumentDTO) error {
	return p.inner.Publish(ctx, userID, "knowledge_document.updated", documentUpdatedEvent{Document: doc})
}

// documentUpdatedEvent 对应契约 KnowledgeDocumentUpdatedEventData。
type documentUpdatedEvent struct {
	Document knowledge.KnowledgeDocumentDTO `json:"document"`
}

// knowledgeMQPublisher 把 RabbitMQ 连接适配成 knowledge.MQPublisher。
type knowledgeMQPublisher struct{ inner *mqx.Conn }

// Publish 发布一条消息到指定队列。
func (p knowledgeMQPublisher) Publish(ctx context.Context, queue string, body []byte) error {
	return p.inner.Publish(ctx, queue, body)
}

// deepseekUsageBridge 把 DeepSeek 网关的用量记录接到 usagex 落库（与 chat
// 模块的桥接同一做法）：上游上报的记录不带用户归属，用户 ID 从 context
// 补齐、渠道 ID 由桥接器自带；补不齐的记录由 usagex 入库前丢弃。
type deepseekUsageBridge struct {
	rec        *usagex.Recorder
	providerID string
}

// OnUsage 实现 deepseek.UsageObserver。必须快速返回，转投异步记录器即可。
func (b *deepseekUsageBridge) OnUsage(ctx context.Context, r deepseek.UsageRecord) {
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
