// inbox.go 实现统一收件箱（规划书 S8，需求 M4 验收口径「提醒、待确认操作
// 和自动化结果都出现在收件箱」）。收件箱不另建数据：就是未归档的通知，
// 分类由 type 映射（不落列），动作按 type + data 分发给拥有该数据的模块。
//
// 对话里的敏感操作确认（confirm_required）由对话模块经 Notify 落库（本包
// 对该类型不做特殊处理）；收件箱上的批准 / 驳回经 ConfirmGateway 转交对话
// 模块——该接线由对话侧的后续任务完成，未接线时返回 409/13905 并提示用户
// 回到对话里重新发起。
package notify

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/paginate"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/validatex"
)

// ---- 分类（kind）----

// 收件箱分类取值。type → kind 的映射写死在这里：类型是开放字符串，映射表
// 没登记的一律按 notice（通用通知）展示，不加列、不改表。
const (
	KindReminder   = "reminder"   // 提醒
	KindConfirm    = "confirm"    // 待确认
	KindAutomation = "automation" // 自动化
	KindFeed       = "feed"       // 动态（子 agent 汇报）
	KindNotice     = "notice"     // 通知（其余类型，含未知类型）
)

// typeKinds 是 type → kind 的映射表。后续任务的新类型在这里登记一行即可，
// 不用动表与查询。
var typeKinds = map[string]string{
	TypeReminderDue:        KindReminder,
	TypeConfirmRequired:    KindConfirm,
	TypeAutomationFinished: KindAutomation,
	TypeSubagentReport:     KindFeed,
}

// kindTypes 是 kind → type 集合的反向映射（筛选与计数用），mappedTypes 是
// 全部已登记的类型（notice 兜底分类的 NOT IN 用）。启动时从 typeKinds 推导，
// 三者不会走偏。
var kindTypes, mappedTypes = func() (map[string][]string, []string) {
	m := map[string][]string{}
	var all []string
	for t, k := range typeKinds {
		m[k] = append(m[k], t)
		all = append(all, t)
	}
	return m, all
}()

// KindOf 把通知类型映射成收件箱分类；未登记的类型按通用通知展示。
func KindOf(t string) string {
	if k, ok := typeKinds[t]; ok {
		return k
	}
	return KindNotice
}

// ---- 状态与处理结论 ----

// 收件箱项的状态：由 archived_at / resolved_at 推导，不落列。
const (
	InboxStateOpen     = "open"     // 未处理且未归档
	InboxStateResolved = "resolved" // 已处理且未归档
	InboxStateArchived = "archived" // 已归档
)

// 处理结论枚举（迁移 000043 的 CHECK 同款口径）。
const (
	ResolutionDone      = "done"      // 完成（待办已标完成）
	ResolutionDismissed = "dismissed" // 搁置（提醒推迟，到点再来一条新的）
	ResolutionApproved  = "approved"  // 批准（工具操作放行）
	ResolutionRejected  = "rejected"  // 驳回（工具操作取消）
	ResolutionExpired   = "expired"   // 已过期（确认超时等，由生产方回写）
)

// ---- 动作 ----

// 收件箱项上可执行的动作名（POST /inbox/{id}/act 的 action 取值）。
const (
	InboxActionComplete = "complete" // 提醒：把待办标成完成
	InboxActionSnooze   = "snooze"   // 提醒：推迟
	InboxActionApprove  = "approve"  // 待确认：批准
	InboxActionReject   = "reject"   // 待确认：驳回
)

// urgentTypes 是「未处理时不能被 archive-all 批量归档」的类型：待确认与
// 提醒是该办的事，一键归档不得把它们藏起来。
var urgentTypes = []string{TypeConfirmRequired, TypeReminderDue}

// snoozeMinutes 缺省与上限（上限 24×60，超出按参数错误拒绝——推迟超过
// 一天应该改提醒时间而不是无限推迟）。
const (
	snoozeMinutesDefault = 60
	snoozeMinutesMax     = 24 * 60
)

// ---- DTO（契约 InboxItem / InboxList / InboxSummary 形状）----

// InboxItemDTO 是收件箱项：一条通知带上分类、状态与可执行动作。
type InboxItemDTO struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Kind       string         `json:"kind"`
	State      string         `json:"state"`
	Resolution *string        `json:"resolution"`
	Title      string         `json:"title"`
	Body       string         `json:"body"`
	Data       map[string]any `json:"data"`
	ReadAt     *time.Time     `json:"read_at"`
	ResolvedAt *time.Time     `json:"resolved_at"`
	ArchivedAt *time.Time     `json:"archived_at"`
	CreatedAt  time.Time      `json:"created_at"`
	Actions    []string       `json:"actions"`
}

// InboxList 是收件箱分页列表。unread_count 与 /notifications 同口径：全部
// 未读数（含已归档），不受筛选影响。
type InboxList struct {
	List        []InboxItemDTO `json:"list"`
	Total       int64          `json:"total"`
	Page        int            `json:"page"`
	PageSize    int            `json:"page_size"`
	UnreadCount int64          `json:"unread_count"`
}

// InboxSummary 是收件箱计数摘要（契约 InboxSummary）。
type InboxSummary struct {
	Unread        int64            `json:"unread"`
	OpenTotal     int64            `json:"open_total"`
	OpenConfirms  int64            `json:"open_confirms"`
	OpenReminders int64            `json:"open_reminders"`
	ByKind        map[string]int64 `json:"by_kind"`
}

// ActRequest 是 POST /inbox/{id}/act 的请求体。
type ActRequest struct {
	Action string `json:"action" binding:"required"`
	// SnoozeMinutes 只在 snooze 动作用：缺省 60，1-1440 之外（含显式 0）
	// 按参数错误拒绝。用指针区分「没给」与「显式 0」——契约写最小值 1，
	// 0 不能吞成缺省。
	SnoozeMinutes *int `json:"snooze_minutes"`
}

// ArchiveAllRequest 是 POST /inbox/archive-all 的请求体：与列表同名的筛选，
// 可整体省略。
type ArchiveAllRequest struct {
	Kind  string `json:"kind" binding:"omitempty"`
	State string `json:"state" binding:"omitempty"`
	Type  string `json:"type" binding:"omitempty"`
}

// ArchiveAllResult 是批量归档的返回。
type ArchiveAllResult struct {
	ArchivedCount int64 `json:"archived_count"`
}

// ---- 跨模块窄接口（装配层适配，见 registry/notify.go）----

// ReminderGateway 是待办模块的窄接口：提醒类通知的动作落到拥有 task 数据
// 的待办模块上。CompleteTask 与待办自身的完成接口同一语义（幂等）；
// SnoozeReminder 与 POST /tasks/{id}/snooze 同一语义（minutes 1-10080）。
type ReminderGateway interface {
	CompleteTask(ctx context.Context, userID, taskID string) error
	SnoozeReminder(ctx context.Context, userID, taskID string, minutes int) error
}

// ConfirmGateway 是对话模块的工具确认窄接口：把收件箱上的批准 / 驳回转交
// 对话里挂起的 confirm.required。由对话侧的后续任务接线；未接线时 act 对
// confirm_required 返回 409/13905。
type ConfirmGateway interface {
	Confirm(ctx context.Context, userID, conversationID, callID string, approve bool) error
}

// SetReminderGateway 注入待办网关（装配层调用）。
func (s *Service) SetReminderGateway(g ReminderGateway) { s.reminders = g }

// SetConfirmGateway 注入确认网关（装配层调用）。
func (s *Service) SetConfirmGateway(g ConfirmGateway) { s.confirms = g }

// ---- 换算 ----

// inboxStateOf 从三列时间推导状态。
func inboxStateOf(n Notification) string {
	switch {
	case n.ArchivedAt != nil:
		return InboxStateArchived
	case n.ResolvedAt != nil:
		return InboxStateResolved
	default:
		return InboxStateOpen
	}
}

// inboxActionsOf 算这条通知当前可执行的动作：已处理的没有动作；未处理的
// 提醒能完成与推迟，待确认能批准与驳回，其余类型没有动作。
func inboxActionsOf(n Notification) []string {
	actions := []string{}
	if n.ResolvedAt != nil {
		return actions
	}
	switch n.Type {
	case TypeReminderDue:
		return []string{InboxActionComplete, InboxActionSnooze}
	case TypeConfirmRequired:
		return []string{InboxActionApprove, InboxActionReject}
	default:
		return actions
	}
}

// toInboxItem 换算成收件箱项的对外形状。
func toInboxItem(n Notification) InboxItemDTO {
	return InboxItemDTO{
		ID:         n.ID,
		Type:       n.Type,
		Kind:       KindOf(n.Type),
		State:      inboxStateOf(n),
		Resolution: n.Resolution,
		Title:      n.Title,
		Body:       n.Body,
		Data:       n.Data,
		ReadAt:     n.ReadAt,
		ResolvedAt: n.ResolvedAt,
		ArchivedAt: n.ArchivedAt,
		CreatedAt:  n.CreatedAt,
		Actions:    inboxActionsOf(n),
	}
}

// dataString 从 data 里取字符串字段（缺字段或类型不对给空串，由调用方按
// 缺关联 ID 处理）。
func dataString(data Payload, key string) string {
	if v, ok := data[key]; ok {
		if str, ok := v.(string); ok {
			return str
		}
	}
	return ""
}

// ---- 服务方法 ----

// validInboxKind / validInboxState 校验查询与请求体里的筛选取值。notice 是
// 兜底分类（不在 typeKinds/kindTypes 里），合法。
func validInboxKind(k string) bool {
	if k == KindNotice {
		return true
	}
	_, ok := kindTypes[k]
	return ok
}

func validInboxState(st string) bool {
	switch st {
	case InboxStateOpen, InboxStateResolved, InboxStateArchived:
		return true
	}
	return false
}

// ListInbox 分页返回收件箱项；筛选见 InboxFilter。unread_count 与
// /notifications 同口径（全部未读），客户端角标不用二次请求。
func (s *Service) ListInbox(ctx context.Context, userID string, f InboxFilter, page, pageSize int) (InboxList, error) {
	rows, total, err := s.st.ListInbox(ctx, userID, f, (page-1)*pageSize, pageSize)
	if err != nil {
		return InboxList{}, errs.ErrInternal.WithDetail("查询收件箱失败: " + err.Error())
	}
	unread, err := s.st.CountUnread(ctx, userID)
	if err != nil {
		return InboxList{}, errs.ErrInternal.WithDetail("统计未读数失败: " + err.Error())
	}
	list := make([]InboxItemDTO, 0, len(rows))
	for _, r := range rows {
		list = append(list, toInboxItem(r))
	}
	return InboxList{List: list, Total: total, Page: page, PageSize: pageSize, UnreadCount: unread}, nil
}

// InboxSummary 汇总收件箱计数。一次按 type 分组查出未归档行的三种计数，
// 再按分类聚合；open_confirms / open_reminders 直接取对应 type 的未处理数。
func (s *Service) InboxSummary(ctx context.Context, userID string) (InboxSummary, error) {
	rows, err := s.st.CountUnarchivedByType(ctx, userID)
	if err != nil {
		return InboxSummary{}, errs.ErrInternal.WithDetail("统计收件箱失败: " + err.Error())
	}
	sum := InboxSummary{ByKind: map[string]int64{}}
	for _, r := range rows {
		sum.Unread += r.Unread
		sum.OpenTotal += r.Open
		sum.ByKind[KindOf(r.Type)] += r.Total
		switch r.Type {
		case TypeConfirmRequired:
			sum.OpenConfirms = r.Open
		case TypeReminderDue:
			sum.OpenReminders = r.Open
		}
	}
	return sum, nil
}

// InboxMarkRead 标记一条为已读并返回最新状态。重复标记幂等。
func (s *Service) InboxMarkRead(ctx context.Context, userID, id string) (InboxItemDTO, error) {
	if _, err := s.st.MarkRead(ctx, userID, id, s.now().UTC()); err != nil {
		return InboxItemDTO{}, errs.ErrInternal.WithDetail("标记已读失败: " + err.Error())
	}
	return s.readBack(ctx, userID, id)
}

// InboxMarkAllRead 把收件箱内（未归档）全部未读置为已读。幂等。
func (s *Service) InboxMarkAllRead(ctx context.Context, userID string) error {
	if _, err := s.st.MarkAllInboxRead(ctx, userID, s.now().UTC()); err != nil {
		return errs.ErrInternal.WithDetail("收件箱全部已读失败: " + err.Error())
	}
	return nil
}

// ArchiveInboxItem 归档一条并返回最新状态。重复归档幂等。
func (s *Service) ArchiveInboxItem(ctx context.Context, userID, id string) (InboxItemDTO, error) {
	if _, err := s.st.Archive(ctx, userID, id, s.now().UTC()); err != nil {
		return InboxItemDTO{}, errs.ErrInternal.WithDetail("归档失败: " + err.Error())
	}
	return s.readBack(ctx, userID, id)
}

// RestoreInboxItem 把已归档的通知移回收件箱并返回最新状态。未归档的幂等原样返回。
func (s *Service) RestoreInboxItem(ctx context.Context, userID, id string) (InboxItemDTO, error) {
	if _, err := s.st.Restore(ctx, userID, id); err != nil {
		return InboxItemDTO{}, errs.ErrInternal.WithDetail("移回收件箱失败: " + err.Error())
	}
	return s.readBack(ctx, userID, id)
}

// ArchiveAllInbox 按筛选批量归档。未处理的待确认与提醒不归档（口径在
// store 层的 NOT 条件里，服务层与入口绕不过去）。
func (s *Service) ArchiveAllInbox(ctx context.Context, userID string, f InboxFilter) (ArchiveAllResult, error) {
	n, err := s.st.ArchiveAll(ctx, userID, f, s.now().UTC())
	if err != nil {
		return ArchiveAllResult{}, errs.ErrInternal.WithDetail("批量归档失败: " + err.Error())
	}
	return ArchiveAllResult{ArchivedCount: n}, nil
}

// readBack 重新读一条通知换算成收件箱项；不存在按 404（别人的通知同口径）。
func (s *Service) readBack(ctx context.Context, userID, id string) (InboxItemDTO, error) {
	n, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return InboxItemDTO{}, errs.ErrInternal.WithDetail("读取通知失败: " + err.Error())
	}
	if n == nil {
		return InboxItemDTO{}, errNotificationNotFound
	}
	return toInboxItem(*n), nil
}

// ActOnInboxItem 执行动作并返回执行后的最新状态。分发按 type：提醒 → 待办
// 网关（complete / snooze），待确认 → 确认网关（approve / reject），其余
// 类型没有动作。对方模块的业务错误原样透传；成功后把这条置 resolved_at +
// resolution（推迟按 dismissed 收口——到点会再来一条新的提醒）。
func (s *Service) ActOnInboxItem(ctx context.Context, userID, id string, req ActRequest) (InboxItemDTO, error) {
	n, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return InboxItemDTO{}, errs.ErrInternal.WithDetail("查询通知失败: " + err.Error())
	}
	if n == nil {
		return InboxItemDTO{}, errNotificationNotFound
	}
	if n.ResolvedAt != nil {
		return InboxItemDTO{}, errInboxAlreadyResolved
	}

	var resolution string
	switch n.Type {
	case TypeReminderDue:
		resolution, err = s.actReminder(ctx, userID, n, req)
	case TypeConfirmRequired:
		resolution, err = s.actConfirm(ctx, userID, n, req)
	default:
		return InboxItemDTO{}, errInboxNoAction
	}
	if err != nil {
		return InboxItemDTO{}, err
	}
	// 收口后重读：拿带 resolved_at / resolution 的最新状态返回
	if _, err := s.st.Resolve(ctx, userID, id, s.now().UTC(), resolution); err != nil {
		return InboxItemDTO{}, errs.ErrInternal.WithDetail("记录处理结论失败: " + err.Error())
	}
	return s.readBack(ctx, userID, id)
}

// actReminder 提醒动作：complete 把待办标完成；snooze 推迟提醒（缺省 60
// 分钟，1-1440 之外按参数错误拒绝）。返回该动作对应的处理结论。
func (s *Service) actReminder(ctx context.Context, userID string, n *Notification, req ActRequest) (string, error) {
	switch req.Action {
	case InboxActionComplete, InboxActionSnooze:
	default:
		return "", errInvalidNotification.WithUserMsg("提醒只支持 complete 与 snooze 动作")
	}
	taskID := dataString(n.Data, "task_id")
	if taskID == "" {
		return "", errInboxNoAction.WithDetail("data 缺 task_id，无法定位待办")
	}
	if s.reminders == nil {
		return "", errs.ErrServiceDirty.WithDetail("待办服务未接线")
	}
	if req.Action == InboxActionComplete {
		if err := s.reminders.CompleteTask(ctx, userID, taskID); err != nil {
			return "", err
		}
		return ResolutionDone, nil
	}
	minutes := snoozeMinutesDefault
	if req.SnoozeMinutes != nil {
		minutes = *req.SnoozeMinutes
		if minutes < 1 || minutes > snoozeMinutesMax {
			return "", errInvalidNotification.WithUserMsg("snooze_minutes 只接受 1 到 1440 的整数（缺省 60）")
		}
	}
	if err := s.reminders.SnoozeReminder(ctx, userID, taskID, minutes); err != nil {
		return "", err
	}
	// 推迟按 dismissed 收口：待办的提醒时间已推后，到点投递的是新的一条
	return ResolutionDismissed, nil
}

// actConfirm 待确认动作：approve / reject 转交对话模块的工具确认。确认网关
// 未接线（对话侧任务未完成）时给出可理解的提示而不是裸错误；接线后的业务
// 错误（确认已过期、已被处理等）原样透传。
func (s *Service) actConfirm(ctx context.Context, userID string, n *Notification, req ActRequest) (string, error) {
	switch req.Action {
	case InboxActionApprove, InboxActionReject:
	default:
		return "", errInvalidNotification.WithUserMsg("待确认只支持 approve 与 reject 动作")
	}
	conversationID := dataString(n.Data, "conversation_id")
	callID := dataString(n.Data, "call_id")
	if conversationID == "" || callID == "" {
		return "", errInboxNoAction.WithDetail("data 缺 conversation_id/call_id，无法定位待确认操作")
	}
	if s.confirms == nil {
		return "", errInboxConfirmUnwired
	}
	if err := s.confirms.Confirm(ctx, userID, conversationID, callID, req.Action == InboxActionApprove); err != nil {
		return "", err
	}
	if req.Action == InboxActionApprove {
		return ResolutionApproved, nil
	}
	return ResolutionRejected, nil
}

// ---- HTTP 层（路由在 handler.go 的 Mount 里挂）----

// inboxFilterOf 解析 kind / state / type 三个查询或请求体筛选，取值非法
// 返回参数错误。kind 与 state 是封闭枚举，type 是开放字符串。
func inboxFilterOf(c *gin.Context, kind, state, typ string) (InboxFilter, bool) {
	if kind != "" && !validInboxKind(kind) {
		resp.AbortErr(c, errInvalidNotification.WithUserMsg("kind 只接受 reminder、confirm、automation、feed、notice"))
		return InboxFilter{}, false
	}
	if state != "" && !validInboxState(state) {
		resp.AbortErr(c, errInvalidNotification.WithUserMsg("state 只接受 open、resolved、archived"))
		return InboxFilter{}, false
	}
	return InboxFilter{Kind: kind, State: state, Type: typ}, true
}

// inboxList GET /inbox?kind=&state=&type=&page=&page_size=
func (h *Handler) inboxList(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	pp, err := paginate.FromQuery(c)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	f, ok := inboxFilterOf(c, c.Query("kind"), c.Query("state"), c.Query("type"))
	if !ok {
		return
	}
	result, err := h.svc.ListInbox(c.Request.Context(), userID, f, pp.Page, pp.PageSize)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// inboxSummary GET /inbox/summary
func (h *Handler) inboxSummary(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	sum, err := h.svc.InboxSummary(c.Request.Context(), userID)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, sum)
}

// inboxReadAll POST /inbox/read-all → 204
func (h *Handler) inboxReadAll(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	if err := h.svc.InboxMarkAllRead(c.Request.Context(), userID); err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// inboxArchiveAll POST /inbox/archive-all → 200 {archived_count}。请求体可省略。
func (h *Handler) inboxArchiveAll(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	var req ArchiveAllRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			resp.AbortErr(c, errInvalidNotification.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
			return
		}
	}
	f, ok := inboxFilterOf(c, req.Kind, req.State, req.Type)
	if !ok {
		return
	}
	result, err := h.svc.ArchiveAllInbox(c.Request.Context(), userID, f)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, result)
}

// inboxItemPost 处理带路径参数的单项 POST（read / archive / restore / act
// 四个动作的公共骨架：取身份 → 取 ID → 执行 → 输出）。
func (h *Handler) inboxItemPost(c *gin.Context, act func(ctx context.Context, userID, id string) (InboxItemDTO, error)) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := notificationIDOf(c)
	if !ok {
		return
	}
	item, err := act(c.Request.Context(), userID, id)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, item)
}

// inboxRead POST /inbox/:notificationId/read
func (h *Handler) inboxRead(c *gin.Context) {
	h.inboxItemPost(c, h.svc.InboxMarkRead)
}

// inboxArchive POST /inbox/:notificationId/archive
func (h *Handler) inboxArchive(c *gin.Context) {
	h.inboxItemPost(c, h.svc.ArchiveInboxItem)
}

// inboxRestore POST /inbox/:notificationId/restore
func (h *Handler) inboxRestore(c *gin.Context) {
	h.inboxItemPost(c, h.svc.RestoreInboxItem)
}

// inboxAct POST /inbox/:notificationId/act
func (h *Handler) inboxAct(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	id, ok := notificationIDOf(c)
	if !ok {
		return
	}
	var req ActRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.AbortErr(c, errInvalidNotification.WithUserMsg(validatex.BindMessage(&req, err)).WithDetail("请求体解析失败"))
		return
	}
	item, err := h.svc.ActOnInboxItem(c.Request.Context(), userID, id, req)
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	resp.OK(c, item)
}
