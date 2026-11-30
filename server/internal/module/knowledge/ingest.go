package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// ctxForUser 把文档所属用户放回 context：模型网关的用量记录按用户归集。
func ctxForUser(ctx context.Context, userID string) context.Context {
	return ctxx.WithUserID(ctx, userID)
}

// 摄取流水线的口径常量。
const (
	// ingestTimeout 是单条任务的整体超时（含下载、解析、OCR、向量化、入库）。
	ingestTimeout = 15 * time.Minute
	// maxAutoRetries 是瞬时失败的最大自动重试次数（初次处理之外再加 3 次）。
	maxAutoRetries = 3
	// stuckAfter 是「卡在 processing」的判定阈值：超过后由周期任务回收重排。
	stuckAfter = 15 * time.Minute
	// missedPublishAfter 是「pending 且从未被排队」的判定阈值（发布失败的
	// 兜底回收窗口）。
	missedPublishAfter = 2 * time.Minute
	// requeueBatch 是周期任务单轮回收的文档数上限。
	requeueBatch = 100
	// ingestMaxSourceBytes 是源内容的大小上限（沿用文件模块对 document
	// 用途的 50MB 上限）。
	ingestMaxSourceBytes = 50 << 20
	// ocrOwnTextMinRunes 是「某页自己提取到的文字足够」的字符数阈值；
	// 不足时用 OCR 的文字替换该页。
	ocrOwnTextMinRunes = 100
	// embedBatchMaxItems / embedBatchMaxTokens 是向量化分批的两个上限。
	embedBatchMaxItems  = 16
	embedBatchMaxTokens = 6000
	// progressThrottle 是进度写回的节流间隔（百分比）；阶段切换总是写回。
	progressThrottle = 5
)

// retryDelays 是自动重试的间隔（第 1/2/3 次失败后）：1、5、15 分钟。
var retryDelays = [...]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// docFailure 是摄取过程中的失败描述：code 落库为 error_code，msg 是给用户
// 看的中文说明（不含密钥与文件内容），transient 决定是否自动重试。
type docFailure struct {
	code      string
	msg       string
	transient bool
	cause     error
}

// permFail / transFail 构造永久/瞬时失败。
func permFail(code, msg string) *docFailure { return &docFailure{code: code, msg: msg} }
func transFail(code, msg string, cause error) *docFailure {
	return &docFailure{code: code, msg: msg, transient: true, cause: cause}
}

// HandleIngestTask 消费一条摄取任务（agentmate.ingest）。幂等：领取是
// pending→processing 的条件更新，同一文档重复消费只有一次真正处理，
// 其余直接成功返回。任务整体有 15 分钟超时；panic 由消费框架兜底。
func (s *Service) HandleIngestTask(ctx context.Context, body []byte) error {
	var t ingestTask
	if err := json.Unmarshal(body, &t); err != nil {
		s.logger.Warn().Msg("摄取任务消息体解析失败，丢弃")
		return nil // 消息体损坏不是暂时性错误，重试无意义
	}
	if _, err := uuidParse(t.DocumentID); err != nil {
		s.logger.Warn().Msg("摄取任务字段不合法，丢弃")
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, ingestTimeout)
	defer cancel()
	return s.runIngest(ctx, t.DocumentID)
}

// runIngest 执行一次摄取：领取 → 取源 → 解析 → OCR 回退 → 分块 → 向量化
// → 入库。任何失败都在本函数内落库（进度/错误状态）并返回 nil，不再把
// 同一条消息抛回队列空转；只有基础设施级错误（数据库抖动）才返回 error
// 让队列重试。
func (s *Service) runIngest(ctx context.Context, docID string) error {
	claimed, err := s.st.ClaimDoc(ctx, docID)
	if err != nil {
		return errs.ErrInternal.WithDetail("领取摄取任务失败: " + err.Error())
	}
	if !claimed {
		return nil // 幂等：已处理完、正在被其他实例处理或文档已删除
	}
	doc, err := s.st.GetDoc(ctx, docID)
	if err != nil {
		return errs.ErrInternal.WithDetail("读取摄取文档失败: " + err.Error())
	}
	if doc == nil {
		return nil // 并发删除
	}
	kb, err := s.st.GetKB(ctx, doc.KnowledgeBaseID)
	if err != nil {
		return s.handleFailure(ctx, doc, transFail(DocErrTransient, "系统暂时不可用，稍后将自动重试", err))
	}
	if kb == nil {
		return nil // 知识库已删除（级联清理），无事可做
	}
	doc.Attempts = max(doc.Attempts, 1) // ClaimDoc 已加一；假实现/重放场景兜底

	// ---- 取源与解析（含 OCR 回退）----
	parsed, fail := s.extractSource(ctx, doc, kb)
	if fail != nil {
		return s.handleFailure(ctx, doc, fail)
	}

	// ---- 分块 ----
	if err := s.setStage(ctx, doc, StageChunk, 50); err != nil {
		return s.abortOrRetry(ctx, doc, err)
	}
	chunks := SplitPages(kb.Chunking(), parsed.Pages)
	if len(chunks) == 0 {
		return s.handleFailure(ctx, doc, permFail(DocErrParseFailed,
			"文档解析后没有可用文本，无法建立索引"))
	}
	fullText := make([]string, 0, len(parsed.Pages))
	for _, p := range parsed.Pages {
		fullText = append(fullText, p.Text)
	}
	joined := strings.Join(fullText, "\n\n")
	doc.PageCount = len(parsed.Pages)
	doc.CharCount = parsed.CharCount
	doc.TokenCount = EstimateTokens(joined)

	// ---- 向量化 ----
	if err := s.setStage(ctx, doc, StageEmbed, 55); err != nil {
		return s.abortOrRetry(ctx, doc, err)
	}
	vectors, fail := s.embedChunks(ctx, doc, kb, chunks)
	if fail != nil {
		return s.handleFailure(ctx, doc, fail)
	}

	// ---- 入库 ----
	if err := s.setStage(ctx, doc, StageIndex, 95); err != nil {
		return s.abortOrRetry(ctx, doc, err)
	}
	rows := make([]KnowledgeChunk, len(chunks))
	now := s.now().UTC()
	for i, c := range chunks {
		rows[i] = KnowledgeChunk{
			ID:              idgen.NewID(),
			KnowledgeBaseID: kb.ID,
			DocumentID:      doc.ID,
			UserID:          doc.UserID,
			ChunkIndex:      c.Index,
			Content:         c.Content,
			Page:            c.Page,
			Section:         sectionPtr(c.Section),
			TokenCount:      c.TokenCount,
			Embedding:       vectors[i],
			EmbeddingDims:   kb.EmbeddingDims,
			CreatedAt:       now,
		}
	}
	doc.ChunkCount = len(rows)
	doc.UpdatedAt = now
	if err := s.st.ReplaceChunks(ctx, doc, rows); err != nil {
		return s.handleFailure(ctx, doc, transFail(DocErrStorageFailed, "索引写入失败，稍后将自动重试", err))
	}
	// 本地副本同步终态（事件数据就是文档对象）
	doc.Status = StatusReady
	doc.Stage = nil
	doc.Progress = 100
	doc.ErrorCode = nil
	doc.ErrorMessage = nil
	doc.ProcessedAt = &now
	s.publishDocEvent(ctx, doc.UserID, *doc)
	s.logger.Info().Str("document_id", doc.ID).Int("chunks", len(rows)).Msg("文档摄取完成")
	return nil
}

// extractSource 取源并解析，必要时走 OCR 回退。返回解析结果（OCR 已按页
// 合并）或失败描述。raw 是源文件的原始字节（OCR 用）；经抓取渠道拿到的
// Markdown 没有原始文件，返回 nil。
func (s *Service) extractSource(ctx context.Context, doc *KnowledgeDocument, kb *KnowledgeBase) (*ParsedSource, *docFailure) {
	if err := s.setStage(ctx, doc, StageParse, 10); err != nil {
		return nil, &docFailure{code: DocErrTransient, msg: "系统暂时不可用，稍后将自动重试", transient: true, cause: err}
	}
	var (
		parsed *ParsedSource
		raw    []byte
		fail   *docFailure
	)
	switch doc.SourceType {
	case SourceUpload:
		parsed, raw, fail = s.extractUpload(ctx, doc)
	case SourceURL:
		parsed, raw, fail = s.extractURL(ctx, doc)
	default:
		return nil, permFail(DocErrParseFailed, "文档来源类型不被支持")
	}
	if fail != nil {
		return nil, fail
	}
	// 解析器的页级警告只进日志（页级缺字常见于表格式版面，不阻断摄取）
	for _, w := range parsed.Warnings {
		s.logger.Info().Str("document_id", doc.ID).Str("warning", w).Msg("文档解析警告")
	}
	// ---- 扫描件回退：解析器标记可疑、或内容是图片时尝试 OCR ----
	if !parsed.Suspicious && !isImageContentType(doc.ContentType) {
		return parsed, nil
	}
	merged, fail := s.applyOCR(ctx, doc, parsed, raw)
	if fail != nil {
		return nil, fail
	}
	return merged, nil
}

// extractUpload 下载 MinIO 对象到临时文件并解析（用完删除）。
func (s *Service) extractUpload(ctx context.Context, doc *KnowledgeDocument) (*ParsedSource, []byte, *docFailure) {
	if s.files == nil || s.objects == nil {
		return nil, nil, permFail(DocErrSourceMissing, "文件能力未就绪，无法读取源文件")
	}
	if doc.FileID == nil {
		return nil, nil, permFail(DocErrSourceMissing, "文档缺少源文件")
	}
	meta, err := s.files.GetDocumentFile(ctx, doc.UserID, *doc.FileID)
	if err != nil {
		if errs.From(err).HTTP == 404 {
			return nil, nil, permFail(DocErrSourceMissing, "源文件已被删除或不可用，请替换源文件后重试")
		}
		return nil, nil, transFail(DocErrSourceFetchFailed, "读取源文件失败，稍后将自动重试", err)
	}
	data, fail := s.downloadCapped(ctx, meta.ObjectKey)
	if fail != nil {
		return nil, nil, fail
	}
	parser := s.parser
	if parser == nil {
		parser = BuiltinParser()
	}
	parsed, perr := parser.Extract(ctx, doc.Kind, newReaderAt(data), int64(len(data)))
	if perr != nil {
		return nil, nil, classifyParseFailure(perr)
	}
	return parsed, data, nil
}

// classifyParseFailure 把解析器的失败归成文档的永久失败。同码 12100 的三种
// 业务错误各说各的：格式不支持、文件损坏/密码保护、超过页数或文本量上限；
// 其余（I/O 等未知错误）按普通解析失败处理。
func classifyParseFailure(perr error) *docFailure {
	switch {
	case businessSentinelIs(perr, ErrUnsupportedFormat):
		return permFail(DocErrUnsupportedFormat, "暂不支持该文档格式，请转换为支持的格式后重试")
	case businessSentinelIs(perr, ErrParseCorrupted):
		return permFail(DocErrParseFailed, "文档无法解析，可能已损坏或受密码保护")
	case businessSentinelIs(perr, ErrParseTooLarge):
		return permFail(DocErrParseFailed,
			"文档超过解析上限（最多 1000 页、总文本量 800 万字符），请拆分后再导入")
	default:
		return permFail(DocErrParseFailed, "文档解析失败，文件可能已损坏")
	}
}

// errEmptyPageSource 是「抓到的网页正文为空」的哨兵：摄取路径按永久失败
// 落库、剪藏路径把它转成给模型的中文原因，两条路径共用同一次判空。
var errEmptyPageSource = errors.New("网页正文为空")

// fetchViaChannel 用用户的抓取渠道抓取并解析网页（Markdown 正文包成单页），
// 返回网页标题与解析结果。extractURL 与剪藏（ClipFromURL）共用这一条抓取
// 路径，正文为空统一按 errEmptyPageSource 返回。
func (s *Service) fetchViaChannel(ctx context.Context, userID, pageURL string) (string, *ParsedSource, error) {
	title, content, err := s.fetch.FetchPage(ctx, userID, pageURL)
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(content) == "" {
		return "", nil, errEmptyPageSource
	}
	return title, markdownSource(content), nil
}

// extractURL 抓取网页并解析：优先走用户的抓取渠道（返回 Markdown 正文），
// 没有渠道时直接 HTTP GET。
func (s *Service) extractURL(ctx context.Context, doc *KnowledgeDocument) (*ParsedSource, []byte, *docFailure) {
	if doc.SourceURL == nil {
		return nil, nil, permFail(DocErrParseFailed, "文档缺少来源地址")
	}
	pageURL := *doc.SourceURL
	if s.fetch != nil && s.fetch.HasFetchChannel(ctx, doc.UserID) {
		title, parsed, err := s.fetchViaChannel(ctxForUser(ctx, doc.UserID), doc.UserID, pageURL)
		if err != nil {
			if errors.Is(err, errEmptyPageSource) {
				return nil, nil, permFail(DocErrParseFailed, "网页正文为空，无法建立索引")
			}
			return nil, nil, transFail(DocErrSourceFetchFailed, "网页抓取失败，稍后将自动重试", err)
		}
		// 建文档时没有网页标题，先用地址占位：抓到真实标题后就地替换
		if title != "" && doc.Title == pageURL {
			doc.Title = truncateRunes(strings.TrimSpace(title), maxTitleRunes)
		}
		return parsed, nil, nil
	}
	// 直连抓取：经 netguard 校验出站目标（拒绝内网/环回/云元数据地址）
	body, contentType, err := httpGetCapped(ctx, pageURL)
	if err != nil {
		return nil, nil, transFail(DocErrSourceFetchFailed, "网页下载失败，稍后将自动重试", err)
	}
	kind := kindFromContentType(contentType)
	parser := s.parser
	if parser == nil {
		parser = BuiltinParser()
	}
	parsed, perr := parser.Extract(ctx, kind, newReaderAt(body), int64(len(body)))
	if perr != nil {
		if businessSentinelIs(perr, ErrUnsupportedFormat) {
			// 理论到不了这里：直连抓取的 Content-Type 都能映射成解析器认识
			// 的类型（html 兜底）。保留防御分支并给出与真实能力一致的说明。
			return nil, nil, permFail(DocErrUnsupportedFormat,
				"该网页内容类型暂不支持解析（未配置抓取渠道时支持纯文本、Markdown、CSV 与 HTML 页面），请配置具备抓取能力的渠道后重试")
		}
		return nil, nil, classifyParseFailure(perr)
	}
	return parsed, body, nil
}

// markdownSource 把抓取渠道返回的 Markdown 正文包成单页解析结果。
func markdownSource(content string) *ParsedSource {
	text := normalizeNewlines(content)
	return &ParsedSource{
		Pages:     []ParsedPage{{Number: 1, Text: text}},
		CharCount: len([]rune(text)),
	}
}

// applyOCR 扫描件识别回退：按页合并——某一页自己提取到的文字足够
// （≥100 字符）就保留自己的，否则用 OCR 的。
//
// 「可疑」不等于「必须 OCR」：pdf/docx/pptx 的可疑规则是平均每页字符数
// 低于阈值，单页备忘、幻灯片导出的 PDF 都会中招。解析器自己提取到了
// 文字（字符数 > 0）时，没有 OCR 渠道也保留自有文字正常摄取（记一条
// 警告），只有完全提取不到文字才必须 OCR——这时没有渠道就永久失败。
func (s *Service) applyOCR(ctx context.Context, doc *KnowledgeDocument, parsed *ParsedSource, raw []byte) (*ParsedSource, *docFailure) {
	if s.ocr == nil || !s.ocr.HasOCRChannel(ctx, doc.UserID) {
		if parsed.CharCount > 0 {
			// 疑似扫描件但自己提取到了文字：短文档被「平均每页字符数」
			// 规则误判，保留自有文字照常摄取。警告进日志（文档对象没有
			// 契约外的警告字段，错误字段只用于失败终态）。
			s.logger.Warn().Str("document_id", doc.ID).
				Msg("解析器怀疑是扫描件但已提取到文本，未配置 OCR 渠道，按自有文本继续摄取")
			return parsed, nil
		}
		return nil, permFail(DocErrOCRRequired,
			"文档里没有提取到任何文字，内容疑似扫描件或纯图片，需要配置具备 OCR 能力的渠道后才能导入")
	}
	if raw == nil {
		// 抓取渠道返回的 Markdown 没有原始文件可识别；文本量可疑说明
		// 抓取结果本身异常，按解析失败处理
		if parsed.CharCount == 0 {
			return nil, permFail(DocErrParseFailed, "网页正文为空，无法建立索引")
		}
		parsed.Suspicious = false
		return parsed, nil
	}
	if err := s.setStage(ctx, doc, StageOCR, 30); err != nil {
		return nil, &docFailure{code: DocErrTransient, msg: "系统暂时不可用，稍后将自动重试", transient: true, cause: err}
	}
	rec, err := s.ocr.RecognizerFor(ctx, doc.UserID)
	if err != nil {
		return nil, transFail(DocErrTransient, "扫描件识别渠道不可用，稍后将自动重试", err)
	}
	ocrPages, err := rec.Recognize(ctxForUser(ctx, doc.UserID), doc.Filename, raw)
	if err != nil {
		return nil, transFail(DocErrTransient, "扫描件识别失败，稍后将自动重试", err)
	}
	byNumber := make(map[int]string, len(ocrPages))
	for _, p := range ocrPages {
		byNumber[p.Number] = p.Text
	}
	merged := make([]ParsedPage, 0, len(parsed.Pages))
	charCount := 0
	for _, p := range parsed.Pages {
		own := []rune(strings.TrimSpace(p.Text))
		if len(own) >= ocrOwnTextMinRunes {
			merged = append(merged, p)
		} else if text, ok := byNumber[p.Number]; ok {
			merged = append(merged, ParsedPage{Number: p.Number, Text: text})
		} else {
			merged = append(merged, p)
		}
	}
	for _, p := range merged {
		charCount += len([]rune(p.Text))
	}
	doc.OCRApplied = true
	return &ParsedSource{Pages: merged, CharCount: charCount}, nil
}

// isImageContentType 判断内容类型是否图片（扫描件的常见入口）。
func isImageContentType(ct string) bool {
	return strings.HasPrefix(strings.ToLower(ct), "image/")
}

// embedChunks 按库锁定的向量模型分批向量化（每批不超过 16 条、批内总
// token 不超 6000），每批失败立即重试一次；返回与分块一一对应的向量。
func (s *Service) embedChunks(ctx context.Context, doc *KnowledgeDocument, kb *KnowledgeBase, chunks []Chunk) ([][]float32, *docFailure) {
	if s.models == nil {
		return nil, permFail(DocErrEmbedFailed, "向量渠道未就绪，无法建立索引")
	}
	callCtx := ctxForUser(ctx, doc.UserID)
	embedder, err := s.models.EmbedderForModel(ctx, doc.UserID, kb.EmbeddingProviderID, kb.EmbeddingModel)
	if err != nil {
		// 用户没有任何具备向量能力的渠道（providers 的 11205）：配置缺口
		// 不会随时间自愈，自动重试只会把文档卡在重试循环里，按永久失败收口，
		// 引导用户先配渠道（与 providers 能力探测同一口径）
		if providers.IsNoProvider(err) {
			return nil, permFail(DocErrEmbedFailed, "还没有可用的向量渠道，请先到「服务渠道」配置具备向量能力的渠道，再重新处理该文档")
		}
		// 库锁定的是具体渠道 ID：渠道已删或不归本人（404，升级前绑定了全局
		// 渠道的知识库正是这种）、渠道/模型不再具备向量能力（ErrChannelNoEmbed）
		// 同样不会自愈，按永久失败收口并引导换绑向量渠道
		if errs.From(err).HTTP == http.StatusNotFound || businessSentinelIs(err, ErrChannelNoEmbed) {
			return nil, permFail(DocErrEmbedFailed, "知识库绑定的向量渠道已不可用，请到知识库设置更换向量渠道后重新处理该文档")
		}
		return nil, transFail(DocErrEmbedFailed, "向量渠道不可用，稍后将自动重试", err)
	}
	batches := splitEmbedBatches(chunks)
	vectors := make([][]float32, len(chunks))
	done := 0
	for _, batch := range batches {
		inputs := make([]string, len(batch))
		for i, idx := range batch {
			inputs[i] = chunks[idx].Content
		}
		vecs, _, err := embedder.Embed(callCtx, kb.EmbeddingModel, inputs)
		if err != nil {
			// 失败重试一次（网络抖动与限流大多是瞬时的；两次都失败交给
			// 文档级自动重试）
			vecs, _, err = embedder.Embed(callCtx, kb.EmbeddingModel, inputs)
		}
		if err != nil {
			return nil, transFail(DocErrEmbedFailed, "向量计算失败，稍后将自动重试", err)
		}
		if len(vecs) != len(batch) {
			return nil, transFail(DocErrEmbedFailed, "向量模型返回的数量与请求不一致，稍后将自动重试", nil)
		}
		for i, v := range vecs {
			if len(v) != kb.EmbeddingDims {
				return nil, permFail(DocErrDimMismatch, fmt.Sprintf(
					"向量模型返回 %d 维，与知识库锁定的 %d 维不一致；请更换向量模型或重建知识库", len(v), kb.EmbeddingDims))
			}
			vectors[batch[i]] = v
		}
		done += len(batch)
		// 进度节流写回：embed 阶段从 55 推进到 90
		pct := 55 + (done*35)/len(chunks)
		if err := s.setStage(ctx, doc, StageEmbed, pct); err != nil {
			return nil, &docFailure{code: DocErrTransient, msg: "系统暂时不可用，稍后将自动重试", transient: true, cause: err}
		}
	}
	return vectors, nil
}

// splitEmbedBatches 按两个上限把分块下标分组（贪心：装满即切）。
func splitEmbedBatches(chunks []Chunk) [][]int {
	out := make([][]int, 0, len(chunks)/embedBatchMaxItems+1)
	cur := make([]int, 0, embedBatchMaxItems)
	tokens := 0
	for i, c := range chunks {
		t := c.TokenCount
		if t > embedBatchMaxTokens {
			t = embedBatchMaxTokens // 单块超预算时按预算计（向量接口自己会截断）
		}
		if len(cur) > 0 && (len(cur) >= embedBatchMaxItems || tokens+t > embedBatchMaxTokens) {
			out = append(out, cur)
			cur = make([]int, 0, embedBatchMaxItems)
			tokens = 0
		}
		cur = append(cur, i)
		tokens += t
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// setStage 节流写回阶段与进度（阶段切换总是写；同阶段进度推进不足
// progressThrottle 个百分点时跳过），并发布文档变更事件。文档已不在
// 处理状态（被删除/被重置）时返回 errDocGone，流水线据此终止。
func (s *Service) setStage(ctx context.Context, doc *KnowledgeDocument, stage string, progress int) error {
	sameStage := doc.Stage != nil && *doc.Stage == stage
	if sameStage && progress != 100 && progress-doc.Progress < progressThrottle {
		return nil
	}
	if err := s.st.UpdateProgress(ctx, doc.ID, stage, progress); err != nil {
		return err
	}
	stageCopy := stage
	doc.Stage = &stageCopy
	doc.Progress = progress
	s.publishDocEvent(ctx, doc.UserID, *doc)
	return nil
}

// abortOrRetry 处理「阶段写回失败」：文档已不在处理状态时静默终止
// （errDocGone），数据库抖动按瞬时失败落库。
func (s *Service) abortOrRetry(ctx context.Context, doc *KnowledgeDocument, err error) error {
	if errors.Is(err, errDocGone) {
		return nil // 文档被并发删除或重置：终止即可
	}
	return s.handleFailure(ctx, doc, transFail(DocErrTransient, "系统暂时不可用，稍后将自动重试", err))
}

// handleFailure 落库一次摄取失败：瞬时失败且未耗尽自动重试额度时退回
// pending 并记录下次尝试时间（由周期任务把到期的重新排队）；否则置为
// failed 等用户手动重试。错误细节（底层原因）只进日志。
func (s *Service) handleFailure(ctx context.Context, doc *KnowledgeDocument, fail *docFailure) error {
	if fail == nil {
		return nil
	}
	now := s.now().UTC()
	doc.Stage = nil
	doc.Progress = 0
	doc.NextAttemptAt = nil
	doc.UpdatedAt = now
	code, msg := fail.code, fail.msg
	doc.ErrorCode = &code
	doc.ErrorMessage = &msg
	if fail.cause != nil {
		s.logger.Warn().Str("document_id", doc.ID).Str("error_code", code).
			Str("detail", fail.cause.Error()).Msg("文档摄取失败")
	} else {
		s.logger.Warn().Str("document_id", doc.ID).Str("error_code", code).
			Msg("文档摄取失败")
	}
	retriesDone := doc.Attempts - 1 // 初次处理之外的已重试次数
	if fail.transient && retriesDone < maxAutoRetries {
		next := now.Add(retryDelays[min(retriesDone, len(retryDelays)-1)])
		doc.NextAttemptAt = &next
		doc.Status = StatusPending
	} else {
		doc.Status = StatusFailed
		// 契约：processed_at 在 ready 或 failed 定格时写入
		failedAt := now
		doc.ProcessedAt = &failedAt
	}
	if err := s.st.SaveDoc(ctx, doc); err != nil {
		if errors.Is(err, errDocGone) {
			return nil // 并发删除
		}
		return errs.ErrInternal.WithDetail("落库摄取失败状态时出错: " + err.Error())
	}
	s.publishDocEvent(ctx, doc.UserID, *doc)
	return nil
}

// RunRequeuePass 是周期任务（knowledge.requeue）的执行体：把到期的重试
// 与漏发布的 pending 文档重新排队；把卡在 processing 超过 15 分钟的文档
// 回收（未耗尽重试额度时退回 pending 重新排队，否则置为 failed）。
// 每几分钟跑一次（注册文件定义间隔）。
func (s *Service) RunRequeuePass(ctx context.Context) error {
	if s.mq == nil {
		return errs.ErrInternal.WithDetail("队列发布器未接线")
	}
	now := s.now().UTC()
	// ---- 到期重试与漏发布 ----
	due, err := s.st.ListDuePending(ctx, now, missedPublishAfter, requeueBatch)
	if err != nil {
		return errs.ErrInternal.WithDetail("扫描待重试文档失败: " + err.Error())
	}
	for _, d := range due {
		if err := s.queueIngest(ctx, d.ID, d.Attempts+1); err != nil {
			// 发布抖动：中止本轮，文档留在 pending 等下一轮
			s.logger.Warn().Msg("重试任务发布失败，本轮回收中止")
			return nil
		}
	}
	// ---- 卡住的 processing ----
	stuck, err := s.st.ListStuckProcessing(ctx, now.Add(-stuckAfter), requeueBatch)
	if err != nil {
		return errs.ErrInternal.WithDetail("扫描卡住文档失败: " + err.Error())
	}
	for _, d := range stuck {
		s.requeueStuck(ctx, d, now)
	}
	if len(due)+len(stuck) > 0 {
		s.logger.Info().Int("due", len(due)).Int("stuck", len(stuck)).Msg("本轮回收的摄取文档数")
	}
	return nil
}

// requeueStuck 回收一个卡住的文档：未耗尽重试额度时退回 pending 重新排队
// （领取条件更新保证不会与新的消费竞争），否则按瞬时失败落库置为 failed。
func (s *Service) requeueStuck(ctx context.Context, d KnowledgeDocument, now time.Time) {
	retriesDone := d.Attempts - 1
	if retriesDone < maxAutoRetries {
		next := now.Add(retryDelays[min(max(retriesDone, 0), len(retryDelays)-1)])
		if err := s.st.MarkPending(ctx, d.ID, &next); err != nil {
			s.logger.Warn().Str("document_id", d.ID).Msg("回收卡住文档失败")
			return
		}
		if err := s.queueIngest(ctx, d.ID, d.Attempts+1); err != nil {
			s.logger.Warn().Str("document_id", d.ID).Msg("卡住文档重新排队失败，等待下一轮")
			return
		}
		updated := d
		updated.Status = StatusPending
		updated.Stage = nil
		updated.Progress = 0
		updated.NextAttemptAt = &next
		s.publishDocEvent(ctx, d.UserID, updated)
		return
	}
	// 自动重试额度已耗尽：按超时置为 failed（用户仍可手动重试）
	msg := "文档处理超时，请稍后手动重试"
	code := DocErrTransient
	updated := d
	updated.Status = StatusFailed
	updated.Stage = nil
	updated.Progress = 0
	updated.ErrorCode = &code
	updated.ErrorMessage = &msg
	updated.NextAttemptAt = nil
	updated.UpdatedAt = now
	if err := s.st.SaveDoc(ctx, &updated); err != nil {
		s.logger.Warn().Str("document_id", d.ID).Msg("回收卡住文档（置失败）失败")
		return
	}
	s.publishDocEvent(ctx, d.UserID, updated)
}

// downloadObject 下载对象内容到内存（预览路径：解析器吃内存字节）。
func (s *Service) downloadObject(ctx context.Context, key string) ([]byte, error) {
	data, fail := s.downloadCapped(ctx, key)
	if fail != nil {
		if fail.code == DocErrSourceMissing || fail.code == DocErrSourceTooLarge {
			return nil, errs.ErrNotFound.WithDetail("文件不存在或超过大小限制")
		}
		return nil, errs.ErrInternal.WithDetail("下载源文件失败: " + fail.msg)
	}
	return data, nil
}

// downloadCapped 带大小上限地下载对象；超限返回永久失败。
func (s *Service) downloadCapped(ctx context.Context, key string) ([]byte, *docFailure) {
	if s.objects == nil {
		return nil, permFail(DocErrSourceMissing, "对象存储未就绪，无法读取源文件")
	}
	limited := &limitedWriter{max: ingestMaxSourceBytes + 1}
	if _, err := s.objects.GetObject(ctx, key, limited); err != nil {
		return nil, transFail(DocErrSourceFetchFailed, "读取源文件失败，稍后将自动重试", err)
	}
	if limited.n > ingestMaxSourceBytes {
		return nil, permFail(DocErrSourceTooLarge, "源文件超过大小上限（50 MB），无法导入")
	}
	return limited.buf, nil
}

// limitedWriter 是带容量上限的字节收集器（超过上限后丢弃后续写入，
// 由调用方按 n 判断超限）。
type limitedWriter struct {
	buf []byte
	n   int
	max int
}

// Write 实现 io.Writer。
func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.n < w.max {
		room := w.max - w.n
		if room > len(p) {
			room = len(p)
		}
		w.buf = append(w.buf, p[:room]...)
	}
	w.n += len(p)
	return len(p), nil
}

// newReaderAt 把内存字节包成只读随机访问源。
func newReaderAt(data []byte) io.ReaderAt { return strings.NewReader(string(data)) }

// httpGetCapped 直接 HTTP GET 抓取网页（无抓取渠道时的回退）：出站经
// netguard 校验（拒绝内网/环回/云元数据地址，SSRF 防护），每个重定向目标
// 再校验一次（见 outgoingClient），响应体带大小上限。与渠道抓取不同，
// 这里拿到的是原始 HTML/文本。
func httpGetCapped(ctx context.Context, pageURL string) ([]byte, string, error) {
	if err := netguard.Check(ctx, pageURL); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "AgentMate-Knowledge/0.1 (+https://agentmate.local)")
	resp, err := outgoingClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		// 类型化错误：摄取路径只看消息文本，剪藏路径按状态码区分中文原因
		return nil, "", &errHTTPStatus{code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ingestMaxSourceBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > ingestMaxSourceBytes {
		return nil, "", fmt.Errorf("网页内容超过 %d MB 上限", ingestMaxSourceBytes>>20)
	}
	return body, resp.Header.Get("Content-Type"), nil
}

// maxRedirectHops 是直连抓取允许的重定向跳数：正常网页三五跳以内，
// 超过按重定向环处理直接失败。
const maxRedirectHops = 5

// followRedirectIfSafe 是直连抓取的 CheckRedirect：每个跳转目标先过
// netguard 校验——公网页面经重定向指向内网/环回/云元数据时在这里拦下
// （拨号层只对「当前请求的解析结果」负责，跳转目标的地址更换必须重校），
// 再限跳数防重定向环。返回错误时 http.Client 停止跟随，按请求失败处理，
// 哨兵经 url.Error 包装后仍可被 errors.Is(ErrDenied/ErrResolve) 识别。
func followRedirectIfSafe(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirectHops {
		return fmt.Errorf("重定向超过 %d 跳", maxRedirectHops)
	}
	return netguard.Check(req.Context(), req.URL.String())
}

// outgoingClient 是直连抓取用的 HTTP 客户端：连接层经 netguard 的拨号器
// 出站（解析一次、只拨校验过的 IP，重绑定改变不了目标），每个重定向目标
// 经 followRedirectIfSafe 重校，10 秒连接超时；整体读取由 httpGetCapped
// 的大小上限看护。
var outgoingClient = &http.Client{
	Transport: &http.Transport{
		DialContext:         netguard.NewDialer(10 * time.Second).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
	},
	CheckRedirect: followRedirectIfSafe,
	Timeout:       60 * time.Second,
}
