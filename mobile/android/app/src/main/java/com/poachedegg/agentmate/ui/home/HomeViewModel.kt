package com.poachedegg.agentmate.ui.home

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.SyncEvent
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 列表过滤维度：全部（未归档）/ 置顶 / 归档；文件夹是独立维度（可叠加） */
enum class SessionFilter { ALL, PINNED, ARCHIVED }

data class HomeUiState(
    /** 接口返回顺序展示：置顶在前，其余按最近消息时间倒序；客户端不重排 */
    val conversations: List<Conversation> = emptyList(),
    val folders: List<Folder> = emptyList(),
    val activeFolderId: String? = null,
    val filter: SessionFilter = SessionFilter.ALL,
    val searchQuery: String = "",
    val isLoading: Boolean = false,
    val isLoadingMore: Boolean = false,
    val hasMore: Boolean = false,
    val error: String? = null,
    val actionError: String? = null,
    val selectionMode: Boolean = false,
    val selectedIds: Set<String> = emptySet(),
    val agents: List<Agent> = emptyList(),
    val agentsLoading: Boolean = false,
    /** 选中的带变量智能体：先弹变量表单再建会话 */
    val pendingVariablesAgent: Agent? = null,
    /** 主对话 id（列表已把它排除，入口卡片的选中判定要用） */
    val mainConversationId: String? = null,
    /** 最近一次进入的会话（入口卡片/列表点击/新建）：入口卡片选中态的依据 */
    val activeConversationId: String? = null,
    /** 列表为空但服务端第一页里只有主对话：空态文案换成「还没有其它对话」 */
    val onlyMainConversation: Boolean = false,
    /** 离线只读态（离线缓存）：列表显示的是缓存的最近会话，顶部给提示条 */
    val isOffline: Boolean = false,
    /** 离线原因：true=有网但连不上服务器（提示加「重试」）；false=真断网 */
    val offlineServerUnreachable: Boolean = false,
)

/** 一次性界面事件 */
sealed interface HomeUiEvent {
    /** 新会话创建成功，跳转对话页 */
    data class OpenConversation(val conversationId: String) : HomeUiEvent
}

/**
 * 主对话从普通列表的数据层排除（不只是不渲染）：主对话只从顶部入口卡片进，
 * 会话列表的刷新、翻页合并、同步 patch 都走这个过滤，保证列表里永远没有主对话行。
 */
internal fun excludeMainConversations(conversations: List<Conversation>): List<Conversation> =
    conversations.filterNot { it.isMain }

/** 主对话入口卡片的选中判定：卡片知道主对话 id 且当前正在看它时为选中态 */
internal fun isMainEntrySelected(mainConversationId: String?, activeConversationId: String?): Boolean =
    mainConversationId != null && mainConversationId == activeConversationId

/**
 * 会话列表 ViewModel：分页、搜索防抖、置顶/归档/文件夹过滤、会话增删改、
 * 多选批量删除（E2）、文件夹管理（E3）、新建会话选智能体、同步通道联动。
 */
@HiltViewModel
class HomeViewModel @Inject constructor(
    private val conversationRepository: ConversationRepository,
    private val agentRepository: AgentRepository,
    private val syncChannelManager: SyncChannelManager,
    // 离线感知读取（生产注入仓库自身；手工构造默认直通适配器，既有单测不感知缓存）
    private val offlineConversations: com.poachedegg.agentmate.data.repository.OfflineConversationRepository =
        com.poachedegg.agentmate.data.repository.PassthroughOfflineConversationRepository(conversationRepository),
    // 离线模式的单一事实来源（手工构造默认恒在线）：断网/恢复的页面表现都从它出发
    private val offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
        com.poachedegg.agentmate.data.network.AlwaysOnlineOfflineMode,
    // 本地媒体（对话图片/视频）：本机发起删除会话时直接删文件，不等同步事件回声
    // （手工构造默认空实现，既有单测不感知）
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(HomeUiState())
    val uiState: StateFlow<HomeUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<HomeUiEvent>(extraBufferCapacity = 4)
    val events: SharedFlow<HomeUiEvent> = _events.asSharedFlow()

    /** 主对话入口打开中：界面据此给入口卡片转圈并防连点 */
    private val _mainOpening = MutableStateFlow(false)

    /** 回顶信号：单调递增计数；列表首条因新建会话或刷新而变化时 +1，界面据此 scrollToItem(0) */
    private val _scrollToTop = MutableStateFlow(0)
    val scrollToTop: StateFlow<Int> = _scrollToTop.asStateFlow()

    private val queryFlow = MutableStateFlow("")
    private var page = 1
    private var loadingMore = false
    /** 刷新任务句柄：新刷新取消旧刷新，慢的旧结果不会覆盖新的搜索词 */
    private var refreshJob: Job? = null
    /** 「多选整理」入口的一次性保护：进入页面后的首次刷新不把多选态冲掉 */
    private var stickySelectionOnce = false

    init {
        refresh()
        loadFolders()
        observeSync()
        // 离线模式联动：断网时挂提示并按 id 合入缓存的最近会话（保证显示的是
        // 缓存里最近的列表），恢复在线时清提示并静默刷新覆盖缓存。drop(1) 跳过
        // 初值：冷启动的离线态由 doRefresh 的快速路径处理，这里只响应「变化」。
        viewModelScope.launch {
            offlineMode.active.drop(1).collect { offline ->
                if (offline) {
                    if (offlineMode.networkLost.value) {
                        // 真断网：按 id 合入缓存的最近会话
                        mergeCachedConversations()
                    } else {
                        // 恢复态：先走一次网络刷新（仓库层短超时），成功即解除恢复态
                        refreshSilently()
                    }
                    _uiState.update {
                        it.copy(isOffline = true, offlineServerUnreachable = !offlineMode.networkLost.value)
                    }
                } else if (_uiState.value.isOffline) {
                    _uiState.update { it.copy(isOffline = false, offlineServerUnreachable = false) }
                    refreshSilently()
                }
            }
        }
        // 关键词搜索防抖：停止输入 300ms 后再请求
        viewModelScope.launch {
            queryFlow.collectLatest { query ->
                if (query == _uiState.value.searchQuery) return@collectLatest
                delay(SEARCH_DEBOUNCE_MS)
                _uiState.update { it.copy(searchQuery = query) }
                refresh()
            }
        }
    }

    fun refresh() {
        refreshJob?.cancel()
        refreshJob = doRefresh(silent = false)
    }

    /** 同步联动用的静默刷新：不闪加载视图、不打断用户当前看到的列表 */
    internal fun refreshSilently() {
        refreshJob?.cancel()
        refreshJob = doRefresh(silent = true)
    }

    /** 断网时的数据来源：缓存的最近会话按 id 合入当前列表（fresh 覆盖同 id，主对话排除在外） */
    private suspend fun mergeCachedConversations() {
        val cached = offlineConversations.readCachedConversations(
            pinned = null,
            archived = false,
            folderId = null,
            search = null,
        ) ?: return
        val visible = excludeMainConversations(cached.conversations)
        _uiState.update { st ->
            val byId = visible.associateBy { it.id }
            val merged = st.conversations.map { byId[it.id] ?: it } +
                visible.filterNot { v -> st.conversations.any { it.id == v.id } }
            st.copy(
                conversations = merged,
                isLoading = false,
                isOffline = true,
                offlineServerUnreachable = !offlineMode.networkLost.value,
                mainConversationId = cached.conversations.firstOrNull { c -> c.isMain }?.id
                    ?: st.mainConversationId,
            )
        }
    }

    private fun doRefresh(silent: Boolean) = viewModelScope.launch {
        if (!silent) _uiState.update { it.copy(isLoading = true, error = null) }
        val s = _uiState.value
        val search = s.searchQuery.takeIf { it.isNotBlank() }
        val pinned = if (s.filter == SessionFilter.PINNED) true else null
        val archived = s.filter == SessionFilter.ARCHIVED
        val folderId = s.activeFolderId
        // 真断网：直接读缓存，不发注定失败的请求。
        // 恢复态（有网但服务器暂不可达）不快速路径——先试网络（仓库层短超时）才有机会解除
        val data: com.poachedegg.agentmate.data.repository.ConversationData<ConversationPage> =
            if (offlineMode.networkLost.value) {
                com.poachedegg.agentmate.data.repository.ConversationData.Offline(
                    offlineConversations.readCachedConversations(pinned, archived, folderId, search),
                )
            } else {
                offlineConversations.listConversationsData(
                    page = 1,
                    pageSize = PAGE_SIZE,
                    search = search,
                    pinned = pinned,
                    archived = archived,
                    folderId = folderId,
                )
            }
        when (data) {
            is com.poachedegg.agentmate.data.repository.ConversationData.Online -> {
                val result = data.value
                page = 1
                // 主对话在数据层排除出普通列表；顺便记录它的 id 供入口卡片选中判定
                val visible = excludeMainConversations(result.conversations)
                // 回顶判断以「结果落库前的列表」为准，先取首条与搜索词再更新
                val before = _uiState.value
                _uiState.update {
                    // 「多选整理」入口进来后的首次刷新保留多选态（否则开启即被冲掉），只保护一次
                    val keepSelection = silent || stickySelectionOnce
                    if (!silent) stickySelectionOnce = false
                    it.copy(
                        conversations = visible,
                        hasMore = result.hasMore,
                        isLoading = false,
                        onlyMainConversation = visible.isEmpty() && result.conversations.isNotEmpty(),
                        mainConversationId = result.conversations.firstOrNull { c -> c.isMain }?.id
                            ?: it.mainConversationId,
                        selectionMode = if (keepSelection) it.selectionMode else false,
                        selectedIds = if (keepSelection) it.selectedIds else emptySet(),
                        isOffline = false,
                    )
                }
                // 刷新换掉了首条时视口回顶：新首条若插在视口上方，带稳定 key 的 LazyColumn
                // 会把首个可见项钉在原位，用户就看不见它；搜索中不打断正在输入的用户
                if (before.searchQuery.isBlank() &&
                    visible.firstOrNull()?.id != before.conversations.firstOrNull()?.id
                ) {
                    notifyScrollToTop()
                }
            }
            is com.poachedegg.agentmate.data.repository.ConversationData.Offline -> {
                val cached = data.cached
                if (cached == null) {
                    // 从未缓存过：保持既有失败表现（静默刷新失败不打扰用户）
                    if (!silent) {
                        _uiState.update { it.copy(isLoading = false, error = OFFLINE_NO_CACHE_ERROR) }
                    }
                } else {
                    page = 1
                    val visible = excludeMainConversations(cached.conversations)
                    val before = _uiState.value
                    _uiState.update {
                        val keepSelection = silent || stickySelectionOnce
                        if (!silent) stickySelectionOnce = false
                        it.copy(
                            conversations = visible,
                            hasMore = false,
                            isLoading = false,
                            onlyMainConversation = visible.isEmpty() && cached.conversations.isNotEmpty(),
                            mainConversationId = cached.conversations.firstOrNull { c -> c.isMain }?.id
                                ?: it.mainConversationId,
                            selectionMode = if (keepSelection) it.selectionMode else false,
                            selectedIds = if (keepSelection) it.selectedIds else emptySet(),
                            isOffline = true,
                            offlineServerUnreachable = !offlineMode.networkLost.value,
                        )
                    }
                    if (before.searchQuery.isBlank() &&
                        visible.firstOrNull()?.id != before.conversations.firstOrNull()?.id
                    ) {
                        notifyScrollToTop()
                    }
                }
            }
            is com.poachedegg.agentmate.data.repository.ConversationData.Failure -> {
                // 静默刷新失败不打扰用户，保留现有列表
                if (!silent) _uiState.update { it.copy(isLoading = false, error = data.error.message) }
            }
        }
    }

    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoadingMore || s.isLoading || loadingMore) return
        // 离线只读（离线缓存）：缓存已整页给全，不再向上翻页
        if (s.isOffline) return
        loadingMore = true
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            conversationRepository.listConversations(
                page = page + 1,
                pageSize = PAGE_SIZE,
                search = s.searchQuery.takeIf { it.isNotBlank() },
                pinned = if (s.filter == SessionFilter.PINNED) true else null,
                archived = s.filter == SessionFilter.ARCHIVED,
                folderId = s.activeFolderId,
            ).onSuccess { result ->
                page += 1
                _uiState.update {
                    // 分页间若有新建/置顶/改名，旧会话可能漂移进下一页；按 id 去重防止列表重复 key 崩溃；
                    // 主对话同样在合并时排除（翻页漂移到后面几页也不能混进普通列表）
                    val known = it.conversations.map { c -> c.id }.toSet()
                    val fresh = result.conversations.filterNot { c -> c.id in known || c.isMain }
                    val merged = it.conversations + fresh
                    it.copy(
                        conversations = merged,
                        hasMore = result.hasMore,
                        isLoadingMore = false,
                        onlyMainConversation = it.onlyMainConversation && merged.isEmpty(),
                        mainConversationId = result.conversations.firstOrNull { c -> c.isMain }?.id
                            ?: it.mainConversationId,
                    )
                }
            }.onFailure { e ->
                _uiState.update { it.copy(isLoadingMore = false, actionError = e.message) }
            }
            loadingMore = false
        }
    }

    fun setSearchQuery(query: String) {
        queryFlow.value = query
    }

    // ---- 主对话（T1）：取或建后直接进入 ----

    /** 主对话入口是否在打开中（防连点；取或建始终 200，只处理失败的网络错误） */
    val mainOpening: StateFlow<Boolean> get() = _mainOpening.asStateFlow()

    /**
     * 点「主对话」入口：调取或建接口拿到会话 ID 后进入。
     * 主对话不进普通列表（patch 只记录 id），同时把它记为当前会话，
     * 入口卡片据此显示选中态。
     */
    fun openMainConversation() {
        if (_mainOpening.value) return
        _mainOpening.value = true
        viewModelScope.launch {
            try {
                conversationRepository.getMainConversation()
                    .onSuccess { main ->
                        patchConversation(main)
                        _uiState.update { it.copy(activeConversationId = main.id) }
                        _events.tryEmit(HomeUiEvent.OpenConversation(main.id))
                    }
                    .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
            } finally {
                _mainOpening.value = false
            }
        }
    }

    /** 列表点击进入普通会话时记录当前会话 id：主对话入口卡片据此退出选中态 */
    fun setActiveConversation(conversationId: String) {
        _uiState.update { it.copy(activeConversationId = conversationId) }
    }

    fun setFilter(filter: SessionFilter) {
        _uiState.update { it.copy(filter = filter) }
        refresh()
    }

    /** 切换文件夹视图；传 null 回到全部（未按文件夹过滤） */
    fun setFolder(folderId: String?) {
        _uiState.update { it.copy(activeFolderId = folderId) }
        refresh()
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    // ---- 新建会话 ----

    /** 打开智能体选择抽屉前加载候选 */
    fun ensureAgents() {
        if (_uiState.value.agents.isNotEmpty()) return
        _uiState.update { it.copy(agentsLoading = true) }
        viewModelScope.launch {
            agentRepository.listAgents()
                .onSuccess { _uiState.update { st -> st.copy(agents = it, agentsLoading = false) } }
                .onFailure { e -> _uiState.update { st -> st.copy(agentsLoading = false, actionError = e.message) } }
        }
    }

    /** 新建会话；[variables] 为提示词变量初值（智能体声明了变量时由表单填写） */
    fun createConversation(agentId: String, variables: Map<String, String>? = null) {
        // 离线拦截：建会话需要网络，离线时给一句说明
        if (_uiState.value.isOffline) {
            _uiState.update { it.copy(actionError = OFFLINE_NEW_CHAT_ERROR) }
            return
        }
        viewModelScope.launch {
            conversationRepository.createConversation(agentId, variables = variables)
                .onSuccess { created ->
                    // 服务端在响应前就广播 conversation.updated(created)，SSE 可能先到并已前置同一条；
                    // 无条件前置会造出重复 id 让 LazyColumn 崩溃，这里改 upsert：已存在则原位替换
                    patchConversation(created)
                    // 新建的普通会话成为当前会话：主对话入口卡片随之退出选中态
                    _uiState.update { it.copy(activeConversationId = created.id) }
                    // 创建成功固定发一次回顶信号（SSE created 只做 patch、不发信号，先到后到都恰好一次）
                    notifyScrollToTop()
                    _events.tryEmit(HomeUiEvent.OpenConversation(created.id))
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    /** 抽屉里选中智能体：声明了变量就先弹表单，否则直接建会话 */
    fun onAgentSelected(agent: Agent) {
        if (agent.variables.isEmpty()) {
            createConversation(agent.id, emptyMap())
        } else {
            _uiState.update { it.copy(pendingVariablesAgent = agent) }
        }
    }

    /** 变量表单确认：允许留空（留空的变量之后按空字符串替换） */
    fun confirmVariablesForm(values: Map<String, String>) {
        val agent = _uiState.value.pendingVariablesAgent ?: return
        _uiState.update { it.copy(pendingVariablesAgent = null) }
        createConversation(agent.id, values)
    }

    fun cancelVariablesForm() {
        _uiState.update { it.copy(pendingVariablesAgent = null) }
    }

    // ---- 单会话操作 ----

    fun renameConversation(id: String, title: String) {
        viewModelScope.launch {
            conversationRepository.updateConversation(id, title = title.trim())
                .onSuccess { patchConversation(it) }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    fun togglePinned(id: String) {
        val target = _uiState.value.conversations.firstOrNull { it.id == id } ?: return
        viewModelScope.launch {
            conversationRepository.updateConversation(id, pinned = !target.pinned)
                .onSuccess { patchConversation(it) }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    fun toggleArchived(id: String) {
        val target = _uiState.value.conversations.firstOrNull { it.id == id } ?: return
        viewModelScope.launch {
            conversationRepository.updateConversation(id, archived = !target.archived)
                .onSuccess { patchConversation(it) }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    /** 删除会话（带确认由界面负责）；正在生成时服务端 409，说明原样上屏 */
    fun deleteConversation(id: String) {
        viewModelScope.launch {
            conversationRepository.deleteConversation(id)
                .onSuccess {
                    // 本机发起的删除直接清该会话的本地媒体（不依赖同步事件回声——
                    // 离线 / 掉线时回声可能永远不来）
                    runCatching { mediaRepository.deleteForConversation(id) }
                    _uiState.update { st ->
                        st.copy(conversations = st.conversations.filterNot { it.id == id })
                    }
                    loadFolders()
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    /** 把会话移入文件夹；folderId 为 null 表示移出 */
    fun moveConversationToFolder(id: String, folderId: String?) {
        viewModelScope.launch {
            conversationRepository.moveConversationToFolder(id, folderId)
                .onSuccess { updated ->
                    if (_uiState.value.activeFolderId != null && updated.folderId != _uiState.value.activeFolderId) {
                        // 已不在当前文件夹视图里：从列表移除
                        _uiState.update { st -> st.copy(conversations = st.conversations.filterNot { it.id == id }) }
                    } else {
                        patchConversation(updated)
                    }
                    loadFolders()
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    private fun patchConversation(conversation: Conversation) {
        _uiState.update { st ->
            // 主对话不进普通列表（入口卡片专用）：同步/取或建来的主会话只记录 id
            if (conversation.isMain) {
                return@update st.copy(mainConversationId = conversation.id)
            }
            // 不符合当前筛选的会话移出或忽略，与 doRefresh 的筛选口径一致；
            // 否则「全部」里归档、置顶视图里取消置顶的会话会一直留在列表直到下次刷新
            if (!matchesCurrentFilter(conversation, st)) {
                return@update st.copy(conversations = st.conversations.filterNot { it.id == conversation.id })
            }
            val exists = st.conversations.any { it.id == conversation.id }
            st.copy(
                conversations = if (exists) {
                    st.conversations.map { if (it.id == conversation.id) conversation else it }
                } else {
                    listOf(conversation) + st.conversations
                },
            )
        }
    }

    /** 与 doRefresh 的列表参数同一套筛选口径；搜索按标题包含近似服务端模糊匹配 */
    private fun matchesCurrentFilter(conversation: Conversation, st: HomeUiState): Boolean {
        if (st.searchQuery.isNotBlank() && !conversation.title.contains(st.searchQuery, ignoreCase = true)) {
            return false
        }
        if (st.activeFolderId != null && conversation.folderId != st.activeFolderId) {
            return false
        }
        return when (st.filter) {
            SessionFilter.ALL -> !conversation.archived
            SessionFilter.PINNED -> conversation.pinned && !conversation.archived
            SessionFilter.ARCHIVED -> conversation.archived
        }
    }

    private fun notifyScrollToTop() {
        _scrollToTop.update { it + 1 }
    }

    // ---- 多选批量删除（E2） ----

    /** 长按进入多选；主对话已从列表排除，能进多选的只会是普通会话 */
    fun enterSelectionMode(firstId: String) {
        _uiState.value.conversations.firstOrNull { it.id == firstId } ?: return
        _uiState.update { it.copy(selectionMode = true, selectedIds = setOf(firstId)) }
    }

    /**
     * 抽屉「多选整理」入口：进页面直接开启多选（不带首选会话）。
     * 开启动作可能赶在首刷结果落地之前，用 stickySelectionOnce 保护一次。
     */
    fun beginSelectionMode() {
        stickySelectionOnce = true
        _uiState.update { it.copy(selectionMode = true, selectedIds = emptySet()) }
    }

    fun exitSelectionMode() {
        _uiState.update { it.copy(selectionMode = false, selectedIds = emptySet()) }
    }

    fun toggleSelected(id: String) {
        _uiState.update { st ->
            val next = if (id in st.selectedIds) st.selectedIds - id else st.selectedIds + id
            st.copy(selectedIds = next, selectionMode = next.isNotEmpty() || st.selectionMode)
        }
    }

    fun selectAll() {
        _uiState.update { st ->
            st.copy(selectedIds = st.conversations.map { c -> c.id }.toSet())
        }
    }

    fun batchDeleteSelected() {
        val ids = _uiState.value.selectedIds.toList()
        if (ids.isEmpty()) return
        viewModelScope.launch {
            conversationRepository.batchDeleteConversations(ids)
                .onSuccess {
                    // 本机发起的批量删除直接清这些会话的本地媒体（理由同单个删除）
                    ids.forEach { id -> runCatching { mediaRepository.deleteForConversation(id) } }
                    _uiState.update { st ->
                        st.copy(
                            conversations = st.conversations.filterNot { it.id in ids },
                            selectionMode = false,
                            selectedIds = emptySet(),
                        )
                    }
                    loadFolders()
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    // ---- 文件夹（E3） ----

    fun loadFolders() {
        viewModelScope.launch {
            conversationRepository.listFolders()
                .onSuccess { folders -> _uiState.update { it.copy(folders = folders) } }
                .onFailure { /* 文件夹加载失败不打断列表，静默保留旧值 */ }
        }
    }

    fun createFolder(name: String) {
        viewModelScope.launch {
            conversationRepository.createFolder(name.trim())
                .onSuccess { loadFolders() }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    fun renameFolder(folderId: String, name: String) {
        viewModelScope.launch {
            conversationRepository.renameFolder(folderId, name.trim())
                .onSuccess { loadFolders() }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    fun deleteFolder(folderId: String) {
        viewModelScope.launch {
            conversationRepository.deleteFolder(folderId)
                .onSuccess {
                    if (_uiState.value.activeFolderId == folderId) {
                        _uiState.update { it.copy(activeFolderId = null) }
                        refresh()
                    }
                    loadFolders()
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    // ---- 同步通道联动 ----

    private fun observeSync() {
        viewModelScope.launch {
            syncChannelManager.events.collect { event ->
                when (event) {
                    is SyncEvent.ConversationUpdated -> {
                        when (event.action) {
                            "deleted" -> _uiState.update { st ->
                                st.copy(conversations = st.conversations.filterNot { it.id == event.conversationId })
                            }
                            else -> event.conversation?.let { patchConversation(it) }
                        }
                    }
                    // 其他设备来了新消息：静默刷新第一页保持排序（置顶/最近消息时间倒序由服务端决定）
                    is SyncEvent.MessageCreated -> refreshSilently()
                    // 系统追加的主动消息（提醒等）：同样刷新会话列表的最后一条与时间
                    is SyncEvent.MessageAppended -> refreshSilently()
                    // 已有消息被更新（生图 / 生视频完成挂回附件）：不在当前会话不打扰，
                    // 只刷新列表（聊天页按会话自行整条替换）
                    is SyncEvent.MessageUpdated -> refreshSilently()
                    // 智能体形象变更（agent.updated，载荷只有 agent_id）：列表里的会话
                    // 挂着这个智能体的就地把摘要换成最新头像地址与主题色（幂等）
                    is SyncEvent.AgentUpdated -> refreshAgentBrief(event.agentId)
                    else -> Unit
                }
            }
        }
    }

    /** 重新拉取智能体，把列表里挂着它的会话摘要就地换成最新头像地址与主题色（幂等） */
    private fun refreshAgentBrief(agentId: String) {
        viewModelScope.launch {
            agentRepository.getAgent(agentId).onSuccess { agent ->
                val brief = com.poachedegg.agentmate.model.AgentBrief(
                    id = agent.id,
                    name = agent.name,
                    avatarFileId = agent.avatarFileId,
                    avatarUrl = agent.avatarUrl,
                    themeColor = agent.themeColor,
                )
                _uiState.update { st ->
                    if (st.conversations.none { it.agentId == agentId }) {
                        st
                    } else {
                        st.copy(
                            conversations = st.conversations.map {
                                if (it.agentId == agentId) it.copy(agent = brief) else it
                            },
                        )
                    }
                }
            }
        }
    }

    private companion object {
        const val PAGE_SIZE = 20
        const val SEARCH_DEBOUNCE_MS = 300L

        /** 离线且无缓存时的失败说明 */
        const val OFFLINE_NO_CACHE_ERROR = "当前离线，且没有可显示的缓存内容"

        /** 离线时「新建会话」的说明 */
        const val OFFLINE_NEW_CHAT_ERROR = "当前离线，联网后才能新建对话"
    }
}
