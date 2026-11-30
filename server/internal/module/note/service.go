package note

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// store 是 service 依赖的数据访问接口（repo 实现，测试里可用假实现替换）。
type store interface {
	CreateNote(ctx context.Context, n *Note) error
	GetNote(ctx context.Context, userID, id string) (*Note, error)
	ListNotes(ctx context.Context, userID string, f ListFilter, page, pageSize int) ([]Note, int64, error)
	UpdateNoteFields(ctx context.Context, userID, id string, fields map[string]any) error
	DeleteNote(ctx context.Context, userID, id string) error
	CountNotes(ctx context.Context, userID string) (int64, error)
	ListTags(ctx context.Context, userID string) ([]TagCount, error)
	SearchNotes(ctx context.Context, userID, q string, limit int) ([]Note, error)
}

// ConversationSource 是本模块对对话模块的窄接口：从消息存笔记时的
// 归属校验与正文读取。实现由装配层适配（registry/note.go），本包不
// 导入对话模块的具体类型。
type ConversationSource interface {
	// AssistantMessageContent 归属校验：会话存在且属于该用户、消息属于
	// 该会话且是助手消息。全部满足返回消息正文（ok=true）；任一不满足
	// ok=false（不区分原因，避免拿 ID 探测他人会话与消息的存在性）；
	// 基础设施故障返回错误。
	AssistantMessageContent(ctx context.Context, userID, conversationID, messageID string) (content string, ok bool, err error)
}

// Service 是笔记模块的业务逻辑：HTTP 层只做协议转换；标签的规整与
// 来源校验的口径都在这里收敛。
type Service struct {
	st    store
	convs ConversationSource // 可为 nil：from-message 返回明确错误（其余接口可用）
	log   zerolog.Logger
	now   func() time.Time
}

// NewService 构造服务。
func NewService(st store, logger zerolog.Logger) *Service {
	return &Service{
		st:  st,
		log: logger.With().Str("module", "note").Logger(),
		now: time.Now,
	}
}

// withNow 覆盖时钟（测试用）。
func (s *Service) withNow(now func() time.Time) *Service {
	s.now = now
	return s
}

// SetConversationSource 注入对话归属校验的窄接口实现（装配层调用）。
func (s *Service) SetConversationSource(g ConversationSource) { s.convs = g }

// errNotFound 资源不存在（越权与不存在同一响应）：本模块统一走通用 404。
func errNotFound() error { return errs.ErrNotFound }

// mapRowGone 把仓储层的「行不存在」信号映射成通用 404；其余错误按内部
// 错误处理（细节只进日志）。
func mapRowGone(err error) error {
	if err == errRowGone {
		return errNotFound()
	}
	return errs.ErrInternal.WithDetail("笔记读写失败: " + err.Error())
}

// ---- 增删改查 ----

// Create 手工新建笔记：校验标题、正文与标签，检查每用户 2000 条的
// 数量上限后落库。无来源（source 为 null）。
func (s *Service) Create(ctx context.Context, userID string, req CreateRequest) (*NoteDTO, error) {
	title, err := validateTitle(req.Title)
	if err != nil {
		return nil, err
	}
	content, err := validateContent(req.Content)
	if err != nil {
		return nil, err
	}
	tags, err := normalizeTags(req.Tags)
	if err != nil {
		return nil, err
	}
	if err := s.checkLimit(ctx, userID); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	n := &Note{
		ID:        newID(),
		UserID:    userID,
		Title:     title,
		Content:   content,
		Tags:      tags,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.st.CreateNote(ctx, n); err != nil {
		return nil, errs.ErrInternal.WithDetail("笔记写入失败: " + err.Error())
	}
	return toDTO(n), nil
}

// List 笔记分页列表：updated_at 倒序；tag 精确匹配一个标签、q 标题与
// 正文模糊匹配，可选过滤。q 的长度上限与 tag 的形状在这里校验。
func (s *Service) List(ctx context.Context, userID string, f ListFilter, page, pageSize int) ([]*NoteDTO, int64, error) {
	if utf8.RuneCountInString(f.Q) > maxQRunes {
		return nil, 0, ErrInvalidNote.WithUserMsg("q 不能超过 100 个字")
	}
	if t := strings.TrimSpace(f.Tag); f.Tag != "" && (t == "" || utf8.RuneCountInString(t) > maxTagRunes) {
		return nil, 0, ErrInvalidNote.WithUserMsg("tag 不是合法的标签（1-20 个字）")
	}
	rows, total, err := s.st.ListNotes(ctx, userID, f, page, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("笔记列表查询失败: " + err.Error())
	}
	out := make([]*NoteDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toDTO(&rows[i]))
	}
	return out, total, nil
}

// Get 取本人笔记；别人的或不存在的一律 404。导出给后续模块
// 按 ID 取笔记内容用。
func (s *Service) Get(ctx context.Context, userID, id string) (*NoteDTO, error) {
	if !isUUID(id) {
		return nil, errNotFound()
	}
	n, err := s.st.GetNote(ctx, userID, id)
	if err != nil {
		return nil, mapRowGone(err)
	}
	return toDTO(n), nil
}

// Update 修改笔记（至少一项）：title/content/tags。tags 整组替换
// （空数组清空全部标签）；来源字段一经写入不改。
func (s *Service) Update(ctx context.Context, userID, id string, req UpdateRequest) (*NoteDTO, error) {
	if !isUUID(id) {
		return nil, errNotFound()
	}
	if req.Title == nil && req.Content == nil && req.Tags == nil {
		return nil, ErrInvalidNote.WithUserMsg("至少要提供 title、content、tags 中的一项")
	}
	if _, err := s.st.GetNote(ctx, userID, id); err != nil {
		return nil, mapRowGone(err)
	}
	fields := map[string]any{"updated_at": s.now().UTC()}
	if req.Title != nil {
		title, err := validateTitle(*req.Title)
		if err != nil {
			return nil, err
		}
		fields["title"] = title
	}
	if req.Content != nil {
		content, err := validateContent(*req.Content)
		if err != nil {
			return nil, err
		}
		fields["content"] = content
	}
	if req.Tags != nil {
		tags, err := normalizeTags(*req.Tags)
		if err != nil {
			return nil, err
		}
		fields["tags"] = tags
	}
	if err := s.st.UpdateNoteFields(ctx, userID, id, fields); err != nil {
		return nil, mapRowGone(err)
	}
	return s.Get(ctx, userID, id)
}

// Delete 删除本人的一条笔记。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	if !isUUID(id) {
		return errNotFound()
	}
	if err := s.st.DeleteNote(ctx, userID, id); err != nil {
		return mapRowGone(err)
	}
	return nil
}

// ---- 标签清单与从消息收藏 ----

// ListTags 当前用户的全部标签及各标签下的笔记数（倒序），侧栏用。
func (s *Service) ListTags(ctx context.Context, userID string) ([]NoteTagDTO, error) {
	rows, err := s.st.ListTags(ctx, userID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("标签清单查询失败: " + err.Error())
	}
	out := make([]NoteTagDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, NoteTagDTO{Tag: r.Tag, NoteCount: r.NoteCount})
	}
	return out, nil
}

// CreateFromMessage 从对话消息存笔记：归属校验经窄接口（会话与消息都
// 属于本人、消息是该会话里的助手消息），对不上返回 404；给了 excerpt
// 则必须是消息正文的子串（存选中的那一段），否则存整条回答；标题不给
// 就用内容前 40 字。
func (s *Service) CreateFromMessage(ctx context.Context, userID string, req FromMessageRequest) (*NoteDTO, error) {
	if !isUUID(req.ConversationID) || !isUUID(req.MessageID) {
		return nil, ErrInvalidNote.WithUserMsg("conversation_id 与 message_id 必须是合法的 UUID")
	}
	tags, err := normalizeTags(req.Tags)
	if err != nil {
		return nil, err
	}
	if req.Title != nil {
		if _, err := validateTitle(*req.Title); err != nil {
			return nil, err
		}
	}
	if req.Excerpt != nil {
		e := *req.Excerpt
		if strings.TrimSpace(e) == "" {
			return nil, ErrInvalidNote.WithUserMsg("excerpt 不能是空白")
		}
		if utf8.RuneCountInString(e) > maxExcerptRunes {
			return nil, ErrInvalidNote.WithUserMsg("excerpt 不能超过 2000 个字")
		}
	}
	if s.convs == nil {
		return nil, ErrSourceInvalid.WithDetail("ConversationSource 能力接口未注入")
	}
	content, ok, err := s.convs.AssistantMessageContent(ctx, userID, req.ConversationID, req.MessageID)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("校验笔记的源消息归属失败: " + err.Error())
	}
	if !ok {
		// 不存在/不属于本人/不是助手消息：按不存在处理，不区分原因
		return nil, errNotFound()
	}
	// 正文为空的源消息没有可收藏的内容；excerpt 必须原样出现在正文里
	if strings.TrimSpace(content) == "" {
		return nil, ErrSourceInvalid.WithUserMsg("源消息正文为空，没有可收藏的内容")
	}
	if req.Excerpt != nil && !strings.Contains(content, *req.Excerpt) {
		return nil, ErrSourceInvalid.WithUserMsg("excerpt 不是源消息正文的子串")
	}
	body := content
	if req.Excerpt != nil {
		body = *req.Excerpt
	}
	title := truncateRunes(strings.TrimSpace(body), titleFromContentRunes)
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
	}
	if err := s.checkLimit(ctx, userID); err != nil {
		return nil, err
	}
	convID := req.ConversationID
	msgID := req.MessageID
	var excerpt *string
	if req.Excerpt != nil {
		excerpt = req.Excerpt
	}
	now := s.now().UTC()
	n := &Note{
		ID:                   newID(),
		UserID:               userID,
		Title:                title,
		Content:              body,
		Tags:                 tags,
		SourceConversationID: &convID,
		SourceMessageID:      &msgID,
		SourceExcerpt:        excerpt,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := s.st.CreateNote(ctx, n); err != nil {
		return nil, errs.ErrInternal.WithDetail("笔记写入失败: " + err.Error())
	}
	return toDTO(n), nil
}

// ---- 全局搜索 ----

// Search 全局搜索本人的笔记：标题与正文都匹配（ILIKE），updated_at
// 降序，最多返回 limit 条。标题命中不产生片段，正文命中给命中处前后
// 各 60 字。q 由调用方（search 模块）保证去首尾空白后 1-200 字；这里
// 再做一遍防御性规整，超长截断而不是报错。
func (s *Service) Search(ctx context.Context, userID, q string, limit int) ([]NoteSearchHit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []NoteSearchHit{}, nil
	}
	if utf8.RuneCountInString(q) > maxQueryRunes {
		q = truncateRunes(q, maxQueryRunes)
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	rows, err := s.st.SearchNotes(ctx, userID, q, limit)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("搜索笔记失败: " + err.Error())
	}
	lower := strings.ToLower(q)
	out := make([]NoteSearchHit, 0, len(rows))
	for i := range rows {
		n := &rows[i]
		hit := NoteSearchHit{ID: n.ID, Title: n.Title, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt}
		// 标题命中按契约不产生片段；只有正文命中才给片段
		if !strings.Contains(strings.ToLower(n.Title), lower) {
			hit.Snippet = snippetAround(n.Content, q)
		}
		out = append(out, hit)
	}
	return out, nil
}

// ---- 内部辅助 ----

// checkLimit 检查每用户 2000 条的数量上限。
func (s *Service) checkLimit(ctx context.Context, userID string) error {
	count, err := s.st.CountNotes(ctx, userID)
	if err != nil {
		return errs.ErrInternal.WithDetail("笔记计数失败: " + err.Error())
	}
	if count >= maxNotesPerUser {
		return ErrNoteLimit
	}
	return nil
}

// validateTitle 去首尾空白后校验标题（非空、不超长）。
func validateTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", ErrInvalidNote.WithUserMsg("标题不能为空")
	}
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return "", ErrInvalidNote.WithUserMsg("标题不能超过 200 个字")
	}
	return title, nil
}

// validateContent 去首尾空白后校验正文（非空、不超长）。Markdown 纯
// 文本原样存储，不做格式校验。
func validateContent(content string) (string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", ErrInvalidNote.WithUserMsg("正文不能为空")
	}
	if utf8.RuneCountInString(content) > maxContentRunes {
		return "", ErrInvalidNote.WithUserMsg("正文不能超过 100000 个字")
	}
	return content, nil
}

// normalizeTags 校验并归一标签：去首尾空白、去重（原样区分大小写，
// 大小写不同算不同标签）、逐项限长、限个数。
func normalizeTags(in []string) (TagList, error) {
	if len(in) > maxTagsPerNote {
		return nil, ErrInvalidNote.WithUserMsg("标签最多 10 个")
	}
	seen := make(map[string]struct{}, len(in))
	out := make(TagList, 0, len(in))
	for _, t := range in {
		t = strings.TrimSpace(t)
		n := utf8.RuneCountInString(t)
		if n == 0 {
			return nil, ErrInvalidNote.WithUserMsg("标签不能是空白")
		}
		if n > maxTagRunes {
			return nil, ErrInvalidNote.WithUserMsg("单个标签不能超过 20 个字")
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

// truncateRunes 按字符数截断字符串（自动标题与超长查询词的防御性规整用）。
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// snippetAround 取 text 里首次命中 q 处前后各 60 字的纯文本片段
// （大小写不敏感，按字符数取；未命中返回 nil）。
func snippetAround(text, q string) *string {
	if text == "" {
		return nil
	}
	idx := strings.Index(strings.ToLower(text), strings.ToLower(q))
	if idx < 0 {
		return nil
	}
	const around = 60
	runes := []rune(text)
	start := utf8.RuneCountInString(text[:idx]) - around
	if start < 0 {
		start = 0
	}
	end := utf8.RuneCountInString(text[:idx]) + utf8.RuneCountInString(q) + around
	if end > len(runes) {
		end = len(runes)
	}
	out := string(runes[start:end])
	return &out
}

// toDTO 单条换算：tags 恒为非 null 数组，source 只在有来源时给出。
func toDTO(n *Note) *NoteDTO {
	tags := n.Tags
	if tags == nil {
		tags = TagList{}
	}
	dto := &NoteDTO{
		ID:        n.ID,
		Title:     n.Title,
		Content:   n.Content,
		Tags:      tags,
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	}
	if n.SourceConversationID != nil && n.SourceMessageID != nil {
		dto.Source = &NoteSourceDTO{
			ConversationID: *n.SourceConversationID,
			MessageID:      *n.SourceMessageID,
		}
	}
	return dto
}

// isUUID 判断字符串是否是合法的 UUID（ID 形状校验：不合法的 ID 与不存在
// 的资源同一响应，不泄露存在性）。
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}
