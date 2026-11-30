package com.poachedegg.agentmate.ui.tasks

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPage
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AgentTaskRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.SyncEvent
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 自主任务列表页状态 */
data class AgentTasksUiState(
    /** 当前状态页签 */
    val tab: AgentTaskTab = AgentTaskTab.ACTIVE,
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 下拉刷新中（旧列表保持可见） */
    val isRefreshing: Boolean = false,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val items: List<AgentTask> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 卡片步骤进度补查缓存：无条目 = 还没查到（卡片显示「准备中」） */
    val stepProgress: Map<String, TaskStepProgress> = emptyMap(),
    /** 主对话会话 ID（无会话任务的确认入口回退到主对话，与网站端同口径） */
    val mainConversationId: String? = null,
    /** 智能体 ID → 名称回显（清单缺失时界面用占位文案） */
    val agentNames: Map<String, String> = emptyMap(),
    /** 首屏失败说明，重试按钮清掉它 */
    val error: String? = null,
    /** 行内操作失败提示（翻页 / 轮询静默失败不打扰），Snackbar 展示后清除 */
    val actionError: String? = null,
    // ---- 新建表单 ----
    /** 非 null 表示新建表单打开 */
    val form: AgentTaskFormState? = null,
    /** 可派发的智能体（本人自建且允许派发） */
    val agents: List<DispatchableAgent> = emptyList(),
    val agentsLoading: Boolean = false,
    val formValidationError: AgentTaskFormError? = null,
    /** 表单提交的后端错误说明 */
    val formError: String? = null,
    val formSaving: Boolean = false,
    /** 创建成功的新任务 ID：界面导航进详情后调 consumeCreatedTaskId 清掉 */
    val createdTaskId: String? = null,
)

/**
 * 自主任务列表页 ViewModel：状态页签、分页列表、下拉刷新、进行中任务的
 * 5 秒静默轮询（由界面按 [shouldPoll] 驱动）、新建表单与提交，以及同步事件
 * `agent_task.progress` 的分发入口（事件到达即静默刷新；后端未发事件前靠轮询）。
 */
@HiltViewModel
class AgentTasksViewModel @Inject constructor(
    private val repository: AgentTaskRepository,
    private val agentRepository: AgentRepository,
    syncEventSource: SyncEventSource,
    // 无会话任务的确认入口回退到主对话（服务端对这类任务的确认卡也发在主对话）
    private val mainConversationCache: com.poachedegg.agentmate.ui.main.MainConversationCache,
) : ViewModel() {

    private val _uiState = MutableStateFlow(AgentTasksUiState())
    val uiState: StateFlow<AgentTasksUiState> = _uiState.asStateFlow()

    private var loadedPages = 0

    /** 列表的数据纪元序号：切页签 / 刷新时自增，使在途结果失效 */
    private var listSeq = 0

    init {
        _uiState.update { it.copy(mainConversationId = mainConversationCache.conversationId) }
        refresh()
        loadAgents()
        observeSync(syncEventSource)
    }

    /** 同步事件分发入口：`agent_task.progress` 到达即静默刷新当前页签 */
    private fun observeSync(syncEventSource: SyncEventSource) {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                if (event is SyncEvent.AgentTaskProgress) silentRefresh()
            }
        }
    }

    // ---- 页签与列表 ----

    fun selectTab(tab: AgentTaskTab) {
        if (_uiState.value.tab == tab) return
        listSeq += 1
        _uiState.update {
            it.copy(tab = tab, isLoading = true, error = null, items = emptyList(), total = 0, hasMore = false)
        }
        loadFirstPage()
    }

    /** 首屏 / 出错重试 / 切页签：回到第一页 */
    fun refresh() {
        listSeq += 1
        _uiState.update { it.copy(isLoading = true, error = null) }
        loadFirstPage()
    }

    /** 下拉刷新：回到第一页，旧列表保持可见 */
    fun pullRefresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isRefreshing = true) }
        viewModelScope.launch {
            fetchPage(_uiState.value.tab, page = 1).fold(
                onSuccess = { page ->
                    if (seq != listSeq) {
                        _uiState.update { it.copy(isRefreshing = false) }
                        return@launch
                    }
                    applyFirstPage(page)
                    _uiState.update { it.copy(isRefreshing = false) }
                },
                onFailure = { e ->
                    if (seq != listSeq) return@launch
                    _uiState.update { it.copy(isRefreshing = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /**
     * 轮询与 `agent_task.progress` 事件共用的静默刷新：不点亮任何加载态，
     * 失败静默（不打扰下一次轮询）。
     */
    fun silentRefresh() {
        if (_uiState.value.isLoading || _uiState.value.isRefreshing) return
        val seq = listSeq
        viewModelScope.launch {
            fetchPage(_uiState.value.tab, page = 1).fold(
                onSuccess = { page ->
                    if (seq != listSeq) return@launch
                    applyFirstPage(page)
                    // 进行中任务的步骤在变：这一轮强制重取它们的进度，其余条目仍走缓存
                    prefetchSteps(page.items, refreshActiveOnly = true)
                },
                onFailure = { _ -> Unit },
            )
        }
    }

    private fun loadFirstPage() {
        val seq = listSeq
        viewModelScope.launch {
            fetchPage(_uiState.value.tab, page = 1).fold(
                onSuccess = { page ->
                    if (seq != listSeq) return@launch
                    applyFirstPage(page)
                },
                onFailure = { e ->
                    if (seq != listSeq) return@launch
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    private fun applyFirstPage(page: AgentTaskPage) {
        loadedPages = 1
        _uiState.update {
            it.copy(
                isLoading = false,
                items = page.items,
                total = page.total,
                hasMore = page.items.size < page.total,
            )
        }
        prefetchSteps(page.items, refreshActiveOnly = false)
    }

    /** 加载更多（列表尾部的「加载更多」按钮） */
    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoading || s.isLoadingMore) return
        val seq = listSeq
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            fetchPage(s.tab, page = loadedPages + 1).fold(
                onSuccess = { page ->
                    if (seq != listSeq) {
                        _uiState.update { it.copy(isLoadingMore = false) }
                        return@launch
                    }
                    loadedPages += 1
                    _uiState.update {
                        val merged = appendUniqueTasks(it.items, page.items)
                        it.copy(
                            items = merged,
                            total = page.total,
                            hasMore = merged.size < page.total && page.items.isNotEmpty(),
                            isLoadingMore = false,
                        )
                    }
                    prefetchSteps(page.items, refreshActiveOnly = false)
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoadingMore = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /**
     * 拉一个页签的一页。「进行中」页签覆盖 queued + running 两个状态，契约
     * 一次只收一个状态值，各拉一页后按创建时间倒序合并（total 是两者之和）。
     */
    private suspend fun fetchPage(tab: AgentTaskTab, page: Int): Result<AgentTaskPage> {
        val statuses = statusesOfTab(tab)
        return if (statuses.size == 1) {
            repository.list(status = statuses[0].wire, page = page, pageSize = PAGE_SIZE)
        } else {
            mergeStatusPages(statuses, page)
        }
    }

    private suspend fun mergeStatusPages(
        statuses: List<AgentTaskStatus>,
        page: Int,
    ): Result<AgentTaskPage> {
        val results = statuses.map { status ->
            repository.list(status = status.wire, page = page, pageSize = PAGE_SIZE)
        }
        val firstFailure = results.firstOrNull { it.isFailure }
        if (firstFailure != null) return firstFailure
        val pages = results.mapNotNull { it.getOrNull() }
        val merged = sortTasksNewestFirst(pages.flatMap { it.items })
        return Result.success(
            AgentTaskPage(
                items = merged,
                total = pages.sumOf { it.total },
                page = page,
                pageSize = PAGE_SIZE,
            ),
        )
    }

    /**
     * 卡片步骤进度补查（口径对齐网站端）：列表接口不带步骤，逐条补查。
     * [refreshActiveOnly] = true 时只重取进行中的任务（轮询路径），其余条目
     * 走缓存；补查失败静默，卡片先不显示步骤进度，下次刷新再试。
     */
    private fun prefetchSteps(tasks: List<AgentTask>, refreshActiveOnly: Boolean) {
        val seq = listSeq
        viewModelScope.launch {
            tasks.forEach { task ->
                if (seq != listSeq) return@launch
                if (refreshActiveOnly && !isTaskActive(task.status)) return@forEach
                if (!refreshActiveOnly && _uiState.value.stepProgress.containsKey(task.id)) return@forEach
                repository.steps(task.id).fold(
                    onSuccess = { steps ->
                        if (seq != listSeq) return@launch
                        val progress = stepProgressOf(steps) ?: return@fold
                        _uiState.update {
                            it.copy(stepProgress = it.stepProgress + (task.id to progress))
                        }
                    },
                    onFailure = { _ -> Unit },
                )
            }
        }
    }

    // ---- 新建表单 ----

    fun openCreate() {
        _uiState.update {
            it.copy(form = AgentTaskFormState(), formValidationError = null, formError = null)
        }
    }

    fun dismissForm() {
        if (_uiState.value.formSaving) return
        _uiState.update { it.copy(form = null, formValidationError = null, formError = null) }
    }

    fun updateForm(transform: (AgentTaskFormState) -> AgentTaskFormState) {
        _uiState.update {
            val form = it.form ?: return@update it
            it.copy(form = transform(form), formValidationError = null)
        }
    }

    fun selectAgent(id: String, name: String) {
        updateForm { it.copy(agentId = id, agentName = name) }
    }

    /** 保存：先前置校验，通过后提交；成功关表单并让界面进详情 */
    fun saveForm() {
        val form = _uiState.value.form ?: return
        if (_uiState.value.formSaving) return
        val validationError = validateAgentTaskForm(form)
        if (validationError != null) {
            _uiState.update { it.copy(formValidationError = validationError) }
            return
        }
        _uiState.update { it.copy(formSaving = true, formError = null) }
        viewModelScope.launch {
            repository.create(toAgentTaskCreateInput(form)).fold(
                onSuccess = { task ->
                    _uiState.update {
                        it.copy(
                            formSaving = false,
                            form = null,
                            formValidationError = null,
                            formError = null,
                            createdTaskId = task.id,
                        )
                    }
                    // 新任务落在「进行中」页签：当前不在该页签就切过去
                    if (tabOfStatus(task.status) != _uiState.value.tab) {
                        selectTab(AgentTaskTab.ACTIVE)
                    } else {
                        silentRefresh()
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(formSaving = false, formError = e.message ?: "") }
                },
            )
        }
    }

    /** 界面消费掉「创建成功」后回调清除，避免返回列表时重复导航 */
    fun consumeCreatedTaskId() {
        _uiState.update { it.copy(createdTaskId = null) }
    }

    /** 取智能体清单：表单下拉只列本人自建且允许派发的；名称映射供卡片回显 */
    private fun loadAgents() {
        if (_uiState.value.agentsLoading || _uiState.value.agents.isNotEmpty()) return
        _uiState.update { it.copy(agentsLoading = true) }
        viewModelScope.launch {
            agentRepository.listAgents().fold(
                onSuccess = { agents ->
                    _uiState.update { state ->
                        state.copy(
                            agentsLoading = false,
                            agents = dispatchableAgents(
                                agents.map { own ->
                                    DispatchableAgent(
                                        id = own.id,
                                        name = own.name,
                                        isBuiltin = own.isBuiltin,
                                        allowSubagent = own.allowSubagent,
                                    )
                                },
                            ),
                            agentNames = agents.associate { it.id to it.name },
                        )
                    }
                },
                onFailure = { _ ->
                    _uiState.update { it.copy(agentsLoading = false) }
                },
            )
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }
}

/** 分页合并：按 id 去重后追加（翻页期间条目漂移会让同一项出现在相邻两页） */
fun appendUniqueTasks(existing: List<AgentTask>, fresh: List<AgentTask>): List<AgentTask> {
    val known = existing.mapTo(HashSet()) { it.id }
    return existing + fresh.filter { it.id !in known }
}

/** 任务按创建时间倒序（进行中页签合并两个状态后排序用；时间缺失的排最后） */
fun sortTasksNewestFirst(tasks: List<AgentTask>): List<AgentTask> =
    tasks.sortedWith(
        compareByDescending<AgentTask> { parseApiMillis(it.createdAt) ?: Long.MIN_VALUE }
            .thenByDescending { it.createdAt },
    )
