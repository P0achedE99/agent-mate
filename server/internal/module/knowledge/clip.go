// 网页剪藏（D10）：对话工具 clip_page 的服务端入口。抓取与入库完全复用
// 「从链接导入」的既有能力——抓取走 extractURL 同一条路径（用户的抓取渠道
// 优先，没有渠道时经 netguard 直连 HTTP 并用同一套解析器），入库按
// CreateDocumentFromURL 的同一形状建 pending 文档并排队摄取，后台流水线
// 完成分块与向量化。同步抓取这一步是为了让工具当场拿到正文预览（模型直接
// 写摘要），代价是同一页会被后台流水线再抓一次——url 来源的文档不落原始
// 正文，流水线只能从来源地址重新取，这是与既有「从链接导入」完全一致的行为。
package knowledge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// clipPreviewRunes 是剪藏结果给模型看的正文预览长度（按字符计）：足够模型
// 当场写两三句话的摘要，不必再调一次 knowledge_search；读更多由模型自己决定。
const clipPreviewRunes = 2000

// errHTTPStatus 是直连抓取时目标返回非 200 状态码的类型化错误：摄取路径
// 只消费消息文本（落库的失败原因），剪藏路径按状态码区分给模型的中文原因。
type errHTTPStatus struct {
	code int
}

// Error 实现 error，文本与既有口径一致（网页返回状态码 %d）。
func (e *errHTTPStatus) Error() string {
	return fmt.Sprintf("网页返回状态码 %d", e.code)
}

// ClipResult 是剪藏的归一结果：Existed 为 true 时 Document 是库内已有的
// 同链接文档（不重复建），Preview 只在新抓取时有值。
type ClipResult struct {
	// Document 是新建或已有的文档（pending 状态：后台流水线完成解析与
	// 向量化后转 ready）。
	Document KnowledgeDocumentDTO
	// Existed 标记同一链接在同一知识库里已经存过（本次没有重复建文档）。
	Existed bool
	// Preview 是正文的前 2000 字（模型直接写摘要用）；Existed 时为空。
	Preview string
	// CharCount 是正文字数（按字符计，与文档的 char_count 同口径）；
	// Existed 时为 0。
	CharCount int
}

// ClipFromURL 把一个网页链接剪藏进知识库：重复检测 → 同步抓取解析（复用
// extractURL 的两条抓取路径）→ 建 pending 文档并排队摄取 → 返回正文预览。
// 目标库必须是用户自建的知识库（ownKB 校验，与从链接导入的 HTTP 接口同一
// 口径）；抓取失败的中文原因按业务错误返回，由对话工具转达给模型，不让
// 一次抓取失败中断对话。
func (s *Service) ClipFromURL(ctx context.Context, userID, kbID, pageURL string) (ClipResult, error) {
	kb, err := s.ownKB(ctx, userID, kbID)
	if err != nil {
		return ClipResult{}, err
	}
	pageURL = strings.TrimSpace(pageURL)
	// 与 CreateDocumentFromURL 同一收紧：契约的 url 规则放行任意 scheme，
	// 这里只收 http/https
	if !strings.HasPrefix(pageURL, "http://") && !strings.HasPrefix(pageURL, "https://") {
		return ClipResult{}, errInvalidKB.WithUserMsg("只支持 http 或 https 链接").WithDetail("url scheme 不支持")
	}
	if _, err := url.Parse(pageURL); err != nil {
		return ClipResult{}, errInvalidKB.WithUserMsg("链接格式不正确，请检查后再试").WithDetail("url 解析失败: " + err.Error())
	}
	// 重复检测：同一链接在同一库里已存过时不重复建文档，返回已有文档并
	// 由工具说明「之前存过」
	if existing, err := s.st.FindDocBySourceURL(ctx, kb.ID, pageURL); err != nil {
		return ClipResult{}, errs.ErrInternal.WithDetail("查询同链接文档失败: " + err.Error())
	} else if existing != nil {
		return ClipResult{Document: toDocumentDTO(*existing), Existed: true}, nil
	}
	// 同步抓取解析：拿到标题与正文预览（模型当场写摘要的依据）
	title, parsed, fetchErr := s.fetchForClip(ctx, userID, pageURL)
	if fetchErr != nil {
		return ClipResult{}, errInvalidKB.WithUserMsg(clipFetchReason(fetchErr)).WithDetail("剪藏抓取失败: " + fetchErr.Error())
	}
	if title == "" {
		title = pageURL
	}
	title = truncateRunes(strings.TrimSpace(title), maxTitleRunes)
	// 正文预览：分页正文按摄取的同一拼法连起来再截前 2000 字；整段剥掉
	// 空白后为空说明网页没有可用正文（直连路径抓到了 HTML/文本但解析不出
	// 内容），不建文档直接把原因回给模型
	full := make([]string, 0, len(parsed.Pages))
	for _, p := range parsed.Pages {
		full = append(full, p.Text)
	}
	joined := strings.Join(full, "\n\n")
	if strings.TrimSpace(joined) == "" {
		return ClipResult{}, errInvalidKB.WithUserMsg("网页没有可提取的正文，无法保存").
			WithDetail("剪藏抓取结果正文为空")
	}
	preview := truncateRunes(joined, clipPreviewRunes)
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
		return ClipResult{}, errs.ErrInternal.WithDetail("写入文档失败: " + err.Error())
	}
	if err := s.queueIngest(ctx, doc.ID, 1); err != nil {
		// 发布失败不回滚建文档：留在 pending，周期任务按「漏发布」兜底排队
		//（与从链接导入的 HTTP 接口同一兜底）
		s.logger.Warn().Str("document_id", doc.ID).Msg("摄取任务发布失败，等待周期任务兜底")
	}
	s.publishDocEvent(ctx, userID, *doc)
	return ClipResult{
		Document:  toDocumentDTO(*doc),
		Preview:   preview,
		CharCount: parsed.CharCount,
	}, nil
}

// fetchForClip 抓取并解析网页：优先走用户的抓取渠道（fetchViaChannel，
// 与摄取流水线共用），没有渠道时直连 HTTP 并用同一套解析器。返回网页标题
// （直连路径为空串）与解析结果。
func (s *Service) fetchForClip(ctx context.Context, userID, pageURL string) (string, *ParsedSource, error) {
	if s.fetch != nil && s.fetch.HasFetchChannel(ctx, userID) {
		return s.fetchViaChannel(ctxForUser(ctx, userID), userID, pageURL)
	}
	body, contentType, err := httpGetCapped(ctx, pageURL)
	if err != nil {
		return "", nil, err
	}
	kind := kindFromContentType(contentType)
	parser := s.parser
	if parser == nil {
		parser = BuiltinParser()
	}
	parsed, perr := parser.Extract(ctx, kind, newReaderAt(body), int64(len(body)))
	if perr != nil {
		return "", nil, perr
	}
	return "", parsed, nil
}

// clipFetchReason 把抓取失败翻译成给模型看的中文原因（业务错误的 UserMsg），
// 让模型能向用户转达「为什么没存成」。不区分内网/环回的具体种类（netguard
// 的对外文案本就固定），不透传上游原文。
func clipFetchReason(err error) string {
	var st *errHTTPStatus
	switch {
	case errors.Is(err, netguard.ErrDenied):
		return "这个链接指向内网或保留地址，出于安全考虑不能抓取"
	case errors.As(err, &st):
		switch {
		case st.code == 404 || st.code == 410:
			return fmt.Sprintf("网页不存在或已被删除（HTTP %d）", st.code)
		case st.code == 401 || st.code == 403:
			return fmt.Sprintf("网页要求登录或拒绝访问（HTTP %d）", st.code)
		default:
			return fmt.Sprintf("网页返回了异常状态码（HTTP %d），可能不是普通网页", st.code)
		}
	case errors.Is(err, errEmptyPageSource):
		return "网页没有可提取的正文，无法保存"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "抓取网页超时了，请稍后再试"
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return "抓取网页超时了，请稍后再试"
	}
	if businessSentinelIs(err, ErrUnsupportedFormat) {
		return "这个链接的内容类型暂不支持解析（未配置抓取渠道时支持纯文本、Markdown、CSV 与 HTML 页面）"
	}
	if businessSentinelIs(err, ErrParseCorrupted) || businessSentinelIs(err, ErrParseTooLarge) {
		return "网页内容无法解析成文本，保存失败"
	}
	return "这个链接现在抓取不到，可能已失效、不是网页或目标站点拒绝访问"
}
