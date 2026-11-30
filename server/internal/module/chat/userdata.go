// userdata.go 是会话模块的数据自主权实现：清空全部对话、数据导出与注销
// 清理。三条路径都在这里（简报约定本模块只新增这一个文件），数据访问经
// 独立的小接口 userDataStore 由 *Repo 实现——不动 repo.go 的 store 接口，
// 既有假实现不受影响；类型断言失败说明装配不完整，返回明确错误而不是
// 静默返回空结果。
package chat

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// userDataStore 是导出、清空与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	// ListConversationIDsByUser 返回该用户全部会话 ID（含归档、置顶与主对话，
	// 与侧栏过滤无关——清空与清理面向的是「全部」）。
	ListConversationIDsByUser(ctx context.Context, userID string) ([]string, error)
	// ClearAllConversations 在一个事务里删除该用户全部会话、消息、反馈与
	// 附件提取缓存，返回删除的会话数。
	ClearAllConversations(ctx context.Context, userID string) (int64, error)
	// ListConversationsForExport 返回该用户全部会话（导出用，无分页上限）。
	ListConversationsForExport(ctx context.Context, userID string) ([]Conversation, error)
	// ListMessagesForExport 返回该用户在这些会话里的全部消息（导出用，
	// 一次 IN 批量取，避免逐会话 N+1）。实现按 conversation_id, id 排序，
	// 调用方按 conversation_id 分组。
	ListMessagesForExport(ctx context.Context, conversationIDs []string) ([]Message, error)
	// PurgeUserData 与 ClearAllConversations 同为全量删除；注销清理复用
	// 同一条 SQL（幂等），独立成方法是为了语义清晰、顺序表可读。
	PurgeUserData(ctx context.Context, userID string) error
}

// userDataAccess 取导出 / 清理数据访问。生产实现（*Repo）带这些方法，
// 类型断言即得；拿到的是接口值，断言按动态类型进行。
func (s *Service) userDataAccess() (userDataStore, error) {
	if uds, ok := any(s.st).(userDataStore); ok {
		return uds, nil
	}
	return nil, errors.New("会话模块的导出与清空能力未接线（store 未实现 userDataStore）")
}

// exportedAttachment 是导出文档里的一条附件元数据：文件本体不打包，
// 这里给出来自附件 JSON 的名称与大小，说明需另行下载。
type exportedAttachment struct {
	FileID    string `json:"file_id"`
	FileName  string `json:"file_name,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// exportedMessage 是导出文档里的一条消息：保留分支关系（parent_message_id
// 与 is_root）与全部正文；工具调用与引用原样保留（都是用户自己的数据）。
type exportedMessage struct {
	ID              string    `json:"id"`
	ConversationID  string    `json:"conversation_id"`
	ParentMessageID *string   `json:"parent_message_id"`
	IsRoot          bool      `json:"is_root"`
	Role            string    `json:"role"`
	Content         string    `json:"content"`
	Origin          string    `json:"origin"`
	Status          string    `json:"status"`
	Model           *string   `json:"model"`
	ToolCalls       any       `json:"tool_calls"`
	Citations       any       `json:"citations"`
	Attachments     any       `json:"attachments"`
	CreatedAt       time.Time `json:"created_at"`
}

// exportedConversation 是导出文档里的一个会话。
type exportedConversation struct {
	ID            string     `json:"id"`
	AgentID       string     `json:"agent_id"`
	FolderID      *string    `json:"folder_id"`
	Title         string     `json:"title"`
	Pinned        bool       `json:"pinned"`
	Archived      bool       `json:"archived"`
	IsMain        bool       `json:"is_main"`
	Variables     VarMap     `json:"variables"`
	MemoryEnabled bool       `json:"memory_enabled"`
	SummaryText   string     `json:"summary_text"`
	LastMessageAt *time.Time `json:"last_message_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

// exportedConversationThread 是导出文档里的一个会话及其全部消息。
type exportedConversationThread struct {
	Conversation exportedConversation `json:"conversation"`
	Messages     []exportedMessage    `json:"messages"`
}

// ClearAllConversations 清空该用户全部会话：先对本进程在途的生成逐一发
// 停止信号（运行时会以 stopped 收尾、不再写库），再整表删除（会话、消息、
// 反馈、附件提取缓存）。归档会话、子 agent 的无头会话一并删除；主对话
// 删掉后下次进入会自动重建。自动化、笔记、待办等其它数据不动。
// 返回删除的会话数。
func (s *Service) ClearAllConversations(ctx context.Context, userID string) (int64, error) {
	uds, err := s.userDataAccess()
	if err != nil {
		return 0, errs.ErrInternal.WithDetail(err.Error())
	}
	// 停止本进程全部在途生成：逐会话发停止信号（跨实例的生成锁只挡
	// 「新的生成」，删除本身不受它拦——清空是用户的明确意志）
	ids, err := uds.ListConversationIDsByUser(ctx, userID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("清空对话：查询会话列表失败: " + err.Error())
	}
	for _, id := range ids {
		s.actives.stopByConversation(id)
	}
	deleted, err := uds.ClearAllConversations(ctx, userID)
	if err != nil {
		return 0, errs.ErrInternal.WithDetail("清空对话失败: " + err.Error())
	}
	// 逐会话广播删除事件：其他设备把列表清空（尽力而为，失败不影响删除）
	for _, id := range ids {
		s.publishSyncBestEffort(ctx, userID, "conversation.updated", conversationUpdatedData{
			ConversationID: id,
			Action:         "deleted",
		})
	}
	s.log.Info().Str("user_id", userID).Int64("deleted", deleted).Msg("已清空用户全部会话")
	return deleted, nil
}

// ExportUserData 导出全部会话与消息（含分支关系与附件元数据）。文件本体
// 不打包：附件里给出文件名与大小，说明需另行下载。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, err := s.userDataAccess()
	if err != nil {
		return nil, errs.ErrInternal.WithDetail(err.Error())
	}
	convs, err := uds.ListConversationsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	// 一次批量取全部会话的消息（避免逐会话 N+1），再按会话分组
	allMsgs, err := uds.ListMessagesForExport(ctx, conversationIDsOf(convs))
	if err != nil {
		return nil, err
	}
	msgsByConv := make(map[string][]Message, len(convs))
	for _, m := range allMsgs {
		msgsByConv[m.ConversationID] = append(msgsByConv[m.ConversationID], m)
	}
	out := make([]exportedConversationThread, 0, len(convs))
	for _, c := range convs {
		msgs := msgsByConv[c.ID]
		outMsgs := make([]exportedMessage, 0, len(msgs))
		for _, m := range msgs {
			outMsgs = append(outMsgs, exportedMessage{
				ID:              m.ID,
				ConversationID:  m.ConversationID,
				ParentMessageID: m.ParentMessageID,
				IsRoot:          m.IsRoot,
				Role:            m.Role,
				Content:         m.Content,
				Origin:          m.Origin,
				Status:          m.Status,
				Model:           m.Model,
				ToolCalls:       m.ToolCalls,
				Citations:       m.Citations,
				Attachments:     m.Attachments,
				CreatedAt:       m.CreatedAt,
			})
		}
		out = append(out, exportedConversationThread{
			Conversation: exportedConversation{
				ID:            c.ID,
				AgentID:       c.AgentID,
				FolderID:      c.FolderID,
				Title:         c.Title,
				Pinned:        c.Pinned,
				Archived:      c.Archived,
				IsMain:        c.IsMain,
				Variables:     c.Variables,
				MemoryEnabled: c.MemoryEnabled,
				SummaryText:   c.SummaryText,
				LastMessageAt: c.LastMessageAt,
				CreatedAt:     c.CreatedAt,
			},
			Messages: outMsgs,
		})
	}
	return out, nil
}

// PurgeUserData 注销清理：与清空对话同一条全量删除（含文件夹——清理是
// 全删，不留空壳），幂等。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, err := s.userDataAccess()
	if err != nil {
		return errs.ErrInternal.WithDetail(err.Error())
	}
	return uds.PurgeUserData(ctx, userID)
}

// ---- repo 实现（*Repo 的新方法，只服务上面三条路径） ----

// ListConversationIDsByUser 实现 userDataStore。
func (r *Repo) ListConversationIDsByUser(ctx context.Context, userID string) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&Conversation{}).
		Where("user_id = ?", userID).Order("created_at ASC").Pluck("id", &ids).Error
	return ids, err
}

// ClearAllConversations 实现 userDataStore：一个事务里删会话、消息、反馈
// 与附件提取缓存。反馈没有会话列、按 user_id 删；附件缓存按 user_id 删。
func (r *Repo) ClearAllConversations(ctx context.Context, userID string) (int64, error) {
	var deleted int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("user_id = ?", userID).Delete(&Conversation{})
		if res.Error != nil {
			return res.Error
		}
		deleted = res.RowsAffected
		if err := tx.Where("user_id = ?", userID).Delete(&MessageFeedback{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", userID).Delete(&Message{}).Error; err != nil {
			return err
		}
		// 运行轨迹（调试模式）显式删除：messages 上有同模块外键级联，这里
		// 照删是兜底（不依赖级联的删除顺序），也是唯一能靠 user_id 全量扫的路径
		if err := tx.Where("user_id = ?", userID).Delete(&MessageTraceRow{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", userID).Delete(&AttachmentText{}).Error
	})
	return deleted, err
}

// PurgeUserData 实现 userDataStore：全量删除再加文件夹（注销不留空壳）。
func (r *Repo) PurgeUserData(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 运行轨迹（调试模式）显式删除：有外键级联也照删防万一（见
		// ClearAllConversations 内的注释）；导出不含轨迹，只有清理会碰它
		for _, model := range []any{&Conversation{}, &Message{}, &MessageTraceRow{}, &MessageFeedback{}, &AttachmentText{}, &Folder{}} {
			if err := tx.Where("user_id = ?", userID).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ListConversationsForExport 实现 userDataStore。
func (r *Repo) ListConversationsForExport(ctx context.Context, userID string) ([]Conversation, error) {
	var out []Conversation
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC, id ASC").Find(&out).Error
	return out, err
}

// messageExportBatchSize 是导出消息时的会话分批大小：每批若干个会话一次
// IN 查询，避免超大用户把整库消息一次性装进内存。
const messageExportBatchSize = 50

// ListMessagesForExport 实现 userDataStore：这些会话的全部消息，按会话
// 分批取（每批 messageExportBatchSize 个会话一次 IN 查询），批内按
// conversation_id, id 升序——uuid v7 时间有序，即插入顺序。
func (r *Repo) ListMessagesForExport(ctx context.Context, conversationIDs []string) ([]Message, error) {
	var out []Message
	for start := 0; start < len(conversationIDs); start += messageExportBatchSize {
		end := start + messageExportBatchSize
		if end > len(conversationIDs) {
			end = len(conversationIDs)
		}
		var batch []Message
		err := r.db.WithContext(ctx).Where("conversation_id IN ?", conversationIDs[start:end]).
			Order("conversation_id ASC, id ASC").Find(&batch).Error
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

// ClearStopMarkers 实现 accountdata.GenerationStopper 的撤销能力
// （薄委托到 ClearStopMarkersForUser）。
func (s *Service) ClearStopMarkers(ctx context.Context, userID string) error {
	return s.ClearStopMarkersForUser(ctx, userID)
}

// ClearStopMarkersForUser 删除该用户会话上的跨实例停止标记（数据自主权
// 的高危操作失败后调用：账号仍可用时不应留着误停无头续跑的标记）。
// 幂等，键不存在是空操作。
func (s *Service) ClearStopMarkersForUser(ctx context.Context, userID string) error {
	uds, err := s.userDataAccess()
	if err != nil {
		return errs.ErrInternal.WithDetail(err.Error())
	}
	if s.redis == nil {
		return nil
	}
	ids, err := uds.ListConversationIDsByUser(ctx, userID)
	if err != nil {
		return errs.ErrInternal.WithDetail("清理停止标记：查询会话列表失败: " + err.Error())
	}
	for _, id := range ids {
		bctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		s.redis.Raw().Del(bctx, s.redis.Key(genStopKey(id)))
		cancel()
	}
	return nil
}

// conversationIDsOf 取会话行的 ID 列表（批量取消息用）。
func conversationIDsOf(convs []Conversation) []string {
	ids := make([]string, 0, len(convs))
	for _, c := range convs {
		ids = append(ids, c.ID)
	}
	return ids
}

// stopMarkerTTL 是跨实例停止标记的存活时间：覆盖一次生成的最长时长。
const stopMarkerTTL = 15 * time.Minute

// genStopKey 是「该会话的生成应停止」的跨实例标记键（注销 / 清空前写入；
// 本进程的在途登记由 actives 直接停，标记供多实例部署下的其它实例侧
// 排障定位与未来执行侧协作停止使用）。
func genStopKey(conversationID string) string { return "chat:genstop:" + conversationID }

// stopMarkerPollInterval 是生成运行侧轮询跨实例停止标记的间隔：一轮生成
// 最长 10 分钟，5 秒的轮询延迟对「清理前停止」足够小。
const stopMarkerPollInterval = 5 * time.Second

// stopMarked 读某会话的跨实例停止标记（Redis；未接线时恒为 false——
// 单实例部署下 actives 的本进程停止已覆盖）。
func (s *Service) stopMarked(ctx context.Context, conversationID string) bool {
	if s.redis == nil {
		return false
	}
	n, err := s.redis.Raw().Get(ctx, s.redis.Key(genStopKey(conversationID))).Int()
	return err == nil && n == 1
}

// watchStopMarker 在生成运行期间轮询跨实例停止标记：别的实例（或 Worker
// 里的无头运行）看到注销 / 清空写入的标记后，走与本进程 StopGeneration
// 完全相同的停止通道（触发 act 的幂等停止），运行器以 stopped 收尾、不再
// 写库。调用方须传入运行 ctx（runGeneration 用 runCtx 调用：带总时长上限、
// runGeneration 返回即取消——协程随生成结束退出，不随 Worker 生命周期泄漏）。
// 返回的 channel 在协程退出时关闭，供测试观测。
func (s *Service) watchStopMarker(ctx context.Context, act *activeGen, conversationID string) <-chan struct{} {
	done := make(chan struct{})
	// 运行 ctx 永不为 nil（runGeneration 的 base 兜底 Background）；防御
	// 直调时缺依赖：没有 Redis / 登记表 / 停止通道就没有轮询的意义
	if s.redis == nil || s.actives == nil || act == nil || ctx == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(stopMarkerPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-act.stop:
				return
			case <-ticker.C:
				if s.stopMarked(ctx, conversationID) {
					s.actives.stopByConversation(conversationID)
					return
				}
			}
		}
	}()
	return done
}

// StopUserGenerations 停止该用户全部在途生成：本进程在途登记逐一发停止
// 信号（运行时以 stopped 收尾、不再写库），并给每个会话留一条跨实例停止
// 标记（Redis，带 TTL）——运行侧的 watchStopMarker 轮询到标记即停，
// 覆盖其它实例与 Worker 里的无头运行。操作最终失败（注销被拒、清空失败）
// 时由 ClearStopMarkersForUser 撤销标记，避免误停 15 分钟内的无头续跑。
func (s *Service) StopUserGenerations(ctx context.Context, userID string) error {
	uds, err := s.userDataAccess()
	if err != nil {
		return errs.ErrInternal.WithDetail(err.Error())
	}
	ids, err := uds.ListConversationIDsByUser(ctx, userID)
	if err != nil {
		return errs.ErrInternal.WithDetail("停止生成：查询会话列表失败: " + err.Error())
	}
	for _, id := range ids {
		s.actives.stopByConversation(id)
		if s.redis != nil {
			bctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			s.redis.Raw().Set(bctx, s.redis.Key(genStopKey(id)), "1", stopMarkerTTL)
			cancel()
		}
	}
	return nil
}

// 确保新增方法确实落在 *Repo 上（编译期检查 userDataStore 的实现）。
var _ userDataStore = (*Repo)(nil)
