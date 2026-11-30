package todo

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 任务字段的长度与取值边界（契约 TaskCreateRequest/TaskUpdateRequest）。
const (
	titleMaxRunes = 200
	notesMaxRunes = 2000
	// snoozeMinutesMax 是推迟提醒的上限：1 分钟到 7 天。
	snoozeMinutesMax = 10080
)

// ChatModel 是本模块用到的非流式对话能力（llm.Adapter 的子集）。
type ChatModel interface {
	Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error)
}

// ModelGateway 按用户解析对话模型：一句话解析用用户的默认对话渠道，
// 选模型的逻辑与标题生成保持一致。实现由装配层适配 providers，
// 返回值里的模型实现已是带上游端点的现成实例。
type ModelGateway interface {
	// DefaultChatFor 返回该用户默认对话渠道的模型实现与模型 ID；
	// 未配置对话渠道时返回错误（一句话解析不可用）。
	DefaultChatFor(ctx context.Context, userID string) (ChatModel, string, error)
}

// ProactiveMessage 是提醒到点后要送进对话的一条主动消息（窄接口的最小
// 形状）。Content 是固定模板的正文（不走模型）；Card 是提醒卡片；DedupeKey
// 让同一轮重试只落一条。
type ProactiveMessage struct {
	ConversationID string // 源会话 ID（可空：落到用户的主对话）
	Content        string
	Card           map[string]any
	DedupeKey      string
}

// ProactiveGateway 是本模块向对话模块声明的窄接口（T1 提醒回到对话）：
// 把提醒作为主动消息投进源会话（不可用时由对话侧落到主对话）。实现由
// 装配层适配；为 nil 时（未接线）跳过并只记日志——投递是否成功仍以站内
// 通知为准，主动消息失败不触发重试。
type ProactiveGateway interface {
	Post(ctx context.Context, userID string, in ProactiveMessage) error
}

// Service 是待办与提醒的业务逻辑。
type Service struct {
	st        store
	notify    Notifier         // 可为 nil：未接线时投递记为失败（走重试），不丢任务
	models    ModelGateway     // 可为 nil：一句话解析不可用
	proactive ProactiveGateway // 可为 nil：未接线时提醒不回对话（只发站内通知）
	logger    zerolog.Logger
	now       func() time.Time // 时间源，测试注入
}

// NewService 构造服务。notify/models 允许为 nil：notify 由编排者在
// notify 模块合入后接线；依赖缺失时对应能力返回明确错误而不是 panic。
func NewService(st store, notify Notifier, models ModelGateway, logger zerolog.Logger) *Service {
	return &Service{
		st:     st,
		notify: notify,
		models: models,
		logger: logger.With().Str("module", "todo").Logger(),
		now:    time.Now,
	}
}

// SetProactive 注入提醒回对话的窄接口（装配层调用）。未注入时提醒只发
// 站内通知，不往会话里写主动消息。
func (s *Service) SetProactive(g ProactiveGateway) { s.proactive = g }

// ---- 管理接口的业务逻辑 ----

// ListTasksFilter 是列表接口的过滤参数（服务层校验与归一）。
type ListTasksFilter struct {
	Status string
	Q      string
	From   *time.Time
	To     *time.Time
}

// List 分页返回当前用户的任务列表。
func (s *Service) List(ctx context.Context, userID string, f ListTasksFilter, page, pageSize int) ([]TaskDTO, int64, error) {
	if f.Status == "" {
		f.Status = StatusPending
	}
	if !isValidStatus(f.Status) {
		return nil, 0, errInvalidTask.WithUserMsg("status 只允许 pending、done、cancelled、all").WithDetail("status 非法")
	}
	if utf8.RuneCountInString(f.Q) > 100 {
		return nil, 0, errInvalidTask.WithUserMsg("q 不能超过 100 个字符").WithDetail("q 超长")
	}
	out := ListFilter{Status: f.Status}
	if f.Q != "" {
		out.Q = escapeLike(strings.TrimSpace(f.Q))
	}
	out.From, out.To = f.From, f.To
	rows, total, err := s.st.List(ctx, userID, out, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询任务列表失败: " + err.Error())
	}
	list := make([]TaskDTO, 0, len(rows))
	for _, t := range rows {
		list = append(list, toDTO(t))
	}
	return list, total, nil
}

// Create 创建一条任务。source 是任务来源（manual/agent/automation/system），
// 由调用方（HTTP 层固定 manual，后续工具调用传 agent）给定。
func (s *Service) Create(ctx context.Context, userID string, req TaskCreateRequest, source string) (TaskDTO, error) {
	title, err := normalizeTitle(req.Title)
	if err != nil {
		return TaskDTO{}, err
	}
	notes, err := normalizeNotes(req.Notes)
	if err != nil {
		return TaskDTO{}, err
	}
	if req.RepeatRule != nil {
		// 显式 null 不提醒、或缺席且没有 due_at：都不会有提醒，重复规则没有意义
		noRemind := (req.RemindAt.Set && req.RemindAt.Null) || (!req.RemindAt.Set && req.DueAt == nil)
		if noRemind {
			return TaskDTO{}, errInvalidTask.WithUserMsg("没有提醒时间的任务不能设置重复规则").WithDetail("remind_at 为空与 repeat_rule 冲突")
		}
	}
	if req.RepeatRule != nil && !req.RepeatRule.valid() {
		return TaskDTO{}, errInvalidTask.WithUserMsg("repeat_rule 不合法：freq 只允许 daily、weekly、monthly、yearly，interval 1-12，until 与 count 至多一个，count 1-365").
			WithDetail("repeat_rule 校验失败")
	}
	if !isValidSource(source) {
		return TaskDTO{}, errInvalidTask.WithDetail("source 非法")
	}
	now := s.now().UTC()
	t := Task{
		ID:         idgen.NewID(),
		UserID:     userID,
		Title:      title,
		Notes:      notes,
		DueAt:      req.DueAt,
		RepeatRule: req.RepeatRule,
		Status:     StatusPending,
		Source:     source,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	// 来源会话（T1 提醒回到对话）：只有对话工具经装配层创建时才带；空串
	// 写 NULL。格式校验在调用方（对话模块保证是当前会话的 ID）。
	if req.SourceConversationID != "" {
		convID := req.SourceConversationID
		t.SourceConversationID = &convID
	}
	// remind_at 缺席等于 due_at；显式 null 表示不提醒（delivery_status=none）
	switch {
	case req.RemindAt.Set && req.RemindAt.Null:
		t.RemindAt = nil
		t.DeliveryStatus = DeliveryNone
	case req.RemindAt.Set:
		t.RemindAt = &req.RemindAt.Value
		t.DeliveryStatus = DeliveryScheduled
	case req.DueAt != nil:
		t.RemindAt = req.DueAt
		t.DeliveryStatus = DeliveryScheduled
	default:
		t.RemindAt = nil
		t.DeliveryStatus = DeliveryNone
	}
	// repeat 至少要提醒一次：不提醒的任务不允许带重复规则（上面已拦），
	// 到这里 remind_at 必有值才可能带 repeat_rule
	if err := s.st.Create(ctx, &t); err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("写入任务失败: " + err.Error())
	}
	return toDTO(t), nil
}

// Get 取当前用户的指定任务；访问别人的任务一律 404。
func (s *Service) Get(ctx context.Context, userID, id string) (TaskDTO, error) {
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("查询任务失败: " + err.Error())
	}
	if t == nil {
		return TaskDTO{}, errTaskNotFound
	}
	return toDTO(*t), nil
}

// Update 修改一条任务。显式 null 表示清除对应字段；修改提醒相关字段后
// 投递状态按新值重算（回 scheduled 或 none），失败计数清零重新排期。
func (s *Service) Update(ctx context.Context, userID, id string, req TaskUpdateRequest) (TaskDTO, error) {
	if !req.provided() {
		return TaskDTO{}, errInvalidTask.WithUserMsg("至少要提供一个修改字段").WithDetail("更新请求为空")
	}
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("查询任务失败: " + err.Error())
	}
	if t == nil {
		return TaskDTO{}, errTaskNotFound
	}
	if req.Title != nil {
		title, err := normalizeTitle(*req.Title)
		if err != nil {
			return TaskDTO{}, err
		}
		t.Title = title
	}
	if req.Notes.Set {
		if req.Notes.Null {
			t.Notes = ""
		} else {
			notes, err := normalizeNotes(req.Notes.Value)
			if err != nil {
				return TaskDTO{}, err
			}
			t.Notes = notes
		}
	}
	if req.RepeatRule.Set {
		if req.RepeatRule.Null {
			t.RepeatRule = nil
		} else if !req.RepeatRule.Value.valid() {
			return TaskDTO{}, errInvalidTask.WithUserMsg("repeat_rule 不合法：freq 只允许 daily、weekly、monthly、yearly，interval 1-12，until 与 count 至多一个，count 1-365").
				WithDetail("repeat_rule 校验失败")
		} else {
			t.RepeatRule = req.RepeatRule.Value
		}
	}
	// 时间字段的先后关系保持不变：due_at 晚于 remind_at 没有意义
	if req.DueAt.Set && !req.DueAt.Null && req.RemindAt.Set && !req.RemindAt.Null &&
		req.DueAt.Value.Before(req.RemindAt.Value) {
		return TaskDTO{}, errInvalidTask.WithUserMsg("due_at 不能早于 remind_at").WithDetail("时间先后关系不合法")
	}
	if req.DueAt.Set {
		if req.DueAt.Null {
			t.DueAt = nil
		} else {
			v := req.DueAt.Value
			t.DueAt = &v
		}
	}
	if req.RemindAt.Set {
		if req.RemindAt.Null {
			t.RemindAt = nil
		} else {
			v := req.RemindAt.Value
			t.RemindAt = &v
		}
	}
	// 不提醒的任务不能带重复规则
	if t.RemindAt == nil {
		t.RepeatRule = nil
	}
	applyDeliverySchedule(t, s.now().UTC())
	t.UpdatedAt = s.now().UTC()
	if err := s.st.Save(ctx, t); err != nil {
		if errors.Is(err, errRowGone) {
			return TaskDTO{}, errTaskNotFound // 并发删除：对外就是 404
		}
		return TaskDTO{}, errs.ErrInternal.WithDetail("更新任务失败: " + err.Error())
	}
	return toDTO(*t), nil
}

// applyDeliverySchedule 按当前的 remind_at 与重复规则重算投递状态：
// 有提醒时间 → 待投递（尝试计数清零、退避与领取标记清掉，用户改了时间
// 就是新一轮投递）；没有 → none。供创建后的字段归一与更新复用。
func applyDeliverySchedule(t *Task, now time.Time) {
	if t.RemindAt == nil {
		t.DeliveryStatus = DeliveryNone
		t.DeliveryAttempts = 0
		t.NextAttemptAt = nil
		t.DeliveryClaimedAt = nil
		return
	}
	t.DeliveryStatus = DeliveryScheduled
	t.DeliveryAttempts = 0
	t.NextAttemptAt = nil
	t.DeliveryClaimedAt = nil
	_ = now
}

// Complete 完成任务。可重复调用：已完成的原样返回（幂等）。
func (s *Service) Complete(ctx context.Context, userID, id string) (TaskDTO, error) {
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("查询任务失败: " + err.Error())
	}
	if t == nil {
		return TaskDTO{}, errTaskNotFound
	}
	if t.Status == StatusDone {
		return toDTO(*t), nil // 幂等：重复完成无害
	}
	now := s.now().UTC()
	t.Status = StatusDone
	t.CompletedAt = &now
	t.UpdatedAt = now
	// 已领取但未投递的标记一并清掉：完成的任务不再投递
	t.DeliveryClaimedAt = nil
	if err := s.st.Save(ctx, t); err != nil {
		if errors.Is(err, errRowGone) {
			return TaskDTO{}, errTaskNotFound
		}
		return TaskDTO{}, errs.ErrInternal.WithDetail("完成任务失败: " + err.Error())
	}
	return toDTO(*t), nil
}

// Reopen 重新打开任务：done/cancelled → pending；已进行中的原样返回。
// 完成时间清空；提醒时间在过去时也回待投递（到期的提醒会补发）。
func (s *Service) Reopen(ctx context.Context, userID, id string) (TaskDTO, error) {
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("查询任务失败: " + err.Error())
	}
	if t == nil {
		return TaskDTO{}, errTaskNotFound
	}
	if t.Status == StatusPending {
		return toDTO(*t), nil
	}
	t.Status = StatusPending
	t.CompletedAt = nil
	applyDeliverySchedule(t, s.now().UTC())
	t.UpdatedAt = s.now().UTC()
	if err := s.st.Save(ctx, t); err != nil {
		if errors.Is(err, errRowGone) {
			return TaskDTO{}, errTaskNotFound
		}
		return TaskDTO{}, errs.ErrInternal.WithDetail("重新打开任务失败: " + err.Error())
	}
	return toDTO(*t), nil
}

// Snooze 把提醒时间推后 minutes 分钟，投递状态回到待投递。只有进行中
// 且设了提醒的任务能推迟；失败退避中的任务也可以（手动重新触发）。
func (s *Service) Snooze(ctx context.Context, userID, id string, minutes int) (TaskDTO, error) {
	if minutes < 1 || minutes > snoozeMinutesMax {
		return TaskDTO{}, errInvalidTask.WithUserMsg("minutes 只允许 1-10080").WithDetail("minutes 超出范围")
	}
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return TaskDTO{}, errs.ErrInternal.WithDetail("查询任务失败: " + err.Error())
	}
	if t == nil {
		return TaskDTO{}, errTaskNotFound
	}
	if t.Status != StatusPending {
		return TaskDTO{}, errInvalidState.WithDetail("任务不在进行中，不能推迟")
	}
	if t.RemindAt == nil {
		return TaskDTO{}, errSnoozeNoReminder
	}
	newRemind := t.RemindAt.Add(time.Duration(minutes) * time.Minute)
	t.RemindAt = &newRemind
	// 推迟同时把到期时间跟着走，保持原来的提前量
	if t.DueAt != nil {
		newDue := t.DueAt.Add(time.Duration(minutes) * time.Minute)
		t.DueAt = &newDue
	}
	applyDeliverySchedule(t, s.now().UTC())
	t.UpdatedAt = s.now().UTC()
	if err := s.st.Save(ctx, t); err != nil {
		if errors.Is(err, errRowGone) {
			return TaskDTO{}, errTaskNotFound
		}
		return TaskDTO{}, errs.ErrInternal.WithDetail("推迟任务失败: " + err.Error())
	}
	return toDTO(*t), nil
}

// Delete 删除一条任务。读写别人的任务一律 404。
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	deleted, err := s.st.Delete(ctx, userID, id)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除任务失败: " + err.Error())
	}
	if !deleted {
		return errTaskNotFound
	}
	return nil
}

// normalizeTitle 归一并校验标题：1-200 字。
func normalizeTitle(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errInvalidTask.WithUserMsg("title 不能为空").WithDetail("title 为空")
	}
	if utf8.RuneCountInString(s) > titleMaxRunes {
		return "", errInvalidTask.WithUserMsg("title 不能超过 200 个字符").WithDetail("title 超长")
	}
	return s, nil
}

// normalizeNotes 归一并校验备注：不超过 2000 字。
func normalizeNotes(s string) (string, error) {
	if utf8.RuneCountInString(s) > notesMaxRunes {
		return "", errInvalidTask.WithUserMsg("notes 不能超过 2000 个字符").WithDetail("notes 超长")
	}
	return s, nil
}
