// Package knowledge 实现知识库：知识库与文档管理、异步摄取流水线
// （解析 → 扫描件 OCR 回退 → 分块 → 向量化 → 入库）、混合检索
// （向量 + 关键词融合 + 可选重排序）、分块预览与检索测试。
// 表结构见迁移 000017_knowledge。
package knowledge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 知识库可见性、文档状态等取值，与迁移 000017 的检查约束一致。
const (
	// VisibilityPrivate 私有库：只有所有者可访问。
	VisibilityPrivate = "private"
	// VisibilityShared 共享库：对全部登录用户开放读、检索与挂载，写仍限所有者。
	VisibilityShared = "shared"

	// StatusPending 待处理：已排队等待摄取。
	StatusPending = "pending"
	// StatusProcessing 处理中：已被某个消费者领取。
	StatusProcessing = "processing"
	// StatusReady 就绪：分块与向量已入库，可参与检索。
	StatusReady = "ready"
	// StatusFailed 失败：永久失败或自动重试耗尽，等用户手动重试。
	StatusFailed = "failed"

	// StageParse 解析阶段。
	StageParse = "parse"
	// StageOCR 扫描件识别阶段。
	StageOCR = "ocr"
	// StageChunk 分块阶段。
	StageChunk = "chunk"
	// StageEmbed 向量化阶段。
	StageEmbed = "embed"
	// StageIndex 入库阶段。
	StageIndex = "index"

	// SourceUpload 上传文件来源。
	SourceUpload = "upload"
	// SourceURL 网页地址来源。
	SourceURL = "url"

	// KindURL 标记网页来源文档；其余 kind 与 docparse 的类型一致。
	KindURL = "url"
	// 文本类 kind（内置纯文本解析器只认这三种）。
	KindTXT = "txt"
	KindMD  = "md"
	KindCSV = "csv"
)

// validKinds 是 kind 的全部合法取值（与迁移检查约束一致）。
var validKinds = []string{"pdf", "docx", "xlsx", "pptx", KindTXT, KindMD, "html", KindCSV, KindURL}

// 列表 scope 的取值。
const (
	ScopeMine   = "mine"
	ScopeShared = "shared"
	ScopeAll    = "all"
)

// maxTitleRunes 是文档标题长度上限（契约：最长 512 字）。
const maxTitleRunes = 512

// 文档 error_code 的稳定取值（写进 knowledge_documents.error_code）。
const (
	// DocErrUnsupportedFormat 格式暂不支持（永久失败：等真实解析器接线或手动处理）。
	DocErrUnsupportedFormat = "unsupported_format"
	// DocErrParseFailed 解析失败或解析后没有可用文本（永久失败）。
	DocErrParseFailed = "parse_failed"
	// DocErrSourceMissing 源文件已被删除或用途不对（永久失败）。
	DocErrSourceMissing = "source_missing"
	// DocErrSourceTooLarge 源内容超过大小上限（永久失败）。
	DocErrSourceTooLarge = "source_too_large"
	// DocErrSourceFetchFailed 源获取失败：网络、对象存储或抓取渠道（瞬时失败）。
	DocErrSourceFetchFailed = "source_fetch_failed"
	// DocErrOCRRequired 内容疑似扫描件但用户没有配置带 OCR 能力的渠道（永久失败）。
	DocErrOCRRequired = "ocr_required"
	// DocErrEmbedFailed 向量化调用失败。两种落法：渠道/模型临时故障是瞬时
	// 失败（自动重试）；没有任何可用向量渠道、库绑定的渠道已删或不归本人、
	// 渠道失去向量能力是配置缺口，按永久失败收口并给引导文案。
	DocErrEmbedFailed = "embedding_failed"
	// DocErrDimMismatch 向量维度与库锁定的维度不一致（永久失败：模型与库不匹配）。
	DocErrDimMismatch = "embedding_dim_mismatch"
	// DocErrStorageFailed 分块入库失败（瞬时失败，自动重试）。
	DocErrStorageFailed = "storage_failed"
	// DocErrTransient 其他瞬时失败（网络、限流、上游 5xx，自动重试）。
	DocErrTransient = "transient_failed"
)

// 业务错误码，号段 12100-12199（编排者分配给 knowledge 模块；契约示例里
// 的 119xx 由编排者统一改写成 121xx）。
//   - 12100：全部校验类 422（含 scope/status/检索参数/分块配置/向量渠道
//     不可用/格式不支持——契约把它们都归入 422）；
//   - 12101：删除仍被挂载的知识库（409，data.agent_count 带数量）；
//   - 12102：文档处理中不可做的操作（删除/重索引/替换，409）；
//   - 12103：非 failed 状态的文档不可重试（409）。
//
// 资源不存在（含越权访问与共享库的写操作）一律用通用 404，不区分
// 「不存在」与「无权访问」。
var (
	errInvalidKB = errs.New(12100, http.StatusUnprocessableEntity, "请求参数不合法")
	// errNoEmbedding 创建/修改知识库或检索时解析不到可用的向量渠道或模型。
	errNoEmbedding = errs.New(12100, http.StatusUnprocessableEntity,
		"没有可用的向量渠道或向量模型，请先在服务渠道里配置具备向量能力的渠道")
	// errEmbedModelInvalid 显式指定的向量渠道或模型不可用（不存在、无权或无向量能力）。
	errEmbedModelInvalid = errs.New(12100, http.StatusUnprocessableEntity,
		"指定的向量渠道或模型不可用，请检查渠道配置")
	// errUnsupportedFormat 解析器不认识的类型（预览接口直接对外；摄取流水线
	// 把它转成文档的永久失败）。装配层接上真实解析器后内置解析器只是兜底，
	// 对外说明不再枚举内置解析器自己的格式清单。
	errUnsupportedFormat = errs.New(12100, http.StatusUnprocessableEntity,
		"暂不支持该文档格式，请转换为支持的格式后重试")
	// errParseCorrupted 解析器认定文件损坏（含密码保护、OOXML 结构异常）。
	// 以前直接透传解析器的内部错误落成 500，预览接口必须给出 422 的中文说明。
	errParseCorrupted = errs.New(12100, http.StatusUnprocessableEntity,
		"文件无法解析，可能已损坏或受密码保护")
	// errParseTooLarge 超过解析器的页数/文本量上限。给明确说明，让用户知道
	// 要拆分文件而不是反复重试。
	errParseTooLarge = errs.New(12100, http.StatusUnprocessableEntity,
		"文件超过解析上限（最多 1000 页、总文本量 800 万字符），请拆分后再导入")
	// errDocProcessing 文档处理中不可做的操作（删除/重索引/替换，409）。
	errDocProcessing = errs.New(12102, http.StatusConflict,
		"这个文档正在处理中，请等处理完成或先停止")
	// errDocNotRetryable 文档不是 failed 状态，不能手动重试。
	errDocNotRetryable = errs.New(12103, http.StatusConflict,
		"只有处理失败的文档才能重试")
	// errInvalidQuery 检索测试参数不合法。
	errInvalidQuery = errs.New(12100, http.StatusUnprocessableEntity, "检索参数不合法")
	// errInvalidScope 列表 scope 不合法。
	errInvalidScope = errs.New(12100, http.StatusUnprocessableEntity, "scope 只允许 mine、shared、all")
)

// ErrChannelNoEmbed 供装配层（registry）在解析不到可用模型/能力时复用，
// 属于本模块号段的业务错误，不放在 registry 包里。
var ErrChannelNoEmbed = errNoEmbedding

// ErrUnsupportedFormat 供装配层的 docparse 适配器复用：真实解析器不认识的
// 类型要与内置解析器归为同一个业务错误（12100/422）——摄取流水线靠这个
// 业务码识别「格式不支持」并转成文档的永久失败，预览接口直接透出说明。
var ErrUnsupportedFormat = errUnsupportedFormat

// ErrParseCorrupted 供装配层的 docparse 适配器把解析器的「文件损坏」错误
// 换成知识库的业务错误（12100/422）：预览接口直接透出中文说明，摄取流水线
// 按解析失败归类为永久失败。与 ErrUnsupportedFormat 同码不同义——摄取侧
// 用 businessSentinelIs 区分，不能只比业务码。
var ErrParseCorrupted = errParseCorrupted

// ErrParseTooLarge 供装配层的 docparse 适配器把解析器的「超过页数/文本量
// 上限」错误换成知识库的业务错误（12100/422，说明带具体上限）。
var ErrParseTooLarge = errParseTooLarge

// KBInUseData 是删除知识库冲突（409）响应的 data：挂载该库的智能体数量。
type KBInUseData struct {
	AgentCount int64 `json:"agent_count"`
}

// errKBInUse 构造「仍被智能体挂载」的 409 业务错误（12101），数量同时出现
// 在给用户看的说明与响应包 data 里（口径同智能体模块的删除保护）。
func errKBInUse(n int64) *errs.Error {
	return errs.NewConflict(12101,
		fmt.Sprintf("有 %d 个智能体挂载了这个知识库，可改用级联删除", n),
		KBInUseData{AgentCount: n})
}

// ---- 表模型 ----

// ChunkingConfig 是知识库的分块配置（knowledge_bases.chunk_config 的形状，
// 与契约 ChunkingConfig 一致）。块大小与重叠的单位是字符；token 数只在
// 输出时用 EstimateTokens 估算。落库前必须经 Normalize 补默认值并校验
// （默认值由应用层补齐，数据库的形状约束只兜底）。
type ChunkingConfig struct {
	Strategy  string `json:"strategy"`
	ChunkSize int    `json:"chunk_size"`
	Overlap   int    `json:"overlap"`
	Separator string `json:"separator"`
}

// 分块配置的默认值与边界（与迁移 000017 的形状约束一致）。
const (
	StrategyFixed     = "fixed"
	StrategySeparator = "separator"
	// DefaultChunkSize 默认块大小（字符）。
	DefaultChunkSize = 800
	// DefaultOverlap 默认块间重叠（字符）。
	DefaultOverlap = 120
	// DefaultSeparator 分隔符策略的默认分隔串。
	DefaultSeparator = "\n\n"
	// MinChunkSize / MaxChunkSize / MaxOverlap 契约边界。
	MinChunkSize = 200
	MaxChunkSize = 4000
	MaxOverlap   = 2000
	// MaxSeparatorLen 分隔符长度上限（与数据库约束一致）。
	MaxSeparatorLen = 64
)

// Normalize 补默认值并校验：strategy 缺省 fixed；chunk_size 缺省 800；
// overlap 缺省 120；separator 缺省 "\n\n"。不合法返回业务错误（422），
// 错误说明指明具体字段。
func (c ChunkingConfig) Normalize() (ChunkingConfig, error) {
	out := c
	if out.Strategy == "" {
		out.Strategy = StrategyFixed
	}
	if out.Strategy != StrategyFixed && out.Strategy != StrategySeparator {
		return out, errInvalidKB.WithUserMsg("chunking.strategy 只允许 fixed、separator").
			WithDetail("chunking.strategy 不合法")
	}
	if out.ChunkSize == 0 {
		out.ChunkSize = DefaultChunkSize
	}
	if out.ChunkSize < MinChunkSize || out.ChunkSize > MaxChunkSize {
		return out, errInvalidKB.WithUserMsg("chunking.chunk_size 须在 200 到 4000 之间").
			WithDetail("chunking.chunk_size 超出范围")
	}
	if out.Overlap == 0 && c.Overlap <= 0 {
		out.Overlap = DefaultOverlap
	}
	if out.Overlap < 0 || out.Overlap > MaxOverlap {
		return out, errInvalidKB.WithUserMsg("chunking.overlap 须在 0 到 2000 之间").
			WithDetail("chunking.overlap 超出范围")
	}
	if out.Overlap >= out.ChunkSize {
		return out, errInvalidKB.WithUserMsg("chunking.overlap 必须小于 chunking.chunk_size").
			WithDetail("overlap >= chunk_size")
	}
	if out.Separator == "" {
		out.Separator = DefaultSeparator
	}
	if n := len([]rune(out.Separator)); n > MaxSeparatorLen {
		return out, errInvalidKB.WithUserMsg("chunking.separator 不能超过 64 个字符").
			WithDetail("separator 超长")
	}
	return out, nil
}

// ParseChunkConfig 反序列化库里的 chunk_config（jsonb），带形状兜底校验。
func ParseChunkConfig(raw []byte) (ChunkingConfig, error) {
	var c ChunkingConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c); err != nil {
			return ChunkingConfig{}, err
		}
	}
	return c.Normalize()
}

// KnowledgeBase 是 knowledge_bases 表的行模型（迁移 000017）。
type KnowledgeBase struct {
	ID                  string          `gorm:"column:id;type:uuid"`
	UserID              string          `gorm:"column:user_id;type:uuid"`
	Name                string          `gorm:"column:name"`
	Description         string          `gorm:"column:description"`
	Visibility          string          `gorm:"column:visibility"`
	EmbeddingProviderID string          `gorm:"column:embedding_provider_id;type:uuid"`
	EmbeddingModel      string          `gorm:"column:embedding_model"`
	EmbeddingDims       int             `gorm:"column:embedding_dims"`
	ChunkConfig         json.RawMessage `gorm:"column:chunk_config;type:jsonb"`
	Rerank              bool            `gorm:"column:rerank"`
	CreatedAt           time.Time       `gorm:"column:created_at"`
	UpdatedAt           time.Time       `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (KnowledgeBase) TableName() string { return "knowledge_bases" }

// Chunking 取库的分块配置（解析失败时返回默认配置：库里的形状由数据库
// 约束保证，这里只兜底）。
func (kb *KnowledgeBase) Chunking() ChunkingConfig {
	c, err := ParseChunkConfig(kb.ChunkConfig)
	if err != nil {
		c, _ = ChunkingConfig{}.Normalize()
	}
	return c
}

// KnowledgeDocument 是 knowledge_documents 表的行模型（迁移 000017）。
type KnowledgeDocument struct {
	ID              string     `gorm:"column:id;type:uuid"`
	KnowledgeBaseID string     `gorm:"column:knowledge_base_id;type:uuid"`
	UserID          string     `gorm:"column:user_id;type:uuid"`
	Title           string     `gorm:"column:title"`
	SourceType      string     `gorm:"column:source_type"`
	SourceURL       *string    `gorm:"column:source_url"`
	FileID          *string    `gorm:"column:file_id;type:uuid"`
	Filename        string     `gorm:"column:filename"`
	ContentType     string     `gorm:"column:content_type"`
	SizeBytes       int64      `gorm:"column:size_bytes"`
	Kind            string     `gorm:"column:kind"`
	Status          string     `gorm:"column:status"`
	Stage           *string    `gorm:"column:stage"`
	Progress        int        `gorm:"column:progress"`
	ErrorCode       *string    `gorm:"column:error_code"`
	ErrorMessage    *string    `gorm:"column:error_message"`
	OCRApplied      bool       `gorm:"column:ocr_applied"`
	PageCount       int        `gorm:"column:page_count"`
	ChunkCount      int        `gorm:"column:chunk_count"`
	TokenCount      int        `gorm:"column:token_count"`
	CharCount       int        `gorm:"column:char_count"`
	Attempts        int        `gorm:"column:attempts"`
	NextAttemptAt   *time.Time `gorm:"column:next_attempt_at"`
	ProcessedAt     *time.Time `gorm:"column:processed_at"`
	CreatedAt       time.Time  `gorm:"column:created_at"`
	UpdatedAt       time.Time  `gorm:"column:updated_at"`
}

// TableName 绑定表名。
func (KnowledgeDocument) TableName() string { return "knowledge_documents" }

// KnowledgeChunk 是 knowledge_chunks 表的行模型（迁移 000017）。
// Embedding/SearchTSV 只在写入与检索路径使用，对外 DTO 不带。
type KnowledgeChunk struct {
	ID              string    `gorm:"column:id;type:uuid"`
	KnowledgeBaseID string    `gorm:"column:knowledge_base_id;type:uuid"`
	DocumentID      string    `gorm:"column:document_id;type:uuid"`
	UserID          string    `gorm:"column:user_id;type:uuid"`
	ChunkIndex      int       `gorm:"column:chunk_index"`
	Content         string    `gorm:"column:content"`
	Page            *int      `gorm:"column:page"`
	Section         *string   `gorm:"column:section"`
	TokenCount      int       `gorm:"column:token_count"`
	Embedding       Vector    `gorm:"column:embedding;type:vector"`
	EmbeddingDims   int       `gorm:"column:embedding_dims"`
	SearchTSV       string    `gorm:"column:search_tsv;->"` // 只读：由 SQL 生成，不回写
	CreatedAt       time.Time `gorm:"column:created_at"`
}

// TableName 绑定表名。
func (KnowledgeChunk) TableName() string { return "knowledge_chunks" }

// ---- DTO ----

// EmbeddingInfoDTO 对应契约里 KnowledgeBase.embedding 的形状。
type EmbeddingInfoDTO struct {
	ProviderID string `json:"provider_id"`
	Model      string `json:"model"`
	Dims       int    `json:"dims"`
}

// DocStatusCountsDTO 对应契约 KnowledgeBase.document_status_counts。
type DocStatusCountsDTO struct {
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	Ready      int64 `json:"ready"`
	Failed     int64 `json:"failed"`
}

// KnowledgeBaseDTO 对应契约 KnowledgeBase：对外输出对象。
type KnowledgeBaseDTO struct {
	ID                   string             `json:"id"`
	Name                 string             `json:"name"`
	Description          string             `json:"description"`
	Visibility           string             `json:"visibility"`
	Embedding            EmbeddingInfoDTO   `json:"embedding"`
	Chunking             ChunkingConfig     `json:"chunking"`
	Rerank               bool               `json:"rerank"`
	IsOwner              bool               `json:"is_owner"`
	DocumentCount        int64              `json:"document_count"`
	ChunkCount           int64              `json:"chunk_count"`
	DocumentStatusCounts DocStatusCountsDTO `json:"document_status_counts"`
	CreatedAt            time.Time          `json:"created_at"`
	UpdatedAt            time.Time          `json:"updated_at"`
}

// KnowledgeDocumentDTO 对应契约 KnowledgeDocument。可空字段保持指针以输出 null。
type KnowledgeDocumentDTO struct {
	ID              string     `json:"id"`
	KnowledgeBaseID string     `json:"knowledge_base_id"`
	Title           string     `json:"title"`
	SourceType      string     `json:"source_type"`
	SourceURL       *string    `json:"source_url"`
	FileID          *string    `json:"file_id"`
	Filename        string     `json:"filename"`
	ContentType     string     `json:"content_type"`
	SizeBytes       int64      `json:"size_bytes"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	Stage           *string    `json:"stage"`
	Progress        int        `json:"progress"`
	ErrorCode       *string    `json:"error_code"`
	ErrorMessage    *string    `json:"error_message"`
	OCRApplied      bool       `json:"ocr_applied"`
	PageCount       int        `json:"page_count"`
	ChunkCount      int        `json:"chunk_count"`
	TokenCount      int        `json:"token_count"`
	CharCount       int        `json:"char_count"`
	Attempts        int        `json:"attempts"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ProcessedAt     *time.Time `json:"processed_at"`
}

// KnowledgeChunkDTO 对应契约 KnowledgeChunk。
type KnowledgeChunkDTO struct {
	ID              string    `json:"id"`
	KnowledgeBaseID string    `json:"knowledge_base_id"`
	DocumentID      string    `json:"document_id"`
	ChunkIndex      int       `json:"chunk_index"`
	Content         string    `json:"content"`
	Page            *int      `json:"page"`
	Section         *string   `json:"section"`
	TokenCount      int       `json:"token_count"`
	CreatedAt       time.Time `json:"created_at"`
}

// KnowledgeChunkDetailDTO 对应契约 KnowledgeChunkDetail：分块全字段加
// 相邻分块的正文片段（各截到 600 字符）。没有相邻分块（首个/末个分块）
// 时对应字段为 null。
type KnowledgeChunkDetailDTO struct {
	KnowledgeChunkDTO
	ContextBefore *string `json:"context_before"`
	ContextAfter  *string `json:"context_after"`
}

// KnowledgeSearchHitDTO 对应契约 KnowledgeSearchHit。rerank_score 只在
// 实际执行了重排序时给出，否则为 null。
type KnowledgeSearchHitDTO struct {
	ChunkID           string   `json:"chunk_id"`
	DocumentID        string   `json:"document_id"`
	DocumentTitle     string   `json:"document_title"`
	KnowledgeBaseID   string   `json:"knowledge_base_id"`
	KnowledgeBaseName string   `json:"knowledge_base_name"`
	Content           string   `json:"content"`
	Page              *int     `json:"page"`
	Section           *string  `json:"section"`
	Score             float64  `json:"score"`
	VectorScore       *float64 `json:"vector_score"`
	RerankScore       *float64 `json:"rerank_score"`
}

// ---- 请求 ----

// EmbeddingSettingRequest 建库/改库时显式指定向量模型；两个字段必须同时
// 出现或同时缺省。
type EmbeddingSettingRequest struct {
	ProviderID string `json:"provider_id"`
	Model      string `json:"model"`
}

// ChunkingRequest 建库/改库/预览时的分块配置（全部可选，缺省走默认值）。
type ChunkingRequest struct {
	Strategy  string  `json:"strategy" binding:"omitempty,oneof=fixed separator"`
	ChunkSize *int    `json:"chunk_size" binding:"omitempty,min=200,max=4000"`
	Overlap   *int    `json:"overlap" binding:"omitempty,min=0,max=2000"`
	Separator *string `json:"separator" binding:"omitempty,max=64"`
}

// config 把请求换算成落库配置：缺省字段补默认值后整体校验。
func (r *ChunkingRequest) config(base ChunkingConfig) (ChunkingConfig, error) {
	c := base
	if r == nil {
		return c.Normalize()
	}
	if r.Strategy != "" {
		c.Strategy = r.Strategy
	}
	if r.ChunkSize != nil {
		c.ChunkSize = *r.ChunkSize
	}
	if r.Overlap != nil {
		c.Overlap = *r.Overlap
	}
	if r.Separator != nil {
		c.Separator = *r.Separator
	}
	return c.Normalize()
}

// KnowledgeBaseCreateRequest 对应契约 KnowledgeBaseCreate。
type KnowledgeBaseCreateRequest struct {
	Name        string                   `json:"name" binding:"required,max=128"`
	Description string                   `json:"description" binding:"max=2000"`
	Visibility  string                   `json:"visibility" binding:"omitempty,oneof=private shared"`
	Embedding   *EmbeddingSettingRequest `json:"embedding"`
	Chunking    *ChunkingRequest         `json:"chunking"`
	Rerank      *bool                    `json:"rerank"`
}

// KnowledgeBaseUpdateRequest 对应契约 KnowledgeBaseUpdate：至少出现一项。
// embedding 变更会清空全部分块并把文档置回 pending 重新索引。
type KnowledgeBaseUpdateRequest struct {
	Name        *string                  `json:"name" binding:"omitempty,min=1,max=128"`
	Description *string                  `json:"description" binding:"omitempty,max=2000"`
	Visibility  *string                  `json:"visibility" binding:"omitempty,oneof=private shared"`
	Embedding   *EmbeddingSettingRequest `json:"embedding"`
	Chunking    *ChunkingRequest         `json:"chunking"`
	Rerank      *bool                    `json:"rerank"`
}

// CreateDocumentRequest 对应契约：向知识库添加一个已上传文件（用途必须
// 是 document）。
type CreateDocumentRequest struct {
	FileID string `json:"file_id" binding:"required,uuid"`
	Title  string `json:"title" binding:"omitempty,max=512"`
}

// CreateDocumentFromURLRequest 对应契约：从网页地址建文档。
type CreateDocumentFromURLRequest struct {
	URL   string `json:"url" binding:"required,url,max=2048"`
	Title string `json:"title" binding:"omitempty,max=512"`
}

// UpdateDocumentRequest 对应契约：只改标题。
type UpdateDocumentRequest struct {
	Title *string `json:"title" binding:"required,min=1,max=512"`
}

// ReplaceDocumentRequest 对应契约：换源文件，保留文档 ID 与标题。
type ReplaceDocumentRequest struct {
	FileID string `json:"file_id" binding:"required,uuid"`
}

// PreviewChunksRequest 对应契约：text 与 file_id 二选一（text 上限
// 100000 字）；chunking 可选（缺省用库的配置）。
type PreviewChunksRequest struct {
	Text     *string          `json:"text" binding:"omitempty,max=100000"`
	FileID   *string          `json:"file_id" binding:"omitempty,uuid"`
	Chunking *ChunkingRequest `json:"chunking"`
}

// SearchRequest 对应契约：检索测试入参。
type SearchRequest struct {
	Query  string `json:"query" binding:"required,min=1,max=2000"`
	TopK   int    `json:"top_k" binding:"omitempty,min=1,max=50"`
	Rerank *bool  `json:"rerank"`
}

// ---- DTO 换算 ----

// toKBBaseDTO 换算库对象（计数由调用方补充）。
func toKBBaseDTO(kb KnowledgeBase, isOwner bool) KnowledgeBaseDTO {
	return KnowledgeBaseDTO{
		ID:          kb.ID,
		Name:        kb.Name,
		Description: kb.Description,
		Visibility:  kb.Visibility,
		Embedding: EmbeddingInfoDTO{
			ProviderID: kb.EmbeddingProviderID,
			Model:      kb.EmbeddingModel,
			Dims:       kb.EmbeddingDims,
		},
		Chunking:  kb.Chunking(),
		Rerank:    kb.Rerank,
		IsOwner:   isOwner,
		CreatedAt: kb.CreatedAt,
		UpdatedAt: kb.UpdatedAt,
	}
}

// toDocumentDTO 换算文档对象。
func toDocumentDTO(d KnowledgeDocument) KnowledgeDocumentDTO {
	return KnowledgeDocumentDTO{
		ID:              d.ID,
		KnowledgeBaseID: d.KnowledgeBaseID,
		Title:           d.Title,
		SourceType:      d.SourceType,
		SourceURL:       d.SourceURL,
		FileID:          d.FileID,
		Filename:        d.Filename,
		ContentType:     d.ContentType,
		SizeBytes:       d.SizeBytes,
		Kind:            d.Kind,
		Status:          d.Status,
		Stage:           d.Stage,
		Progress:        d.Progress,
		ErrorCode:       d.ErrorCode,
		ErrorMessage:    d.ErrorMessage,
		OCRApplied:      d.OCRApplied,
		PageCount:       d.PageCount,
		ChunkCount:      d.ChunkCount,
		TokenCount:      d.TokenCount,
		CharCount:       d.CharCount,
		Attempts:        d.Attempts,
		CreatedAt:       d.CreatedAt,
		UpdatedAt:       d.UpdatedAt,
		ProcessedAt:     d.ProcessedAt,
	}
}

// toChunkDTO 换算分块对象。
func toChunkDTO(c KnowledgeChunk) KnowledgeChunkDTO {
	return KnowledgeChunkDTO{
		ID:              c.ID,
		KnowledgeBaseID: c.KnowledgeBaseID,
		DocumentID:      c.DocumentID,
		ChunkIndex:      c.ChunkIndex,
		Content:         c.Content,
		Page:            c.Page,
		Section:         c.Section,
		TokenCount:      c.TokenCount,
		CreatedAt:       c.CreatedAt,
	}
}
