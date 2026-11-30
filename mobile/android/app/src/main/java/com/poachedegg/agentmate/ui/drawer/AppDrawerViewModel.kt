package com.poachedegg.agentmate.ui.drawer

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.repository.InboxRepository
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.notifications.NotificationCenter
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 抽屉界面状态（会话区由 [assembleDrawerSections] 从三个来源组装） */
data class AppDrawerUiState(
    val nickname: String = "",
    val avatarUrl: String? = null,
    /** 主对话（置顶区第一行，高亮圆角底色；永远只出现这一次） */
    val main: Conversation? = null,
    /** 用户置顶的会话 */
    val pinned: List<Conversation> = emptyList(),
    /** 最近会话（非置顶、非主对话） */
    val recent: List<Conversation> = emptyList(),
    /** 首次装载中（会话区转圈；已有数据时静默刷新不置位） */
    val isLoading: Boolean = false,
    val isLoadingMore: Boolean = false,
    val hasMore: Boolean = false,
    val error: String? = null,
    /** 动作失败（建会话/建文件夹）的行内提示 */
    val actionError: String? = null,
    /** 离线只读态（离线缓存）：会话区显示的是缓存的最近会话，顶部给提示条 */
    val isOffline: Boolean = false,
    /** 离线原因：true=有网但连不上服务器（提示加「重试」）；false=真断网 */
    val offlineServerUnreachable: Boolean = false,
    val agents: List<Agent> = emptyList(),
    val agentsLoading: Boolean = false,
    val showAgentPicker: Boolean = false,
    /** 选中的带变量智能体：先弹变量表单再建会话 */
    val pendingVariablesAgent: Agent? = null,
    val showCreateFolder: Boolean = false,
)

/** 一次性界面事件 */
sealed interface AppDrawerEvent {
    /** 「新对话」建会话成功，跳转对话页（非顶级入口） */
    data class OpenConversation(val conversationId: String) : AppDrawerEvent
}

/**
 * 汉堡抽屉的 ViewModel：打开时刷新（资料、角标、主对话、置顶、最近第一页），
 * 「最近」滚到底继续翻页；「新对话」复用选智能体 →（变量表单）→ 建会话的既有流程；
 * 「新建文件夹」直接调仓库。登出时 [clear] 清空全部数据。
 * 分区组装与去重的口径在 [assembleDrawerSections]（纯函数，单测固化）。
 */
@HiltViewModel
class AppDrawerViewModel @Inject constructor(
    private val conversationRepository: ConversationRepository,
    private val agentRepository: AgentRepository,
    private val userRepository: UserRepository,
    private val inboxRepository: InboxRepository,
    private val notificationCenter: NotificationCenter,
    // 同步事件（生产注入 SyncChannelManager；手工构造默认无事件，既有单测不感知）
    private val syncEventSource: com.poachedegg.agentmate.data.sync.SyncEventSource =
        com.poachedegg.agentmate.data.sync.NoopSyncEventSource,
    // 离线感知读取（生产注入仓库自身；手工构造默认直通适配器，既有单测不感知缓存）
    private val offlineConversations: com.poachedegg.agentmate.data.repository.OfflineConversationRepository =
        com.poachedegg.agentmate.data.repository.PassthroughOfflineConversationRepository(conversationRepository),
    // 离线模式的单一事实来源（手工构造默认恒在线）：断网/恢复的页面表现都从它出发
    private val offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
        com.poachedegg.agentmate.data.network.AlwaysOnlineOfflineMode,
    // 账号资料的离线缓存（手工构造默认空实现，既有单测不感知）：拉取失败时回退渲染缓存的昵称头像
    private val profileCache: com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore =
        com.poachedegg.agentmate.data.local.cache.NoopAccountProfileCacheStore,
) : ViewModel() {

    private val _uiState = MutableStateFlow(AppDrawerUiState())
    val uiState: StateFlow<AppDrawerUiState> = _uiState.asStateFlow()

    init {
        observeAgentUpdates()
        // 离线模式联动：断网时挂提示并读一次缓存（保证显示的是缓存里最近的列表），
        // 恢复在线时清提示并按既有口径静默刷新。drop(1) 跳过初值，只响应「变化」。
        viewModelScope.launch {
            offlineMode.active.drop(1).collect { offline ->
                val run = generation
                if (offline) {
                    if (offlineMode.networkLost.value) {
                        // 真断网：读缓存保证显示的是缓存里最近的列表
                        applyCachedSections()
                    } else {
                        // 恢复态（有网但服务器暂不可达）：先走一次网络刷新
                        // （仓库层短超时，失败自然回落），成功即解除恢复态
                        silentRefreshAll()
                    }
                    if (run == generation) {
                        _uiState.update {
                            it.copy(isOffline = true, offlineServerUnreachable = !offlineMode.networkLost.value)
                        }
                    }
                } else if (_uiState.value.isOffline) {
                    if (run == generation) {
                        _uiState.update { it.copy(isOffline = false, offlineServerUnreachable = false) }
                    }
                    silentRefreshAll()
                }
            }
        }
    }

    /**
     * 用缓存刷新会话区（不发请求）：OfflineMode 生效时打开抽屉 / 断网瞬间的
     * 数据来源。按 id 合并——缓存里最近的数据覆盖同 id 条目，内存里多翻的
     * 页保留，主对话缺失时用缓存里的主对话补上。
     */
    private suspend fun applyCachedSections() {
        val cached = offlineConversations.readCachedConversations(
            pinned = null,
            archived = false,
            folderId = null,
            search = null,
        )
        if (cached != null) {
            pinnedCache = mergeById(pinnedCache, cached.conversations)
            loadedPages = mergeById(loadedPages, cached.conversations)
            page = 1
        }
        if (mainConversation == null) {
            mainConversation = offlineConversations.readCachedEntryConversation()
                ?.takeIf { it.isMain }
                ?: mainConversation
        }
        publishSections(hasMore = false, clearLoading = true)
    }

    /** 按 id 合并：fresh 覆盖同 id 的 current 条目，新条目追加在尾部 */
    private fun mergeById(current: List<Conversation>, fresh: List<Conversation>): List<Conversation> {
        if (fresh.isEmpty()) return current
        val byId = fresh.associateBy { it.id }
        return current.map { byId[it.id] ?: it } +
            fresh.filterNot { f -> current.any { it.id == f.id } }
    }

    /** 抽屉底部铃铛的未读角标（NotificationCenter 是单一事实来源） */
    val unreadCount: StateFlow<Int> get() = notificationCenter.unreadCount

    private val _events = MutableSharedFlow<AppDrawerEvent>(extraBufferCapacity = 4)
    val events: SharedFlow<AppDrawerEvent> = _events.asSharedFlow()

    /** 回顶信号：抽屉每次打开 +1，界面据此把会话列表滚回顶部（LazyColumn 的条目 key 保持会把前插内容留在视口上方） */
    private val _scrollToTop = MutableStateFlow(0)
    val scrollToTop: StateFlow<Int> = _scrollToTop.asStateFlow()

    /** 置顶筛选的一页结果 */
    private var pinnedCache: List<Conversation> = emptyList()

    /** 最近会话的累积分页（原样保存，组装时统一去重） */
    private var loadedPages: List<Conversation> = emptyList()
    private var page = 1
    private var loadingMore = false

    /** 取或建的主对话（成功后缓存，分区组装用） */
    private var mainConversation: Conversation? = null
    private var mainLoaded = false

    /** 清空代次：登出 clear() 后，在途的刷新结果不得再写回状态 */
    private var generation = 0

    /** 抽屉打开：回顶一次、刷新资料、角标与会话区（已有数据时静默，不打扰用户滚动位置） */
    fun onOpen() {
        _scrollToTop.update { it + 1 }
        silentRefreshAll()
    }

    /**
     * 常驻侧栏（展开宽度大屏）的数据刷新：与 [onOpen] 同一套刷新口径，但不回顶——
     * 侧栏永远可见，用户可能正滚在某条会话上，顶级页切换时只更新数据。
     */
    fun silentRefreshAll() {
        refresh(silent = recentOrPinnedPresent())
        refreshProfile()
        refreshBadge()
    }

    private fun recentOrPinnedPresent(): Boolean =
        _uiState.value.pinned.isNotEmpty() || _uiState.value.recent.isNotEmpty()

    private fun refresh(silent: Boolean) {
        if (!silent) _uiState.update { it.copy(isLoading = true, error = null) }
        val run = generation
        viewModelScope.launch {
            if (offlineMode.networkLost.value) {
                // 真断网：直接用缓存刷新会话区，不发注定失败的请求。
                // 恢复态（有网但服务器暂不可达）不快速路径——先试网络才有机会解除
                applyCachedSections()
                if (run == generation) {
                    _uiState.update {
                        it.copy(isLoading = false, isOffline = true, offlineServerUnreachable = false)
                    }
                }
                return@launch
            }
            // 主对话、置顶、最近三路并行请求，全部落定后一次性发布：
            // 列表不从「没有主对话」的中间态先排版（带稳定 key 的 LazyColumn 会把
            // 首个可见项钉在原位，补齐时前插的置顶区会被顶到可视区上方）；
            // 取或建失败不阻塞分区（置顶/最近照常展示）。
            // 三路都走离线感知读取：网络类失败时回落缓存并置离线态（离线缓存）
            var offline = false
            val mainJob = launch {
                if (!mainLoaded) {
                    when (val data = offlineConversations.getMainConversationData()) {
                        is com.poachedegg.agentmate.data.repository.ConversationData.Online ->
                            if (run == generation) {
                                mainConversation = data.value
                                mainLoaded = true
                            }
                        is com.poachedegg.agentmate.data.repository.ConversationData.Offline ->
                            if (run == generation) mainConversation = data.cached ?: mainConversation
                        is com.poachedegg.agentmate.data.repository.ConversationData.Failure -> Unit
                    }
                }
            }
            val pinnedJob = launch {
                val data = offlineConversations.listConversationsData(
                    page = 1,
                    pageSize = PINNED_PAGE_SIZE,
                    pinned = true,
                    archived = false,
                )
                val rows = when (data) {
                    is com.poachedegg.agentmate.data.repository.ConversationData.Online -> data.value.conversations
                    is com.poachedegg.agentmate.data.repository.ConversationData.Offline -> {
                        if (data.cached != null && run == generation) offline = true
                        data.cached?.conversations
                    }
                    is com.poachedegg.agentmate.data.repository.ConversationData.Failure -> null
                }
                if (rows != null && run == generation) pinnedCache = rows
            }
            val recentResult = async {
                offlineConversations.listConversationsData(
                    page = 1,
                    pageSize = PAGE_SIZE,
                    archived = false,
                )
            }
            val recent = recentResult.await()
            mainJob.join()
            pinnedJob.join()
            when (val data = recent) {
                is com.poachedegg.agentmate.data.repository.ConversationData.Online -> {
                    if (run != generation) return@launch
                    page = 1
                    loadedPages = data.value.conversations
                    publishSections(hasMore = data.value.hasMore, clearLoading = true)
                    _uiState.update { it.copy(isOffline = false) }
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Offline -> {
                    if (run != generation) return@launch
                    val cached = data.cached
                    if (cached != null) {
                        // 有缓存：显示缓存的最近会话并进离线态（不再向上翻页）
                        offline = true
                        page = 1
                        loadedPages = cached.conversations
                    } else if (!silent) {
                        // 从未缓存过：保持既有失败表现
                        _uiState.update { it.copy(error = OFFLINE_NO_CACHE_ERROR) }
                    }
                    if (!silent) {
                        _uiState.update { it.copy(isLoading = false) }
                    }
                    publishSections(
                        hasMore = if (cached != null) false else _uiState.value.hasMore,
                        clearLoading = !silent,
                    )
                    if (offline) {
                        _uiState.update {
                            it.copy(isOffline = true, offlineServerUnreachable = !offlineMode.networkLost.value)
                        }
                    }
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Failure -> {
                    if (run != generation) return@launch
                    if (!silent) {
                        _uiState.update { it.copy(isLoading = false, error = data.error.message) }
                    }
                    // 与既有 onFailure 同构：失败也按内存中的分区数据重新发布一次
                    publishSections()
                }
            }
        }
    }

    /** 「最近」滚到底继续加载（服务端排序，客户端组装时去重、排除置顶与主对话） */
    fun loadMore() {
        if (!_uiState.value.hasMore || _uiState.value.isLoadingMore || loadingMore) return
        // 离线只读（离线缓存）：缓存已整页给全，不再向上翻页
        if (_uiState.value.isOffline) return
        loadingMore = true
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            conversationRepository.listConversations(page = page + 1, pageSize = PAGE_SIZE, archived = false)
                .onSuccess { result ->
                    page += 1
                    // 分页漂移可能带回同一会话，整体由组装函数按 id 去重
                    loadedPages = loadedPages + result.conversations
                    publishSections(hasMore = result.hasMore)
                    _uiState.update { it.copy(isLoadingMore = false) }
                }
                .onFailure { e ->
                    _uiState.update { it.copy(isLoadingMore = false, actionError = e.message) }
                }
            loadingMore = false
        }
    }

    /** 组装分区并发布；clearLoading 把转圈结束并进同一次更新，不让中间态单独成帧 */
    private fun publishSections(hasMore: Boolean = _uiState.value.hasMore, clearLoading: Boolean = false) {
        val sections = assembleDrawerSections(mainConversation, pinnedCache, loadedPages)
        _uiState.update {
            it.copy(
                main = sections.main,
                pinned = sections.pinned,
                recent = sections.recent,
                hasMore = hasMore,
                isLoading = if (clearLoading) false else it.isLoading,
            )
        }
    }

    /**
     * agent.updated（智能体形象变更，载荷只有 agent_id）：重新拉取该智能体，
     * 会话区（主对话 / 置顶 / 最近）与智能体选择清单里挂着它的摘要就地换上
     * 最新头像地址与主题色。刷新是幂等的，重复事件无副作用；拉取失败保持原样
     * （下次打开抽屉的整体刷新自然兜底）。
     */
    private fun observeAgentUpdates() {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                if (event is com.poachedegg.agentmate.model.SyncEvent.AgentUpdated) {
                    refreshAgentBrief(event.agentId)
                }
            }
        }
    }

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
                fun List<Conversation>.withRefreshedBrief() = map {
                    if (it.agentId == agentId) it.copy(agent = brief) else it
                }
                pinnedCache = pinnedCache.withRefreshedBrief()
                loadedPages = loadedPages.withRefreshedBrief()
                mainConversation = mainConversation?.let {
                    if (it.agentId == agentId) it.copy(agent = brief) else it
                }
                publishSections()
                _uiState.update { st ->
                    st.copy(agents = st.agents.map { if (it.id == agentId) agent else it })
                }
            }
        }
    }

    private fun refreshProfile() {
        viewModelScope.launch {
            userRepository.getCurrentUser().fold(
                onSuccess = { user ->
                    val avatarUrl = user.avatarFileId?.let { userRepository.fetchAvatarUrl(it).getOrNull() }
                    _uiState.update { it.copy(nickname = user.nickname, avatarUrl = avatarUrl) }
                },
                onFailure = {
                    // 拉取失败（断网 / 服务器不可达）：回退缓存的资料，没有缓存才保持通用占位。
                    // 带代次守卫：登出 clear() 后在途的回退不得把旧昵称写回状态
                    val run = generation
                    val cached = profileCache.read()
                    if (cached != null && run == generation) {
                        _uiState.update { it.copy(nickname = cached.nickname, avatarUrl = cached.avatarUrl) }
                    }
                },
            )
        }
    }

    /** 打开时校正一次角标（收件箱摘要的 unread = 收件箱内未归档未读，铃铛统一口径） */
    private fun refreshBadge() {
        viewModelScope.launch {
            inboxRepository.summary().fold(
                onSuccess = { summary -> notificationCenter.setUnreadCount(summary.unread) },
                onFailure = { /* 拉不到就维持本地口径，不打扰 */ },
            )
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    // ---- 新对话（复用选智能体 → 变量表单 → 建会话的既有流程） ----

    /** 点「新对话」：展开智能体选择抽屉并加载候选 */
    fun createNewChat() {
        // 离线拦截：建会话需要网络，离线时给一句说明不展开选择抽屉
        if (_uiState.value.isOffline) {
            _uiState.update { it.copy(actionError = OFFLINE_NEW_CHAT_ERROR) }
            return
        }
        _uiState.update { it.copy(showAgentPicker = true) }
        if (_uiState.value.agents.isNotEmpty()) return
        _uiState.update { it.copy(agentsLoading = true) }
        viewModelScope.launch {
            agentRepository.listAgents()
                .onSuccess { _uiState.update { st -> st.copy(agents = it, agentsLoading = false) } }
                .onFailure { e ->
                    _uiState.update { st -> st.copy(agentsLoading = false, actionError = e.message) }
                }
        }
    }

    fun dismissAgentPicker() {
        _uiState.update { it.copy(showAgentPicker = false) }
    }

    /** 选中智能体：声明了变量就先弹表单，否则直接建会话 */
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

    private fun createConversation(agentId: String, variables: Map<String, String>?) {
        viewModelScope.launch {
            conversationRepository.createConversation(agentId, variables = variables)
                .onSuccess { created ->
                    _uiState.update { it.copy(showAgentPicker = false) }
                    loadedPages = listOf(created) + loadedPages
                    publishSections()
                    _events.tryEmit(AppDrawerEvent.OpenConversation(created.id))
                }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    // ---- 「最近」菜单：新建文件夹 ----

    fun openCreateFolder() {
        _uiState.update { it.copy(showCreateFolder = true) }
    }

    fun dismissCreateFolder() {
        _uiState.update { it.copy(showCreateFolder = false) }
    }

    fun createFolder(name: String) {
        viewModelScope.launch {
            conversationRepository.createFolder(name.trim())
                .onSuccess { _uiState.update { it.copy(showCreateFolder = false) } }
                .onFailure { e -> _uiState.update { it.copy(actionError = e.message) } }
        }
    }

    /** 登出：清空抽屉数据（界面同时关抽屉） */
    fun clear() {
        generation += 1
        pinnedCache = emptyList()
        loadedPages = emptyList()
        page = 1
        loadingMore = false
        mainConversation = null
        mainLoaded = false
        _uiState.value = AppDrawerUiState()
    }

    private companion object {
        const val PAGE_SIZE = 20
        const val PINNED_PAGE_SIZE = 50

        /** 离线且无缓存时的失败说明 */
        const val OFFLINE_NO_CACHE_ERROR = "当前离线，且没有可显示的缓存内容"

        /** 离线时「新对话」的说明 */
        const val OFFLINE_NEW_CHAT_ERROR = "当前离线，联网后才能新建对话"
    }
}
