package chat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/docparse"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 对话文件问答（G2 第一棒）的口径常量：可附加的文档类型与上限、整条消息
// 的提取预算、归一化全文的分页标记格式。提示词注入、读取工具、引用与摘要
// 由下一棒接手，本文件只负责「提取 → 落库缓存 → 写回快照 → 发状态事件」。
const (
	// maxDocBytes 是单个文档附件的大小上限；上传侧 document 用途允许 50 MB，
	// 对话问答只收 ≤ 20 MB（超限在校验阶段返回 11518，不会进入提取）。
	maxDocBytes = 20 << 20
	// maxDocAttachments 是每条消息的文档附件数上限（超过返回 11519）。
	maxDocAttachments = 3
	// attachmentFetchTimeout 是单个附件下载的时长上限，防止慢存储独占
	// 整条消息的提取预算。
	attachmentFetchTimeout = 15 * time.Second
	// attachmentPresignTTL 是提取下载用预签名地址的有效期：立即消费，
	// 一分钟足够。
	attachmentPresignTTL = time.Minute
	// attachmentCacheTimeout 是提取路径上缓存查询与落库的独立时长上限：
	// 它们跑在脱离预算的 context 上（预算耗尽后缓存命中仍要 ready、提取
	// 成功的文本仍要落库），但同样不能无限等待。
	attachmentCacheTimeout = 5 * time.Second
)

// attachmentExtractBudget 是整条消息全部文档附件的提取预算：预签名、下载
// 与解析都跑在这个派生 context 上，超时只取消提取自身，绝不影响后续的回答
// 生成（超时的附件记为 failed）。用变量便于测试缩短。
var attachmentExtractBudget = 20 * time.Second

// docExtractConc 是进程级提取并发闸的容量：多条消息的提取各在独立
// goroutine 里跑，没有闸时并发的下载与解析会同时把 CPU、内存与下游
// 带宽打满。按文档数加权占用（一条消息占它文档数的额度）。
const docExtractConc = 4

// docExtractSlots 是并发闸的空槽：占一个槽 = 一个文档额度被占用。
var docExtractSlots = make(chan struct{}, docExtractConc)

// acquireDocSlots 按权重 n 占用提取并发闸（n ≤ 闸容量，由每条消息的文档
// 数上限保证；防御性截断）。等待经 ctx：预算耗尽或用户停止时让出已占的
// 额度并返回 false，等待时长自然计入该消息的提取预算。返回的 release
// 释放全部额度。
func acquireDocSlots(ctx context.Context, n int) (func(), bool) {
	if n > docExtractConc {
		n = docExtractConc
	}
	acquired := 0
	for acquired < n {
		select {
		case docExtractSlots <- struct{}{}:
			acquired++
		case <-ctx.Done():
			for i := 0; i < acquired; i++ {
				<-docExtractSlots
			}
			return nil, false
		}
	}
	return func() {
		for i := 0; i < n; i++ {
			<-docExtractSlots
		}
	}, true
}

// detachedExtractCtx 脱离提取预算的短超时上下文：缓存查询与落库不能因
// 预算耗尽被取消，但也不能无限等待。
func detachedExtractCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), attachmentCacheTimeout)
}

// 文档附件在消息快照里的提取状态取值（契约 Attachment.text_status）。
const (
	TextStatusReady  = "ready"
	TextStatusFailed = "failed"
)

// attachmentPageMarkerFmt 是归一化全文的分页标记：页与页之间用「空行 +
// ----- 第 N 页 ----- + 空行」分隔（N 从 2 起；第 1 页前没有标记）。下一棒
// 的读取工具按它切页，但权威分页依据是 page_offsets 的字符偏移——文档正文
// 里可能恰好出现同形标记，重新切分会错位。
const attachmentPageMarkerFmt = "\n\n----- 第 %d 页 -----\n\n"

// errAttachmentFileGone 标记「文件读不到」（已删除或对象丢失）：此时残留的
// 提取记录已无意义，调用方会顺手删掉它。
var errAttachmentFileGone = errors.New("附件文件不存在")

// ---- 契约事件 attachment.status 的 data 结构（与 openapi.yaml 一致） ----

type attachmentStatusItem struct {
	FileID     string `json:"file_id"`
	TextStatus string `json:"text_status"`
	PageCount  int    `json:"page_count"`
	CharCount  int    `json:"char_count"`
}

type attachmentStatusData struct {
	MessageID   string                 `json:"message_id"`
	Attachments []attachmentStatusItem `json:"attachments"`
}

// ---- 提取依赖的窄接口（都可在测试里替换） ----

// attachmentParser 是文档解析的窄接口：生产实现转发 infra/docparse（纯 Go、
// 带畸形输入防护），测试注入假实现以计数或阻塞。kind 用 docparse.Kind
// 传递（受限的字符串别名），不让测试重复定义一套类型。
type attachmentParser interface {
	DetectKind(filename, contentType string) (docparse.Kind, error)
	Extract(ctx context.Context, kind docparse.Kind, r io.ReaderAt, size int64) (*docparse.Document, error)
}

// docparseParser 是 attachmentParser 的生产实现：直接转发包级函数。
type docparseParser struct{}

func (docparseParser) DetectKind(filename, contentType string) (docparse.Kind, error) {
	return docparse.DetectKind(filename, contentType)
}

func (docparseParser) Extract(ctx context.Context, kind docparse.Kind, r io.ReaderAt, size int64) (*docparse.Document, error) {
	return docparse.Extract(ctx, kind, r, size)
}

// attachmentSource 是「取附件文件内容」的窄接口：生产实现走预签名地址下载
// （文件模块自己做归属校验），测试注入假实现统计下载次数、返回固定内容。
// 文件读不到时返回 errAttachmentFileGone（errors.Is 可判定）。
type attachmentSource interface {
	Fetch(ctx context.Context, userID, fileID string) ([]byte, error)
}

// presignSource 是 attachmentSource 的生产实现：预签名 → HTTP GET，入内存，
// 上限 maxBytes（超限按错误返回；能走到这里说明校验已放过，超限只可能是
// 对象与元数据不一致的异常情况）。
type presignSource struct {
	gw       FileGateway
	cli      *http.Client
	maxBytes int64
}

// Fetch 实现 attachmentSource。
func (p presignSource) Fetch(ctx context.Context, userID, fileID string) ([]byte, error) {
	fctx, cancel := context.WithTimeout(ctx, attachmentFetchTimeout)
	defer cancel()
	url, err := p.gw.Presign(fctx, userID, fileID, attachmentPresignTTL)
	if err != nil {
		// 文件已被删除（404）或已过期（410，对话里的图片和视频只保留 7 天）：
		// 都归入「读不到」，提取按失败收场，不让整个请求挂掉
		status := errsHTTPStatus(err)
		if status == http.StatusNotFound || status == http.StatusGone {
			return nil, errAttachmentFileGone
		}
		return nil, err
	}
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errAttachmentFileGone
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载附件失败：状态 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, p.maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > p.maxBytes {
		return nil, fmt.Errorf("下载附件失败：内容超过大小上限")
	}
	return body, nil
}

// errsHTTPStatus 取业务错误的 HTTP 状态（非业务错误返回 0）。
func errsHTTPStatus(err error) int {
	if err == nil {
		return 0
	}
	return errs.From(err).HTTP
}

// ---- 提取编排 ----

// extractUserDocs 同步提取本轮用户消息的文档附件（runGeneration 在模型调用
// 之前调用，与知识库召回同一阶段）：逐个附件先查缓存（file_id 命中直接
// 复用计数），未命中则「预签名 → 下载 → 解析 → 归一化 → 落库」。提取预算
// attachmentExtractBudget，由派生 context 执行（只取消提取，不影响 runCtx）；
// 任何失败都把该附件记为 failed 并照常回答，绝不拖垮生成。全部结束后把
// 结果合并回用户消息的附件快照并经事件中枢发一个 attachment.status。
// stop 是会话的停止信号：提取 ctx 随它取消（用户点停止时提取立即中断，
// 不必等预算耗尽），且文档之间检查它——停止后剩余文档不再提取，也不写
// 快照与事件（剩余附件保持原状，由收尾流程按 cancelled 处理）。
func (s *Service) extractUserDocs(ctx context.Context, stop <-chan struct{}, p *genParams) {
	if len(p.userDocs) == 0 || p.docMsgID == "" {
		return
	}
	ectx, cancel := context.WithTimeout(ctx, attachmentExtractBudget)
	defer cancel()
	if stop != nil {
		// 监听 goroutine 在 ectx 结束（超时或取消）后自行退出
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ectx.Done():
			}
		}()
	}
	// 进程级并发闸：按文档数加权占用，整段提取期间持有；拿不到闸的等待
	// 计入预算。没拿到也继续走循环：预算耗尽只应跳过下载与解析，已缓存
	// 的文档仍要经缓存查询拿到 ready（见 extractOneDoc）。
	if release, ok := acquireDocSlots(ectx, len(p.userDocs)); ok {
		defer release()
	}
	for i := range p.userDocs {
		if stopTriggered(stop) {
			return
		}
		att := &p.userDocs[i]
		status, pages, chars := s.extractOneDocSafe(ectx, p.userID, *att)
		att.TextStatus = textStatusPtr(status)
		att.PageCount = intPtr(pages)
		att.CharCount = intPtr(chars)
	}
	if stopTriggered(stop) {
		return
	}
	// 写回与事件用 runCtx：预算可能已耗尽（ectx 已取消），快照与状态事件
	// 仍要落到客户端
	s.writeBackAttachmentStatus(ctx, p)
}

// stopTriggered 非阻塞检查停止信号。
func stopTriggered(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// extractOneDocSafe 给单文档提取兜一层 recover：docparse 内部已把解析库
// 的 panic 转成错误，这里兜住其余意外路径，panic 的附件记 failed 后继续
// 处理其余文档，不让单个附件打断整条消息的提取。
func (s *Service) extractOneDocSafe(ctx context.Context, userID string, att Attachment) (status string, pages, chars int) {
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Warn().Interface("panic", rec).Str("file_id", att.FileID).
				Msg("文档附件提取出现异常，已按失败处理")
			status, pages, chars = TextStatusFailed, 0, 0
		}
	}()
	return s.extractOneDoc(ctx, userID, att)
}

// extractOneDoc 提取单个文档附件，返回 (状态, 页数, 字符数)。失败的附件
// 返回 failed 与零计数，原因只进日志（类别词，不含文件内容）。
func (s *Service) extractOneDoc(ctx context.Context, userID string, att Attachment) (string, int, int) {
	// 1. 缓存命中直接复用：上一轮生成或别的会话已提取过同一份文件。查询
	// 1. 缓存命中直接复用：上一轮生成或别的会话已提取过同一份文件。查询
	// 用脱离预算的短超时 ctx：预算耗尽后未缓存的文档按「预算耗尽」失败，
	// 但已缓存的文档仍要拿到 ready，不能陪着报「下载失败」。
	cctx, ccancel := detachedExtractCtx(ctx)
	row, err := s.st.GetAttachmentText(cctx, userID, att.FileID)
	ccancel()
	switch {
	case err != nil:
		s.log.Warn().Err(err).Str("file_id", att.FileID).Msg("查询附件提取缓存失败，本次将重新提取")
	case row != nil:
		return TextStatusReady, row.PageCount, row.CharCount
	}
	// 预算已耗尽（或用户已停止）：跳过下载与解析，按预算耗尽记失败
	if ctx.Err() != nil {
		s.logAttachmentFail(att, "提取预算耗尽")
		return TextStatusFailed, 0, 0
	}

	// 2. 识别类型（校验阶段已按同一口径放过，这里失败按解析失败处理）
	kind, err := s.docParser.DetectKind(att.FileName, derefStr(att.MimeType))
	if err != nil {
		s.logAttachmentFail(att, "类型不支持")
		return TextStatusFailed, 0, 0
	}

	// 3. 下载（≤ 20 MB 入内存）
	data, err := s.docSource.Fetch(ctx, userID, att.FileID)
	if err != nil {
		if errors.Is(err, errAttachmentFileGone) {
			// 文件已删除：清掉残留的提取记录（缓存查询失败或他处遗留时兜底）
			dctx, dcancel := detachedExtractCtx(ctx)
			_, derr := s.st.DeleteAttachmentText(dctx, userID, att.FileID)
			dcancel()
			if derr != nil {
				s.log.Warn().Err(derr).Str("file_id", att.FileID).Msg("清理已删除文件的提取缓存失败")
			}
			s.logAttachmentFail(att, "文件不存在或已删除")
			return TextStatusFailed, 0, 0
		}
		s.logAttachmentFail(att, "下载失败")
		return TextStatusFailed, 0, 0
	}

	// 4. 解析：超过页数/字符上限、损坏都记 failed；chat 只把「没有文字层」
	// 判为扫描件——docparse 的 Suspicious 还包含「平均每页字数偏少」，那是
	// 知识库「转 OCR」的阈值，对话里没有 OCR 兜底，稀疏但有文字的文档
	// （15 页共 1200 字的 pptx）是合法输入，照常 ready。
	doc, err := s.docParser.Extract(ctx, kind, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		s.logAttachmentFail(att, "解析失败或超过上限")
		return TextStatusFailed, 0, 0
	}
	if doc.CharCount == 0 {
		s.logAttachmentFail(att, "疑似扫描件，没有可提取的文字层")
		return TextStatusFailed, 0, 0
	}

	// 5. 归一化 + 落库缓存。char_count 由 page_offsets 重新计数（不含页间
	// 分隔标记），保证与分页偏移恒一致。落库用脱离预算的短超时 ctx：预算
	// 耗尽不能让已提取成功的文本丢掉缓存；仍失败则该附件按失败处理——
	// 快照与事件说 ready 而表里没有行，注入时才会拿不到正文。
	content, offsets := normalizeAttachmentContent(doc.Pages)
	chars := 0
	for _, off := range offsets {
		chars += off.End - off.Start
	}
	now := time.Now().UTC()
	rec := &AttachmentText{
		FileID:        att.FileID,
		UserID:        userID,
		Kind:          string(kind),
		PageCount:     len(doc.Pages),
		CharCount:     chars,
		Content:       content,
		PageOffsets:   offsets,
		SummaryStatus: AttachmentSummaryNone,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	uctx, ucancel := detachedExtractCtx(ctx)
	uerr := s.st.UpsertAttachmentText(uctx, rec)
	ucancel()
	if uerr != nil {
		s.log.Warn().Err(uerr).Str("file_id", att.FileID).Msg("附件提取缓存落库失败，本次按失败处理")
		return TextStatusFailed, 0, 0
	}
	return TextStatusReady, len(doc.Pages), chars
}

// logAttachmentFail 记一条提取失败的警告：只有类别词与文件 ID，
// 不含文件内容与文件名以外的用户数据。
func (s *Service) logAttachmentFail(att Attachment, reason string) {
	s.log.Warn().Str("file_id", att.FileID).Str("reason", reason).Msg("文档附件文本提取失败，本次回答不带该附件的内容")
}

// writeBackAttachmentStatus 把提取结果合并回用户消息的附件快照（图片条目
// 与原有顺序不动，只按 file_id 覆盖文档条目），随后发 attachment.status
// 事件（失败的附件也在内）。写回失败只记日志：状态事件照发，客户端在本轮
// 流式里仍能拿到结果，历史消息的快照缺失不影响回答。
func (s *Service) writeBackAttachmentStatus(ctx context.Context, p *genParams) {
	merged := make(AttachmentList, len(p.userAtts))
	copy(merged, p.userAtts)
	docs := make(map[string]Attachment, len(p.userDocs))
	for _, d := range p.userDocs {
		docs[d.FileID] = d
	}
	for i := range merged {
		if d, ok := docs[merged[i].FileID]; ok {
			merged[i] = d
		}
	}
	if err := s.st.UpdateMessage(ctx, p.docMsgID, map[string]any{"attachments": merged}); err != nil {
		s.log.Warn().Err(err).Str("message_id", p.docMsgID).Msg("附件提取状态写回消息快照失败")
	}
	items := make([]attachmentStatusItem, 0, len(p.userDocs))
	for _, d := range p.userDocs {
		items = append(items, attachmentStatusItem{
			FileID:     d.FileID,
			TextStatus: derefStr(d.TextStatus),
			PageCount:  derefInt(d.PageCount),
			CharCount:  derefInt(d.CharCount),
		})
	}
	p.hub.publish("attachment.status", attachmentStatusData{
		MessageID:   p.docMsgID,
		Attachments: items,
	})
}

// ---- 归一化与快照拆分 ----

// normalizeAttachmentContent 把按页文本归一化成一份全文：去掉所有 \r，
// 页间插入统一分页标记（格式见 attachmentPageMarkerFmt），并记录每页文本在
// 全文里的字符起止（rune 计，End 开区间）。第 1 页前没有标记；空页也占一个
// 零长偏移区间，页序与解析结果的页号一一对应。
func normalizeAttachmentContent(pages []docparse.Page) (string, []PageOffset) {
	var b strings.Builder
	offsets := make([]PageOffset, 0, len(pages))
	pos := 0 // 已写入的字符数（rune 计）
	for i, pg := range pages {
		text := strings.ReplaceAll(pg.Text, "\r", "")
		if i > 0 {
			marker := fmt.Sprintf(attachmentPageMarkerFmt, i+1)
			b.WriteString(marker)
			pos += utf8.RuneCountInString(marker)
		}
		n := utf8.RuneCountInString(text)
		offsets = append(offsets, PageOffset{Page: i + 1, Start: pos, End: pos + n})
		b.WriteString(text)
		pos += n
	}
	return b.String(), offsets
}

// attachmentIsDoc 判断快照里的一个附件是不是文档附件：提取字段已写入的
// （text_status 存在）必是文档；否则按文件名与 MIME 重新识别（历史消息的
// 快照里图片不会带 image/ 以外的可解析类型，旧图片快照没有 MIME 也判回
// 图片）。只用于存量快照的分类，发送时的分类以校验阶段的结果为准。
func (s *Service) attachmentIsDoc(att Attachment) bool {
	if att.TextStatus != nil {
		return true
	}
	mime := derefStr(att.MimeType)
	if strings.HasPrefix(mime, "image/") {
		return false
	}
	_, err := s.docParser.DetectKind(att.FileName, mime)
	return err == nil
}

// splitDocAttachments 把消息附件快照拆成（图片, 文档）两组，各自保持原顺序：
// 图片继续走图片消息块，文档进同步提取（本棒不注入文本，下一棒接手）。
func (s *Service) splitDocAttachments(atts AttachmentList) (images, docs AttachmentList) {
	images = make(AttachmentList, 0, len(atts))
	docs = make(AttachmentList, 0, len(atts))
	for _, att := range atts {
		if s.attachmentIsDoc(att) {
			docs = append(docs, att)
		} else {
			images = append(images, att)
		}
	}
	return images, docs
}

// attachmentCleanupConc 是清理查询的进程级并发上限：批量删除会话时每个
// 会话一个清理 goroutine，没有闸会同时压出几十个长查询。
const attachmentCleanupConc = 2

// attachmentCleanupSlots 是并发闸的空槽。
var attachmentCleanupSlots = make(chan struct{}, attachmentCleanupConc)

// cleanupAttachmentTextsBestEffort 删除会话/消息后清理其附件的提取记录：
// 只删「已无任何消息附件引用」的文件（同一文件可能被其他会话的消息引用，
// 引用判定沿用文件删除保护的 jsonb 包含查询）。清理在独立 goroutine 里
// 异步执行，删除主流程不等它——同步内联时批量删除最坏每个会话多等 5 秒。
// 失败只记日志——残留的缓存内容仍然正确（文件没删），不影响后续命中。
func (s *Service) cleanupAttachmentTextsBestEffort(ctx context.Context, userID string, fileIDs []string) {
	if len(fileIDs) == 0 {
		return
	}
	go func() {
		// 删除主流程完成后才走到这里：解除请求取消联动，配独立超时与
		// 并发闸；等闸超时就放弃（尽力而为，后续删除还会再清）
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attachmentCacheTimeout)
		defer cancel()
		select {
		case attachmentCleanupSlots <- struct{}{}:
			defer func() { <-attachmentCleanupSlots }()
		case <-cctx.Done():
			s.log.Warn().Int("count", len(fileIDs)).Msg("清理附件提取缓存等待并发闸超时，本轮回放弃")
			return
		}
		if _, err := s.st.DeleteUnreferencedAttachmentTexts(cctx, userID, fileIDs); err != nil {
			s.log.Warn().Err(err).Int("count", len(fileIDs)).Msg("清理附件提取缓存失败，未引用的残留记录不影响正确性")
		}
	}()
}

// textStatusPtr 把提取状态转成快照字段用的指针。
func textStatusPtr(s string) *string { return &s }

func intPtr(n int) *int { return &n }

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
