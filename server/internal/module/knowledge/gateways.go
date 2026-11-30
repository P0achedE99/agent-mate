package knowledge

import (
	"context"
	"io"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
)

// IngestQueue 是文档摄取任务队列，拓扑在 internal/infra/mq 一次性声明
// （agentmate.ingest），本模块只在 registry 里登记消费者，不自建拓扑。
const IngestQueue = "agentmate.ingest"

// ingestTask 是队列里的一条摄取任务（消息体与编排者约定的 JSON 一致）。
// attempt 只是发布方记录的排队序号，领取互斥以数据库的条件更新为准。
type ingestTask struct {
	DocumentID string `json:"document_id"`
	Attempt    int    `json:"attempt"`
}

// DocumentFileMeta 是摄取需要的最小文件元数据（含对象键）。
type DocumentFileMeta struct {
	ID        string
	ObjectKey string
	FileName  string
	MimeType  string
	SizeBytes int64
	Purpose   string
}

// FileSource 是本模块向文件模块声明的窄接口：按 ID 取「document」用途的
// 文件元数据与对象键（带归属校验，非本人或用途不符按不存在处理），并驱动
// 源文件的「长期保留」开关——上传来源的文档入库时标记源文件不过期
// （MarkPersistent），移除 / 换源 / 删除时写回 7 天保留期（ReleasePersistent）。
// 实现由装配层适配 file 模块，本模块不导入其类型。
type FileSource interface {
	GetDocumentFile(ctx context.Context, userID, fileID string) (DocumentFileMeta, error)
	// MarkPersistent 标记源文件长期保留（清除其预计过期时刻）。只在文档
	// 建档成功路径上调用。
	MarkPersistent(ctx context.Context, userID, fileID string) error
	// ReleasePersistent 撤销长期保留（写回 7 天保留期；已过线的即刻过期，
	// 由文件模块的清理任务删对象）。移除 / 换源 / 删除文档的收尾调用。
	ReleasePersistent(ctx context.Context, userID, fileID string) error
}

// ObjectStore 是对象读取的窄接口（MinIO 适配由装配层注入）。
type ObjectStore interface {
	// GetObject 把对象内容写入 w，返回实际字节数。大小上限由调用方控制
	//（沿用文件模块对 document 用途的上限）。
	GetObject(ctx context.Context, key string, w io.Writer) (int64, error)
}

// EmbedModelGateway 是本模块向渠道模块声明的窄接口：向量与重排序能力。
// 实现由装配层适配 providers（含密钥解密与用量观察者），本模块不导入其类型。
type EmbedModelGateway interface {
	// EmbedderFor 返回该用户的默认向量渠道实现、渠道 ID 与模型 ID（解析
	// 规则：默认渠道优先，否则最新的启用渠道；模型取渠道里第一个具备
	// 向量能力的）。
	EmbedderFor(ctx context.Context, userID string) (embedder llm.Embedder, providerID, modelID string, err error)
	// EmbedderForModel 按显式指定的渠道与模型返回向量实现（建库/改库时
	// 用户明确给了 embedding.provider_id + model）。
	EmbedderForModel(ctx context.Context, userID, providerID, modelID string) (embedder llm.Embedder, err error)
	// RerankerFor 返回该用户的重排序渠道实现、渠道 ID 与模型 ID；未配置
	// 渠道时返回错误。渠道 ID 一并返回：检索侧重排调用失败要按「哪个渠道
	// 的哪个模型」记日志定位问题。
	RerankerFor(ctx context.Context, userID string) (reranker llm.Reranker, providerID, modelID string, err error)
}

// WebFetchGateway 是网页抓取的窄接口：url 来源的文档优先走用户配置的
// 抓取渠道；实现由装配层适配（deepseek 工具网关）。
type WebFetchGateway interface {
	// HasFetchChannel 判断该用户是否配置了具备抓取能力的渠道。
	HasFetchChannel(ctx context.Context, userID string) bool
	// FetchPage 抓取网页正文（Markdown）。仅在 HasFetchChannel 为真时调用。
	FetchPage(ctx context.Context, userID, pageURL string) (title, content string, err error)
}

// OCRPage 是单页识别结果，Number 从 1 开始（与 ParsedPage 对齐）。
type OCRPage struct {
	Number int
	Text   string
}

// Recognizer 是扫描件识别的窄能力接口（装配层适配 deepseek 的文档识别）。
type Recognizer interface {
	// Recognize 识别整个文档文件，按页返回文字。
	Recognize(ctx context.Context, filename string, data []byte) ([]OCRPage, error)
}

// OCRGateway 是扫描件识别的窄接口：解析结果可疑或内容是图片时回退调用。
type OCRGateway interface {
	// HasOCRChannel 判断该用户是否配置了具备 OCR 能力的渠道。
	HasOCRChannel(ctx context.Context, userID string) bool
	// RecognizerFor 返回该用户的 OCR 实现；仅在 HasOCRChannel 为真时调用。
	RecognizerFor(ctx context.Context, userID string) (Recognizer, error)
}

// EventPublisher 是同步通道的窄接口：文档状态与进度变化时发布
// knowledge_document.updated 事件。事件名与数据包装（{"document": <文档>}，
// 契约 KnowledgeDocumentUpdatedEventData）由装配层适配器统一负责，与
// notify/auth 的事件发布器同一分工；可为 nil：没有它只写库不发事件。
type EventPublisher interface {
	PublishDocumentUpdated(ctx context.Context, userID string, doc KnowledgeDocumentDTO) error
}

// AgentMountGateway 是本模块向智能体模块声明的可选能力接口：删除知识库
// 前的挂载统计与级联取消挂载。**由智能体模块在汇合时接线**（智能体侧的
// 挂载字段是 knowledge_base_ids JSONB 数组，迁移 000020 已就位），未接线时
// 本模块不做删除保护（此时智能体还没有挂载数据）。接线方按此定义实现：
//
//	type kbMountGateway struct{ inner *agents.Service }
//	func (g kbMountGateway) CountMountingAgents(ctx, kbID string) (int64, error)
//	func (g kbMountGateway) UnmountFromAgents(ctx, kbID string) (int64, error)
//
// 并在注册文件里把实例传给 knowledge.NewService 的 mounts 参数。
type AgentMountGateway interface {
	// CountMountingAgents 统计挂载了该知识库的智能体数量（跨用户，因为
	// 管理员场景下挂载者不一定是库的所有者）。
	CountMountingAgents(ctx context.Context, knowledgeBaseID string) (int64, error)
	// UnmountFromAgents 把该知识库从所有挂载它的智能体上取消挂载，
	// 返回受影响的智能体数量。
	UnmountFromAgents(ctx context.Context, knowledgeBaseID string) (int64, error)
}

// MQPublisher 是队列发布的窄接口（RabbitMQ 适配由装配层注入）。
type MQPublisher interface {
	Publish(ctx context.Context, queue string, body []byte) error
}
