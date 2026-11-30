package com.poachedegg.agentmate.ui.memory

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.MemoryRepository
import com.poachedegg.agentmate.model.Memory
import com.poachedegg.agentmate.model.MemorySource
import com.poachedegg.agentmate.model.MemoryStatus
import com.poachedegg.agentmate.model.MemoryType
import dagger.hilt.android.lifecycle.HiltViewModel
import java.time.OffsetDateTime
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import java.io.File
import javax.inject.Inject

/** 每页条数（与网站端一致） */
private const val PAGE_SIZE = 20

/**
 * 「全部状态」合并展示的数据源状态（契约的 status 参数没有「全部」取值，
 * 缺省只回生效中）。合并拉取三种状态后客户端分页，与网站端同一口径。
 */
private val MERGED_STATUSES = listOf(MemoryStatus.ACTIVE, MemoryStatus.DISABLED, MemoryStatus.ARCHIVED)

/** 合并拉取时单一状态的最大页数（个人记忆量级小，通常一页；只兜极端情况） */
private const val MERGE_MAX_PAGES = 20

/** 搜索防抖间隔 */
private const val SEARCH_DEBOUNCE_MS = 300L

/** 画像被手动修改、需 force 才能重新生成的业务码（409 一并按需确认处理） */
private const val PROFILE_FORCE_CODE = 11606

/** 单条记忆展开后的来源加载状态 */
sealed interface MemorySourceUi {
    data object Loading : MemorySourceUi

    data class Loaded(val source: MemorySource) : MemorySourceUi

    /** 手动新增的记忆没有来源会话，不发请求 */
    data object Manual : MemorySourceUi

    data class Failed(val message: String) : MemorySourceUi
}

/** 一次性界面事件：文案由界面层解析成资源，数量等数据由事件携带 */
sealed interface MemoryUiEvent {
    /** 清空完成，携带实际删除的条数 */
    data class Cleared(val deleted: Int) : MemoryUiEvent

    /** 导出完成，携带落盘的文件（界面交给系统分享面板） */
    data class Exported(val file: File) : MemoryUiEvent

    /** 单条修改（编辑/置顶/禁用启用）成功 */
    data object MemoryUpdated : MemoryUiEvent

    /** 用户画像更新成功（手动保存 / 重新生成，T1 用户画像） */
    data object ProfileUpdated : MemoryUiEvent
}

/** 记忆页状态 */
data class MemoryUiState(
    val isLoading: Boolean = true,
    val isLoadingMore: Boolean = false,
    val items: List<Memory> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    val error: String? = null,
    /** 记忆总开关（无设置记录时视为开启） */
    val masterEnabled: Boolean = true,
    val settingsBusy: Boolean = false,
    /** 类型筛选：null 表示全部 */
    val typeFilter: MemoryType? = null,
    /** 状态筛选：null 表示全部（合并三种状态展示） */
    val statusFilter: MemoryStatus? = null,
    /** 搜索框实时输入值 */
    val searchInput: String = "",
    /** 防抖后生效的搜索词（真正下发到接口的 q） */
    val searchQuery: String = "",
    /** 行内操作失败提示（后端中文说明），界面以 Snackbar 展示后清除 */
    val actionError: String? = null,
    /** 行内操作进行中的记忆 ID（转圈/防双击） */
    val busyMemoryId: String? = null,
    /** 清空进行中 */
    val clearing: Boolean = false,
    /** 展开详情的记忆 ID；null 表示全部收起 */
    val expandedMemoryId: String? = null,
    val sourceStates: Map<String, MemorySourceUi> = emptyMap(),
    /** 编辑提交中的记忆 ID */
    val editingMemoryId: String? = null,
    /** 编辑提交失败的后端说明（对话框内展示），成功时为 null */
    val editError: String? = null,
    /** 可选的记忆池（T1 记忆池）：全局池固定第一，后面是 isolated 自建智能体 */
    val pools: List<MemoryPool> = emptyList(),
    /** 当前记忆池的 agent_id（null = 全局池） */
    val activePoolAgentId: String? = null,
    /** 用户画像（T1 用户画像）；null = 尚未拉到 */
    val profile: com.poachedegg.agentmate.model.UserProfile? = null,
    val profileLoading: Boolean = false,
    /** 画像保存（编辑提交）进行中 */
    val profileSaving: Boolean = false,
    /** 画像重新生成进行中 */
    val regenerating: Boolean = false,
    /**
     * 重新生成被拒（409/11606：画像已被手动修改）：界面先弹确认，确认后带 force=true 重试
     */
    val profileForceConfirm: Boolean = false,
)

/**
 * 记忆页 ViewModel（N15）：筛选与搜索（300ms 防抖）、分页（「全部状态」为
 * 三种状态合并后的客户端分页）、单条置顶/禁用/编辑/删除、全部清空、
 * 导出、来源查看与总开关读写；T1 另加用户画像（读取 / 修正 / 重新生成）
 * 与记忆池切换（全局池 + isolated 自建智能体的独立池）。
 */
@HiltViewModel
class MemoryViewModel @Inject constructor(
    private val memoryRepository: MemoryRepository,
    private val agentRepository: com.poachedegg.agentmate.data.repository.AgentRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(MemoryUiState())
    val uiState: StateFlow<MemoryUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<MemoryUiEvent>(extraBufferCapacity = 4)
    val events: SharedFlow<MemoryUiEvent> = _events.asSharedFlow()

    /** 「全部状态」合并视图的完整数据源；其它筛选模式不使用 */
    private var mergedItems: List<Memory> = emptyList()

    /** 单一状态模式已加载到的页码 */
    private var loadedPages = 0

    private var searchJob: Job? = null

    init {
        refresh()
        loadPools()
        loadProfile()
    }

    /** 首屏/出错重试/单条操作成功后的重载：回到第一页并重新拉总开关 */
    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            loadSettingsQuietly()
            val result = loadFirstPage()
            _uiState.update {
                if (result == null) {
                    it.copy(isLoading = false)
                } else {
                    it.copy(isLoading = false, error = result)
                }
            }
        }
    }

    // ---- 记忆池（T1） ----

    /** 记忆池列表只拉一次：全局池固定第一，后接本人 isolated 的自建智能体 */
    private fun loadPools() {
        viewModelScope.launch {
            agentRepository.listAgents().onSuccess { agents ->
                _uiState.update { it.copy(pools = memoryPools(agents)) }
            }
            // 拉取失败不打断列表：记忆池退化为只有全局池，下次进入页面重试
        }
    }

    /** 切换记忆池：带 agent_id 重新拉列表（切回全局不带）；画像只来自全局池，不受影响 */
    fun setPool(pool: MemoryPool) {
        if (_uiState.value.activePoolAgentId == pool.queryAgentId) return
        _uiState.update { it.copy(activePoolAgentId = pool.queryAgentId) }
        reloadKeepingFilters()
    }

    /** 只拉总开关；失败不打断列表（顶栏开关保持上次值，重开页面会重试） */
    private suspend fun loadSettingsQuietly() {
        memoryRepository.getSettings().onSuccess { settings ->
            _uiState.update { it.copy(masterEnabled = settings.enabled) }
        }
    }

    /**
     * 加载第一页。返回 null 表示成功；返回字符串表示失败说明。
     * 「全部状态」走三种状态合并拉取，其余走接口分页。
     */
    private suspend fun loadFirstPage(): String? {
        val status = _uiState.value.statusFilter
        return if (status == null) {
            val failure = mergeAllStatuses()
            if (failure != null) return failure
            publishMergedSlice(1)
            null
        } else {
            val result = memoryRepository.listMemories(
                type = _uiState.value.typeFilter,
                status = status,
                q = _uiState.value.searchQuery.takeIf { it.isNotBlank() },
                agentId = _uiState.value.activePoolAgentId,
                page = 1,
                pageSize = PAGE_SIZE,
            )
            result.fold(
                onSuccess = { page ->
                    mergedItems = emptyList()
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            items = sortMemories(page.memories),
                            total = page.total,
                            hasMore = page.total > page.memories.size,
                        )
                    }
                    null
                },
                onFailure = { it.message ?: "" },
            )
        }
    }

    /**
     * 滑到底部加载下一页。合并模式从内存切片（不发请求）；
     * 单一状态模式按页码继续取。
     */
    fun loadNextPage() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoadingMore || s.isLoading) return
        if (s.statusFilter == null) {
            publishMergedSlice(s.items.size / PAGE_SIZE + 1)
            return
        }
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            val result = memoryRepository.listMemories(
                type = _uiState.value.typeFilter,
                status = _uiState.value.statusFilter,
                q = _uiState.value.searchQuery.takeIf { it.isNotBlank() },
                agentId = _uiState.value.activePoolAgentId,
                page = loadedPages + 1,
                pageSize = PAGE_SIZE,
            )
            result.fold(
                onSuccess = { page ->
                    loadedPages += 1
                    _uiState.update {
                        val known = it.items.map { m -> m.id }.toSet()
                        val fresh = sortMemories(page.memories).filterNot { m -> m.id in known }
                        it.copy(
                            items = it.items + fresh,
                            total = page.total,
                            hasMore = it.items.size + fresh.size < page.total,
                            isLoadingMore = false,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoadingMore = false, actionError = e.message) }
                },
            )
        }
    }

    /** 合并拉取三种状态（各自翻全量），成功返回 null、失败返回错误说明 */
    private suspend fun mergeAllStatuses(): String? {
        val type = _uiState.value.typeFilter
        val q = _uiState.value.searchQuery.takeIf { it.isNotBlank() }
        val parts = coroutineScope {
            MERGED_STATUSES.map { status ->
                async { fetchAllPages(status, type, q) }
            }.awaitAll()
        }
        val failed = parts.filterIsInstance<String>().firstOrNull()
        if (failed != null) return failed
        val all = parts.filterIsInstance<List<Memory>>().flatten()
        mergedItems = sortMemories(all)
        return null
    }

    /** 单一状态全量拉取（置顶在前接口已排序，这里只拼页），失败返回错误说明 */
    private suspend fun fetchAllPages(
        status: MemoryStatus,
        type: MemoryType?,
        q: String?,
    ): Any {
        val out = mutableListOf<Memory>()
        var total = 0
        for (page in 1..MERGE_MAX_PAGES) {
            val result = memoryRepository.listMemories(
                type = type,
                status = status,
                q = q,
                agentId = _uiState.value.activePoolAgentId,
                page = page,
                pageSize = PAGE_SIZE,
            )
            val data = result.getOrElse { return it.message ?: "" }
            total = data.total
            out += data.memories
            if (out.size >= total) break
        }
        // 翻页期间条目漂移会让同一记忆出现在相邻两页，按 id 去重（保留先出现的）
        return out.distinctBy { it.id }
    }

    /** 合并视图按页切片：页码越界时收敛到最后一页 */
    private fun publishMergedSlice(page: Int) {
        val totalPages = ((mergedItems.size + PAGE_SIZE - 1) / PAGE_SIZE).coerceAtLeast(1)
        val current = page.coerceIn(1, totalPages)
        val visible = mergedItems.take(current * PAGE_SIZE)
        _uiState.update {
            it.copy(
                items = visible,
                total = mergedItems.size,
                hasMore = visible.size < mergedItems.size,
            )
        }
    }

    /** 置顶在前，其余按更新时间倒序（ISO 字符串含偏移，按真实时刻比较） */
    internal fun sortMemories(list: List<Memory>): List<Memory> =
        list.sortedWith(
            compareByDescending<Memory> { it.pinned }
                .thenByDescending { updatedEpochMillis(it.updatedAt) },
        )

    private fun updatedEpochMillis(value: String): Long =
        runCatching { OffsetDateTime.parse(value).toInstant().toEpochMilli() }.getOrDefault(0L)

    // ---- 筛选与搜索 ----

    fun setTypeFilter(type: MemoryType?) {
        if (_uiState.value.typeFilter == type) return
        _uiState.update { it.copy(typeFilter = type) }
        reloadKeepingFilters()
    }

    fun setStatusFilter(status: MemoryStatus?) {
        if (_uiState.value.statusFilter == status) return
        _uiState.update { it.copy(statusFilter = status) }
        reloadKeepingFilters()
    }

    /** 搜索框输入：300ms 防抖后按新关键词回到第一页 */
    fun onSearchInputChanged(text: String) {
        _uiState.update { it.copy(searchInput = text) }
        searchJob?.cancel()
        searchJob = viewModelScope.launch {
            delay(SEARCH_DEBOUNCE_MS)
            val trimmed = text.trim()
            if (_uiState.value.searchQuery == trimmed) return@launch
            _uiState.update { it.copy(searchQuery = trimmed) }
            reloadKeepingFilters()
        }
    }

    /** 筛选/搜索变化后的重载：不转整屏 loading，保留原列表直到新数据到达 */
    private fun reloadKeepingFilters() {
        viewModelScope.launch {
            val failure = loadFirstPage()
            _uiState.update { if (failure == null) it.copy(error = null) else it.copy(error = failure) }
        }
    }

    // ---- 单条操作 ----

    /** 置顶/取消置顶 */
    fun togglePin(memory: Memory) {
        submitUpdate(memory.id) {
            memoryRepository.updateMemory(memoryId = memory.id, pinned = !memory.pinned)
        }
    }

    /** 禁用/启用：生效中改禁用，其余（归档/禁用）恢复生效 */
    fun toggleDisabled(memory: Memory) {
        val target = if (memory.status == MemoryStatus.ACTIVE) MemoryStatus.DISABLED else MemoryStatus.ACTIVE
        submitUpdate(memory.id) {
            memoryRepository.updateMemory(memoryId = memory.id, status = target)
        }
    }

    /** 编辑正文与类型；失败时列表不动，后端中文说明写进 editError 由对话框展示 */
    fun submitEdit(memoryId: String, content: String, type: MemoryType) {
        _uiState.update { it.copy(editingMemoryId = memoryId, editError = null) }
        viewModelScope.launch {
            memoryRepository.updateMemory(memoryId = memoryId, content = content, type = type)
                .onSuccess {
                    _uiState.update { it.copy(editingMemoryId = null, editError = null) }
                    _events.tryEmit(MemoryUiEvent.MemoryUpdated)
                    reloadKeepingFilters()
                }
                .onFailure { e ->
                    _uiState.update { it.copy(editingMemoryId = null, editError = e.message) }
                }
        }
    }

    /** 行内单字段更新的公共流程：成功后重载列表并提示，失败透传后端中文说明 */
    private fun submitUpdate(memoryId: String, call: suspend () -> Result<Memory>) {
        if (_uiState.value.busyMemoryId != null) return
        _uiState.update { it.copy(busyMemoryId = memoryId) }
        viewModelScope.launch {
            call()
                .onSuccess {
                    _uiState.update { it.copy(busyMemoryId = null) }
                    _events.tryEmit(MemoryUiEvent.MemoryUpdated)
                    reloadKeepingFilters()
                }
                .onFailure { e ->
                    _uiState.update { it.copy(busyMemoryId = null, actionError = e.message) }
                }
        }
    }

    fun deleteMemory(memoryId: String) {
        if (_uiState.value.busyMemoryId != null) return
        _uiState.update { it.copy(busyMemoryId = memoryId) }
        viewModelScope.launch {
            memoryRepository.deleteMemory(memoryId)
                .onSuccess {
                    _uiState.update { it.copy(busyMemoryId = null) }
                    reloadKeepingFilters()
                }
                .onFailure { e ->
                    _uiState.update { it.copy(busyMemoryId = null, actionError = e.message) }
                }
        }
    }

    /** 全部清空（二次确认由界面负责），成功后发事件带出删除条数 */
    fun clearAll() {
        if (_uiState.value.clearing) return
        _uiState.update { it.copy(clearing = true) }
        viewModelScope.launch {
            memoryRepository.clearMemories()
                .onSuccess { result ->
                    _uiState.update { it.copy(clearing = false) }
                    _events.tryEmit(MemoryUiEvent.Cleared(result.deleted))
                    reloadKeepingFilters()
                }
                .onFailure { e ->
                    _uiState.update { it.copy(clearing = false, actionError = e.message) }
                }
        }
    }

    // ---- 总开关 ----

    /** 乐观切换总开关：失败回滚并把后端说明交给 Snackbar */
    fun toggleMasterSwitch() {
        val s = _uiState.value
        if (s.settingsBusy) return
        val next = !s.masterEnabled
        _uiState.update { it.copy(settingsBusy = true, masterEnabled = next) }
        viewModelScope.launch {
            memoryRepository.updateSettings(next)
                .onSuccess { settings ->
                    _uiState.update { it.copy(settingsBusy = false, masterEnabled = settings.enabled) }
                }
                .onFailure { e ->
                    _uiState.update {
                        it.copy(settingsBusy = false, masterEnabled = !next, actionError = e.message)
                    }
                }
        }
    }

    // ---- 来源 ----

    /** 展开/收起一条记忆的详情；首次展开时拉来源 */
    fun expandMemory(memory: Memory) {
        val expanded = _uiState.value.expandedMemoryId
        if (expanded == memory.id) {
            _uiState.update { it.copy(expandedMemoryId = null) }
            return
        }
        _uiState.update { it.copy(expandedMemoryId = memory.id) }
        ensureSource(memory)
    }

    private fun ensureSource(memory: Memory) {
        if (_uiState.value.sourceStates[memory.id] != null) return
        if (memory.sourceConversationId.isNullOrBlank()) {
            _uiState.update { it.copy(sourceStates = it.sourceStates + (memory.id to MemorySourceUi.Manual)) }
            return
        }
        _uiState.update { it.copy(sourceStates = it.sourceStates + (memory.id to MemorySourceUi.Loading)) }
        viewModelScope.launch {
            memoryRepository.getMemorySource(memory.id)
                .onSuccess { source ->
                    _uiState.update {
                        it.copy(sourceStates = it.sourceStates + (memory.id to MemorySourceUi.Loaded(source)))
                    }
                }
                .onFailure { e ->
                    _uiState.update {
                        it.copy(sourceStates = it.sourceStates + (memory.id to MemorySourceUi.Failed(e.message ?: "")))
                    }
                }
        }
    }

    // ---- 用户画像（T1） ----

    /** 拉一次画像：尚未生成时 content 为空串，界面上给空态与「重新生成」入口 */
    private fun loadProfile() {
        _uiState.update { it.copy(profileLoading = true) }
        viewModelScope.launch {
            memoryRepository.getProfile()
                .onSuccess { profile ->
                    _uiState.update { it.copy(profileLoading = false, profile = profile) }
                }
                .onFailure {
                    // 失败静默：画像卡片退化为空态，不打断下面的记忆列表
                    _uiState.update { it.copy(profileLoading = false) }
                }
        }
    }

    /** 手动修正画像：成功后更新状态并提示；失败把后端说明交给 Snackbar */
    fun saveProfile(content: String) {
        if (_uiState.value.profileSaving) return
        _uiState.update { it.copy(profileSaving = true) }
        viewModelScope.launch {
            memoryRepository.updateProfile(content)
                .onSuccess { profile ->
                    _uiState.update { it.copy(profileSaving = false, profile = profile) }
                    _events.tryEmit(MemoryUiEvent.ProfileUpdated)
                }
                .onFailure { e ->
                    _uiState.update { it.copy(profileSaving = false, actionError = e.message) }
                }
        }
    }

    /**
     * 重新生成画像：source=manual 的画像默认拒绝（409/11606），置确认标记由界面
     * 弹确认，用户确认后带 force=true 重试；其余失败透出后端中文说明。
     */
    fun regenerateProfile(force: Boolean = false) {
        if (_uiState.value.regenerating) return
        _uiState.update { it.copy(regenerating = true, profileForceConfirm = false) }
        viewModelScope.launch {
            memoryRepository.regenerateProfile(force)
                .onSuccess { profile ->
                    _uiState.update { it.copy(regenerating = false, profile = profile) }
                    _events.tryEmit(MemoryUiEvent.ProfileUpdated)
                }
                .onFailure { e ->
                    val needsForce = e is com.poachedegg.agentmate.data.remote.ApiException &&
                        (e.httpStatus == 409 || e.businessCode == PROFILE_FORCE_CODE)
                    if (needsForce) {
                        _uiState.update { it.copy(regenerating = false, profileForceConfirm = true) }
                    } else {
                        _uiState.update { it.copy(regenerating = false, actionError = e.message) }
                    }
                }
        }
    }

    /** 关闭强制覆盖确认框（不覆盖） */
    fun dismissProfileForceConfirm() {
        _uiState.update { it.copy(profileForceConfirm = false) }
    }

    // ---- 导出 ----

    /** 导出生效中的记忆到 [to] 目录（界面传应用缓存目录），完成后发事件带出文件 */
    fun export(to: File) {
        if (_uiState.value.clearing) return
        viewModelScope.launch {
            memoryRepository.exportMemories(to)
                .onSuccess { file -> _events.tryEmit(MemoryUiEvent.Exported(file)) }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    /** 关闭编辑对话框时清掉上一次的失败说明 */
    fun clearEditError() {
        _uiState.update { it.copy(editError = null) }
    }
}
