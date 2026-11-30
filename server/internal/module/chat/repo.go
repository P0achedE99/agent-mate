package chat

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	// 会话
	CreateConversation(ctx context.Context, c *Conversation) error
	GetConversation(ctx context.Context, userID, id string) (*Conversation, error)
	// GetMainConversation 取当前用户的主对话；尚无主对话返回 (nil, nil)。
	GetMainConversation(ctx context.Context, userID string) (*Conversation, error)
	// GetConversationAny 只按 ID 取会话（不做归属过滤）。仅供记忆模块的
	// 抽取消费者按领取结果读取（摘要之外不外发内容）。
	GetConversationAny(ctx context.Context, id string) (*Conversation, error)
	ListConversations(ctx context.Context, userID string, f listFilter, offset, limit int) ([]Conversation, int64, error)
	// SearchConversations 全局搜索本人的会话（search 模块经窄接口调用）：
	// 标题恒参与匹配（归档的也搜得到），消息正文只在查询不少于 2 个字时
	// 参与且限定在该用户最近 2000 条消息里；标题与正文都命中时按正文命中
	// 返回（带消息 ID 与原文，片段由服务层裁剪）。见 Repo 实现。
	SearchConversations(ctx context.Context, userID, q string, limit int) ([]ConversationSearchRow, error)
	UpdateConversation(ctx context.Context, c *Conversation, fields map[string]any) error
	DeleteConversation(ctx context.Context, userID, id string) (bool, error)
	TouchConversation(ctx context.Context, id string, at time.Time) error
	CASConversationTitle(ctx context.Context, id string, expect, title string) (bool, error)
	// CountByAgent 统计该用户挂在某智能体下的会话数（不分归档与置顶）。
	CountByAgent(ctx context.Context, userID, agentID string) (int64, error)
	// ListIDsByAgent 返回该用户挂在某智能体下的全部会话 ID。
	ListIDsByAgent(ctx context.Context, userID, agentID string) ([]string, error)

	// 消息
	InsertMessage(ctx context.Context, m *Message) error
	// InsertMessagePair 在一个事务里写入用户消息与助手占位：两次独立写入时
	// 第二次失败会留下孤儿用户消息。
	InsertMessagePair(ctx context.Context, user, asst *Message) error
	// ListMessageLinks 只查构链用的骨架（ID、父 ID、根标记），不读大字段。
	ListMessageLinks(ctx context.Context, conversationID string) ([]MessageLink, error)
	// ListMessagesByIDs 按给定 ID（已按链序排好）取整行，供构链后取正文。
	ListMessagesByIDs(ctx context.Context, ids []string) ([]Message, error)
	GetMessage(ctx context.Context, userID, id string) (*Message, error)
	GetMessageInConversation(ctx context.Context, conversationID, id string) (*Message, error)
	// GetMessageByDedupeKey 按幂等键取会话内的消息（主动消息投递的幂等
	// 依据）；同键不存在返回 (nil, nil)。
	GetMessageByDedupeKey(ctx context.Context, conversationID, dedupeKey string) (*Message, error)
	ListMessagesDesc(ctx context.Context, conversationID, beforeID string, limit int) ([]Message, bool, error)
	ListMessagesAsc(ctx context.Context, conversationID string) ([]Message, error)
	// SearchHistoryMessages 在该用户的消息正文里检索（history_search 工具）：
	// 按 user_id 隔离、可选排除一个会话（当前会话）、按时间倒序截 limit 条。
	// 见 Repo 实现。
	SearchHistoryMessages(ctx context.Context, userID, q string, excludeConversationID string, limit int) ([]HistoryMessageRow, error)
	// ListMessagesAround 取会话内锚点消息前后各 window 条（含锚点，时间正序）。
	// 锚点不存在或不属于该会话返回 (nil, nil)。见 Repo 实现。
	ListMessagesAround(ctx context.Context, conversationID, anchorID string, window int) ([]Message, error)
	FirstMessageByRole(ctx context.Context, conversationID, role string) (*Message, error)
	UpdateMessage(ctx context.Context, id string, fields map[string]any) error
	// DeleteMessageCascade 删除消息及其全部后代（沿 parent_message_id 传递）与
	// 反馈（同一事务），并刷新会话最近消息时间。返回是否删除与会话 ID。
	DeleteMessageCascade(ctx context.Context, userID, messageID string) (bool, string, error)

	// 反馈
	UpsertFeedback(ctx context.Context, f *MessageFeedback) error
	DeleteFeedback(ctx context.Context, messageID, userID string) (bool, error)
	// FeedbackByIDs 一次批量取当前用户对一组消息的反馈（E6：一页消息查一次）。
	FeedbackByIDs(ctx context.Context, userID string, messageIDs []string) (map[string]string, error)

	// FileAttached 判断文件是否出现在该用户任一消息的附件里。
	FileAttached(ctx context.Context, userID, fileID string) (bool, error)

	// 文件夹（E3）
	CreateFolder(ctx context.Context, f *Folder) error
	GetFolder(ctx context.Context, userID, id string) (*Folder, error)
	ListFolders(ctx context.Context, userID string) ([]Folder, error)
	RenameFolder(ctx context.Context, userID, id, name string) error
	DeleteFolder(ctx context.Context, userID, id string) (bool, []string, error)
	CountFolders(ctx context.Context, userID string) (int64, error)
	FolderNameExists(ctx context.Context, userID, name, excludeID string) (bool, error)
	CountConversationsByFolder(ctx context.Context, userID string) (map[string]int64, error)

	// 记忆挂钩（记忆模块经窄接口使用，迁移 000014）
	// ClaimMemoryCandidates 找出满足领取条件的会话（不改任何状态）：
	// 开启记忆、无在途任务、已到下次尝试时间、空闲、有未抽取消息、
	// 且最新助手消息已结束（非 generating）。excludeAgentIDs 非空时排除
	// 这些智能体（关闭了记忆的）的会话。
	ClaimMemoryCandidates(ctx context.Context, idleBefore time.Time, limit int, excludeAgentIDs []string) ([]MemoryClaimRow, error)
	// ClaimMemoryMark 原子领取：把在途标记置为 latestMessageID 并写入领取
	// 时间（卡住判定按它判断），仅当仍无在途任务时生效。返回是否领取成功
	//（影响行数=1）。
	ClaimMemoryMark(ctx context.Context, conversationID, latestMessageID string, now time.Time) (bool, error)
	// FinishMemoryExtraction 结束一次抽取。ok=true 推进水位并清零失败：
	// 在途标记仍等于 until，或标记已被清理器释放而重投的任务又成功时都生效
	//（后者只允许水位前进）。ok=false 失败次数加一，达到 maxExtractFailures
	// 放弃（推进水位、清零、清在途），否则清在途并设指数退避的下次尝试时间。
	// 返回是否生效。
	FinishMemoryExtraction(ctx context.Context, conversationID, until string, ok bool, now time.Time) (bool, error)
	// ReleaseMemoryExtraction 清掉在途标记与领取时间，**不计失败、不推进
	// 水位**：条件是在途标记仍等于 until。任务投递失败或尚未到数据库退避
	// 时间时用（重试不是任务的真实失败，不能消耗放弃额度）。
	ReleaseMemoryExtraction(ctx context.Context, conversationID, until string) (bool, error)
	// ListMemoryStuck 找出在途任务存在、但领取时间早于 stuckBefore 的会话 ID
	//（领取时间不明的旧数据按早已卡住处理）。
	ListMemoryStuck(ctx context.Context, stuckBefore time.Time, limit int) ([]string, error)
	// PushMemoryWatermarksByAgent 把该智能体全部会话的抽取水位推到各自
	// 当时最新的一条消息，并清掉在途标记与领取时间（智能体记忆开关切换时
	// 由智能体模块经窄接口触发）。返回受影响的会话数。
	PushMemoryWatermarksByAgent(ctx context.Context, agentID string) (int64, error)
	// MessagesBetween 取两个消息 ID 之间的消息（ID 升序；不含 after、含 until；
	// after 为空表示从头开始）。调用方先确认会话存在。
	MessagesBetween(ctx context.Context, conversationID, after, until string, limit int) ([]Message, error)

	// 滚动摘要（迁移 000018）
	// ClaimSummaryMark 原子领取摘要任务：仅当仍无在途任务时写入领取时间，
	// 看影响行数。多实例同时领取时只有一个生效。
	ClaimSummaryMark(ctx context.Context, conversationID string, now time.Time) (bool, error)
	// FinishSummary 落库摘要：仅当领取时间仍是自己的（任务没被卡住清理释放、
	// 没被别的实例接手）时写入摘要正文、覆盖点与覆盖条数并清掉领取时间。
	// coveredCount 冗余进会话行供状态展示直接读取（列表接口不必回溯骨架）。
	// 返回是否生效，0 行由调用方按错误处理。
	FinishSummary(ctx context.Context, conversationID string, claimedAt time.Time, summaryText, uptoMessageID string, coveredCount int) (bool, error)
	// ReleaseSummaryClaim 清掉领取时间（必须仍是自己的）：正在生成时不处理、
	// 处理失败重试前都要释放，重试不是真实失败，不产生其他副作用。
	ReleaseSummaryClaim(ctx context.Context, conversationID string, claimedAt time.Time) (bool, error)
	// ReleaseStuckSummaryClaims 清掉所有领取时间早于 stuckBefore 的在途摘要
	// 任务（卡住释放，不计失败），返回释放的数量。
	ReleaseStuckSummaryClaims(ctx context.Context, stuckBefore time.Time) (int64, error)

	// 附件提取文本缓存（迁移 000031）。实现见 attachment_repo.go。
	// GetAttachmentText 按 file_id 取缓存行（只取元数据列，Content 不装填；
	// 命中判断与快照回填只需要计数）。不存在返回 (nil, nil)。
	GetAttachmentText(ctx context.Context, userID, fileID string) (*AttachmentText, error)
	// GetAttachmentTextContent 按 file_id 取缓存行全部列（含正文）：提示词
	// 注入、read_attachment 读取与摘要消费者用。不存在返回 (nil, nil)。
	GetAttachmentTextContent(ctx context.Context, userID, fileID string) (*AttachmentText, error)
	// UpdateAttachmentSummaryStatus 摘要状态的条件流转（none→pending 领取、
	// pending→ready/failed/none 收尾或回退；to=ready 时写入摘要正文），
	// 仅当前状态等于 from 时生效，返回是否生效。
	UpdateAttachmentSummaryStatus(ctx context.Context, userID, fileID, from, to string, summary *string) (bool, error)
	// UpsertAttachmentText 写入或整体覆盖缓存行（summary/summary_status 保留）。
	UpsertAttachmentText(ctx context.Context, row *AttachmentText) error
	// DeleteAttachmentText 删除某文件的缓存行（提取时发现文件已删除的兜底）。
	DeleteAttachmentText(ctx context.Context, userID, fileID string) (bool, error)
	// DeleteUnreferencedAttachmentTexts 删除已无任何消息附件引用的缓存行，
	// 返回删除的行数（会话/消息删除后的低成本清理）。
	DeleteUnreferencedAttachmentTexts(ctx context.Context, userID string, fileIDs []string) (int64, error)
	// AttachmentFileIDsOfConversation 收集会话全部消息附件里出现过的文件 ID
	//（删除会话前收集，作为上面清理方法的输入）。
	AttachmentFileIDsOfConversation(ctx context.Context, userID, conversationID string) ([]string, error)
	// ListDescendantMessageIDs 收集消息及其全部后代（沿 parent_message_id）的
	// ID（删除消息前收集，作为附件收集与清理的输入）。
	ListDescendantMessageIDs(ctx context.Context, userID, messageID string) ([]string, error)
	// AttachmentFileIDsOfMessages 收集一组消息附件里出现过的文件 ID。
	AttachmentFileIDsOfMessages(ctx context.Context, userID string, messageIDs []string) ([]string, error)
}

// maxExtractFailures 是连续失败多少次后放弃这一批（推进水位）。
const maxExtractFailures = 3

// MemoryClaimRow 是领取扫描命中的一条待抽取会话。
type MemoryClaimRow struct {
	ID              string `gorm:"column:id"`
	UserID          string `gorm:"column:user_id"`
	LatestMessageID string `gorm:"column:latest_id"`
}

// MessageLink 是构链用的消息骨架：只取 ID、父 ID 与根标记，回溯一条父链
// 不必把整个会话连同正文、工具记录等大字段全部读出来。
type MessageLink struct {
	ID              string  `gorm:"column:id"`
	ParentMessageID *string `gorm:"column:parent_message_id"`
	IsRoot          bool    `gorm:"column:is_root"`
}

// listFilter 是会话列表的过滤条件（契约 listConversations 的查询参数）。
type listFilter struct {
	Search   string // 按标题模糊搜索，空串不过滤
	Pinned   bool   // 只看置顶
	Archived bool   // 只看归档；false 表示未归档（契约：不传或 false 均为未归档）
	FolderID string // 只看某文件夹里的会话，空串不过滤（E3）
}

// ConversationSearchRow 是全局搜索里的一条会话命中（repo 层形状）。
// MessageID / Content 只在正文命中时有值（标题命中为空串）；Content 是命中
// 消息的原文，片段由服务层裁剪，避免在 SQL 里做字符级处理。
type ConversationSearchRow struct {
	ID            string
	Title         string
	MessageID     string
	Content       string
	LastMessageAt *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Repo 是会话/消息/反馈三张表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// CreateConversation 插入一条会话（ID 由应用层生成）。
func (r *Repo) CreateConversation(ctx context.Context, c *Conversation) error {
	if c.ID == "" {
		c.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(c).Error
}

// GetConversation 取当前用户的会话；不存在返回 (nil, nil)。
func (r *Repo) GetConversation(ctx context.Context, userID, id string) (*Conversation, error) {
	var c Conversation
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&c).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// GetConversationAny 只按 ID 取会话（不做归属过滤）。
func (r *Repo) GetConversationAny(ctx context.Context, id string) (*Conversation, error) {
	var c Conversation
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&c).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// GetMainConversation 取当前用户的主对话；尚无主对话返回 (nil, nil)。
func (r *Repo) GetMainConversation(ctx context.Context, userID string) (*Conversation, error) {
	var c Conversation
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND is_main = ?", userID, true).
		First(&c).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// ListConversations 返回过滤后的会话分页：主对话恒排第一（不依赖置顶），
// 其余置顶在前、按最近消息时间倒序（尚无消息的会话按创建时间参与排序）。
// total 是同条件下的总数。
func (r *Repo) ListConversations(ctx context.Context, userID string, f listFilter, offset, limit int) ([]Conversation, int64, error) {
	q := r.db.WithContext(ctx).Model(&Conversation{}).Where("user_id = ?", userID)
	if f.Archived {
		q = q.Where("archived = ?", true)
	} else {
		q = q.Where("archived = ?", false)
	}
	if f.Pinned {
		q = q.Where("pinned = ?", true)
	}
	if s := strings.TrimSpace(f.Search); s != "" {
		// LIKE 通配符转义，避免用户输入的 % _ 干扰匹配
		esc := escapeLike(s)
		q = q.Where("title LIKE ? ESCAPE '\\'", "%"+esc+"%")
	}
	if f.FolderID != "" {
		q = q.Where("folder_id = ?", f.FolderID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Conversation
	err := q.
		Order("is_main DESC, pinned DESC, COALESCE(last_message_at, created_at) DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// escapeLike 转义 LIKE 模式里的通配符与转义符。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	return strings.ReplaceAll(s, `_`, `\_`)
}

// ---- 全局搜索（search 模块经窄接口调用） ----

// searchMessageWindow 是正文检索的消息窗口：只在该用户最近 2000 条消息里
// 找。content 无索引、ILIKE 全扫成本高（编排者定下的口径：不建索引、不加
// 迁移），窗口是单次搜索的成本上限。
const searchMessageWindow = 2000

// searchMessageRow 是正文命中的一条消息（DISTINCT ON 每个会话取最近一条，
// 并连带会话的标题与时间，正文命中行不需要再查会话表）。
type searchMessageRow struct {
	ConversationID string     `gorm:"column:conversation_id"`
	MessageID      string     `gorm:"column:message_id"`
	Content        string     `gorm:"column:content"`
	Title          string     `gorm:"column:title"`
	LastMessageAt  *time.Time `gorm:"column:last_message_at"`
	CreatedAt      time.Time  `gorm:"column:conv_created_at"`
	UpdatedAt      time.Time  `gorm:"column:conv_updated_at"`
}

// conversationBodySearchSQL 是正文检索：content 是 TEXT 列（迁移 000007），
// ILIKE 直接可用、无需 ::text 转换。子查询先把范围收窄到该用户最近
// searchMessageWindow 条消息，DISTINCT ON 每个会话只留最近的一条命中
// （ID 是 uuid v7 时间有序，id DESC 即最新）。
const conversationBodySearchSQL = `
	SELECT DISTINCT ON (m.conversation_id)
	       m.conversation_id, m.id AS message_id, m.content,
	       c.title, c.last_message_at,
	       c.created_at AS conv_created_at, c.updated_at AS conv_updated_at
	FROM messages m
	JOIN conversations c ON c.id = m.conversation_id
	WHERE m.id IN (
		SELECT id FROM messages WHERE user_id = ? ORDER BY created_at DESC LIMIT ?
	) AND m.content ILIKE ? ESCAPE '\'
	ORDER BY m.conversation_id, m.id DESC`

// SearchConversations 全局搜索本人的会话（全局搜索窄接口的数据访问）：
// 标题恒参与匹配、只按 user_id 过滤（归档的也搜得到）；消息正文只在查询
// 不少于 2 个字时参与——单字在长文本里命中太泛（与速记搜索同一口径）。
// 两类都命中时正文命中优先（带消息 ID 与原文，片段由服务层裁剪），标题
// 信息不丢（Title 仍是会话标题）。按 COALESCE(last_message_at, created_at)
// DESC, id DESC 排序后截 limit。
func (r *Repo) SearchConversations(ctx context.Context, userID, q string, limit int) ([]ConversationSearchRow, error) {
	pat := "%" + escapeLike(q) + "%"
	// 标题命中：列表接口按 LIKE 区分大小写，全局搜索与其它来源一致用 ILIKE
	var convs []Conversation
	if err := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("user_id = ?", userID).
		Where("title ILIKE ? ESCAPE '\\'", pat).
		Find(&convs).Error; err != nil {
		return nil, err
	}
	rows := make(map[string]*ConversationSearchRow, len(convs))
	for i := range convs {
		c := convs[i]
		rows[c.ID] = &ConversationSearchRow{
			ID:            c.ID,
			Title:         c.Title,
			LastMessageAt: c.LastMessageAt,
			CreatedAt:     c.CreatedAt,
			UpdatedAt:     c.UpdatedAt,
		}
	}
	if utf8.RuneCountInString(q) >= searchMinBodyRunes {
		var msgs []searchMessageRow
		if err := r.db.WithContext(ctx).Raw(conversationBodySearchSQL,
			userID, searchMessageWindow, pat).Scan(&msgs).Error; err != nil {
			return nil, err
		}
		for _, m := range msgs {
			// 正文命中覆盖标题命中的同一会话：MessageID/Content 有值即正文命中
			rows[m.ConversationID] = &ConversationSearchRow{
				ID:            m.ConversationID,
				Title:         m.Title,
				MessageID:     m.MessageID,
				Content:       m.Content,
				LastMessageAt: m.LastMessageAt,
				CreatedAt:     m.CreatedAt,
				UpdatedAt:     m.UpdatedAt,
			}
		}
	}
	out := make([]ConversationSearchRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		at, bt := searchSortTime(out[i]), searchSortTime(out[j])
		if !at.Equal(bt) {
			return at.After(bt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// searchSortTime 是会话命中的排序时间：最近消息时间，尚无消息时用创建
// 时间（与列表接口的 COALESCE 口径一致）。
func searchSortTime(row ConversationSearchRow) time.Time {
	if row.LastMessageAt != nil {
		return *row.LastMessageAt
	}
	return row.CreatedAt
}

// ---- 历史对话问答（history_search / history_read 两个隐式工具的数据访问） ----

// historyMessageRow 是历史检索的一条命中（消息行连带会话标题，模型引用时
// 需要 conversation_id 与 message_id）。
type HistoryMessageRow struct {
	MessageID      string    `gorm:"column:message_id"`
	ConversationID string    `gorm:"column:conversation_id"`
	Role           string    `gorm:"column:role"`
	Content        string    `gorm:"column:content"`
	Title          string    `gorm:"column:title"`
	CreatedAt      time.Time `gorm:"column:created_at"`
}

// historySearchSQLFmt 是历史消息检索：复用全局搜索正文检索的同一窗口口径
// （该用户最近 searchMessageWindow 条消息内 ILIKE，content 是 TEXT 列无需
// 转换）。只按 user_id 过滤——归档会话也是用户自己的历史，照样能被翻到；
// %s 占位在 ORDER BY 之前，「排除当前会话」的可选条件由 SearchHistoryMessages
// 按需注入（SQL 不能在 LIMIT 之后拼条件）。每个命中一条消息（全局搜索的
// DISTINCT ON 按会话去重在这里不适用：历史问答要的是消息级命中）。
const historySearchSQLFmt = `
	SELECT m.id AS message_id, m.conversation_id, m.role, m.content,
	       m.created_at, c.title
	FROM messages m
	JOIN conversations c ON c.id = m.conversation_id
	WHERE m.id IN (
		SELECT id FROM messages WHERE user_id = ? ORDER BY created_at DESC LIMIT ?
	) AND m.content ILIKE ? ESCAPE '\'
	%s
	ORDER BY m.created_at DESC, m.id DESC
	LIMIT ?`

// SearchHistoryMessages 检索本人的历史消息正文。查询词少于 2 个字时直接
// 返回空（单字命中太泛，与全局搜索的正文口径一致）；excludeConversationID
// 非空时排除当前会话（把正在聊的内容从「以前问过的」里剔掉），为空串表示
// 不排除任何会话。
func (r *Repo) SearchHistoryMessages(ctx context.Context, userID, q string, excludeConversationID string, limit int) ([]HistoryMessageRow, error) {
	if utf8.RuneCountInString(q) < searchMinBodyRunes {
		return []HistoryMessageRow{}, nil
	}
	pat := "%" + escapeLike(q) + "%"
	excludeClause := ""
	args := []any{userID, searchMessageWindow, pat}
	if excludeConversationID != "" {
		excludeClause = "AND m.conversation_id <> ?"
		args = append(args, excludeConversationID)
	}
	args = append(args, limit)
	var out []HistoryMessageRow
	err := r.db.WithContext(ctx).Raw(fmt.Sprintf(historySearchSQLFmt, excludeClause), args...).Scan(&out).Error
	return out, err
}

// ListMessagesAround 取会话内锚点消息前后各 window 条（含锚点，按 id 升序，
// uuid v7 时间有序）。锚点不存在或不属于该会话返回 (nil, nil)。
func (r *Repo) ListMessagesAround(ctx context.Context, conversationID, anchorID string, window int) ([]Message, error) {
	var anchor Message
	err := r.db.WithContext(ctx).
		Where("id = ? AND conversation_id = ?", anchorID, conversationID).
		First(&anchor).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var before, after []Message
	if err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND id < ?", conversationID, anchor.ID).
		Order("id DESC").Limit(window).
		Find(&before).Error; err != nil {
		return nil, err
	}
	if err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND id > ?", conversationID, anchor.ID).
		Order("id ASC").Limit(window).
		Find(&after).Error; err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(before)+len(after)+1)
	for i := len(before) - 1; i >= 0; i-- {
		out = append(out, before[i])
	}
	out = append(out, anchor)
	out = append(out, after...)
	return out, nil
}

// UpdateConversation 按给定字段做部分更新并刷新 updated_at，带归属过滤。
func (r *Repo) UpdateConversation(ctx context.Context, c *Conversation, fields map[string]any) error {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["updated_at"] = time.Now().UTC()
	return r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND user_id = ?", c.ID, c.UserID).
		Updates(fields).Error
}

// DeleteConversation 删除会话，并在同一事务里连带删除全部消息与反馈。
// 返回是否删除了行。附件提取缓存的清理由调用方在删除前用
// AttachmentFileIDsOfConversation 收集输入、删除后尽力执行（见 attachment_repo.go）。
func (r *Repo) DeleteConversation(ctx context.Context, userID, id string) (bool, error) {
	var deleted bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? AND user_id = ?", id, userID).Delete(&Conversation{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			deleted = false
			return nil
		}
		deleted = true
		// 反馈没有会话列，先按本会话的消息集合删，再删消息本身
		if err := tx.Exec(
			`DELETE FROM message_feedback WHERE message_id IN (SELECT id FROM messages WHERE conversation_id = ?)`,
			id,
		).Error; err != nil {
			return err
		}
		return tx.Where("conversation_id = ?", id).Delete(&Message{}).Error
	})
	return deleted, err
}

// TouchConversation 刷新会话的最近消息时间。
func (r *Repo) TouchConversation(ctx context.Context, id string, at time.Time) error {
	return r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ?", id).
		Updates(map[string]any{"last_message_at": at, "updated_at": at}).Error
}

// CountByAgent 统计该用户挂在某智能体下的会话数（删除智能体前的引用检查用）。
// 不分归档与置顶：只要会话存在就算引用。
func (r *Repo) CountByAgent(ctx context.Context, userID, agentID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("user_id = ? AND agent_id = ?", userID, agentID).
		Count(&n).Error
	return n, err
}

// ListIDsByAgent 返回该用户挂在某智能体下的全部会话 ID
// （强制删除智能体时逐个清理用）。
func (r *Repo) ListIDsByAgent(ctx context.Context, userID, agentID string) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("user_id = ? AND agent_id = ?", userID, agentID).
		Pluck("id", &ids).Error
	return ids, err
}

// CASConversationTitle 只在标题仍为 expect 时更新为新标题（自动命名的并发安全保证）。
// 返回是否发生了更新。
func (r *Repo) CASConversationTitle(ctx context.Context, id, expect, title string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND title = ?", id, expect).
		Updates(map[string]any{"title": title, "updated_at": time.Now().UTC()})
	return res.RowsAffected > 0, res.Error
}

// normalizeMessageForInsert 落库前的兜底归一：空状态按「已完成」、空来源按
// 「chat」（origin 检查约束要求非空）、空幂等键按 NULL（空串不能占用部分
// 唯一索引里的键位）。
func normalizeMessageForInsert(m *Message) {
	if m.ID == "" {
		m.ID = idgen.NewID()
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	if m.Status == "" {
		m.Status = StatusCompleted
	}
	if m.Origin == "" {
		m.Origin = OriginChat
	}
	if m.DedupeKey != nil && *m.DedupeKey == "" {
		m.DedupeKey = nil
	}
}

// InsertMessage 插入一条消息（ID 由应用层生成 uuid v7）。
func (r *Repo) InsertMessage(ctx context.Context, m *Message) error {
	normalizeMessageForInsert(m)
	return r.db.WithContext(ctx).Create(m).Error
}

// InsertMessagePair 在一个事务里写入用户消息与助手占位，第二次写入失败时
// 回滚第一次，避免留下没有占位的孤儿用户消息。
func (r *Repo) InsertMessagePair(ctx context.Context, user, asst *Message) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		normalizeMessageForInsert(user)
		normalizeMessageForInsert(asst)
		if err := tx.Create(user).Error; err != nil {
			return err
		}
		return tx.Create(asst).Error
	})
}

// ListMessageLinks 按消息 ID 升序返回会话的消息骨架。
func (r *Repo) ListMessageLinks(ctx context.Context, conversationID string) ([]MessageLink, error) {
	var out []MessageLink
	err := r.db.WithContext(ctx).
		Model(&Message{}).
		Select("id, parent_message_id, is_root").
		Where("conversation_id = ?", conversationID).
		Order("id ASC").
		Find(&out).Error
	return out, err
}

// ListMessagesByIDs 按给定 ID 取整行（保持传入顺序的升序返回）。
func (r *Repo) ListMessagesByIDs(ctx context.Context, ids []string) ([]Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []Message
	err := r.db.WithContext(ctx).
		Where("id IN ?", ids).
		Order("id ASC").
		Find(&out).Error
	return out, err
}

// GetMessage 取当前用户的消息；不存在返回 (nil, nil)。
func (r *Repo) GetMessage(ctx context.Context, userID, id string) (*Message, error) {
	var m Message
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// GetMessageInConversation 取会话内的指定消息（发送消息时校验父消息归属用）。
func (r *Repo) GetMessageInConversation(ctx context.Context, conversationID, id string) (*Message, error) {
	var m Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND id = ?", conversationID, id).
		First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// GetMessageByDedupeKey 按幂等键取会话内的消息（主动消息投递的幂等依据）。
// 同键不存在返回 (nil, nil)。
func (r *Repo) GetMessageByDedupeKey(ctx context.Context, conversationID, dedupeKey string) (*Message, error) {
	var m Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND dedupe_key = ?", conversationID, dedupeKey).
		First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// ListMessagesDesc 游标分页取一页消息：按时间倒序（最新在前），beforeID 为空
// 表示首页。为判断 has_more 多取一条；返回 (页数据, 是否还有更早消息, 错误)。
func (r *Repo) ListMessagesDesc(ctx context.Context, conversationID, beforeID string, limit int) ([]Message, bool, error) {
	q := r.db.WithContext(ctx).
		Where("conversation_id = ?", conversationID)
	if beforeID != "" {
		q = q.Where("id < ?", beforeID)
	}
	var out []Message
	err := q.
		Order("id DESC").
		Limit(limit + 1).
		Find(&out).Error
	if err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// ListMessagesAsc 按时间正序取会话全部消息（分支链回溯的底稿）。
func (r *Repo) ListMessagesAsc(ctx context.Context, conversationID string) ([]Message, error) {
	var out []Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ?", conversationID).
		Order("id ASC").
		Find(&out).Error
	return out, err
}

// FirstMessageByRole 取会话里某角色的第一条消息（标题生成用）。
func (r *Repo) FirstMessageByRole(ctx context.Context, conversationID, role string) (*Message, error) {
	var m Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role = ?", conversationID, role).
		Order("id ASC").
		First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// UpdateMessage 按给定字段更新消息（生成收尾落库用）。
func (r *Repo) UpdateMessage(ctx context.Context, id string, fields map[string]any) error {
	return r.db.WithContext(ctx).Model(&Message{}).
		Where("id = ?", id).
		Updates(fields).Error
}

// UpsertFeedback 写入或更新反馈（message_id 主键冲突时更新 rating 与时间）。
func (r *Repo) UpsertFeedback(ctx context.Context, f *MessageFeedback) error {
	now := time.Now().UTC()
	if f.CreatedAt.IsZero() {
		f.CreatedAt = now
	}
	f.UpdatedAt = now
	return r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "message_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"rating", "updated_at"}),
		}).
		Create(f).Error
}

// DeleteFeedback 删除反馈（rating=none 的撤销语义），返回是否删除了行。
func (r *Repo) DeleteFeedback(ctx context.Context, messageID, userID string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("message_id = ? AND user_id = ?", messageID, userID).
		Delete(&MessageFeedback{})
	return res.RowsAffected > 0, res.Error
}

// FeedbackByIDs 一次批量取当前用户对一组消息的反馈（E6：一页消息查一次，
// 不逐条查）。key 是消息 ID，value 是 like/dislike。
func (r *Repo) FeedbackByIDs(ctx context.Context, userID string, messageIDs []string) (map[string]string, error) {
	if len(messageIDs) == 0 {
		return map[string]string{}, nil
	}
	var rows []MessageFeedback
	if err := r.db.WithContext(ctx).
		Where("user_id = ? AND message_id IN ?", userID, messageIDs).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, f := range rows {
		out[f.MessageID] = f.Rating
	}
	return out, nil
}

// FileAttached 用 jsonb 包含运算判断该用户任一消息的附件里是否出现该文件
// （删除文件前的引用检查用）。条件先按 user_id 收窄再匹配 file_id，
// 不做全表扫描；attachments 是 JSON 数组，包含目标对象即视为命中。
func (r *Repo) FileAttached(ctx context.Context, userID, fileID string) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Raw(
		`SELECT EXISTS (
			SELECT 1 FROM messages
			WHERE user_id = ? AND attachments @> ?::jsonb
			LIMIT 1
		)`,
		userID, fmt.Sprintf(`[{"file_id": %q}]`, fileID),
	).Scan(&exists).Error
	return exists, err
}

// descendantIDsSQL 是「消息及其全部后代」的递归收集：用 UNION（而非
// UNION ALL）去重，即便脏数据成环也能终止递归。删除消息的级联与删除前的
// 附件收集共用同一份。
const descendantIDsSQL = `
	WITH RECURSIVE descendants AS (
		SELECT id FROM messages WHERE id = ? AND user_id = ?
		UNION
		SELECT c.id FROM messages c JOIN descendants d ON c.parent_message_id = d.id
	) SELECT id FROM descendants`

// DeleteMessageCascade 删除消息及其全部后代（沿 parent_message_id 递归收集）
// 与它们的反馈，并在同一事务里刷新会话的最近消息时间（没有消息时置 NULL）。
// 返回是否删除了行与消息所属会话 ID。附件提取缓存的清理由调用方在删除前
// 用 ListDescendantMessageIDs + AttachmentFileIDsOfMessages 收集输入。
func (r *Repo) DeleteMessageCascade(ctx context.Context, userID, messageID string) (bool, string, error) {
	var (
		deleted bool
		convID  string
	)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var m Message
		err := tx.Where("id = ? AND user_id = ?", messageID, userID).First(&m).Error
		if err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil
			}
			return err
		}
		convID = m.ConversationID
		var ids []string
		if err := tx.Raw(descendantIDsSQL, messageID, userID).Scan(&ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		deleted = true
		// 反馈没有会话列，先按消息集合删，再删消息本身
		if err := tx.Where("message_id IN ?", ids).Delete(&MessageFeedback{}).Error; err != nil {
			return err
		}
		if err := tx.Where("id IN ?", ids).Delete(&Message{}).Error; err != nil {
			return err
		}
		// 刷新最近消息时间：剩余消息的最大创建时间，没有消息时为 NULL
		return tx.Exec(
			`UPDATE conversations SET
				last_message_at = (SELECT MAX(created_at) FROM messages WHERE conversation_id = ?),
				updated_at = now()
			WHERE id = ?`,
			convID, convID,
		).Error
	})
	return deleted, convID, err
}

// ListDescendantMessageIDs 收集消息及其全部后代的 ID（删除前的附件收集用，
// 与级联删除同一份递归 SQL）。消息不存在返回空切片。
func (r *Repo) ListDescendantMessageIDs(ctx context.Context, userID, messageID string) ([]string, error) {
	if !validUUID(messageID) {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).Raw(descendantIDsSQL, messageID, userID).Scan(&ids).Error
	return ids, err
}

// ---- 文件夹（E3） ----

// CreateFolder 插入一条文件夹（ID 由应用层生成 uuid v7）。
func (r *Repo) CreateFolder(ctx context.Context, f *Folder) error {
	if f.ID == "" {
		f.ID = idgen.NewID()
	}
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now().UTC()
		f.UpdatedAt = f.CreatedAt
	}
	return r.db.WithContext(ctx).Create(f).Error
}

// GetFolder 取当前用户的文件夹；不存在返回 (nil, nil)。
func (r *Repo) GetFolder(ctx context.Context, userID, id string) (*Folder, error) {
	var f Folder
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&f).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &f, nil
}

// ListFolders 返回当前用户的全部文件夹（不分页），按创建时间正序。
func (r *Repo) ListFolders(ctx context.Context, userID string) ([]Folder, error) {
	var out []Folder
	err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at ASC, id ASC").
		Find(&out).Error
	return out, err
}

// RenameFolder 改文件夹名并刷新 updated_at，带归属过滤。
func (r *Repo) RenameFolder(ctx context.Context, userID, id, name string) error {
	return r.db.WithContext(ctx).Model(&Folder{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]any{"name": name, "updated_at": time.Now().UTC()}).Error
}

// DeleteFolder 删除文件夹并在同一事务里把其中会话的 folder_id 置空（不删会话）。
// 返回是否删除了文件夹与被移出的会话 ID 列表（广播 conversation.updated 用）。
func (r *Repo) DeleteFolder(ctx context.Context, userID, id string) (bool, []string, error) {
	var (
		deleted bool
		moved   []string
	)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? AND user_id = ?", id, userID).Delete(&Folder{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		deleted = true
		if err := tx.Model(&Conversation{}).
			Where("user_id = ? AND folder_id = ?", userID, id).
			Pluck("id", &moved).Error; err != nil {
			return err
		}
		if len(moved) == 0 {
			return nil
		}
		return tx.Model(&Conversation{}).
			Where("user_id = ? AND folder_id = ?", userID, id).
			Updates(map[string]any{"folder_id": nil, "updated_at": time.Now().UTC()}).Error
	})
	return deleted, moved, err
}

// CountFolders 统计当前用户的文件夹数量（100 个上限的校验用）。
func (r *Repo) CountFolders(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Folder{}).
		Where("user_id = ?", userID).
		Count(&n).Error
	return n, err
}

// FolderNameExists 判断当前用户是否已有同名文件夹；excludeID 非空时排除它
// （改名场景允许保留自己的原名）。
func (r *Repo) FolderNameExists(ctx context.Context, userID, name, excludeID string) (bool, error) {
	var n int64
	q := r.db.WithContext(ctx).Model(&Folder{}).
		Where("user_id = ? AND name = ?", userID, name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.Count(&n).Error
	return n > 0, err
}

// CountConversationsByFolder 统计当前用户每个文件夹里未归档的会话数
// （契约 Folder.conversation_count）。一次分组查询取全部文件夹的计数。
func (r *Repo) CountConversationsByFolder(ctx context.Context, userID string) (map[string]int64, error) {
	type row struct {
		FolderID string `gorm:"column:folder_id"`
		N        int64  `gorm:"column:n"`
	}
	var rows []row
	err := r.db.WithContext(ctx).Model(&Conversation{}).
		Select("folder_id, COUNT(*) AS n").
		Where("user_id = ? AND archived = ? AND folder_id IS NOT NULL", userID, false).
		Group("folder_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.FolderID] = r.N
	}
	return out, nil
}

// ensure Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)

// ClaimMemoryCandidates 找出满足领取条件的会话（只读，不改状态）。
// 条件：开启记忆、无在途任务、已到下次尝试时间、最近一条消息早于 idleBefore
// （last_message_at 为空时用 created_at）、水位之后还有消息、且最新一条助手
// 消息已结束（没有助手消息视为可抽取）。excludeAgentIDs 非空时排除这些
// 智能体（关闭了记忆的）的会话——在 SQL 里排除而不是领取后释放，避免它们
// 每轮都被空领一次。
func (r *Repo) ClaimMemoryCandidates(ctx context.Context, idleBefore time.Time, limit int, excludeAgentIDs []string) ([]MemoryClaimRow, error) {
	if limit <= 0 {
		return nil, nil
	}
	// 排除集经 pq.Array 绑成单个 uuid[] 参数（<> ALL）：GORM 会把裸切片
	// 展开成逐个绑定的 IN 列表，参数超过 65535 个（驱动上限）时领取 SQL
	// 直接报错、全体抽取停摆；单参数数组没有这个上限。排除集为空时不加
	// 条件（ALL 对空数组恒真，语义相同，少传一个参数）。
	excludeSQL := ""
	args := []any{idleBefore}
	if len(excludeAgentIDs) > 0 {
		excludeSQL = " AND c.agent_id <> ALL(?::uuid[])"
		args = append(args, pq.Array(excludeAgentIDs))
	}
	args = append(args, limit)
	var out []MemoryClaimRow
	err := r.db.WithContext(ctx).Raw(`
		SELECT c.id, c.user_id,
		       (SELECT m.id FROM messages m WHERE m.conversation_id = c.id ORDER BY m.id DESC LIMIT 1) AS latest_id
		FROM conversations c
		WHERE c.memory_enabled = TRUE
		  AND c.memory_extract_scheduled_until IS NULL
		  AND (c.memory_extract_next_attempt_at IS NULL OR c.memory_extract_next_attempt_at <= now())
		  AND COALESCE(c.last_message_at, c.created_at) < ?
		  AND COALESCE((SELECT m2.id FROM messages m2 WHERE m2.conversation_id = c.id ORDER BY m2.id DESC LIMIT 1),
		               '00000000-0000-0000-0000-000000000000'::uuid)
		      > COALESCE(c.memory_extracted_until, '00000000-0000-0000-0000-000000000000'::uuid)
		  AND COALESCE((
		        SELECT m3.status FROM messages m3
		        WHERE m3.conversation_id = c.id AND m3.role = 'assistant'
		        ORDER BY m3.id DESC LIMIT 1), 'completed') IN ('completed', 'stopped', 'failed')`+
		excludeSQL+`
		ORDER BY COALESCE(c.last_message_at, c.created_at) ASC
		LIMIT ?`, args...).Scan(&out).Error
	return out, err
}

// ClaimMemoryMark 原子领取：带「仍无在途任务」条件的更新，看影响行数。
// 多实例同时领取同一会话时只有一个更新生效。领取时间一并写入：卡住判定
// 看的是它而不是消息年龄（P2-1），否则排队久了的任务会被误判卡住。
func (r *Repo) ClaimMemoryMark(ctx context.Context, conversationID, latestMessageID string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND memory_extract_scheduled_until IS NULL", conversationID).
		Updates(map[string]any{
			"memory_extract_scheduled_until": latestMessageID,
			"memory_extract_next_attempt_at": nil,
			"memory_extract_claimed_at":      now,
		})
	return res.RowsAffected > 0, res.Error
}

// FinishMemoryExtraction 结束一次抽取。ok=true 的生效条件放宽（P2-1 附带
// 第二点）：在途标记仍等于 until，或标记已被清理器释放/退避清空而**重投
// 的任务又成功了**——此时也把水位推到 until，否则首次失败后重投成功的
// 批次永远推进不了水位，会被重复抽取、提到次数重复累加。倒退不允许：
// 标记为空时还要求 until 大于当前水位（更新的批次已在途时不动水位）。
func (r *Repo) FinishMemoryExtraction(ctx context.Context, conversationID, until string, ok bool, now time.Time) (bool, error) {
	zero := "00000000-0000-0000-0000-000000000000"
	updates := map[string]any{}
	if ok {
		res := r.db.WithContext(ctx).Model(&Conversation{}).
			Where(`id = ? AND (
				memory_extract_scheduled_until = ?
				OR (memory_extract_scheduled_until IS NULL
					AND COALESCE(memory_extracted_until, ?::uuid) < ?::uuid))`,
				conversationID, until, zero, until).
			Updates(map[string]any{
				"memory_extracted_until":         until,
				"memory_extract_failures":        0,
				"memory_extract_scheduled_until": nil,
				"memory_extract_next_attempt_at": nil,
				"memory_extract_claimed_at":      nil,
			})
		return res.RowsAffected > 0, res.Error
	}
	// 失败次数加一：失败次数达到上限就放弃这一批（推进水位、清零、清在途），
	// 否则清在途并按 2 的失败次数方分钟退避
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND memory_extract_scheduled_until = ?", conversationID, until).
		UpdateColumn("memory_extract_failures", gorm.Expr("memory_extract_failures + 1"))
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	var failures int64
	if err := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ?", conversationID).
		Select("memory_extract_failures").Scan(&failures).Error; err != nil {
		return false, err
	}
	updates["memory_extract_claimed_at"] = nil
	if failures >= maxExtractFailures {
		updates["memory_extracted_until"] = until
		updates["memory_extract_failures"] = 0
		updates["memory_extract_scheduled_until"] = nil
		updates["memory_extract_next_attempt_at"] = nil
	} else {
		updates["memory_extract_scheduled_until"] = nil
		updates["memory_extract_next_attempt_at"] = now.Add(time.Duration(1<<uint(failures)) * time.Minute)
	}
	res = r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND memory_extract_scheduled_until = ?", conversationID, until).
		Updates(updates)
	return res.RowsAffected > 0, res.Error
}

// ReleaseMemoryExtraction 清掉在途标记与领取时间，不计失败、不推进水位。
// 条件是在途标记仍等于 until（已被别的批次接手时不动）。
func (r *Repo) ReleaseMemoryExtraction(ctx context.Context, conversationID, until string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND memory_extract_scheduled_until = ?", conversationID, until).
		Updates(map[string]any{
			"memory_extract_scheduled_until": nil,
			"memory_extract_claimed_at":      nil,
		})
	return res.RowsAffected > 0, res.Error
}

// PushMemoryWatermarksByAgent 把该智能体全部会话的抽取水位推到各自当时
// 最新的一条消息，并清掉在途标记与领取时间（一条 SQL 完成，语义与会话级
// 重开一致）。没有消息的会话水位保持原值（COALESCE 兜底），返回受影响的
// 会话数。智能体记忆开关切换时由智能体模块经窄接口触发。
func (r *Repo) PushMemoryWatermarksByAgent(ctx context.Context, agentID string) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE conversations c
		SET memory_extracted_until = COALESCE(
				(SELECT m.id FROM messages m WHERE m.conversation_id = c.id ORDER BY m.id DESC LIMIT 1),
				COALESCE(c.memory_extracted_until, '00000000-0000-0000-0000-000000000000'::uuid)),
			memory_extract_scheduled_until = NULL,
			memory_extract_claimed_at = NULL,
			updated_at = now()
		WHERE c.agent_id = ?`, agentID)
	return res.RowsAffected, res.Error
}

// ListMemoryStuck 找出在途任务存在、但领取时间早于 stuckBefore 的会话 ID
// （P2-1：按领取时间判断，刚领取的任务不会因为消息已经空闲很久而被误判；
// 领取时间不明的迁移前旧数据按早已卡住处理）。
func (r *Repo) ListMemoryStuck(ctx context.Context, stuckBefore time.Time, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []string
	err := r.db.WithContext(ctx).Model(&Conversation{}).
		Where(`memory_extract_scheduled_until IS NOT NULL
			AND COALESCE(memory_extract_claimed_at, '1970-01-01'::timestamptz) < ?`, stuckBefore).
		Order("id ASC").Limit(limit).Pluck("id", &out).Error
	return out, err
}

// MessagesBetween 取两个消息 ID 之间的消息（ID 升序；不含 after、含 until；
// after 为空表示从头开始）。
func (r *Repo) MessagesBetween(ctx context.Context, conversationID, after, until string, limit int) ([]Message, error) {
	q := r.db.WithContext(ctx).Where("conversation_id = ?", conversationID)
	if after != "" {
		q = q.Where("id > ?", after)
	}
	if until != "" {
		q = q.Where("id <= ?", until)
	}
	var out []Message
	err := q.Order("id ASC").Limit(limit).Find(&out).Error
	return out, err
}

// ---- 滚动摘要（迁移 000018） ----

// ClaimSummaryMark 原子领取摘要任务：带「仍无在途任务」条件的更新看影响行数，
// 多实例同时领取同一会话时只有一个生效。领取时间写入后卡住判定看它。
func (r *Repo) ClaimSummaryMark(ctx context.Context, conversationID string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND summary_claimed_at IS NULL", conversationID).
		Updates(map[string]any{"summary_claimed_at": now})
	return res.RowsAffected > 0, res.Error
}

// FinishSummary 落库摘要并清掉领取时间。条件是领取时间仍等于自己的——
// 任务被卡住清理释放或被别的实例接手时本结果作废，返回 0 行。coveredCount
// 是被摘要覆盖的消息条数（覆盖点在链上的序号），冗余进会话行供状态展示
// 直接读取，会话列表不必为每个会话回溯消息骨架。
func (r *Repo) FinishSummary(ctx context.Context, conversationID string, claimedAt time.Time, summaryText, uptoMessageID string, coveredCount int) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND summary_claimed_at = ?", conversationID, claimedAt).
		Updates(map[string]any{
			"summary_text":            summaryText,
			"summary_upto_message_id": uptoMessageID,
			"summary_msg_count":       coveredCount,
			"summary_claimed_at":      nil,
		})
	return res.RowsAffected > 0, res.Error
}

// ReleaseSummaryClaim 清掉领取时间（必须仍是自己的）：正在生成时让路、
// 处理失败交还重试都用它，不产生其他副作用。
func (r *Repo) ReleaseSummaryClaim(ctx context.Context, conversationID string, claimedAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("id = ? AND summary_claimed_at = ?", conversationID, claimedAt).
		Updates(map[string]any{"summary_claimed_at": nil})
	return res.RowsAffected > 0, res.Error
}

// ReleaseStuckSummaryClaims 清掉所有领取时间早于 stuckBefore 的在途摘要任务。
// 领取时间本身就是在途标记，为空即无在途任务，不存在「标记在途但领取时间
// 不明」的状态。
func (r *Repo) ReleaseStuckSummaryClaims(ctx context.Context, stuckBefore time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("summary_claimed_at IS NOT NULL AND summary_claimed_at < ?", stuckBefore).
		Updates(map[string]any{"summary_claimed_at": nil})
	return res.RowsAffected, res.Error
}

// RecentFailureRows 跨全部用户取 since 之后失败的对话生成消息行（手写 SQL，
// 仅供本模块的 opsmonStore 使用）。判定口径：role = assistant 且 origin = chat
// 且 status = failed——只有普通对话里真正失败的助手消息才算（origin 的其余
// 取值是提醒、自动化结果、子 agent 汇报等系统插入的消息，不是对话生成；
// stopped 是用户主动停止，也不进运行监控）。failed_at 取 created_at：
// messages 表没有 updated_at 之类的完成时间列（迁移 000007，收尾更新只写
// 业务字段），助手占位行在生成开始时落库、失败紧随其后发生，created_at 是
// 最接近「失败发生」的既有时间列。排序以 id 作决胜列：同刻多行不带决胜列
// 时，LIMIT 截断处选哪一行是不确定的，管理员每 10 秒轮询一次会把列表看抖。
// 本次约定不建 (status, created_at) 复合索引：这是仅管理员可达的管理端
// 查询，现阶段数据量下全表过滤的代价可接受，数据量大了再补索引。
func (r *Repo) RecentFailureRows(ctx context.Context, since time.Time, limit int) ([]opsmonFailureRow, error) {
	var rows []opsmonFailureRow
	err := r.db.WithContext(ctx).Raw(`
		SELECT id, user_id,
		       COALESCE(error_message, '') AS error_message,
		       created_at AS failed_at
		FROM messages
		WHERE role = 'assistant' AND origin = 'chat' AND status = 'failed'
		  AND created_at >= ?
		ORDER BY created_at DESC, id DESC
		LIMIT ?`, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}
