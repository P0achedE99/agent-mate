package com.poachedegg.agentmate.ui.notifications

import androidx.annotation.StringRes
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxItem
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.data.remote.dto.InboxSummary
import com.poachedegg.agentmate.data.repository.InboxRepository
import com.poachedegg.agentmate.notifications.ExactAlarmCapability
import com.poachedegg.agentmate.notifications.NotificationDestination
import com.poachedegg.agentmate.notifications.NotificationGateStore
import com.poachedegg.agentmate.notifications.NotificationCenter
import com.poachedegg.agentmate.notifications.ReminderSnapshotStore
import com.poachedegg.agentmate.notifications.destinationFor
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 通知中心页（收件箱）状态 */
data class NotificationsUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 下拉刷新中（旧列表保持可见） */
    val isRefreshing: Boolean = false,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val items: List<InboxItem> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 首屏失败说明（三态里的失败态），重试按钮清掉它 */
    val error: String? = null,
    /** 行内操作失败的后端中文说明（Snackbar 展示后清除） */
    val actionError: String? = null,
    /** 业务码对应的固定提示（如 13905）；优先于 [actionError] 展示 */
    @StringRes val actionErrorHintRes: Int? = null,
    /** 操作成功提示的文案资源（全部已读 / 归档 / 移回等） */
    @StringRes val infoRes: Int? = null,
    /** 带数字参数的提示参数（归档条数），配合 [infoRes] 使用 */
    val infoArg: Int? = null,
    /** 当前分类页签 */
    val tab: InboxTab = InboxTab.ALL,
    /** 当前状态筛选 */
    val stateFilter: InboxState = InboxState.OPEN,
    /** 收件箱计数摘要（页签计数与角标的数据源） */
    val summary: InboxSummary? = null,
    /** 行内动作进行中的条目 ID（防双击，按钮置灰） */
    val actingId: String? = null,
    /** 「全部已读」进行中（防连点） */
    val markingAll: Boolean = false,
    /** 「归档已处理项」进行中（防连点） */
    val archivingAll: Boolean = false,
    /** POST_NOTIFICATIONS 被拒后的顶部引导 */
    val permissionGuideVisible: Boolean = false,
    /** 有带时间的待办但没有精确闹钟权限时的顶部引导 */
    val exactAlarmGuideVisible: Boolean = false,
)

/** 一次性事件：点开收件箱项后跳转 */
sealed interface NotificationsUiEvent {
    data class Open(val destination: NotificationDestination) : NotificationsUiEvent
}

/**
 * 通知中心页 ViewModel（收件箱 = 未归档的通知）：分类页签 +「待处理 / 已处理 /
 * 已归档」筛选，提醒项直接完成 / 推迟 1 小时，归档 / 移回，全部已读与归档已
 * 处理项；点击一条 = 标记已读并按跳转规则进入对应页面。摘要动作之后整份重拉
 * 校准（不做本地推算）；实时事件到达时就地插入。权限引导逻辑沿用原通知中心。
 */
@HiltViewModel
class NotificationsViewModel @Inject constructor(
    private val repository: InboxRepository,
    private val notificationCenter: NotificationCenter,
    private val gateStore: NotificationGateStore,
    private val exactAlarmCapability: ExactAlarmCapability,
    private val snapshotStore: ReminderSnapshotStore,
) : ViewModel() {

    private val _uiState = MutableStateFlow(NotificationsUiState())
    val uiState: StateFlow<NotificationsUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<NotificationsUiEvent>(extraBufferCapacity = 8)
    val events: SharedFlow<NotificationsUiEvent> = _events.asSharedFlow()

    private var loadedPages = 0

    /** 列表的数据纪元序号：切筛选 / 刷新时自增，使在途结果失效 */
    private var listSeq = 0

    /** 摘要请求的纪元序号：动作密集时只认最新一次的摘要结果 */
    private var summarySeq = 0

    init {
        refresh()
        observeLive()
        observeGuides()
    }

    // ---- 列表 ----

    /** 首屏 / 出错重试 / 切页签与筛选：回到第一页；摘要一并校准 */
    fun refresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isLoading = true, error = null) }
        loadPage(seq, page = 1, firstLoad = true)
    }

    /** 下拉刷新：回到第一页，旧列表保持可见；失败保留列表走行内提示 */
    fun pullRefresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isRefreshing = true) }
        loadPage(seq, page = 1, firstLoad = false)
    }

    /** 加载更多（列表尾部的「加载更多」按钮 / 滚动到底触发） */
    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoading || s.isLoadingMore) return
        val seq = listSeq
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            repository.list(
                kind = s.tab.kindFilter(),
                state = s.stateFilter,
                page = loadedPages + 1,
                pageSize = PAGE_SIZE,
            ).fold(
                onSuccess = { page ->
                    if (seq != listSeq) {
                        _uiState.update { it.copy(isLoadingMore = false) }
                        return@fold
                    }
                    loadedPages += 1
                    _uiState.update {
                        val merged = appendUnique(it.items, page.items)
                        it.copy(
                            items = merged,
                            total = page.total,
                            hasMore = merged.size < page.total && page.items.isNotEmpty(),
                            isLoadingMore = false,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoadingMore = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /**
     * 取一页数据。过期请求（序号落后）的成功与失败都直接丢弃，不碰任何状态——
     * 否则旧请求的失败会盖掉新请求的结果，旧成功还会清掉新请求的加载标志。
     * [firstLoad] 区分首屏与下拉刷新：只有首屏失败才换整页错误态；
     * 下拉刷新失败保留旧列表，走行内错误提示（保持可重试）。
     */
    private fun loadPage(seq: Int, page: Int, firstLoad: Boolean) {
        val filter = _uiState.value
        viewModelScope.launch {
            repository.list(
                kind = filter.tab.kindFilter(),
                state = filter.stateFilter,
                page = page,
                pageSize = PAGE_SIZE,
            ).fold(
                onSuccess = { result ->
                    if (seq != listSeq) return@fold
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            isRefreshing = false,
                            items = result.items,
                            total = result.total,
                            hasMore = result.total > result.items.size,
                            error = null,
                        )
                    }
                    refreshSummary()
                },
                onFailure = { e ->
                    if (seq != listSeq) return@fold
                    // 两条失败分支各自清干净两个标志：「首屏在途时来了一次下拉刷新
                    // 且后者失败」的序列里，isLoading 不能悬着
                    if (firstLoad) {
                        _uiState.update {
                            it.copy(isLoading = false, isRefreshing = false, error = e.message ?: "")
                        }
                    } else {
                        _uiState.update {
                            it.copy(isLoading = false, isRefreshing = false, actionError = e.message ?: "")
                        }
                    }
                },
            )
        }
    }

    /**
     * 静默重拉当前筛选：不置任何加载标志（不整页转圈、不动滚动位置），
     * 失败只走行内提示。给「动作失败后动作清单已过期」的校准用。
     */
    private fun reloadSilently() {
        val seq = ++listSeq
        val filter = _uiState.value
        viewModelScope.launch {
            repository.list(
                kind = filter.tab.kindFilter(),
                state = filter.stateFilter,
                page = 1,
                pageSize = PAGE_SIZE,
            ).fold(
                onSuccess = { result ->
                    if (seq != listSeq) return@fold
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            items = result.items,
                            total = result.total,
                            hasMore = result.total > result.items.size,
                            error = null,
                        )
                    }
                },
                onFailure = { e ->
                    if (seq != listSeq) return@fold
                    _uiState.update { it.copy(actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 页签与筛选 ----

    /** 切分类页签：回到第一页重拉（计数来自摘要，不本地推算） */
    fun setTab(tab: InboxTab) {
        if (_uiState.value.tab == tab) return
        _uiState.update { it.copy(tab = tab) }
        refresh()
    }

    /** 切状态筛选：回到第一页重拉 */
    fun setStateFilter(state: InboxState) {
        if (_uiState.value.stateFilter == state) return
        _uiState.update { it.copy(stateFilter = state) }
        refresh()
    }

    // ---- 点击：标记已读并跳转 ----

    /** 点开一条：已读（尽力而为）+ 跳转目的地（纯函数 destinationFor） */
    fun open(item: InboxItem) {
        if (!item.isRead) {
            viewModelScope.launch {
                repository.markRead(item.id).fold(
                    onSuccess = {
                        _uiState.update { state ->
                            state.copy(items = state.items.map {
                                if (it.id == item.id) it.copy(readAt = READ_LOCALLY) else it
                            })
                        }
                        notificationCenter.addUnread(-1)
                        refreshSummary()
                    },
                    onFailure = { /* 已读失败不阻断跳转；下次刷新以服务端为准 */ },
                )
            }
        }
        _events.tryEmit(NotificationsUiEvent.Open(destinationFor(item.asAppNotification())))
    }

    // ---- 行内动作：完成 / 推迟 / 归档 / 移回 ----

    /** 提醒项动作：complete 完成；snooze 推迟 1 小时（固定档位） */
    fun act(item: InboxItem, action: InboxAction) {
        val infoRes = when (action) {
            InboxAction.COMPLETE -> R.string.inbox_completed_toast
            InboxAction.SNOOZE -> R.string.inbox_snoozed_toast
            else -> null
        }
        submitItemAction(item, infoRes) {
            repository.act(
                notificationId = item.id,
                action = action,
                snoozeMinutes = if (action == InboxAction.SNOOZE) INBOX_SNOOZE_MINUTES else null,
            )
        }
    }

    /** 归档一条（幂等：重复归档原样返回；未处理的提醒与待确认只有批量归档才受保护） */
    fun archive(item: InboxItem) {
        submitItemAction(item, R.string.inbox_archived_item_toast) { repository.archive(item.id) }
    }

    /** 把已归档的条目移回收件箱 */
    fun restore(item: InboxItem) {
        submitItemAction(item, R.string.inbox_restored_toast) { repository.restore(item.id) }
    }

    /**
     * 行内动作公共流程：actingId 防双击；成功用返回的最新状态回写列表，
     * 不再匹配当前筛选（如「待处理」里被处理掉）时移除；摘要整份重拉校准。
     * 成功提示由调用方给出（act 的提示取决于动作）。
     */
    private fun submitItemAction(item: InboxItem, infoRes: Int? = null, call: suspend () -> Result<InboxItem>) {
        val state = _uiState.value
        if (state.actingId != null) return
        _uiState.update { it.copy(actingId = item.id, actionError = null, actionErrorHintRes = null) }
        viewModelScope.launch {
            call().fold(
                onSuccess = { updated ->
                    applyUpdatedItem(updated, infoRes)
                },
                onFailure = { e ->
                    val hint = (e as? ApiException)?.let { inboxActionErrorHint(it.businessCode) }
                    _uiState.update {
                        it.copy(actingId = null, actionError = e.message ?: "", actionErrorHintRes = hint)
                    }
                    // 已处理不能重复操作 / 没有可执行动作：本地的动作清单已过期，
                    // 静默重拉一次列表（不整页转圈、滚动位置不动），别让带失效
                    // 按钮的条目留在页面上
                    if (e is ApiException &&
                        (e.businessCode == INBOX_CODE_ALREADY_RESOLVED || e.businessCode == INBOX_CODE_NO_ACTION)
                    ) {
                        reloadSilently()
                    }
                },
            )
        }
    }

    /** 动作成功后的回写：匹配筛选就地替换，不匹配移除；提示与摘要校准 */
    private fun applyUpdatedItem(updated: InboxItem, infoRes: Int?) {
        _uiState.update { state ->
            val removed = !matchesInboxFilter(updated, state.tab, state.stateFilter)
            val items = if (removed) {
                state.items.filterNot { it.id == updated.id }
            } else {
                state.items.map { if (it.id == updated.id) updated else it }
            }
            state.copy(
                actingId = null,
                items = items,
                total = if (removed) (state.total - 1).coerceAtLeast(0) else state.total,
                infoRes = infoRes ?: state.infoRes,
            )
        }
        refreshSummary()
    }

    // ---- 顶部全局动作 ----

    /**
     * 全部已读（幂等接口）：列表就地置已读，不整页重拉（排序不变）。接口只
     * 动收件箱内（未归档）的通知，已归档视图里的条目不本地置已读。
     */
    fun markAllRead() {
        if (_uiState.value.markingAll) return
        _uiState.update { it.copy(markingAll = true) }
        viewModelScope.launch {
            repository.markAllRead().fold(
                onSuccess = {
                    _uiState.update { state ->
                        state.copy(
                            markingAll = false,
                            infoRes = R.string.notifications_all_read_toast,
                            items = state.items.map {
                                if (it.state != InboxState.ARCHIVED && !it.isRead) {
                                    it.copy(readAt = READ_LOCALLY)
                                } else {
                                    it
                                }
                            },
                        )
                    }
                    notificationCenter.setUnreadCount(0)
                    refreshSummary()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(markingAll = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /**
     * 归档已处理项：不传筛选——未处理的提醒与待确认由后端保护；返回归档条数
     * 后整页重拉（可归档的从当前视图消失）。
     */
    fun archiveProcessed() {
        if (_uiState.value.archivingAll) return
        _uiState.update { it.copy(archivingAll = true) }
        viewModelScope.launch {
            repository.archiveAll().fold(
                onSuccess = { count ->
                    _uiState.update {
                        it.copy(archivingAll = false, infoRes = R.string.inbox_archived_toast, infoArg = count)
                    }
                    refresh()
                    refreshSummary()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(archivingAll = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    fun clearInfo() {
        _uiState.update { it.copy(infoRes = null, infoArg = null) }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null, actionErrorHintRes = null) }
    }

    // ---- 摘要（角标与页签计数的数据源） ----

    /** 摘要整份重拉校准：动作之后都调，尽力而为（角标维持现值等下一次校准） */
    private fun refreshSummary() {
        // 动作密集时会有多个在途摘要请求：只认最新一次的结果，旧的不回写
        val seq = ++summarySeq
        viewModelScope.launch {
            repository.summary().fold(
                onSuccess = { summary ->
                    if (seq != summarySeq) return@fold
                    _uiState.update { it.copy(summary = summary) }
                    // 角标口径与铃铛一致：收件箱内（未归档）未读数
                    notificationCenter.setUnreadCount(summary.unread)
                },
                onFailure = { /* 尽力而为 */ },
            )
        }
    }

    // ---- 引导与权限 ----

    /**
     * 权限请求结果回填：授予则隐藏引导；拒绝则持久化「拒绝过」，此后不再弹
     * 系统对话框（shouldRequestNotificationPermission），只显示引导。
     */
    fun onPermissionResult(granted: Boolean, declinedBefore: Boolean) {
        if (!granted && !declinedBefore) {
            viewModelScope.launch { gateStore.markPermissionDeclined() }
        }
        _uiState.update { it.copy(permissionGuideVisible = !granted) }
    }

    /** 引导点击：界面据此打开系统设置或重新发起请求 */
    fun dismissPermissionGuide() {
        _uiState.update { it.copy(permissionGuideVisible = false) }
    }

    /** 有带时间的待办且没有精确闹钟权限时显示引导（纯函数，重点测） */
    fun shouldShowExactAlarmGuide(hasTimedReminders: Boolean, canScheduleExactAlarms: Boolean): Boolean =
        hasTimedReminders && !canScheduleExactAlarms

    // ---- 实时 ----

    private fun observeLive() {
        viewModelScope.launch {
            notificationCenter.liveNotifications.collect { incoming ->
                insertLiveNotification(incoming)
                // 到达就校准摘要：没插进当前视图的（如「已归档」视图收到新通知）
                // 也改变了各分类的计数，页签要与列表保持一致（与网站同一做法）
                refreshSummary()
            }
        }
    }

    /**
     * 实时到达的新通知插到列表最前（同 id 去重）；不匹配当前筛选
     * （如「待处理」页签收到 notice、或正看「已归档」视图）就不插入。
     */
    private fun insertLiveNotification(incoming: AppNotification): Boolean {
        var inserted = false
        _uiState.update { state ->
            if (state.items.any { it.id == incoming.id }) return@update state
            val item = inboxItemFromNotification(incoming)
            if (!matchesInboxFilter(item, state.tab, state.stateFilter)) return@update state
            inserted = true
            state.copy(items = listOf(item) + state.items, total = state.total + 1)
        }
        return inserted
    }

    private fun observeGuides() {
        viewModelScope.launch {
            gateStore.permissionDeclined.collect { declined ->
                _uiState.update { it.copy(permissionGuideVisible = it.permissionGuideVisible || declined) }
            }
        }
        viewModelScope.launch {
            val canExact = exactAlarmCapability.canScheduleExactAlarms()
            snapshotStore.snapshot.collect { snapshot ->
                _uiState.update {
                    it.copy(exactAlarmGuideVisible = shouldShowExactAlarmGuide(snapshot.isNotEmpty(), canExact))
                }
            }
        }
    }
}

/** 本地先行置已读的占位值：只用于「未读加粗」的展示判断，真实 readAt 以服务端为准 */
private const val READ_LOCALLY = "read-locally"

/** 收件箱项 → 通知视图：跳转规则 destinationFor 吃的是 AppNotification */
private fun InboxItem.asAppNotification() = AppNotification(
    id = id,
    type = type,
    title = title,
    body = body,
    data = data,
    readAt = readAt,
    createdAt = createdAt,
)

/** 分页合并：同 id 去重（刷新与翻页之间服务端列表可能位移），新页接在尾部 */
private fun appendUnique(current: List<InboxItem>, incoming: List<InboxItem>): List<InboxItem> {
    val known = current.mapTo(HashSet()) { it.id }
    return current + incoming.filterNot { it.id in known }
}
