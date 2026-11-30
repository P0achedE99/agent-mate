package share

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 业务码 143xx 号段（简报指定）：14301 参数/校验失败（422）；
// 14302 分享已过期、已撤销或会话已删除（410）；14303 当前分支仍有生成中的
// 消息，创建被拒（422）。资源不存在一律沿用通用 NotFound，
// 不区分「会话不存在」与「分享不存在」，避免泄露存在性。
var (
	errInvalidExpiry = errs.New(14301, http.StatusUnprocessableEntity, "有效期参数不合法：只能传 0、1、7 或 30（天），0 表示永久")
	errShareGone     = errs.New(14302, http.StatusGone, "分享链接已失效")
	errGenerating    = errs.New(14303, http.StatusUnprocessableEntity, "智能体正在回复，请等回复完成后再分享")
)

// errNotFoundShare 是分享类资源缺失的 404：沿用通用 NotFound 的业务码，
// 对外说明指明对象（契约示例口径）。
var errNotFoundShare = errs.ErrNotFound.WithUserMsg("分享链接不存在")

// repo 是数据访问的抽象：*Repo 是生产实现，单测用假实现替换，不连数据库。
type repo interface {
	CreateWithRevoke(ctx context.Context, share *Share) error
	ActiveByConversation(ctx context.Context, conversationID string) (*Share, error)
	RevokeByConversation(ctx context.Context, conversationID string) (bool, error)
	ByTokenHash(ctx context.Context, tokenHash string) (*Share, error)
	// FillSnapshot 给还没有快照的有效行补写内容快照（旧分享首次公开读取时）。
	// 返回影响行数：0 行说明行已失效（撤销/过期）或被并发首读抢先补写。
	FillSnapshot(ctx context.Context, id string, content *SnapshotContent, at time.Time) (int64, error)
	CleanupOldCandidates(ctx context.Context, revokedBefore, expiredBefore time.Time, limit int) ([]CleanupCandidate, error)
	CleanupPendingCheck(ctx context.Context, cutoff time.Time, limit int) ([]CleanupCandidate, error)
	DeleteByIDs(ctx context.Context, ids []string) error
	// ClearExpiredSnapshots 把已到期行的快照清空（清理任务第一步，删行之前）。
	ClearExpiredSnapshots(ctx context.Context, now time.Time, limit int) (int64, error)
}

// Service 是分享的业务逻辑。
type Service struct {
	repo    repo
	chats   ConversationGateway
	agents  AgentNamer
	limiter IPLimiter // 可为 nil：不限流（仅测试）
	log     zerolog.Logger
	// now 可替换：单测固定时间验证有效期换算，不睡眠等待。
	now func() time.Time
}

// NewService 构造业务层。limiter 传 nil 表示不限流（仅测试）。
func NewService(r repo, chats ConversationGateway, agents AgentNamer, limiter IPLimiter, logger zerolog.Logger) *Service {
	return &Service{
		repo:    r,
		chats:   chats,
		agents:  agents,
		limiter: limiter,
		log:     logger.With().Str("module", "share").Logger(),
		now:     func() time.Time { return time.Now().UTC() },
	}
}

// ---- 跨模块窄接口（适配器在 registry/share.go，本包不导入对话/智能体包）----

// ConversationRef 是本模块视角的会话最小字段集。
type ConversationRef struct {
	ID        string
	UserID    string
	AgentID   string
	Title     string
	CreatedAt time.Time
}

// MessageAttachment 是消息附件里分享需要的字段：文件名与 MIME 类型。
// 刻意不带 file_id 等存储信息，杜绝地址被拼进公开响应。
type MessageAttachment struct {
	FileName string
	MimeType *string
}

// ChatMessage 是本模块视角的消息最小字段集（字段含义与对话模块一致）。
// 刻意不带思考过程与工具调用记录：私有数据根本不进分享模块，快照列与
// 公开响应都无从泄露。
type ChatMessage struct {
	ID              string
	ParentMessageID *string
	Role            string
	Content         string
	Citations       []Citation
	Attachments     []MessageAttachment
	Status          string
	CreatedAt       time.Time
}

// ConversationGateway 是会话只读窄接口：两个方法都带归属校验，
// 会话不存在或不属于该用户返回 404 业务错误。
type ConversationGateway interface {
	// GetConversation 取会话。
	GetConversation(ctx context.Context, userID, conversationID string) (ConversationRef, error)
	// ListMessagesAsc 按时间正序取会话全部消息（含全部分支）。
	ListMessagesAsc(ctx context.Context, userID, conversationID string) ([]ChatMessage, error)
}

// AgentNamer 取智能体名称（内置智能体也能取到）。
type AgentNamer interface {
	Name(ctx context.Context, userID, agentID string) (string, error)
}

// ---- 创建 ----

// 有效天数取值：1、7、30；0 表示永久（契约 ShareCreateRequest）。
const defaultExpiryDays = 7

// Create 为会话创建分享：一个会话同一时刻最多一个有效分享，再次创建在
// 事务里先撤销旧的（见 Repo.CreateWithRevoke），旧链接立即 410。内容在
// 创建那一刻固化进快照：之后会话里的新消息对链接访客不可见，标题与
// 智能体名也以创建时为准。
//
// 当前分支有生成中的消息时拒绝（422/14303）：固化规则会跳过生成中的消息，
// 静默创建会把分享做成永久缺最后一条回答的链接。网页侧对当前视图的生成中
// 会话已禁用入口，这里兜住跨标签页、其它设备与直接调接口的情况。
func (s *Service) Create(ctx context.Context, userID, conversationID string, expiresInDays int) (ConversationShareDTO, error) {
	if !validExpiryDays(expiresInDays) {
		return ConversationShareDTO{}, errInvalidExpiry
	}
	conv, err := s.chats.GetConversation(ctx, userID, conversationID)
	if err != nil {
		return ConversationShareDTO{}, err
	}
	msgs, err := s.chats.ListMessagesAsc(ctx, userID, conversationID)
	if err != nil {
		return ConversationShareDTO{}, err
	}
	if hasGenerating(currentBranch(msgs)) {
		return ConversationShareDTO{}, errGenerating
	}
	content := s.snapshotFrom(ctx, userID, conv, msgs)
	token, err := newToken()
	if err != nil {
		return ConversationShareDTO{}, errs.ErrInternal.WithDetail("生成分享令牌失败: " + err.Error())
	}
	now := s.now()
	row := Share{
		ID:             idgen.NewID(),
		ConversationID: conversationID,
		UserID:         userID,
		TokenHash:      tokenHash(token),
		CreatedAt:      now,
		ExpiresAt:      expiresAtOf(now, expiresInDays),
		Snapshot:       content,
		SnapshotAt:     &now,
	}
	if err := s.repo.CreateWithRevoke(ctx, &row); err != nil {
		return ConversationShareDTO{}, errs.ErrInternal.WithDetail("写入分享失败: " + err.Error())
	}
	s.log.Info().Str("share_id", row.ID).Int("messages", len(content.Messages)).Msg("创建会话分享")
	return ConversationShareDTO{
		ShareInfoDTO: shareInfoOf(row, true),
		Token:        token,
	}, nil
}

// validExpiryDays 校验有效天数取值。
func validExpiryDays(days int) bool {
	switch days {
	case 0, 1, 7, 30:
		return true
	}
	return false
}

// expiresAtOf 由创建时间与有效天数换算过期时间；0 天表示永久，返回 nil。
func expiresAtOf(now time.Time, days int) *time.Time {
	if days == 0 {
		return nil
	}
	t := now.AddDate(0, 0, days)
	return &t
}

// ---- 状态与撤销 ----

// Status 查会话当前的分享状态（不含 token）。只看有效的那条：从未创建过、
// 已撤销或已过期都算「没有」（404，不泄露历史链接的存在性）。
func (s *Service) Status(ctx context.Context, userID, conversationID string) (ShareInfoDTO, error) {
	if _, err := s.chats.GetConversation(ctx, userID, conversationID); err != nil {
		return ShareInfoDTO{}, err
	}
	row, err := s.repo.ActiveByConversation(ctx, conversationID)
	if err != nil {
		if isMissing(err) {
			return ShareInfoDTO{}, errNotFoundShare
		}
		return ShareInfoDTO{}, errs.ErrInternal.WithDetail("查询分享失败: " + err.Error())
	}
	return shareInfoOf(*row, true), nil
}

// Revoke 撤销会话的分享。幂等：没有有效分享时同样返回成功（204）。
// 撤销时顺带清空快照内容：链接已失效，私有消息不必在库里多留到清理期。
func (s *Service) Revoke(ctx context.Context, userID, conversationID string) error {
	if _, err := s.chats.GetConversation(ctx, userID, conversationID); err != nil {
		return err
	}
	revoked, err := s.repo.RevokeByConversation(ctx, conversationID)
	if err != nil {
		return errs.ErrInternal.WithDetail("撤销分享失败: " + err.Error())
	}
	if revoked {
		s.log.Info().Str("conversation_id", conversationID).Msg("撤销会话分享")
	}
	return nil
}

// ---- 公开读取 ----

// PublicRead 凭 token 读取分享创建时固化的只读快照。不做任何用户身份校验：
// token 本身就是凭证。防护：按 IP 限流、token 形状不对不查库、
// 响应头 no-store（handler 设置）、日志只记分享 ID 不记 token。
// 会话存在性仍按创建者身份核对（会话被删按失效处理 410），内容本身读快照，
// 不再经网关取消息；存量行（无快照）在首次读取时按当时内容补快照。
func (s *Service) PublicRead(ctx context.Context, ip, token string) (SharedConversation, error) {
	if s.limiter != nil {
		if err := s.limiter.Allow(ctx, ip); err != nil {
			return SharedConversation{}, err
		}
	}
	// 形状明显不对的 token 直接按不存在处理，不把垃圾请求打到数据库
	if !tokenShapeOK(token) {
		return SharedConversation{}, errNotFoundShare.WithDetail("token 形状不合法，未查询数据库")
	}
	row, err := s.repo.ByTokenHash(ctx, tokenHash(token))
	if err != nil {
		if isMissing(err) {
			return SharedConversation{}, errNotFoundShare
		}
		return SharedConversation{}, errs.ErrInternal.WithDetail("查询分享失败: " + err.Error())
	}
	switch {
	case row.RevokedAt != nil:
		return SharedConversation{}, errShareGone.WithDetail("分享已撤销")
	case s.expired(row):
		return SharedConversation{}, errShareGone.WithDetail("分享已过期")
	}
	// 会话存在性以创建者身份查（窄接口带归属校验）：会话已被删除时按失效
	// 处理（410），不把「会话不存在」泄露给访客
	conv, err := s.chats.GetConversation(ctx, row.UserID, row.ConversationID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return SharedConversation{}, errShareGone.WithDetail("分享的会话已删除")
		}
		return SharedConversation{}, err
	}
	// 迁移前的存量行没有快照：首次读取按当下会话与消息现读一次（脱敏后
	// 补写快照），固化时刻即首次访问时刻；此后该分享与 Live 内容再无关系。
	// 条件更新（含 revoked_at IS NULL 与未过期守卫）保证并发首读只有一行
	// 写成功，且不会把快照写进首读与撤销并发之间的已撤销行。
	// 补写判据只看 Snapshot：repo 的补写条件也是 snapshot IS NULL，两边必须
	// 对齐，否则「有快照、无固化时刻」的行会被重复现读并覆盖。
	if row.Snapshot == nil {
		content, err := s.snapshotOf(ctx, row.UserID, conv)
		if err != nil {
			return SharedConversation{}, err
		}
		at := s.now()
		affected, err := s.repo.FillSnapshot(ctx, row.ID, content, at)
		if err != nil {
			// 快照写失败不影响本次读取：响应已按现场读到的内容组装
			//（口径见 Repo.FillSnapshot 注释），只记一条无敏感信息的日志。
			// 客户端断开导致的 context.Canceled 不是故障，降为 Debug 不刷 Warn
			evt := s.log.Warn()
			if errors.Is(err, context.Canceled) {
				evt = s.log.Debug()
			}
			evt.Err(err).Str("share_id", row.ID).Msg("补写分享快照失败，本次按现读内容返回")
			return sharedConversationOf(content, row.ExpiresAt, &at), nil
		}
		if affected == 0 {
			// 条件未命中：要么行已失效（撤销恰把 snapshot 置回 NULL），要么
			// 被并发首读抢先补写。按 token 重读复核：已撤销/已过期返回 410
			//（与上面的失效文案一致）
			recheck, err := s.repo.ByTokenHash(ctx, tokenHash(token))
			if err != nil {
				if isMissing(err) {
					return SharedConversation{}, errNotFoundShare
				}
				return SharedConversation{}, errs.ErrInternal.WithDetail("查询分享失败: " + err.Error())
			}
			switch {
			case recheck.RevokedAt != nil:
				return SharedConversation{}, errShareGone.WithDetail("分享已撤销")
			case s.expired(recheck):
				return SharedConversation{}, errShareGone.WithDetail("分享已过期")
			}
			if recheck.Snapshot != nil {
				// 落败方返回已落库的那份快照：与先到者看到同一内容、同一固化
				// 时刻，访客刷新不会出现两份不同的内容
				return sharedConversationOf(recheck.Snapshot, recheck.ExpiresAt, snapshotAtOf(recheck)), nil
			}
			// 复核有效但库里仍无快照（到期边界等罕见形状）：按本次现读内容返回
			return sharedConversationOf(content, row.ExpiresAt, &at), nil
		}
		s.log.Info().Str("share_id", row.ID).Int("messages", len(content.Messages)).Msg("存量分享首次读取时补写快照")
		return sharedConversationOf(content, row.ExpiresAt, &at), nil
	}
	return sharedConversationOf(row.Snapshot, row.ExpiresAt, snapshotAtOf(row)), nil
}

// snapshotAtOf 取行的固化时刻。补写与创建总是同时写 snapshot 与 snapshot_at，
// 「有快照、无固化时刻」只在手工改库时出现：为不让访客看到 null，用行的
// created_at 兜底（快照内容即创建前后不久的固化，误差可接受）。
func snapshotAtOf(row *Share) *time.Time {
	if row.SnapshotAt != nil {
		return row.SnapshotAt
	}
	if row.Snapshot != nil {
		at := row.CreatedAt
		return &at
	}
	return nil
}

// snapshotOf 在当前时刻固化会话内容：标题与智能体名以当下为准，消息取当前
// 分支并脱敏。读消息与写分享行不共用事务：固化瞬间正在生成的消息按现有
// 规则（生成中或无正文）跳过，不进快照。
func (s *Service) snapshotOf(ctx context.Context, userID string, conv ConversationRef) (*SnapshotContent, error) {
	msgs, err := s.chats.ListMessagesAsc(ctx, userID, conv.ID)
	if err != nil {
		return nil, err
	}
	return s.snapshotFrom(ctx, userID, conv, msgs), nil
}

// snapshotFrom 由已取到的消息组装快照（Create 与存量补写共用，消息只取一次）。
func (s *Service) snapshotFrom(ctx context.Context, userID string, conv ConversationRef, msgs []ChatMessage) *SnapshotContent {
	// 智能体名称尽力而为：取不到（如智能体被删）时输出空串，分享不因此失败
	agentName, err := s.agents.Name(ctx, userID, conv.AgentID)
	if err != nil {
		s.log.Warn().Err(err).Str("conversation_id", conv.ID).Msg("取分享会话的智能体名称失败，按空串固化")
		agentName = ""
	}
	return &SnapshotContent{
		Title:     conv.Title,
		AgentName: agentName,
		CreatedAt: conv.CreatedAt,
		Messages:  toSharedMessages(currentBranch(msgs)),
	}
}

// hasGenerating 判断当前分支是否还有生成中的消息：Create 以此在固化前拒绝，
// 而不是固化后静默丢掉这条回答。只看当前分支：其它分支的消息不进快照，
// 生成中也不影响分享。
func hasGenerating(branch []ChatMessage) bool {
	for _, m := range branch {
		if m.Status == "generating" {
			return true
		}
	}
	return false
}

// sharedConversationOf 由内容快照与分享行元数据组装公开响应。
func sharedConversationOf(content *SnapshotContent, expiresAt, snapshotAt *time.Time) SharedConversation {
	return SharedConversation{
		Title:      content.Title,
		AgentName:  content.AgentName,
		CreatedAt:  content.CreatedAt,
		ExpiresAt:  expiresAt,
		SnapshotAt: snapshotAt,
		Messages:   content.Messages,
	}
}

// expired 判断分享是否已过期（过期了的也算「没有」，口径与 Status 一致）。
func (s *Service) expired(row *Share) bool {
	return row.ExpiresAt != nil && !s.now().Before(*row.ExpiresAt)
}

// isMissing 判断 repo 错误是否为「不存在」。
func isMissing(err error) bool { return err == ErrShareMissing }

// ---- 清理任务 ----

// cleanupLimit 是清理任务单轮各类候选的上限：任务 10 分钟一轮，
// 小步多轮比一次扫全表稳（会话存在性检查要逐行走窄接口）。
const cleanupLimit = 500

// RunCleanup 是每 10 分钟一次的清理任务：先把到期未删行的快照清空（过期后
// 访客已 410，固化内容不陪行留满 30 天），再删掉「已撤销超过 30 天」「已过期
// 超过 30 天」「会话已不存在」的分享行。幂等：清已清、删已删都是空操作；
// 多实例互斥由 app.Job 的 Redis 锁保证。
func (s *Service) RunCleanup(ctx context.Context) error {
	// 第一步：清空到期行的快照。分批循环到清完（任务 10 分钟一轮，
	// 一轮内清多少都行，但单条 UPDATE 别一次扫太多行）。
	var cleared int64
	for {
		n, err := s.repo.ClearExpiredSnapshots(ctx, s.now(), cleanupLimit)
		if err != nil {
			return errs.ErrInternal.WithDetail("清空到期分享的快照失败: " + err.Error())
		}
		cleared += n
		if n < int64(cleanupLimit) {
			break
		}
	}
	if cleared > 0 {
		s.log.Info().Int64("count", cleared).Msg("清空到期分享的快照")
	}
	cutoff := s.now().Add(-30 * 24 * time.Hour)
	// 第一类：确定要删的（撤销/过期超过 30 天）
	old, err := s.repo.CleanupOldCandidates(ctx, cutoff, cutoff, cleanupLimit)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询清理候选失败: " + err.Error())
	}
	ids := make([]string, 0, len(old))
	for _, c := range old {
		ids = append(ids, c.ID)
	}
	// 第二类：还不满足时间条件的，看会话是否已删除（以创建者身份查，
	// 404 即算不存在）
	pending, err := s.repo.CleanupPendingCheck(ctx, cutoff, cleanupLimit)
	if err != nil {
		return errs.ErrInternal.WithDetail("查询待核对分享失败: " + err.Error())
	}
	for _, c := range pending {
		_, err := s.chats.GetConversation(ctx, c.UserID, c.ConversationID)
		if err == nil {
			continue
		}
		if errs.From(err).HTTP != http.StatusNotFound {
			// 数据库故障等不该误删分享，记日志下轮重试
			s.log.Warn().Err(err).Str("share_id", c.ID).Msg("核对分享的会话存在性失败，本轮跳过")
			continue
		}
		ids = append(ids, c.ID)
	}
	if err := s.repo.DeleteByIDs(ctx, ids); err != nil {
		return errs.ErrInternal.WithDetail("删除失效分享失败: " + err.Error())
	}
	if len(ids) > 0 {
		s.log.Info().Int("count", len(ids)).Strs("share_ids", ids).Msg("清理失效的会话分享")
	}
	return nil
}

// ---- 令牌 ----

// newToken 生成分享令牌：32 字节密码学随机数，base64url 无填充编码
// （43 个字符）。明文只在创建响应里出现一次，库里只存摘要。
func newToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// tokenHash 计算令牌的 SHA-256 十六进制摘要（64 个字符，入库值）。
// 比较时对传入 token 做同样摘要后按摘要查，明文不落库也不进日志。
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// tokenShapeOK 判断传入 token 的形状：长度 16–64、只含 base64url 字符
// （与契约 ShareToken 的长度约束一致）。形状明显不对的直接 404，不查库。
func tokenShapeOK(token string) bool {
	if len(token) < 16 || len(token) > 64 {
		return false
	}
	for _, ch := range token {
		switch {
		case ch >= 'A' && ch <= 'Z', ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', ch == '-', ch == '_':
		default:
			return false
		}
	}
	return true
}

// ---- DTO 换算 ----

// shareInfoOf 由表行换算分享状态 DTO。active 恒为 true：状态接口只返回
// 有效分享，创建响应的新分享天然有效。快照计数优先用 SQL 直读的条数
// （DB 行，见 Repo.ActiveByConversation）；内存里刚构造的行（创建响应）
// 没有这个值，回退到数快照内容。两条路径对「尚无快照」都得到 0（契约口径）。
func shareInfoOf(row Share, active bool) ShareInfoDTO {
	info := ShareInfoDTO{
		ID:           row.ID,
		Path:         SharePathTemplate,
		CreatedAt:    row.CreatedAt,
		ExpiresAt:    row.ExpiresAt,
		RevokedAt:    row.RevokedAt,
		IsActive:     active,
		SnapshotAt:   row.SnapshotAt,
		MessageCount: row.MessageCount,
	}
	if row.Snapshot != nil && info.MessageCount == 0 {
		info.MessageCount = len(row.Snapshot.Messages)
	}
	return info
}

// toSharedMessages 把当前分支换算成访客视角的消息列表：
// 只输出 user 与 assistant 两种角色；生成中的占位消息与没有正文的消息
// （失败的助手消息）跳过；附件只留类型与文件名，绝不下发文件地址；
// 思考过程与工具调用记录在窄接口处就不存在，这里无从泄露。
func toSharedMessages(branch []ChatMessage) []SharedMessage {
	out := make([]SharedMessage, 0, len(branch))
	for _, m := range branch {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if m.Status == "generating" || m.Content == "" {
			continue
		}
		out = append(out, SharedMessage{
			ID:          m.ID,
			ParentID:    m.ParentMessageID,
			Role:        m.Role,
			Content:     m.Content,
			Citations:   nonNilCitations(m.Citations),
			Attachments: sharedAttachments(m.Attachments),
			CreatedAt:   m.CreatedAt,
		})
	}
	return out
}

// nonNilCitations 数组字段保证输出 [] 而不是 null（与对话模块的口径一致）。
func nonNilCitations(v []Citation) []Citation {
	if v == nil {
		return []Citation{}
	}
	return v
}

// sharedAttachments 只留类型与文件名。
func sharedAttachments(v []MessageAttachment) []SharedAttachment {
	out := make([]SharedAttachment, 0, len(v))
	for _, a := range v {
		out = append(out, SharedAttachment{Type: attachmentType(a.MimeType), Name: a.FileName})
	}
	return out
}

// attachmentType 由 MIME 类型归纳附件类型；未知或缺省按文档处理。
func attachmentType(mime *string) string {
	if mime == nil {
		return "document"
	}
	switch {
	case len(*mime) >= 6 && (*mime)[:6] == "image/":
		return "image"
	case len(*mime) >= 6 && (*mime)[:6] == "audio/":
		return "audio"
	case len(*mime) >= 6 && (*mime)[:6] == "video/":
		return "video"
	default:
		return "document"
	}
}

// ---- 当前分支 ----

// chatBefore 消息先后比较：创建时间早者在前，同刻按 ID 升序
// （ID 是时间有序的 uuid v7，与网站 message-tree.ts 的口径一致）。
func chatBefore(a, b ChatMessage) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// currentBranch 从全量消息里取当前分支：从最新的一条沿父消息 ID 走到根，
// 再按时间正序输出（与网站默认展示「根 → 最新叶子」路径一致）。
// 父消息不在集合里（被并发删除等）时停在当前节点，按根处理。
func currentBranch(all []ChatMessage) []ChatMessage {
	if len(all) == 0 {
		return nil
	}
	byID := make(map[string]ChatMessage, len(all))
	var newest ChatMessage
	for i, m := range all {
		byID[m.ID] = all[i]
		if i == 0 || chatBefore(newest, m) {
			newest = m
		}
	}
	chain := make([]ChatMessage, 0, len(all))
	current := newest
	for {
		chain = append(chain, current)
		if current.ParentMessageID == nil {
			break
		}
		parent, ok := byID[*current.ParentMessageID]
		if !ok {
			break
		}
		current = parent
	}
	// 沿父链收集得到的是「叶子 → 根」，反转成时间正序
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}
