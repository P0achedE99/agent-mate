package com.poachedegg.agentmate.ui.automation

import androidx.annotation.StringRes
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.Automation
import com.poachedegg.agentmate.data.remote.dto.AutomationPage
import com.poachedegg.agentmate.data.remote.dto.AutomationRun
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerType
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AutomationRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 表单智能体下拉的选项（只取本人的自建智能体，内置的不可选） */
data class AgentOption(
    val id: String,
    val name: String,
)

/** 运行记录子界面（底部抽屉）的状态；automationId 为 null 表示抽屉关闭 */
data class RunsUiState(
    val automationId: String? = null,
    val automationName: String = "",
    val items: List<AutomationRun> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    val isLoading: Boolean = false,
    val isLoadingMore: Boolean = false,
    /** 抽屉内翻页失败的提示 */
    val actionError: String? = null,
    /** 「结果回到对话」开关的当前值；null 表示还没有对应自动化的数据（开关不渲染） */
    val deliverToConversation: Boolean? = null,
    /** 结果送回的会话 ID；非空时显示「发回到：…」入口 */
    val conversationId: String? = null,
    /** 开关切换在途：防连点 */
    val deliverToggling: Boolean = false,
)

/** 自动化页状态 */
data class AutomationUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 下拉刷新中（旧列表保持可见） */
    val isRefreshing: Boolean = false,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val items: List<Automation> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 首屏失败说明（三态里的失败态），重试按钮清掉它 */
    val error: String? = null,
    /** 行内操作失败提示（开关 / 手动运行 / 删除 / 翻页失败），Snackbar 展示后清除 */
    val actionError: String? = null,
    /** 操作成功提示的文案资源（启用 / 停用 / 创建 / 删除 / 已排队） */
    @StringRes val infoRes: Int? = null,
    /** 卡片的最近一次运行缓存：手动运行与运行记录首页回填，优先于列表接口的 last_run_at */
    val latestRuns: Map<String, LastRunSummary> = emptyMap(),
    /** 正在切换开关的条目：开关是受控的，切换中禁用避免连点 */
    val togglingId: String? = null,
    /** 正在手动运行的条目 */
    val runningId: String? = null,
    /** 待确认删除的自动化 */
    val deleteTarget: Automation? = null,
    val deleting: Boolean = false,
    // ---- 表单 ----
    val agents: List<AgentOption> = emptyList(),
    val agentsLoading: Boolean = false,
    /** 非 null 表示表单打开（首版只有新建） */
    val form: AutomationFormState? = null,
    val formSaving: Boolean = false,
    val formValidationError: AutomationFormError? = null,
    /** 表单提交的后端错误说明 */
    val formError: String? = null,
    /** 定时检查中（解析接口在途） */
    val scheduleChecking: Boolean = false,
    /** 定时检查失败的本地文案资源（输入 cron 不合法 / 解析不出定时） */
    @StringRes val scheduleHintRes: Int? = null,
    /** 定时检查失败的后端说明（如 503/13808 的「暂时无法解析」），优先于资源文案 */
    val scheduleHintText: String? = null,
    // ---- 运行记录抽屉 ----
    val runs: RunsUiState = RunsUiState(),
    /** 主对话 ID：判断「发回到：主对话」还是普通会话；拉取失败为 null（按普通会话显示） */
    val mainConversationId: String? = null,
)

/**
 * 自动化页 ViewModel（规划书 N16）：分页列表、下拉刷新、开关（受控，失败
 * 时状态不动并提示）、手动运行、删除、新建（定时 cron 或只跑一次 run_at）、
 * 运行记录抽屉（含「结果回到对话」开关）。智能体下拉用本人的自建智能体列表。
 */
@HiltViewModel
class AutomationViewModel @Inject constructor(
    private val repository: AutomationRepository,
    private val agentRepository: AgentRepository,
    private val conversationRepository: ConversationRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(AutomationUiState())
    val uiState: StateFlow<AutomationUiState> = _uiState.asStateFlow()

    /** 主对话 ID：判断「发回到：主对话」还是普通会话（抽屉需要时再拉取） */
    private var mainConversationId: String? = null

    private var loadedPages = 0

    /** 列表的数据纪元序号：刷新时自增，使在途翻页结果失效 */
    private var listSeq = 0

    /** 运行记录抽屉的纪元序号：开关抽屉时自增，使在途翻页结果失效 */
    private var runsSeq = 0

    init {
        refresh()
        loadAgents()
    }

    // ---- 列表 ----

    /** 首屏 / 出错重试：回到第一页 */
    fun refresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isLoading = true, error = null) }
        viewModelScope.launch {
            val result = repository.list(page = 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) return@launch
            result.fold(
                onSuccess = { page -> applyFirstPage(page) },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    /** 下拉刷新：回到第一页，旧列表保持可见 */
    fun pullRefresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isRefreshing = true) }
        viewModelScope.launch {
            val result = repository.list(page = 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) {
                _uiState.update { it.copy(isRefreshing = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    applyFirstPage(page)
                    _uiState.update { it.copy(isRefreshing = false) }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isRefreshing = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    private fun applyFirstPage(page: AutomationPage) {
        loadedPages = 1
        _uiState.update {
            it.copy(
                isLoading = false,
                items = page.items,
                total = page.total,
                hasMore = page.total > page.items.size,
            )
        }
        hydrateRunsDeliver()
    }

    /**
     * 抽屉开着而开关数据还没有着落时（对话页卡片深链直接开抽屉，列表可能
     * 还在装载），从列表首条匹配项回填「结果回到对话」的开关与目标会话。
     */
    private fun hydrateRunsDeliver() {
        _uiState.update { state ->
            val runsId = state.runs.automationId ?: return@update state
            if (state.runs.deliverToConversation != null) return@update state
            val item = state.items.firstOrNull { it.id == runsId } ?: return@update state
            state.copy(
                runs = state.runs.copy(
                    deliverToConversation = item.deliverToConversation,
                    conversationId = item.conversationId,
                ),
            )
        }
    }

    /** 加载更多（列表尾部的「加载更多」按钮） */
    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoading || s.isLoadingMore) return
        val seq = listSeq
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            val result = repository.list(page = loadedPages + 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) {
                _uiState.update { it.copy(isLoadingMore = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    loadedPages += 1
                    _uiState.update {
                        val merged = appendUnique(it.items, page.items) { item -> item.id }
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

    // ---- 开关 ----

    /**
     * 启用 / 停用：开关是受控的（没有乐观更新），失败时界面状态本来就没动，
     * 等价回滚，只提示后端返回的中文说明。
     */
    fun toggleEnabled(item: Automation, enabled: Boolean) {
        if (_uiState.value.togglingId != null) return
        _uiState.update { it.copy(togglingId = item.id) }
        viewModelScope.launch {
            repository.toggle(item.id, enabled).fold(
                onSuccess = { updated ->
                    _uiState.update { state ->
                        state.copy(
                            togglingId = null,
                            infoRes = if (enabled) R.string.automations_enabled_toast else R.string.automations_disabled_toast,
                            items = state.items.map { if (it.id == updated.id) updated else it },
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(togglingId = null, actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 手动运行 ----

    /** 立即运行：成功给轻提示并把排队记录顶到「最近一次运行」；失败提示业务错误（含每小时上限） */
    fun runNow(item: Automation) {
        if (_uiState.value.runningId != null) return
        _uiState.update { it.copy(runningId = item.id) }
        viewModelScope.launch {
            repository.run(item.id).fold(
                onSuccess = { run ->
                    _uiState.update { state ->
                        state.copy(
                            runningId = null,
                            infoRes = R.string.automations_run_queued_toast,
                            latestRuns = state.latestRuns + (item.id to lastRunSummaryOf(run)),
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(runningId = null, actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 删除 ----

    fun requestDelete(item: Automation) {
        _uiState.update { it.copy(deleteTarget = item) }
    }

    fun dismissDelete() {
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleteTarget = null) }
    }

    fun confirmDelete() {
        val target = _uiState.value.deleteTarget ?: return
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleting = true) }
        viewModelScope.launch {
            repository.delete(target.id).fold(
                onSuccess = {
                    _uiState.update { state ->
                        state.copy(
                            deleting = false,
                            deleteTarget = null,
                            infoRes = R.string.automations_deleted_toast,
                            items = state.items.filterNot { it.id == target.id },
                            total = (state.total - 1).coerceAtLeast(0),
                            latestRuns = state.latestRuns - target.id,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(deleting = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 表单 ----

    fun openCreate() {
        _uiState.update {
            it.copy(
                form = AutomationFormState(),
                formValidationError = null,
                formError = null,
                scheduleHintRes = null,
                scheduleHintText = null,
                scheduleChecking = false,
            )
        }
    }

    fun dismissForm() {
        if (_uiState.value.formSaving || _uiState.value.scheduleChecking) return
        _uiState.update { it.copy(form = null, formValidationError = null, formError = null, scheduleHintRes = null, scheduleHintText = null) }
    }

    fun updateForm(transform: (AutomationFormState) -> AutomationFormState) {
        _uiState.update {
            val form = it.form ?: return@update it
            it.copy(form = transform(form), formValidationError = null)
        }
    }

    fun selectAgent(option: AgentOption) {
        updateForm { it.copy(agentId = option.id, agentName = option.name) }
    }

    fun clearInfo() {
        _uiState.update { it.copy(infoRes = null) }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    /**
     * 检查定时：输入是 cron 形状的走本地校验；否则调解析接口
     * （失焦与「检查」按钮共用）。解析不出 cron 时提示换种说法。
     */
    fun checkSchedule() {
        val form = _uiState.value.form ?: return
        val text = form.scheduleInput.trim()
        if (text.isEmpty() || _uiState.value.scheduleChecking) return
        _uiState.update { it.copy(scheduleHintRes = null, scheduleHintText = null) }
        if (isCronShaped(text)) {
            val valid = isCronExpression(text) && validateCron(text) == null
            _uiState.update {
                it.copy(
                    scheduleChecking = false,
                    scheduleHintRes = if (valid) null else R.string.automations_error_schedule_invalid,
                    form = it.form?.withResolvedCron(if (valid) text else null),
                )
            }
            return
        }
        _uiState.update { it.copy(scheduleChecking = true) }
        viewModelScope.launch {
            repository.parse(text).fold(
                onSuccess = { draft ->
                    _uiState.update {
                        // 解析不出对应触发器的时间规则（schedule 无 cron / once 无 run_at）才提示换说法；
                        // once 草稿同时切表单到「只跑一次」并预填日期时间
                        val missing = if (draft.triggerType == AutomationTriggerType.ONCE) {
                            draft.runAt == null
                        } else {
                            draft.cron == null
                        }
                        it.copy(
                            scheduleChecking = false,
                            scheduleHintRes = if (missing) R.string.automations_parse_no_schedule else null,
                            scheduleHintText = null,
                            form = it.form?.withResolvedDraft(draft),
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update {
                        it.copy(
                            scheduleChecking = false,
                            // 原文保留在输入框里；说明用后端中文（如 13808），兜底本地文案
                            scheduleHintText = e.message?.takeIf { msg -> msg.isNotBlank() },
                            scheduleHintRes = R.string.automations_parse_failed,
                        )
                    }
                },
            )
        }
    }

    fun clearScheduleHint() {
        _uiState.update { it.copy(scheduleHintRes = null, scheduleHintText = null) }
    }

    /** 保存（新建）：先前置校验，通过后提交；后端错误保留表单原样提示 */
    fun saveForm() {
        val form = _uiState.value.form ?: return
        if (_uiState.value.formSaving) return
        val validationError = validateAutomationForm(form)
        if (validationError != null) {
            _uiState.update { it.copy(formValidationError = validationError) }
            return
        }
        _uiState.update { it.copy(formSaving = true, formError = null) }
        viewModelScope.launch {
            repository.create(toAutomationCreateInput(form)).fold(
                onSuccess = { _ ->
                    _uiState.update {
                        it.copy(
                            formSaving = false,
                            form = null,
                            formValidationError = null,
                            formError = null,
                            scheduleHintRes = null,
                            scheduleHintText = null,
                            infoRes = R.string.automations_created_toast,
                        )
                    }
                    // 服务端有自己的排序（定时按下次运行时间），新建后整页重拉更可靠
                    refresh()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(formSaving = false, formError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 智能体下拉 ----

    /** 只取本人的自建智能体；失败不阻塞表单（校验会拦住空选项） */
    private fun loadAgents() {
        _uiState.update { it.copy(agentsLoading = true) }
        viewModelScope.launch {
            agentRepository.listAgents().fold(
                onSuccess = { agents ->
                    _uiState.update { state ->
                        state.copy(
                            agentsLoading = false,
                            agents = agents.filter { own -> !own.isBuiltin }.map { own -> AgentOption(own.id, own.name) },
                        )
                    }
                },
                onFailure = { _ ->
                    _uiState.update { it.copy(agentsLoading = false) }
                },
            )
        }
    }

    // ---- 运行记录抽屉 ----

    fun openRuns(item: Automation) {
        openRunsById(automationId = item.id, automationName = item.name)
    }

    /**
     * 按 ID 打开运行记录抽屉：对话页 automation_run 卡的「查看运行记录」
     * 直接落到对应自动化（名称只用于抽屉标题回显）；「结果回到对话」的
     * 开关数据优先取列表里已有的条目，列表还没装载就等首屏回填。
     */
    fun openRunsById(automationId: String, automationName: String) {
        val seq = ++runsSeq
        val known = _uiState.value.items.firstOrNull { it.id == automationId }
        _uiState.update {
            it.copy(
                runs = RunsUiState(
                    automationId = automationId,
                    automationName = automationName.ifBlank { known?.name.orEmpty() },
                    isLoading = true,
                    deliverToConversation = known?.deliverToConversation,
                    conversationId = known?.conversationId,
                ),
            )
        }
        ensureMainConversationId(automationId)
        viewModelScope.launch {
            val result = repository.listRuns(automationId, page = 1, pageSize = PAGE_SIZE)
            if (seq != runsSeq) return@launch
            result.fold(
                onSuccess = { page ->
                    _uiState.update { state ->
                        // 最新一条回填卡片「最近一次运行」，状态徽标随之准确
                        val latest = page.items.firstOrNull()?.let(::lastRunSummaryOf)
                        state.copy(
                            runs = state.runs.copy(
                                isLoading = false,
                                items = page.items,
                                total = page.total,
                                hasMore = page.total > page.items.size,
                                actionError = null,
                            ),
                            latestRuns = if (latest != null) state.latestRuns + (automationId to latest) else state.latestRuns,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update {
                        it.copy(runs = it.runs.copy(isLoading = false, actionError = e.message ?: ""))
                    }
                },
            )
        }
    }

    /** 抽屉需要展示「发回到：主对话 / 会话」时才取主对话 ID（失败静默，按普通会话显示） */
    private fun ensureMainConversationId(automationId: String) {
        if (_uiState.value.items.firstOrNull { it.id == automationId }?.conversationId == null &&
            _uiState.value.runs.conversationId == null
        ) {
            return
        }
        if (mainConversationId != null) return
        viewModelScope.launch {
            conversationRepository.getMainConversation().fold(
                onSuccess = { main ->
                    mainConversationId = main.id
                    _uiState.update { it.copy(mainConversationId = main.id) }
                },
                onFailure = { _ -> Unit },
            )
        }
    }

    /**
     * 「结果回到对话」开关（抽屉内，切换即 PATCH deliver_to_conversation）：
     * 受控开关，失败状态不动并提示，成功后同步列表条目与抽屉状态。
     */
    fun setDeliverToConversation(enabled: Boolean) {
        val runs = _uiState.value.runs
        val automationId = runs.automationId ?: return
        if (runs.deliverToggling || runs.deliverToConversation == null) return
        _uiState.update { it.copy(runs = it.runs.copy(deliverToggling = true)) }
        viewModelScope.launch {
            repository.update(automationId, deliverToConversation = enabled).fold(
                onSuccess = { updated ->
                    _uiState.update { state ->
                        state.copy(
                            runs = state.runs.copy(
                                deliverToggling = false,
                                deliverToConversation = updated.deliverToConversation,
                            ),
                            infoRes = if (enabled) {
                                R.string.automations_deliver_on_toast
                            } else {
                                R.string.automations_deliver_off_toast
                            },
                            items = state.items.map { if (it.id == updated.id) updated else it },
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update {
                        it.copy(
                            runs = it.runs.copy(deliverToggling = false),
                            actionError = e.message ?: "",
                        )
                    }
                },
            )
        }
    }

    fun loadMoreRuns() {
        val s = _uiState.value.runs
        val automationId = s.automationId ?: return
        if (!s.hasMore || s.isLoading || s.isLoadingMore) return
        val seq = runsSeq
        val nextPage = (s.items.size + PAGE_SIZE - 1) / PAGE_SIZE + 1
        _uiState.update { it.copy(runs = it.runs.copy(isLoadingMore = true)) }
        viewModelScope.launch {
            val result = repository.listRuns(automationId, page = nextPage, pageSize = PAGE_SIZE)
            if (seq != runsSeq) return@launch
            result.fold(
                onSuccess = { page ->
                    _uiState.update { state ->
                        val merged = appendUnique(state.runs.items, page.items) { run -> run.id }
                        state.copy(
                            runs = state.runs.copy(
                                items = merged,
                                total = page.total,
                                hasMore = merged.size < page.total && page.items.isNotEmpty(),
                                isLoadingMore = false,
                            ),
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update {
                        it.copy(runs = it.runs.copy(isLoadingMore = false, actionError = e.message ?: ""))
                    }
                },
            )
        }
    }

    fun dismissRuns() {
        runsSeq += 1
        _uiState.update { it.copy(runs = RunsUiState()) }
    }

    /** 卡片展示的最近一次运行：缓存优先，缓存未就绪时先按列表接口的时间顶一下 */
    fun lastRunOf(item: Automation): LastRunSummary? {
        _uiState.value.latestRuns[item.id]?.let { return it }
        return lastRunSummaryOf(item)
    }
}
