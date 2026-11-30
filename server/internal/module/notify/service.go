package notify

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// EventPublisher 是同步通道的窄接口：通知落库成功后向该用户在线的设备
// 推送 notification.received 事件（数据为 NotificationReceivedEventData
// 形状：{"notification": <通知对象>}）。由注册文件把对话模块的事件中枢
// 适配成本接口；可为 nil：没接线时只落库，设备下次上线从列表接口拿到
// （设备不在线是常态，不是错误）。
type EventPublisher interface {
	PublishNotificationReceived(ctx context.Context, userID string, n NotificationDTO) error
}

// Service 是站内通知的业务逻辑。
type Service struct {
	st     store
	events EventPublisher // 可为 nil：只落库不发布
	// 收件箱的动作网关（inbox.go，装配层经 setter 注入）：提醒动作落到
	// 待办模块，待确认动作落到对话模块。可为 nil：对应动作返回明确错误
	//（确认网关未接线是预期中的过渡态）。
	reminders ReminderGateway
	confirms  ConfirmGateway
	logger    zerolog.Logger
	now       func() time.Time // 时间源，测试注入
}

// NewService 构造服务。events 允许为 nil。
func NewService(st store, events EventPublisher, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		events: events,
		logger: logger.With().Str("module", "notify").Logger(),
		now:    time.Now,
	}
}

// Notify 给用户发一条通知：校验与修剪入参 → 合并或落库 → 发布同步事件。
// 带 merge_key 且同用户同类型同键下已有未读且未处理的通知时，更新那一条
// （标题、正文、data、created_at）并照样推事件，而不是新插——高频定时
// 任务的重复结果不再刷爆收件箱。落库成功就算送达：发布失败只记日志不
// 返回错误——用户下次打开时会从列表接口拿到，设备不在线是常态。
func (s *Service) Notify(ctx context.Context, userID string, in In) (NotificationDTO, error) {
	// 长度校验与空白修剪：调用方传进来的字段不再二次确认来源，统一收紧
	typ := strings.TrimSpace(in.Type)
	if typ == "" || utf8.RuneCountInString(typ) > MaxTypeLen {
		return NotificationDTO{}, errInvalidNotifyPayload.WithDetail("type 必填且不超过 32 字符")
	}
	title := strings.TrimSpace(in.Title)
	if title == "" || utf8.RuneCountInString(title) > MaxTitleLen {
		return NotificationDTO{}, errInvalidNotifyPayload.WithDetail("title 必填且不超过 200 字符")
	}
	body := strings.TrimSpace(in.Body)
	if utf8.RuneCountInString(body) > MaxBodyLen {
		return NotificationDTO{}, errInvalidNotifyPayload.WithDetail("body 不超过 4000 字符")
	}
	mergeKey := strings.TrimSpace(in.MergeKey)
	if utf8.RuneCountInString(mergeKey) > MaxMergeKeyLen {
		return NotificationDTO{}, errInvalidNotifyPayload.WithDetail("merge_key 不超过 128 字符")
	}
	data := Payload(nil)
	if in.Data != nil {
		raw, err := json.Marshal(in.Data)
		if err != nil {
			return NotificationDTO{}, errInvalidNotifyPayload.WithDetail("data 无法序列化为 JSON: " + err.Error())
		}
		if len(raw) > MaxDataBytes {
			return NotificationDTO{}, errInvalidNotifyPayload.
				WithDetail("data 序列化后超过 8 KiB")
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			return NotificationDTO{}, errInvalidNotifyPayload.WithDetail("data 不是 JSON 对象")
		}
	}
	now := s.now().UTC()

	// 合并发送：已有同键的未读未处理通知就刷新它，用户不被重复结果刷屏
	if mergeKey != "" {
		existing, err := s.st.FindMergable(ctx, userID, typ, mergeKey)
		if err != nil {
			return NotificationDTO{}, errs.ErrInternal.WithDetail("查找可合并通知失败: " + err.Error())
		}
		if existing != nil {
			if err := s.st.ApplyMerge(ctx, existing.ID, title, body, data, now); err != nil {
				return NotificationDTO{}, errs.ErrInternal.WithDetail("合并通知失败: " + err.Error())
			}
			existing.Title, existing.Body, existing.Data, existing.CreatedAt = title, body, data, now
			if s.events != nil {
				if err := s.events.PublishNotificationReceived(ctx, userID, toDTO(*existing)); err != nil {
					s.logger.Warn().Err(err).Str("notification_id", existing.ID).
						Str("type", existing.Type).Msg("notification.received 事件发布失败，等客户端下次拉取")
				}
			}
			return toDTO(*existing), nil
		}
	}

	n := Notification{
		ID:        idgen.NewID(),
		UserID:    userID,
		Type:      typ,
		Title:     title,
		Body:      body,
		Data:      data,
		MergeKey:  mergeKey,
		CreatedAt: now,
	}

	// 软上限：写入前总量已到上限就先删最旧的已读腾位。已读不够删（全是
	// 未读）时照常写入——堆积只是暂时的，每日清理会兜底。修剪失败不阻断
	// 写入：软上限是保护性收缩，不是硬约束。
	if total, err := s.st.Count(ctx, userID); err != nil {
		s.logger.Warn().Err(err).Msg("统计通知总量失败，跳过软上限修剪")
	} else if total >= SoftCapPerUser {
		if trimmed, err := s.st.TrimOldestRead(ctx, userID, SoftCapPerUser-1); err != nil {
			s.logger.Warn().Err(err).Msg("修剪最旧的已读通知失败")
		} else if trimmed > 0 {
			s.logger.Info().Int64("count", trimmed).Msg("超过通知软上限，删除了最旧的已读通知")
		}
	}

	if err := s.st.Create(ctx, &n); err != nil {
		return NotificationDTO{}, errs.ErrInternal.WithDetail("写入通知失败: " + err.Error())
	}

	// 发布失败只记日志：落库成功即送达，事件只是加速在线设备感知
	if s.events != nil {
		if err := s.events.PublishNotificationReceived(ctx, userID, toDTO(n)); err != nil {
			s.logger.Warn().Err(err).Str("notification_id", n.ID).
				Str("type", n.Type).Msg("notification.received 事件发布失败，等客户端下次拉取")
		}
	}
	return toDTO(n), nil
}

// List 分页返回当前用户的通知；unreadOnly 只看未读。unread_count 始终是
// 全部未读数，不受筛选影响（角标口径恒定，客户端翻页时不用重新累计）。
func (s *Service) List(ctx context.Context, userID string, unreadOnly bool, page, pageSize int) (ListResult, error) {
	rows, total, err := s.st.List(ctx, userID, unreadOnly, (page-1)*pageSize, pageSize)
	if err != nil {
		return ListResult{}, errs.ErrInternal.WithDetail("查询通知列表失败: " + err.Error())
	}
	unread, err := s.st.CountUnread(ctx, userID)
	if err != nil {
		return ListResult{}, errs.ErrInternal.WithDetail("统计未读数失败: " + err.Error())
	}
	list := make([]NotificationDTO, 0, len(rows))
	for _, r := range rows {
		list = append(list, toDTO(r))
	}
	return ListResult{List: list, Total: total, Page: page, PageSize: pageSize, UnreadCount: unread}, nil
}

// MarkRead 标记一条通知为已读。重复标记幂等：已读的直接原样返回。
func (s *Service) MarkRead(ctx context.Context, userID, id string) (NotificationDTO, error) {
	updated, err := s.st.MarkRead(ctx, userID, id, s.now().UTC())
	if err != nil {
		return NotificationDTO{}, errs.ErrInternal.WithDetail("标记已读失败: " + err.Error())
	}
	if updated {
		n, err := s.st.GetByID(ctx, userID, id)
		if err != nil {
			return NotificationDTO{}, errs.ErrInternal.WithDetail("读取已读后的通知失败: " + err.Error())
		}
		return toDTO(*n), nil
	}
	// 没更新到行：不存在（404）或本来就已读（幂等返回现状）
	n, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return NotificationDTO{}, errs.ErrInternal.WithDetail("查询通知失败: " + err.Error())
	}
	if n == nil {
		return NotificationDTO{}, errNotificationNotFound
	}
	return toDTO(*n), nil
}

// MarkAllRead 把该用户全部未读置为已读。
func (s *Service) MarkAllRead(ctx context.Context, userID string) error {
	if _, err := s.st.MarkAllRead(ctx, userID, s.now().UTC()); err != nil {
		return errs.ErrInternal.WithDetail("全部已读失败: " + err.Error())
	}
	return nil
}

// Delete 删除该用户的一条通知；别人的通知按不存在处理（404）。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	ok, err := s.st.Delete(ctx, userID, id)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除通知失败: " + err.Error())
	}
	if !ok {
		return errNotificationNotFound
	}
	return nil
}

// Clear 按条件清理该用户的通知。readOnly=false 且未给 before 时拒绝：
// 不允许一键清空全部未读（未读是待办信号，误清等于替用户丢提醒）。
func (s *Service) Clear(ctx context.Context, userID string, req ClearRequest) error {
	readOnly := true
	if req.ReadOnly != nil {
		readOnly = *req.ReadOnly
	}
	if !readOnly && req.Before == nil {
		return errInvalidNotification.WithUserMsg("不允许一键清空全部未读通知：请指定 before 或只清已读")
	}
	if req.Before != nil && req.Before.After(s.now()) {
		return errInvalidNotification.WithUserMsg("before 不能是未来的时间")
	}
	if _, err := s.st.Clear(ctx, userID, req.Before, readOnly); err != nil {
		return errs.ErrInternal.WithDetail("清理通知失败: " + err.Error())
	}
	return nil
}

// RunDailyCleanup 每日清理：删除已读且超过 90 天的通知、创建超过 180 天的
// 全部通知，以及归档超过 30 天的通知（归档 30 天视为用户已了结，收件箱
// 不无限膨胀）。幂等：删过的不存在，条件命中为空即空转；多实例安全由
// app.Job 的 Redis 锁保证，且 DELETE 本身按条件执行，重复跑结果一致。
func (s *Service) RunDailyCleanup(ctx context.Context) error {
	now := s.now()
	n, err := s.st.Cleanup(ctx, now.Add(-retainRead), now.Add(-retainUnread), now.Add(-retainArchived))
	if err != nil {
		return errs.ErrInternal.WithDetail("清理过期通知失败: " + err.Error())
	}
	if n > 0 {
		s.logger.Info().Int64("count", n).Msg("清理了过期通知")
	}
	return nil
}
