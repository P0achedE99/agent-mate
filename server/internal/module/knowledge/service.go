package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// Service 是知识库的业务逻辑：库与文档的增删改查、摄取排队、预览与检索。
// 跨模块依赖全部经窄接口注入，均可为 nil（对应能力降级或报明确错误）。
type Service struct {
	st      store
	files   FileSource        // 文件元数据与对象键；nil 时上传来源的文档无法摄取
	objects ObjectStore       // MinIO 对象读取；nil 时上传来源的文档无法摄取
	models  EmbedModelGateway // 向量与重排序渠道；nil 时建库与检索不可用
	fetch   WebFetchGateway   // 网页抓取渠道；nil 时 url 来源直接 HTTP 抓取
	ocr     OCRGateway        // 扫描件识别渠道；nil 时可疑内容按需要配置渠道失败
	parser  SourceParser      // 源文档解析器；nil 时用内置纯文本解析器
	events  EventPublisher    // 同步通道；nil 时只写库不发事件
	mounts  AgentMountGateway // 智能体挂载网关；nil 时删除不做挂载保护
	mq      MQPublisher       // 队列发布；nil 时摄取任务无法排队
	logger  zerolog.Logger
	now     func() time.Time // 时间源，测试注入
}

// NewService 构造服务。除 st 外的依赖都可为 nil，缺失能力按各自的注释降级。
func NewService(st store, files FileSource, objects ObjectStore, models EmbedModelGateway,
	fetch WebFetchGateway, ocr OCRGateway, parser SourceParser, events EventPublisher,
	mounts AgentMountGateway, mq MQPublisher, logger zerolog.Logger) *Service {
	return &Service{
		st:      st,
		files:   files,
		objects: objects,
		models:  models,
		fetch:   fetch,
		ocr:     ocr,
		parser:  parser,
		events:  events,
		mounts:  mounts,
		mq:      mq,
		logger:  logger.With().Str("module", "knowledge").Logger(),
		now:     time.Now,
	}
}

// ---- 通用小工具 ----

// uuidParse 是路径参数的 UUID 形状校验：不合法直接按不存在处理（404），
// 避免把语法错误打到数据库。
func uuidParse(s string) (uuid.UUID, error) { return uuid.Parse(s) }

// businessSentinelIs 判断 err 是否由某个导出哨兵业务错误派生而来。本模块把
// 多种校验失败共用 12100 一个业务码，只比 Code 会把「格式不支持」「文件
// 损坏」「超过上限」误判成同一种失败，因此连 UserMsg 一起精确比对（派生
// 时 WithDetail/WithUserMsg 都保留原值，这里比对的是未覆盖 UserMsg 的派生）。
func businessSentinelIs(err error, sentinel *errs.Error) bool {
	be := errs.From(err)
	return be.Code == sentinel.Code && be.UserMsg == sentinel.UserMsg
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// statusDTOFrom 把 状态→数量 映射换成契约形状（缺的状态为 0）。
func statusDTOFrom(m map[string]int64) DocStatusCountsDTO {
	return DocStatusCountsDTO{
		Pending:    m[StatusPending],
		Processing: m[StatusProcessing],
		Ready:      m[StatusReady],
		Failed:     m[StatusFailed],
	}
}

// kbDTO 取单个库的完整 DTO（带计数）。
func (s *Service) kbDTO(ctx context.Context, kb KnowledgeBase) KnowledgeBaseDTO {
	return s.withCounts(ctx, []KnowledgeBase{kb})[0]
}

// withCounts 给库列表补文档数、分块数与状态计数（三次分组查询，避免逐库 N+1）。
func (s *Service) withCounts(ctx context.Context, rows []KnowledgeBase) []KnowledgeBaseDTO {
	ids := make([]string, 0, len(rows))
	for _, kb := range rows {
		ids = append(ids, kb.ID)
	}
	docCounts, _ := s.st.DocumentCounts(ctx, ids)
	chunkCounts, _ := s.st.ChunkCounts(ctx, ids)
	statusCounts, _ := s.st.DocStatusCounts(ctx, ids)
	out := make([]KnowledgeBaseDTO, 0, len(rows))
	for _, kb := range rows {
		dto := toKBBaseDTO(kb, true)
		dto.DocumentCount = docCounts[kb.ID]
		dto.ChunkCount = chunkCounts[kb.ID]
		dto.DocumentStatusCounts = statusDTOFrom(statusCounts[kb.ID])
		out = append(out, dto)
	}
	return out
}

// publishDocEvent 发布文档变更事件（失败只记日志：事件是通知语义，
// 不阻塞业务）。创建、进度推进、重试、重新索引、替换等路径全部经此
// 一个漏斗发出，保证 knowledge_document.updated 的形状只有一处决定。
func (s *Service) publishDocEvent(ctx context.Context, userID string, d KnowledgeDocument) {
	if s.events == nil {
		return
	}
	if err := s.events.PublishDocumentUpdated(ctx, userID, toDocumentDTO(d)); err != nil {
		s.logger.Warn().Str("document_id", d.ID).Msg("文档变更事件发布失败")
	}
}

// queueIngest 把一条摄取任务投进队列。
func (s *Service) queueIngest(ctx context.Context, docID string, attempt int) error {
	if s.mq == nil {
		return errs.ErrInternal.WithDetail("队列发布器未接线")
	}
	body, err := json.Marshal(ingestTask{DocumentID: docID, Attempt: attempt})
	if err != nil {
		return errs.ErrInternal.WithDetail("摄取任务序列化失败: " + err.Error())
	}
	return s.mq.Publish(ctx, IngestQueue, body)
}

// ---- 访问判定 ----

// loadKB 取库并按读口径判定访问：不存在、或访问不属于自己的私有库一律
// 404（不泄露存在性）。共享库对非所有者开放读。
func (s *Service) loadKB(ctx context.Context, userID, kbID string) (*KnowledgeBase, error) {
	if _, err := uuidParse(kbID); err != nil {
		return nil, errs.ErrNotFound
	}
	kb, err := s.st.GetKB(ctx, kbID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询知识库失败: " + err.Error())
	}
	if kb == nil || (kb.UserID != userID && kb.Visibility != VisibilityShared) {
		return nil, errs.ErrNotFound
	}
	return kb, nil
}

// ownKB 取库并按写口径判定：只有所有者可写；共享库的非所有者写操作
// 同样 404（不泄露存在性）。
func (s *Service) ownKB(ctx context.Context, userID, kbID string) (*KnowledgeBase, error) {
	kb, err := s.loadKB(ctx, userID, kbID)
	if err != nil {
		return nil, err
	}
	if kb.UserID != userID {
		return nil, errs.ErrNotFound
	}
	return kb, nil
}

// CanAccess 供智能体模块的 KnowledgeAccess 适配（汇合接线用）：判断用户
// 能否访问某知识库，不区分不存在与无权。
func (s *Service) CanAccess(ctx context.Context, userID, kbID string) (bool, error) {
	if _, err := uuidParse(kbID); err != nil {
		return false, nil
	}
	kb, err := s.st.GetKB(ctx, kbID)
	if err != nil {
		return false, errs.ErrInternal.WithDetail("查询知识库失败: " + err.Error())
	}
	return kb != nil && (kb.UserID == userID || kb.Visibility == VisibilityShared), nil
}

// Names 供智能体模块的 KnowledgeAccess 适配：按 ID 列表取当前名称，
// 查不到的 ID 跳过，顺序与入参一致。
func (s *Service) Names(ctx context.Context, userID string, kbIDs []string) ([]string, error) {
	out := make([]string, 0, len(kbIDs))
	for _, id := range kbIDs {
		kb, err := s.st.GetKB(ctx, id)
		if err != nil {
			return nil, errs.ErrInternal.WithDetail("查询知识库失败: " + err.Error())
		}
		if kb != nil && (kb.UserID == userID || kb.Visibility == VisibilityShared) && kb.Name != "" {
			out = append(out, kb.Name)
		}
	}
	return out, nil
}

// CanAccessAll 供智能体模块的 KnowledgeAccessBatch 适配：一条 SQL 判断
// 列表里的知识库是否全部对该用户可访问（自己的，或 visibility=shared）。
// 语义与逐个 CanAccess 一致：非法 UUID 与访问不到的都按不可访问算，
// 不区分不存在与无权限；空列表恒为 true（没有要校验的东西）。
func (s *Service) CanAccessAll(ctx context.Context, userID string, kbIDs []string) (bool, error) {
	if len(kbIDs) == 0 {
		return true, nil
	}
	// 规范成小写连字符形式并去重：uuid.Parse 放行大写、花括号等写法，
	// 不规范会让「两种写法指向同一个库」被误判为可访问数不足
	seen := make(map[string]struct{}, len(kbIDs))
	ids := make([]string, 0, len(kbIDs))
	for _, id := range kbIDs {
		u, err := uuid.Parse(id)
		if err != nil {
			return false, nil
		}
		id = u.String()
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	n, err := s.st.CountAccessibleKBs(ctx, userID, ids)
	if err != nil {
		return false, errs.ErrInternal.WithDetail("批量查询知识库失败: " + err.Error())
	}
	return int(n) == len(ids), nil
}

// ---- 知识库 ----

// ListKBs 分页返回当前用户可见的知识库（scope=mine|shared|all）。
func (s *Service) ListKBs(ctx context.Context, userID, scope, q string, page, pageSize int) ([]KnowledgeBaseDTO, int64, error) {
	switch scope {
	case ScopeMine, ScopeShared, ScopeAll:
	default:
		return nil, 0, errInvalidScope
	}
	f := ListFilter{Scope: scope}
	if q = strings.TrimSpace(q); q != "" {
		if n := len([]rune(q)); n > 100 {
			return nil, 0, errInvalidKB.WithUserMsg("q 不能超过 100 个字符").WithDetail("q 超长")
		}
		f.Q = escapeLike(q)
	}
	rows, total, err := s.st.ListKBs(ctx, userID, f, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询知识库列表失败: " + err.Error())
	}
	ids := make([]string, 0, len(rows))
	for _, kb := range rows {
		ids = append(ids, kb.ID)
	}
	docCounts, _ := s.st.DocumentCounts(ctx, ids)
	chunkCounts, _ := s.st.ChunkCounts(ctx, ids)
	statusCounts, _ := s.st.DocStatusCounts(ctx, ids)
	out := make([]KnowledgeBaseDTO, 0, len(rows))
	for _, kb := range rows {
		dto := toKBBaseDTO(kb, kb.UserID == userID)
		dto.DocumentCount = docCounts[kb.ID]
		dto.ChunkCount = chunkCounts[kb.ID]
		dto.DocumentStatusCounts = statusDTOFrom(statusCounts[kb.ID])
		out = append(out, dto)
	}
	return out, total, nil
}

// ---- 全局搜索（search 模块经窄接口调用） ----

// searchStore 是全局搜索需要的最小数据访问，作为可选能力接口与 store
// 分开声明：现有单测的假仓储不必补实现（运行时经类型断言取用，未实现时
// 对应搜索返回空），真实 Repo 实现全部方法。
type searchStore interface {
	SearchKBs(ctx context.Context, userID, like string, limit int) ([]KnowledgeBase, error)
	SearchDocs(ctx context.Context, userID, like string, limit int) ([]KnowledgeDocument, error)
}

// KBSearchHit 是全局搜索里一条知识库命中；库没有正文，命中只来自名称或
// 描述，因此没有 snippet。
type KBSearchHit struct {
	ID        string
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// DocumentSearchHit 是全局搜索里一条文档命中；文档命中只来自标题，
// KnowledgeBaseID 供结果定位所属库。
type DocumentSearchHit struct {
	ID              string
	Title           string
	KnowledgeBaseID string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// 全局搜索的口径（与 search 模块一致）：查询词去首尾空白后 1–200 字，
// search 模块已做 422 校验，这里超长按截断做防御性规整；limit 只兜底默认值。
const (
	globalSearchMaxRunes = 200 // 查询词的字符数上限（与契约一致）
	globalSearchDefLimit = 20  // 每类条数上限的默认值（与契约一致）
)

// normalizeSearchQ 全局搜索查询词的公共规整：去首尾空白；空白返回空串
// （调用方按空结果处理）；超长截到 200 字（截断复用本包已有的
// truncateRunes）。
func normalizeSearchQ(q string) string {
	q = strings.TrimSpace(q)
	if q == "" {
		return ""
	}
	if len([]rune(q)) > globalSearchMaxRunes {
		q = truncateRunes(q, globalSearchMaxRunes)
	}
	return q
}

// searchLimit 规整每类条数上限：非正数落回默认值（search 模块已校验
// 1–50，这里只防御）。
func searchLimit(limit int) int {
	if limit <= 0 {
		return globalSearchDefLimit
	}
	return limit
}

// SearchKBs 全局搜索当前用户可访问的知识库（自己的 + 共享给所有人的），
// 按名称或描述模糊匹配，按 updated_at 降序最多返回 limit 条。
func (s *Service) SearchKBs(ctx context.Context, userID, q string, limit int) ([]KBSearchHit, error) {
	q = normalizeSearchQ(q)
	if q == "" {
		return []KBSearchHit{}, nil
	}
	ss, ok := s.st.(searchStore)
	if !ok {
		return []KBSearchHit{}, nil
	}
	rows, err := ss.SearchKBs(ctx, userID, escapeLike(q), searchLimit(limit))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("搜索知识库失败: " + err.Error())
	}
	out := make([]KBSearchHit, 0, len(rows))
	for _, kb := range rows {
		out = append(out, KBSearchHit{ID: kb.ID, Name: kb.Name, CreatedAt: kb.CreatedAt, UpdatedAt: kb.UpdatedAt})
	}
	return out, nil
}

// SearchDocuments 全局搜索文档：跨库按标题模糊匹配，只返回所属库对该用户
// 可访问（自己的或共享的）的文档，按 updated_at 降序最多返回 limit 条。
func (s *Service) SearchDocuments(ctx context.Context, userID, q string, limit int) ([]DocumentSearchHit, error) {
	q = normalizeSearchQ(q)
	if q == "" {
		return []DocumentSearchHit{}, nil
	}
	ss, ok := s.st.(searchStore)
	if !ok {
		return []DocumentSearchHit{}, nil
	}
	rows, err := ss.SearchDocs(ctx, userID, escapeLike(q), searchLimit(limit))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("搜索文档失败: " + err.Error())
	}
	out := make([]DocumentSearchHit, 0, len(rows))
	for _, d := range rows {
		out = append(out, DocumentSearchHit{
			ID:              d.ID,
			Title:           d.Title,
			KnowledgeBaseID: d.KnowledgeBaseID,
			CreatedAt:       d.CreatedAt,
			UpdatedAt:       d.UpdatedAt,
		})
	}
	return out, nil
}

// probeText 是建库锁定维度用的探测文本：足够短（一次很小的调用），
// 又同时包含汉字与英文。
const probeText = "维度探测 dimension probe"

// probeDims 用一次很短的探测文本测出向量维度（向量模型一般不回传元数据，
// 维度只能实测），写入库后锁定。
func probeDims(ctx context.Context, e llm.Embedder, model string) (int, error) {
	vecs, _, err := e.Embed(ctx, model, []string{probeText})
	if err != nil {
		return 0, errNoEmbedding.WithDetail("向量维度探测失败: " + err.Error())
	}
	if len(vecs) == 0 || len(vecs[0]) == 0 {
		return 0, errNoEmbedding.WithDetail("向量维度探测返回空向量")
	}
	return len(vecs[0]), nil
}

// resolveEmbedding 解析建库/改库用的向量模型：显式指定时校验渠道与模型；
// 未指定时取用户的默认向量渠道与它的第一个向量模型。返回锁定的三元组。
func (s *Service) resolveEmbedding(ctx context.Context, userID string, req *EmbeddingSettingRequest) (providerID, model string, dims int, err error) {
	if s.models == nil {
		return "", "", 0, errNoEmbedding
	}
	if req != nil {
		if req.ProviderID == "" || req.Model == "" {
			return "", "", 0, errInvalidKB.WithUserMsg("embedding 的 provider_id 与 model 必须同时提供").
				WithDetail("embedding 设置只给了一半")
		}
		e, ferr := s.models.EmbedderForModel(ctx, userID, req.ProviderID, req.Model)
		if ferr != nil {
			return "", "", 0, errEmbedModelInvalid.WithDetail(ferr.Error())
		}
		d, derr := probeDims(ctx, e, req.Model)
		if derr != nil {
			return "", "", 0, derr
		}
		return req.ProviderID, req.Model, d, nil
	}
	e, pid, mid, ferr := s.models.EmbedderFor(ctx, userID)
	if ferr != nil {
		return "", "", 0, errNoEmbedding.WithDetail(ferr.Error())
	}
	d, derr := probeDims(ctx, e, mid)
	if derr != nil {
		return "", "", 0, derr
	}
	return pid, mid, d, nil
}

// CreateKB 新建知识库：校验配置、解析并锁定向量模型（含维度探测）、落库。
func (s *Service) CreateKB(ctx context.Context, userID string, req KnowledgeBaseCreateRequest) (KnowledgeBaseDTO, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return KnowledgeBaseDTO{}, errInvalidKB.WithUserMsg("name 不能为空").WithDetail("name 为空")
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = VisibilityPrivate
	}
	chunking, err := req.Chunking.config(ChunkingConfig{})
	if err != nil {
		return KnowledgeBaseDTO{}, err
	}
	raw, err := json.Marshal(chunking)
	if err != nil {
		return KnowledgeBaseDTO{}, errs.ErrInternal.WithDetail("分块配置序列化失败: " + err.Error())
	}
	providerID, model, dims, err := s.resolveEmbedding(ctx, userID, req.Embedding)
	if err != nil {
		return KnowledgeBaseDTO{}, err
	}
	rerank := true
	if req.Rerank != nil {
		rerank = *req.Rerank
	}
	now := s.now().UTC()
	kb := &KnowledgeBase{
		ID:                  idgen.NewID(),
		UserID:              userID,
		Name:                name,
		Description:         req.Description,
		Visibility:          visibility,
		EmbeddingProviderID: providerID,
		EmbeddingModel:      model,
		EmbeddingDims:       dims,
		ChunkConfig:         raw,
		Rerank:              rerank,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := s.st.CreateKB(ctx, kb); err != nil {
		return KnowledgeBaseDTO{}, errs.ErrInternal.WithDetail("写入知识库失败: " + err.Error())
	}
	return s.kbDTO(ctx, *kb), nil
}

// GetKB 取单个知识库（读口径）。
func (s *Service) GetKB(ctx context.Context, userID, kbID string) (KnowledgeBaseDTO, error) {
	kb, err := s.loadKB(ctx, userID, kbID)
	if err != nil {
		return KnowledgeBaseDTO{}, err
	}
	dto := toKBBaseDTO(*kb, kb.UserID == userID)
	ids := []string{kb.ID}
	if m, err := s.st.DocumentCounts(ctx, ids); err == nil {
		dto.DocumentCount = m[kb.ID]
	}
	if m, err := s.st.ChunkCounts(ctx, ids); err == nil {
		dto.ChunkCount = m[kb.ID]
	}
	if m, err := s.st.DocStatusCounts(ctx, ids); err == nil {
		dto.DocumentStatusCounts = statusDTOFrom(m[kb.ID])
	}
	return dto, nil
}

// UpdateKB 修改知识库（写口径）。向量模型或分块配置变更时：清空该库全部
// 分块、把全部文档置回 pending 并排队重新索引——旧分块与新配置/新模型的
// 语义不一致，留着会污染检索结果。
func (s *Service) UpdateKB(ctx context.Context, userID, kbID string, req KnowledgeBaseUpdateRequest) (KnowledgeBaseDTO, error) {
	if req.Name == nil && req.Description == nil && req.Visibility == nil &&
		req.Embedding == nil && req.Chunking == nil && req.Rerank == nil {
		return KnowledgeBaseDTO{}, errInvalidKB.WithUserMsg("至少要提供一个修改字段").WithDetail("PATCH 请求体为空")
	}
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return KnowledgeBaseDTO{}, err
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return KnowledgeBaseDTO{}, errInvalidKB.WithUserMsg("name 不能为空").WithDetail("name 为空")
		}
		kb.Name = name
	}
	if req.Description != nil {
		kb.Description = *req.Description
	}
	if req.Visibility != nil {
		kb.Visibility = *req.Visibility
	}
	if req.Rerank != nil {
		kb.Rerank = *req.Rerank
	}
	currentChunking := kb.Chunking()
	newChunking, err := req.Chunking.config(currentChunking)
	if err != nil {
		return KnowledgeBaseDTO{}, err
	}

	// 向量模型变更：重新解析并探测维度
	newProvider, newModel, newDims := kb.EmbeddingProviderID, kb.EmbeddingModel, kb.EmbeddingDims
	embeddingChanged := false
	if req.Embedding != nil {
		p, m, d, rerr := s.resolveEmbedding(ctx, userID, req.Embedding)
		if rerr != nil {
			return KnowledgeBaseDTO{}, rerr
		}
		embeddingChanged = p != kb.EmbeddingProviderID || m != kb.EmbeddingModel || d != kb.EmbeddingDims
		newProvider, newModel, newDims = p, m, d
	}
	chunkingChanged := newChunking != currentChunking

	kb.EmbeddingProviderID = newProvider
	kb.EmbeddingModel = newModel
	kb.EmbeddingDims = newDims
	raw, err := json.Marshal(newChunking)
	if err != nil {
		return KnowledgeBaseDTO{}, errs.ErrInternal.WithDetail("分块配置序列化失败: " + err.Error())
	}
	kb.ChunkConfig = raw
	kb.UpdatedAt = s.now().UTC()
	if err := s.st.SaveKB(ctx, kb); err != nil {
		return KnowledgeBaseDTO{}, errs.ErrInternal.WithDetail("更新知识库失败: " + err.Error())
	}

	if embeddingChanged || chunkingChanged {
		if _, err := s.reindexAllDocs(ctx, *kb); err != nil {
			// 库本身已更新成功，重排队失败只记日志：文档留在 pending，
			// 周期任务会按「漏发布」兜底重新排队
			s.logger.Warn().Str("kb_id", kb.ID).Msg("重建索引排队失败，等待周期任务兜底")
		}
	}
	return s.kbDTO(ctx, *kb), nil
}

// DeleteKB 删除知识库（写口径）。挂载网关已接线时：未带 cascade 且仍有
// 智能体挂载返回 409（data 带数量）；cascade=true 先取消挂载再删。
// 库、文档、分块在一个事务里原子清理。
//
// 取舍说明：「取消挂载」与「删除库」不在同一个事务里——取消挂载落在智能体
// 侧自己的 repo（knowledge_base_ids 是 agents 表的列），跨模块事务要求把
// 数据库事务句柄经窄接口透传给智能体侧，等于在两个模块之间暴露底层执行器，
// 破坏「跨模块只调 service 接口」的边界，改造成本大于收益。当前顺序刻意
// 「先取消挂载、后删库」：中途失败留下的中间态是「库还在、已无人挂载」，
// 重试删除即可完成，不会出现指向已删库的悬空引用。
func (s *Service) DeleteKB(ctx context.Context, userID, kbID string, cascade bool) error {
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return err
	}
	if s.mounts != nil {
		n, err := s.mounts.CountMountingAgents(ctx, kb.ID)
		if err != nil {
			// 网关错误已是业务错误，内部细节经 Detail() 取出（err.Error() 不含细节）
			return errs.ErrInternal.WithDetail("统计知识库挂载失败: " + errs.From(err).Detail())
		}
		if n > 0 {
			if !cascade {
				return errKBInUse(n)
			}
			if _, err := s.mounts.UnmountFromAgents(ctx, kb.ID); err != nil {
				return errs.ErrInternal.WithDetail("取消智能体挂载失败: " + errs.From(err).Detail())
			}
		}
	}
	// 事务前取出库内去重的源文件 ID：事务成功后逐个撤销长期保留。不撤销的
	// 后果是留下「不过期、计入额度、又清不掉」的孤儿文件——知识库删了，用户
	// 再也没有入口释放它，只能等注销清理。
	fileIDs, err := s.st.ListDocFileIDs(ctx, kb.ID)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询知识库源文件失败: " + err.Error())
	}
	err = s.st.WithTx(ctx, func(tx store) error {
		if err := tx.DeleteChunksByKB(ctx, kb.ID); err != nil {
			return err
		}
		if err := tx.DeleteDocsByKB(ctx, kb.ID); err != nil {
			return err
		}
		return tx.DeleteKB(ctx, kb.ID)
	})
	if err != nil {
		return errs.ErrInternal.WithDetail("删除知识库失败: " + err.Error())
	}
	// 库已删：源文件不再被本库引用，其它库可能还引用同一文件——由
	// releaseFileIfUnreferenced 判定（有其他引用则保持长期保留）。逐个尽力
	// 撤销，单个失败只记警告不阻塞（主流程已完成；文件保持长期保留、计入
	// 额度，用户仍可在文件接口手动删除，与删除单文档的口径一致）。
	for _, fileID := range fileIDs {
		s.releaseFileIfUnreferenced(ctx, userID, fileID, "")
	}
	return nil
}

// ReindexKB 重建索引：把库里全部文档置回 pending 并排队，返回排队数量。
func (s *Service) ReindexKB(ctx context.Context, userID, kbID string) (int, error) {
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return 0, err
	}
	return s.reindexAllDocs(ctx, *kb)
}

// reindexAllDocs 清空分块、文档全部置回 pending 并逐个排队。库对象必须是
// 修改后的最新值（调用方保证）。
func (s *Service) reindexAllDocs(ctx context.Context, kb KnowledgeBase) (int, error) {
	if err := s.st.DeleteChunksByKB(ctx, kb.ID); err != nil {
		return 0, errs.ErrInternal.WithDetail("清理旧分块失败: " + err.Error())
	}
	if _, err := s.st.SetDocsPending(ctx, kb.ID); err != nil {
		return 0, errs.ErrInternal.WithDetail("重置文档状态失败: " + err.Error())
	}
	docs, err := s.st.ListDocIDs(ctx, kb.ID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("查询待重建文档失败: " + err.Error())
	}
	queued := 0
	for _, id := range docs {
		if err := s.queueIngest(ctx, id, 0); err != nil {
			// 单条发布失败不中断整体：留在 pending，周期任务按「漏发布」兜底
			s.logger.Warn().Str("document_id", id).Msg("重建索引任务发布失败")
			continue
		}
		queued++
	}
	return queued, nil
}

// ---- 文档 ----

// loadDoc 取库内文档并校验归属链：文档不存在或不属于该库一律 404。
func (s *Service) loadDoc(ctx context.Context, userID, kbID, docID string) (*KnowledgeBase, *KnowledgeDocument, error) {
	kb, err := s.loadKB(ctx, userID, kbID)
	if err != nil {
		return nil, nil, err
	}
	if _, err := uuidParse(docID); err != nil {
		return nil, nil, errs.ErrNotFound
	}
	doc, err := s.st.GetDoc(ctx, docID)
	if err != nil {
		return nil, nil, errs.ErrInternal.WithDetail("查询文档失败: " + err.Error())
	}
	if doc == nil || doc.KnowledgeBaseID != kb.ID {
		return nil, nil, errs.ErrNotFound
	}
	return kb, doc, nil
}

// CreateDocumentFromFile 把一个已上传文件（用途必须是 document）加进知识库，
// 返回 pending 状态的文档并排队摄取。
func (s *Service) CreateDocumentFromFile(ctx context.Context, userID, kbID string, req CreateDocumentRequest) (KnowledgeDocumentDTO, error) {
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	if _, err := uuidParse(req.FileID); err != nil {
		return KnowledgeDocumentDTO{}, errs.ErrNotFound.WithDetail("file_id 不是合法 UUID")
	}
	if s.files == nil {
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("文件网关未接线")
	}
	meta, err := s.files.GetDocumentFile(ctx, userID, req.FileID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err // 文件模块已做归属与用途校验，404 原样透传
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(meta.FileName)
	}
	if title == "" {
		title = "未命名文档"
	}
	if n := len([]rune(title)); n > 512 {
		title = string([]rune(title)[:512])
	}
	kind, err := kindFromFileName(meta.FileName)
	if err != nil {
		// 创建时就拒收（422），不要等到处理时才失败：文件模块对 document
		// 用途仍放行 .doc/.xls/.ppt 等老格式（文件模块不归本任务改），这里
		// 在类型映射里明确拒绝，错误说明指路新格式。
		return KnowledgeDocumentDTO{}, errUnsupportedFormat.WithUserMsg(
			"知识库暂不支持该文件格式；.doc、.xls、.ppt 等老版 Office 格式请先另存为 docx、xlsx、pptx 后重试").
			WithDetail("文件 " + meta.FileName + " 没有对应的摄取类型")
	}
	now := s.now().UTC()
	// 标记源文件长期保留（清除 7 天保留期）要在建档之前：标记失败就整体
	// 失败返回，绝不出现「文档已建好、源文件却在 7 天后过期被清」的状态。
	// 建档失败时撤销标记（尽力），源文件回到上传时的保留期。
	if err := s.files.MarkPersistent(ctx, userID, req.FileID); err != nil {
		return KnowledgeDocumentDTO{}, errs.ErrInternal.
			WithDetail("标记源文件长期保留失败: " + errs.From(err).Detail())
	}
	doc := &KnowledgeDocument{
		ID:              idgen.NewID(),
		KnowledgeBaseID: kb.ID,
		UserID:          userID,
		Title:           title,
		SourceType:      SourceUpload,
		FileID:          &req.FileID,
		Filename:        meta.FileName,
		ContentType:     meta.MimeType,
		SizeBytes:       meta.SizeBytes,
		Kind:            kind,
		Status:          StatusPending,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.st.CreateDoc(ctx, doc); err != nil {
		if rerr := s.files.ReleasePersistent(ctx, userID, req.FileID); rerr != nil {
			s.logger.Warn().Err(rerr).Str("file_id", req.FileID).
				Msg("建档失败的撤销长期保留也失败，源文件保留为长期保留状态")
		}
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("写入文档失败: " + err.Error())
	}
	if err := s.queueIngest(ctx, doc.ID, 1); err != nil {
		// 发布失败不回滚建文档：留在 pending，周期任务按「漏发布」兜底排队
		s.logger.Warn().Str("document_id", doc.ID).Msg("摄取任务发布失败，等待周期任务兜底")
	}
	s.publishDocEvent(ctx, userID, *doc)
	return toDocumentDTO(*doc), nil
}

// CreateDocumentFromURL 从网页地址建文档并排队摄取。标题缺省先用地址
// （抓取渠道拿到网页标题后由流水线就地补上）。
func (s *Service) CreateDocumentFromURL(ctx context.Context, userID, kbID string, req CreateDocumentFromURLRequest) (KnowledgeDocumentDTO, error) {
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	pageURL := strings.TrimSpace(req.URL)
	// 契约：只支持 http/https；binding 的 url 规则放行任意 scheme，这里再收紧
	if !strings.HasPrefix(pageURL, "http://") && !strings.HasPrefix(pageURL, "https://") {
		return KnowledgeDocumentDTO{}, errInvalidKB.WithUserMsg("只支持 http 或 https 链接").
			WithDetail("url scheme 不支持")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = pageURL
	}
	if n := len([]rune(title)); n > 512 {
		title = string([]rune(title)[:512])
	}
	now := s.now().UTC()
	doc := &KnowledgeDocument{
		ID:              idgen.NewID(),
		KnowledgeBaseID: kb.ID,
		UserID:          userID,
		Title:           title,
		SourceType:      SourceURL,
		SourceURL:       &pageURL,
		Filename:        slugFromURL(pageURL),
		ContentType:     "",
		Kind:            KindURL,
		Status:          StatusPending,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.st.CreateDoc(ctx, doc); err != nil {
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("写入文档失败: " + err.Error())
	}
	if err := s.queueIngest(ctx, doc.ID, 1); err != nil {
		s.logger.Warn().Str("document_id", doc.ID).Msg("摄取任务发布失败，等待周期任务兜底")
	}
	s.publishDocEvent(ctx, userID, *doc)
	return toDocumentDTO(*doc), nil
}

// slugFromURL 从网页地址取文件名展示值：路径最后一段非空用它，否则用主机名
// （契约：url 来源的 filename 取 slug 或标题）。
func slugFromURL(pageURL string) string {
	u, err := url.Parse(pageURL)
	if err != nil || u.Path == "" || u.Path == "/" {
		if u != nil && u.Host != "" {
			return u.Host
		}
		return "page"
	}
	seg := strings.Trim(u.Path, "/")
	if i := strings.LastIndexByte(seg, '/'); i >= 0 {
		seg = seg[i+1:]
	}
	if seg == "" {
		if u.Host != "" {
			return u.Host
		}
		return "page"
	}
	return seg
}

// ListDocuments 分页返回库内文档（读口径：共享库对非所有者开放）。
func (s *Service) ListDocuments(ctx context.Context, userID, kbID, status, q string, page, pageSize int) ([]KnowledgeDocumentDTO, int64, error) {
	if _, err := s.loadDocKBOnly(ctx, userID, kbID); err != nil {
		return nil, 0, err
	}
	switch status {
	case "", StatusPending, StatusProcessing, StatusReady, StatusFailed:
	default:
		return nil, 0, errInvalidKB.WithUserMsg("status 只允许 pending、processing、ready、failed").WithDetail("status 不合法")
	}
	f := DocListFilter{Status: status}
	if q = strings.TrimSpace(q); q != "" {
		if n := len([]rune(q)); n > 100 {
			return nil, 0, errInvalidKB.WithUserMsg("q 不能超过 100 个字符").WithDetail("q 超长")
		}
		f.Q = escapeLike(q)
	}
	rows, total, err := s.st.ListDocs(ctx, kbID, f, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询文档列表失败: " + err.Error())
	}
	out := make([]KnowledgeDocumentDTO, 0, len(rows))
	for _, d := range rows {
		out = append(out, toDocumentDTO(d))
	}
	return out, total, nil
}

// loadDocKBOnly 只校验库的读口径（文档列表不需要具体文档行）。
func (s *Service) loadDocKBOnly(ctx context.Context, userID, kbID string) (*KnowledgeBase, error) {
	return s.loadKB(ctx, userID, kbID)
}

// GetDocument 取单个文档（读口径）。
func (s *Service) GetDocument(ctx context.Context, userID, kbID, docID string) (KnowledgeDocumentDTO, error) {
	_, doc, err := s.loadDoc(ctx, userID, kbID, docID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	return toDocumentDTO(*doc), nil
}

// UpdateDocument 修改文档标题（写口径）。
func (s *Service) UpdateDocument(ctx context.Context, userID, kbID, docID string, req UpdateDocumentRequest) (KnowledgeDocumentDTO, error) {
	_, doc, err := s.loadDocOwned(ctx, userID, kbID, docID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	title := strings.TrimSpace(*req.Title)
	if title == "" {
		return KnowledgeDocumentDTO{}, errInvalidKB.WithUserMsg("title 不能为空").WithDetail("title 为空")
	}
	doc.Title = title
	doc.UpdatedAt = s.now().UTC()
	if err := s.st.SaveDoc(ctx, doc); err != nil {
		if err == errDocGone {
			return KnowledgeDocumentDTO{}, errs.ErrNotFound
		}
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("更新文档失败: " + err.Error())
	}
	s.publishDocEvent(ctx, userID, *doc)
	return toDocumentDTO(*doc), nil
}

// loadDocOwned 写口径的文档加载：库必须属于用户。
func (s *Service) loadDocOwned(ctx context.Context, userID, kbID, docID string) (*KnowledgeBase, *KnowledgeDocument, error) {
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return nil, nil, err
	}
	if _, err := uuidParse(docID); err != nil {
		return nil, nil, errs.ErrNotFound
	}
	doc, err := s.st.GetDoc(ctx, docID)
	if err != nil {
		return nil, nil, errs.ErrInternal.WithDetail("查询文档失败: " + err.Error())
	}
	if doc == nil || doc.KnowledgeBaseID != kb.ID {
		return nil, nil, errs.ErrNotFound
	}
	return kb, doc, nil
}

// DeleteDocument 删除文档与它的全部分块（写口径）。正在处理中的文档
// 不允许删除（409，契约口径）；非处理状态的文档删除后，流水线的下一次
// 写回会因状态条件不满足而自行终止。
func (s *Service) DeleteDocument(ctx context.Context, userID, kbID, docID string) error {
	_, doc, err := s.loadDocOwned(ctx, userID, kbID, docID)
	if err != nil {
		return err
	}
	if doc.Status == StatusProcessing {
		return errDocProcessing
	}
	if err := s.st.WithTx(ctx, func(tx store) error {
		if err := tx.DeleteChunksByDoc(ctx, docID); err != nil {
			return err
		}
		return tx.DeleteDoc(ctx, docID)
	}); err != nil {
		return errs.ErrInternal.WithDetail("删除文档失败: " + err.Error())
	}
	// 文档已删：上传来源的源文件不再被引用时写回 7 天保留期（额度随之
	// 在过期后被释放）。现有行为不删文件本体——文件按对话文档的保留期
	// 自然过期，或由用户在文件接口手动删除。
	if doc.FileID != nil {
		s.releaseFileIfUnreferenced(ctx, userID, *doc.FileID, doc.ID)
	}
	return nil
}

// releaseFileIfUnreferenced 撤销源文件的长期保留（移除 / 换源 / 删除文档的
// 收尾）：仅当没有其他文档还引用同一 file_id 时才撤销。撤销失败只记警告
// （主流程已完成；文件保持长期保留、计入存储额度，用户仍可在文件接口手动
// 删除），绝不让文档操作本身失败。
func (s *Service) releaseFileIfUnreferenced(ctx context.Context, userID, fileID, excludeDocID string) {
	if fileID == "" || s.files == nil {
		return
	}
	others, err := s.st.CountOtherDocsByFile(ctx, fileID, excludeDocID)
	if err != nil {
		s.logger.Warn().Err(err).Str("file_id", fileID).
			Msg("统计源文件的其他引用失败，保留其长期保留状态")
		return
	}
	if others > 0 {
		return
	}
	if err := s.files.ReleasePersistent(ctx, userID, fileID); err != nil {
		s.logger.Warn().Err(err).Str("file_id", fileID).
			Msg("撤销源文件长期保留失败，文件保留为长期保留状态")
	}
}

// retryDoc 把 failed 的文档重置并重新排队（手动重试；processing 时拒绝）。
func (s *Service) RetryDocument(ctx context.Context, userID, kbID, docID string) (KnowledgeDocumentDTO, error) {
	return s.resetAndQueue(ctx, userID, kbID, docID, true)
}

// ReindexDocument 重新索引单个文档（写口径；processing 时拒绝）。
func (s *Service) ReindexDocument(ctx context.Context, userID, kbID, docID string) (KnowledgeDocumentDTO, error) {
	return s.resetAndQueue(ctx, userID, kbID, docID, false)
}

// resetAndQueue 重置文档并重新排队。onlyFailed 为真时只允许 failed 状态
// （手动重试口径，非 failed 返回 409/12103）；为假时 pending/ready/failed
// 都允许（重新索引口径）。processing 一律 409/12102。
func (s *Service) resetAndQueue(ctx context.Context, userID, kbID, docID string, onlyFailed bool) (KnowledgeDocumentDTO, error) {
	_, doc, err := s.loadDocOwned(ctx, userID, kbID, docID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	if doc.Status == StatusProcessing {
		return KnowledgeDocumentDTO{}, errDocProcessing
	}
	if onlyFailed && doc.Status != StatusFailed {
		return KnowledgeDocumentDTO{}, errDocNotRetryable
	}
	doc.Status = StatusPending
	doc.Stage = nil
	doc.Progress = 0
	doc.ErrorCode = nil
	doc.ErrorMessage = nil
	doc.Attempts = 0
	doc.NextAttemptAt = nil
	doc.UpdatedAt = s.now().UTC()
	if err := s.st.SaveDoc(ctx, doc); err != nil {
		if err == errDocGone {
			return KnowledgeDocumentDTO{}, errs.ErrNotFound
		}
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("重置文档失败: " + err.Error())
	}
	if err := s.queueIngest(ctx, doc.ID, 1); err != nil {
		s.logger.Warn().Str("document_id", doc.ID).Msg("摄取任务发布失败，等待周期任务兜底")
	}
	s.publishDocEvent(ctx, userID, *doc)
	return toDocumentDTO(*doc), nil
}

// ReplaceDocument 换源文件：保留文档 ID 与标题，清掉旧分块并重新排队
// （写口径）。只允许 upload 来源的文档；处理中的文档 409。
func (s *Service) ReplaceDocument(ctx context.Context, userID, kbID, docID string, req ReplaceDocumentRequest) (KnowledgeDocumentDTO, error) {
	_, doc, err := s.loadDocOwned(ctx, userID, kbID, docID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	if doc.Status == StatusProcessing {
		return KnowledgeDocumentDTO{}, errDocProcessing
	}
	if doc.SourceType != SourceUpload {
		return KnowledgeDocumentDTO{}, errInvalidKB.WithUserMsg("只有上传来源的文档可以替换源文件").
			WithDetail("source_type=" + doc.SourceType)
	}
	if _, err := uuidParse(req.FileID); err != nil {
		return KnowledgeDocumentDTO{}, errs.ErrNotFound.WithDetail("file_id 不是合法 UUID")
	}
	if s.files == nil {
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("文件网关未接线")
	}
	meta, err := s.files.GetDocumentFile(ctx, userID, req.FileID)
	if err != nil {
		return KnowledgeDocumentDTO{}, err
	}
	kind, err := kindFromFileName(meta.FileName)
	if err != nil {
		// 与 CreateDocumentFromFile 同一口径：换源时就把老版 Office 格式
		// 拒收掉，不等到处理时才失败。
		return KnowledgeDocumentDTO{}, errUnsupportedFormat.WithUserMsg(
			"知识库暂不支持该文件格式；.doc、.xls、.ppt 等老版 Office 格式请先另存为 docx、xlsx、pptx 后重试").
			WithDetail("文件 " + meta.FileName + " 没有对应的摄取类型")
	}
	// 新源文件先标记长期保留（与建档同一顺序：失败即返回，文档保持原状）
	if err := s.files.MarkPersistent(ctx, userID, req.FileID); err != nil {
		return KnowledgeDocumentDTO{}, errs.ErrInternal.
			WithDetail("标记新源文件长期保留失败: " + errs.From(err).Detail())
	}
	oldFileID := ""
	if doc.FileID != nil {
		oldFileID = *doc.FileID
	}
	if err := s.st.WithTx(ctx, func(tx store) error {
		if err := tx.DeleteChunksByDoc(ctx, doc.ID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		// 换源失败：撤销新文件的标记（尽力），文档保持原状
		if rerr := s.files.ReleasePersistent(ctx, userID, req.FileID); rerr != nil {
			s.logger.Warn().Err(rerr).Str("file_id", req.FileID).
				Msg("换源失败的撤销长期保留也失败，新源文件保留为长期保留状态")
		}
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("清理旧分块失败: " + err.Error())
	}
	doc.FileID = &req.FileID
	doc.Filename = meta.FileName
	doc.ContentType = meta.MimeType
	doc.SizeBytes = meta.SizeBytes
	doc.Kind = kind
	doc.Status = StatusPending
	doc.Stage = nil
	doc.Progress = 0
	doc.ErrorCode = nil
	doc.ErrorMessage = nil
	doc.Attempts = 0
	doc.NextAttemptAt = nil
	doc.PageCount = 0
	doc.ChunkCount = 0
	doc.TokenCount = 0
	doc.CharCount = 0
	doc.OCRApplied = false
	doc.UpdatedAt = s.now().UTC()
	if err := s.st.SaveDoc(ctx, doc); err != nil {
		// 换源失败：撤销新文件的长期保留（尽力，与上面清分块失败的补偿同一
		// 口径），文档保持原状仍引用旧文件。换源就是它自己时不撤销——文档
		// 没换成，文件还在被引用，撤销会错误地把它送进保留期
		if oldFileID == "" || oldFileID != req.FileID {
			if rerr := s.files.ReleasePersistent(ctx, userID, req.FileID); rerr != nil {
				s.logger.Warn().Err(rerr).Str("file_id", req.FileID).
					Msg("换源失败（保存文档阶段）的撤销长期保留也失败，新源文件保留为长期保留状态")
			}
		}
		if err == errDocGone {
			return KnowledgeDocumentDTO{}, errs.ErrNotFound
		}
		return KnowledgeDocumentDTO{}, errs.ErrInternal.WithDetail("更新文档失败: " + err.Error())
	}
	// 旧源文件在文档不再引用（且无其他文档引用）后写回保留期：同一文件
	// 可能被多个知识库文档引用，也可能换源就是它自己（此时跳过撤销）
	if oldFileID != "" && oldFileID != req.FileID {
		s.releaseFileIfUnreferenced(ctx, userID, oldFileID, doc.ID)
	}
	if err := s.queueIngest(ctx, doc.ID, 1); err != nil {
		s.logger.Warn().Str("document_id", doc.ID).Msg("摄取任务发布失败，等待周期任务兜底")
	}
	s.publishDocEvent(ctx, userID, *doc)
	return toDocumentDTO(*doc), nil
}

// ---- 分块 ----

// ListChunks 分页返回文档的分块（读口径）。
func (s *Service) ListChunks(ctx context.Context, userID, kbID, docID string, page, pageSize int) ([]KnowledgeChunkDTO, int64, error) {
	_, doc, err := s.loadDoc(ctx, userID, kbID, docID)
	if err != nil {
		return nil, 0, err
	}
	rows, total, err := s.st.ListChunksByDoc(ctx, doc.ID, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询分块失败: " + err.Error())
	}
	out := make([]KnowledgeChunkDTO, 0, len(rows))
	for _, c := range rows {
		out = append(out, toChunkDTO(c))
	}
	return out, total, nil
}

// chunkContextMaxRunes 是分块详情里相邻分块正文的截断长度。
const chunkContextMaxRunes = 600

// GetChunkDetail 取分块详情（含相邻分块正文片段，读口径）。没有相邻分块
// （首个/末个分块）时对应字段为 null。
func (s *Service) GetChunkDetail(ctx context.Context, userID, kbID, chunkID string) (KnowledgeChunkDetailDTO, error) {
	if _, err := s.loadKB(ctx, userID, kbID); err != nil {
		return KnowledgeChunkDetailDTO{}, err
	}
	if _, err := uuidParse(chunkID); err != nil {
		return KnowledgeChunkDetailDTO{}, errs.ErrNotFound
	}
	c, err := s.st.GetChunk(ctx, chunkID)
	if err != nil {
		return KnowledgeChunkDetailDTO{}, errs.ErrInternal.WithDetail("查询分块失败: " + err.Error())
	}
	if c == nil || c.KnowledgeBaseID != kbID {
		return KnowledgeChunkDetailDTO{}, errs.ErrNotFound
	}
	before, after, err := s.st.NeighborContents(ctx, c.DocumentID, c.ChunkIndex)
	if err != nil {
		return KnowledgeChunkDetailDTO{}, errs.ErrInternal.WithDetail("查询相邻分块失败: " + err.Error())
	}
	out := KnowledgeChunkDetailDTO{
		KnowledgeChunkDTO: toChunkDTO(*c),
		ContextBefore:     contextPtr(before),
		ContextAfter:      contextPtr(after),
	}
	return out, nil
}

// contextPtr 把相邻分块正文换成可空片段：空串（没有相邻分块）为 null，
// 非空截到 600 字符。
func contextPtr(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	t := truncateRunes(s, chunkContextMaxRunes)
	return &t
}

// PreviewChunks 分块预览：text 或 file_id 二选一（必须且只能给一个），
// chunking 可缺省（用库的配置）。不落库，返回的分块带临时 ID。
func (s *Service) PreviewChunks(ctx context.Context, userID, kbID string, req PreviewChunksRequest) ([]KnowledgeChunkDTO, error) {
	kb, err := s.loadKB(ctx, userID, kbID)
	if err != nil {
		return nil, err
	}
	hasText := req.Text != nil
	hasFile := req.FileID != nil
	if hasText == hasFile {
		return nil, errInvalidKB.WithUserMsg("text 与 file_id 必须二选一").WithDetail("预览来源不明确")
	}
	cfg, err := req.Chunking.config(kb.Chunking())
	if err != nil {
		return nil, err
	}
	var pages []ParsedPage
	if hasText {
		text := normalizeNewlines(*req.Text)
		if strings.TrimSpace(text) == "" {
			return nil, errInvalidKB.WithUserMsg("text 不能为空").WithDetail("text 为空")
		}
		pages = []ParsedPage{{Number: 1, Text: text}}
	} else {
		pages, err = s.parseFileForPreview(ctx, userID, *req.FileID)
		if err != nil {
			return nil, err
		}
	}
	chunks := SplitPages(cfg, pages)
	// 契约的 KnowledgeChunk 要求 document_id 是 uuid；预览没有落库文档，
	// 本次响应内用一个临时 UUID 代表「虚拟文档」，仅作形状占位
	virtualDocID := idgen.NewID()
	out := make([]KnowledgeChunkDTO, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, KnowledgeChunkDTO{
			ID:              idgen.NewID(),
			KnowledgeBaseID: kb.ID,
			DocumentID:      virtualDocID,
			ChunkIndex:      c.Index,
			Content:         c.Content,
			Page:            c.Page,
			Section:         sectionPtr(c.Section),
			TokenCount:      c.TokenCount,
		})
	}
	return out, nil
}

// parseFileForPreview 下载并解析文件（预览不做 OCR 回退）。解析失败一律
// 422（文件损坏、密码保护、老版 Office 格式各自带中文说明），不再把解析器
// 的内部错误透传成 500。
func (s *Service) parseFileForPreview(ctx context.Context, userID, fileID string) ([]ParsedPage, error) {
	if _, err := uuidParse(fileID); err != nil {
		return nil, errs.ErrNotFound.WithDetail("file_id 不是合法 UUID")
	}
	if s.files == nil || s.objects == nil {
		return nil, errs.ErrInternal.WithDetail("文件能力未接线")
	}
	meta, err := s.files.GetDocumentFile(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	kind, err := kindFromFileName(meta.FileName)
	if err != nil {
		return nil, errUnsupportedFormat.WithUserMsg(
			"知识库暂不支持该文件格式；.doc、.xls、.ppt 等老版 Office 格式请先另存为 docx、xlsx、pptx 后重试").
			WithDetail("文件 " + meta.FileName + " 没有对应的摄取类型")
	}
	data, err := s.downloadObject(ctx, meta.ObjectKey)
	if err != nil {
		return nil, err
	}
	parser := s.parser
	if parser == nil {
		parser = BuiltinParser()
	}
	src, err := parser.Extract(ctx, kind, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		// 适配器已把损坏/超限/不支持换成 422 业务错误的直接透传；其余
		// （I/O 失败等未知错误）统一收敛成 422，细节只进日志
		if be := errs.From(err); be.HTTP == http.StatusUnprocessableEntity {
			return nil, be
		}
		return nil, errParseCorrupted.WithDetail("解析预览源文件失败: " + err.Error())
	}
	return src.Pages, nil
}

// truncateRunes 按 rune 截断字符串。
func truncateRunes(s string, max int) string {
	if n := len([]rune(s)); n <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// sectionPtr 把空标题转成 nil（DTO 的 section 可空）。
func sectionPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
