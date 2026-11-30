package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AgentCapabilityRepository
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AvatarGeneration
import com.poachedegg.agentmate.data.repository.CustomTool
import com.poachedegg.agentmate.data.repository.KnowledgeBase
import com.poachedegg.agentmate.data.repository.McpServer
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.data.repository.SkillRepository
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.CUSTOM_TOOL_PREFIX
import com.poachedegg.agentmate.model.DEFAULT_ENABLED_TOOL_WIRES
import com.poachedegg.agentmate.model.MCP_TOOL_PREFIX
import com.poachedegg.agentmate.model.AgentTool
import com.poachedegg.agentmate.model.MemoryScope
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ReplyTone
import com.poachedegg.agentmate.model.SKILL_CONTENT_MAX
import com.poachedegg.agentmate.model.SKILL_FILE_MAX_BYTES
import com.poachedegg.agentmate.model.Skill
import com.poachedegg.agentmate.model.SkillFormErrors
import com.poachedegg.agentmate.model.SkillFormLogic
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.SyncEvent
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import javax.inject.Inject

/** 编辑器表单的字符串字段，保存时统一转成 AgentForm */
data class AgentEditorFields(
    val name: String = "",
    val description: String = "",
    val systemPrompt: String = "",
    val greeting: String = "",
    val suggestedQuestionsText: String = "",
    val providerId: String = "",
    val modelId: String = "",
    val temperatureText: String = "0.7",
    val topPText: String = "1.0",
    val maxTokensText: String = "4096",
    /** 工具引用集合：内置裸名 / custom:<工具ID> / mcp:<服务器ID>:<工具名>，保持插入顺序 */
    val enabledTools: Set<String> = emptySet(),
    /** 挂载的知识库 ID 集合 */
    val knowledgeBaseIds: Set<String> = emptySet(),
    /**
     * 挂载的技能包 ID 集合（LinkedHashSet：勾选顺序即挂载顺序，保存时整体替换提交）。
     */
    val mountedSkillIds: Set<String> = emptySet(),
    /** 该智能体的会话是否召回与抽取记忆 */
    val memoryEnabled: Boolean = true,
    /** 记忆范围（T1 记忆范围）：全局共享池或独立池，随保存提交 */
    val memoryScope: MemoryScope = MemoryScope.GLOBAL,
    /** 回复语气：null = 跟随我的设置（默认），随保存提交 */
    val tone: ReplyTone? = null,
    /** tone 为 CUSTOM 时的语气描述（本地截到 100 字） */
    val toneCustom: String = "",
    /** 是否允许派发子 agent（本期只保存） */
    val allowSubagent: Boolean = false,
)

/** 勾选列表（自定义工具 / MCP / 知识库）的加载状态：三个列表独立加载互不阻塞 */
enum class CapabilityListState { LOADING, READY, FAILED }

/**
 * 生成头像失败的类型化标记：界面按类型映射本地化文案（中英双语），
 * 后端 422 的中文说明原样透出（与其它表单错误的口径一致）。
 */
sealed interface AvatarGenerateFailure {
    /** 404：内置的或别人的智能体一律 404 */
    data object NotAllowed : AvatarGenerateFailure

    /** 422：描述不合法等（含 11205 没有可用的生图渠道），用服务端返回的说明 */
    data class InvalidPrompt(val message: String) : AvatarGenerateFailure

    /** 429：每小时 5 次的生成上限 */
    data object RateLimited : AvatarGenerateFailure

    /** 502：没有生图渠道或生成失败 */
    data object ServiceUnavailable : AvatarGenerateFailure

    /** 其余按通用失败处理；message 为后端说明（可为 null，界面用通用文案兜底） */
    data class Other(val message: String?) : AvatarGenerateFailure
}

/** 智能体编辑页状态 */
data class AgentEditorUiState(
    val isLoading: Boolean = true,
    val error: String? = null,
    val fields: AgentEditorFields = AgentEditorFields(),
    /** 可选的对话渠道（只列具备 chat 能力的） */
    val chatProviders: List<Provider> = emptyList(),
    val isSubmitting: Boolean = false,
    /** 字段级校验错误 */
    val nameError: Boolean = false,
    val modelConfigError: Boolean = false,
    val numericError: Boolean = false,
    /** 选了自定义语气但描述为空 */
    val toneCustomError: Boolean = false,
    /** 提交失败的整体错误（后端中文说明） */
    val submitError: String? = null,
    /** 编辑模式下的原智能体 */
    val original: Agent? = null,
    /** 头像：已上传的文件 ID（新建上传或原有值） */
    val avatarFileId: String? = null,
    /** true 表示用户要求清除头像（保存时显式携带 avatar_file_id=null） */
    val avatarCleared: Boolean = false,
    val avatarUploading: Boolean = false,
    /** 选图后本地压缩失败（与上传失败分开提示） */
    val avatarPickFailed: Boolean = false,
    /** 上传失败的中文说明（后端返回） */
    val avatarError: String? = null,
    /**
     * 上传失败是否「存储空间不足」（413/11310）：确定性失败，界面只补一句
     * 「到账号与数据清理」的指引文案——编辑中途跳去设置会丢草稿，不做跳转
     */
    val avatarQuotaExceeded: Boolean = false,
    /** 原头像的临时展示地址（清除或替换后不再显示） */
    val avatarPreviewUrl: String? = null,
    /** 选图后的本地字节预览（还没上传完 / 有了文件 ID 但没有远端地址时先看自己选的图） */
    val avatarPreviewModel: Any? = null,
    /** 当前头像的主题色（原始 #RRGGBB 字符串；界面侧解析，非法按无主题色处理） */
    val themeColor: String? = null,
    /** 生成已转后台（202）：头像区标出「生成中」，事件到达或 90 秒后清除 */
    val avatarGenerating: Boolean = false,
    /** 「用 AI 生成」对话框 */
    val avatarGenerateDialogOpen: Boolean = false,
    val avatarGeneratePrompt: String = "",
    /** 描述为空就提交的本地拦截标记（文案由界面渲染） */
    val avatarGeneratePromptEmpty: Boolean = false,
    /** 生成请求在途（服务端同步等待约 50 秒） */
    val avatarGenerateBusy: Boolean = false,
    /** 生成失败的类型化标记：界面映射为本地化文案（422 的后端说明原样透出） */
    val avatarGenerateError: AvatarGenerateFailure? = null,
    /** 本地解析出的格式不合法占位符（提交前拦截；界面用资源文案渲染） */
    val invalidPlaceholders: List<String> = emptyList(),
    /** 当前用户的自定义工具（勾选项来源，也是判断 custom: 引用是否失效的依据） */
    val customTools: List<CustomTool> = emptyList(),
    val customToolsState: CapabilityListState = CapabilityListState.LOADING,
    /** MCP 服务器及各自已发现的工具（mcp: 引用的勾选项与失效判定依据） */
    val mcpServers: List<McpServer> = emptyList(),
    val mcpServersState: CapabilityListState = CapabilityListState.LOADING,
    /** 可挂载的知识库（自己的 + shared，服务端按 scope=all 过滤） */
    val knowledgeBases: List<KnowledgeBase> = emptyList(),
    val knowledgeBasesState: CapabilityListState = CapabilityListState.LOADING,
    /** 当前用户的技能包清单（勾选挂载的来源，也是编辑 / 删除 / 启停操作的对象） */
    val skills: List<Skill> = emptyList(),
    val skillsState: CapabilityListState = CapabilityListState.LOADING,
    /**
     * 该智能体挂载清单的加载状态：编辑模式从挂载接口回显。LOADING / FAILED 时
     * 保存会跳过挂载 PUT（整体替换语义下，PUT 空数组会清掉智能体的全部挂载，
     * 宁可不改动也不能拿「没加载到」当「没挂载」）。
     */
    val mountedSkillsState: CapabilityListState = CapabilityListState.READY,
    /** 挂载清单没加载成功：本次保存未改动挂载，展示给用户的提示位 */
    val mountNotSynced: Boolean = false,
    /** 技能包新建 / 编辑对话框：editingId 为 null 表示新建 */
    val skillDialogOpen: Boolean = false,
    val skillEditingId: String? = null,
    val skillName: String = "",
    val skillContent: String = "",
    val skillDescription: String = "",
    val skillTriggersText: String = "",
    val skillSaving: Boolean = false,
    val skillErrors: SkillFormErrors? = null,
    /** 创建后服务端走了元数据回退：对话框留在编辑态并提示用户补全 */
    val skillMetaFallback: Boolean = false,
    /** 技能包表单提交失败（后端中文说明） */
    val skillError: String? = null,
    /** 导入的 .md 文件超限（2MB） */
    val skillFileTooLarge: Boolean = false,
    /** 导入的文件类型不受支持（只接受 .md / Markdown / 纯文本） */
    val skillFileTypeUnsupported: Boolean = false,
    /** 导入的文件读不出来（读流失败） */
    val skillFileReadFailed: Boolean = false,
    /** 删除确认对话框的目标技能包 */
    val deletingSkill: Skill? = null,
    val skillDeleting: Boolean = false,
    /** 正在启停的技能包 ID（在途保护：同一时刻只允许一个启停请求） */
    val skillTogglingId: String? = null,
    /** 删除 / 启停等列表操作失败的提示（后端中文说明） */
    val skillActionError: String? = null,
    /** 智能体保存成功但挂载清单保存失败：留在表单并提示，勾选不丢 */
    val mountFailed: Boolean = false,
) {
    val isEditMode: Boolean get() = original != null

    /**
     * 「用 AI 生成」入口的显示条件：编辑态、智能体已保存、非内置（与网站端一致）。
     * 新建态还没保存，没有可生成的目标；是否真有生图渠道不在本地判断，
     * 完全靠服务端的响应码兜底（11205 无渠道按 422 透出说明）。
     */
    val canGenerateAvatar: Boolean get() = isEditMode && original?.isBuiltin == false

    /** 系统提示词里声明的提示词变量（本地实时解析，规则与后端一致） */
    val variables: com.poachedegg.agentmate.model.PromptVariables.ParsedVariables
        get() = com.poachedegg.agentmate.model.PromptVariables.parse(fields.systemPrompt)

    /**
     * 已失效的工具引用：enabledTools 里有、但清单里已不存在的 custom:/mcp: 引用
     * （工具被删、MCP 重新发现后改名），以及不在内置清单里的未知裸名。
     * 列表加载中或失败时不对对应前缀下「已失效」的结论（避免失败被误判成失效）；
     * 未知裸名不依赖清单，随时可判。不自动剔除，展示后由用户决定移除。
     */
    val staleToolRefs: List<String>
        get() {
            val builtinWires = AgentTool.entries.map { it.wire }.toSet()
            val customReady = customToolsState == CapabilityListState.READY
            val mcpReady = mcpServersState == CapabilityListState.READY
            // 与 mcpRefs 同构：id 补上引用前缀后再比较，避免「ref 对裸 ID」漏判
            val customIds = customTools.map { CUSTOM_TOOL_PREFIX + it.id }.toSet()
            val mcpRefs = mcpServers
                .flatMap { server -> server.tools.map { "$MCP_TOOL_PREFIX${server.id}:${it.name}" } }
                .toSet()
            return fields.enabledTools.filter { ref ->
                when {
                    ref.startsWith(MCP_TOOL_PREFIX) -> mcpReady && ref !in mcpRefs
                    ref.startsWith(CUSTOM_TOOL_PREFIX) -> customReady && ref !in customIds
                    else -> ref !in builtinWires
                }
            }
        }
}

@HiltViewModel
class AgentEditorViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val agentRepository: AgentRepository,
    private val providerRepository: ProviderRepository,
    private val capabilityRepository: AgentCapabilityRepository,
    private val skillRepository: SkillRepository,
    /** 导入文件的读取所在调度器：生产为 IO；单测注入虚拟时间调度器以便稳定驱动 */
    @com.poachedegg.agentmate.di.IoDispatcher private val ioDispatcher: kotlinx.coroutines.CoroutineDispatcher,
    // 同步事件（生产注入 SyncChannelManager；手工构造默认无事件，既有单测不感知）
    private val syncEventSource: SyncEventSource =
        com.poachedegg.agentmate.data.sync.NoopSyncEventSource,
) : ViewModel() {

    /** 新建时不带 agentId 参数 */
    private val agentId: String = savedStateHandle.get<String>("agentId").orEmpty()

    /**
     * 本轮会话里创建成功的智能体 ID（仅新建模式）：挂载清单保存失败后用户重按
     * 保存时只补挂载，不再重复创建智能体（否则会一按一个新智能体）。
     */
    private var createdAgentId: String? = null

    /** 编辑模式下从挂载接口加载到的原始清单；null = 尚未成功加载 */
    private var serverMountedIds: List<String>? = null

    /** 本轮保存是否发起过挂载 PUT（决定「空勾选且原本为空」时是否可跳过） */
    private var mountPutAttempted: Boolean = false

    /** 最近一次成功保存的智能体表单：挂载失败后原样重按保存时，本体不再重复提交 */
    private var lastSavedForm: AgentForm? = null

    private val _uiState = MutableStateFlow(AgentEditorUiState())
    val uiState: StateFlow<AgentEditorUiState> = _uiState

    /** 一次性事件：保存成功 */
    private val _saved = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val saved: SharedFlow<Unit> = _saved.asSharedFlow()

    /** 一次性提示（string 资源 ID）：生成已受理 / 已完成，界面用 Toast 呈现 */
    private val _notices = MutableSharedFlow<Int>(extraBufferCapacity = 4, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val notices: SharedFlow<Int> = _notices.asSharedFlow()

    /** 202 之后等待 agent.updated 的窗口计时；事件先到就取消 */
    private var generatingTimeoutJob: Job? = null

    init {
        load()
        loadCustomTools()
        loadMcpServers()
        loadKnowledgeBases()
        loadSkills()
        observeAgentUpdates()
    }

    private fun load() {
        viewModelScope.launch {
            val providersResult = providerRepository.listProviders()
            val chatProviders = providersResult.getOrElse { emptyList() }
                .filter { it.capabilities.any { c -> c.wire == CAPABILITY_CHAT } }

            if (agentId.isEmpty()) {
                // 新建模式：没有挂载清单可回显，直接就绪
                _uiState.update {
                    it.copy(
                        isLoading = false,
                        chatProviders = chatProviders,
                        mountedSkillsState = CapabilityListState.READY,
                        // 默认选中第一个渠道与其第一个模型，减少手动输入；工具默认勾选六项
                        fields = defaultFields(chatProviders),
                    )
                }
                return@launch
            }

            agentRepository.getAgent(agentId).fold(
                onSuccess = { agent ->
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            error = null,
                            original = agent,
                            chatProviders = chatProviders,
                            fields = fieldsOf(agent, chatProviders),
                            avatarPreviewUrl = agent.avatarUrl,
                            themeColor = agent.themeColor,
                        )
                    }
                    // 内置智能体不能挂技能包（挂载接口对内置 404），不拉清单
                    if (!agent.isBuiltin) {
                        loadMountedSkills()
                    } else {
                        _uiState.update { it.copy(mountedSkillsState = CapabilityListState.READY) }
                    }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isLoading = false, error = error.message) }
                },
            )
        }
    }

    private fun loadCustomTools() {
        viewModelScope.launch {
            capabilityRepository.listCustomTools().fold(
                onSuccess = { tools ->
                    _uiState.update { it.copy(customTools = tools, customToolsState = CapabilityListState.READY) }
                },
                onFailure = {
                    _uiState.update { it.copy(customToolsState = CapabilityListState.FAILED) }
                },
            )
        }
    }

    private fun loadMcpServers() {
        viewModelScope.launch {
            capabilityRepository.listMcpServers().fold(
                onSuccess = { servers ->
                    _uiState.update { it.copy(mcpServers = servers, mcpServersState = CapabilityListState.READY) }
                },
                onFailure = {
                    _uiState.update { it.copy(mcpServersState = CapabilityListState.FAILED) }
                },
            )
        }
    }

    private fun loadKnowledgeBases() {
        viewModelScope.launch {
            capabilityRepository.listKnowledgeBases().fold(
                onSuccess = { bases ->
                    _uiState.update {
                        it.copy(knowledgeBases = bases, knowledgeBasesState = CapabilityListState.READY)
                    }
                },
                onFailure = {
                    _uiState.update { it.copy(knowledgeBasesState = CapabilityListState.FAILED) }
                },
            )
        }
    }

    /** 加载失败后的手动重试：只重拉对应列表，不影响其它分区 */
    fun retryCustomTools() {
        if (_uiState.value.customToolsState == CapabilityListState.LOADING) return
        _uiState.update { it.copy(customToolsState = CapabilityListState.LOADING) }
        loadCustomTools()
    }

    fun retryMcpServers() {
        if (_uiState.value.mcpServersState == CapabilityListState.LOADING) return
        _uiState.update { it.copy(mcpServersState = CapabilityListState.LOADING) }
        loadMcpServers()
    }

    fun retryKnowledgeBases() {
        if (_uiState.value.knowledgeBasesState == CapabilityListState.LOADING) return
        _uiState.update { it.copy(knowledgeBasesState = CapabilityListState.LOADING) }
        loadKnowledgeBases()
    }

    // ---- 技能包区（清单加载、勾选挂载、新建 / 编辑 / 删除 / 启停） ----

    private fun loadSkills() {
        viewModelScope.launch {
            skillRepository.listSkills().fold(
                onSuccess = { skills ->
                    _uiState.update { it.copy(skills = skills, skillsState = CapabilityListState.READY) }
                },
                onFailure = {
                    _uiState.update { it.copy(skillsState = CapabilityListState.FAILED) }
                },
            )
        }
    }

    /** 编辑模式：拉取该智能体当前挂载的技能包 ID 清单用于回显勾选 */
    private fun loadMountedSkills() {
        viewModelScope.launch {
            skillRepository.listAgentSkills(agentId).fold(
                onSuccess = { ids ->
                    serverMountedIds = ids
                    _uiState.update {
                        it.copy(
                            mountedSkillsState = CapabilityListState.READY,
                            mountNotSynced = false,
                            fields = it.fields.copy(mountedSkillIds = ids.toCollection(LinkedHashSet())),
                        )
                    }
                },
                onFailure = {
                    // 加载失败不吞：保存时要据此跳过挂载 PUT（空清单会误清全部挂载）
                    _uiState.update { it.copy(mountedSkillsState = CapabilityListState.FAILED) }
                },
            )
        }
    }

    /** 挂载清单加载失败后的手动重试：成功后保存才会携带挂载 PUT */
    fun retryMountedSkills() {
        if (agentId.isEmpty()) return
        if (_uiState.value.mountedSkillsState == CapabilityListState.LOADING) return
        _uiState.update { it.copy(mountedSkillsState = CapabilityListState.LOADING) }
        loadMountedSkills()
    }

    /** 技能包清单加载失败后的手动重试 */
    fun retrySkills() {
        if (_uiState.value.skillsState == CapabilityListState.LOADING) return
        _uiState.update { it.copy(skillsState = CapabilityListState.LOADING) }
        loadSkills()
    }

    /**
     * 挂载勾选：停用的技能包不可勾选（后端按 15103 拒绝）；满 20 个后其余置灰，
     * 这里对超限与停用再兜底一次。
     */
    fun onSkillToggle(skillId: String, checked: Boolean) {
        _uiState.update { state ->
            val mounted = state.fields.mountedSkillIds
            when {
                !checked -> state.copy(fields = state.fields.copy(mountedSkillIds = mounted - skillId))
                skillId in state.skills.filter { !it.enabled }.map { it.id }.toSet() -> state
                mounted.size >= com.poachedegg.agentmate.model.SKILL_MOUNT_MAX -> state
                else -> state.copy(fields = state.fields.copy(mountedSkillIds = mounted + skillId))
            }
        }
    }

    fun openSkillCreate() {
        _uiState.update {
            it.copy(
                skillDialogOpen = true,
                skillEditingId = null,
                skillName = "",
                skillContent = "",
                skillDescription = "",
                skillTriggersText = "",
                skillErrors = null,
                skillMetaFallback = false,
                skillError = null,
                skillFileTooLarge = false,
                skillFileTypeUnsupported = false,
            )
        }
    }

    /** 清单条目带全量字段，直接回填表单（内容可能是大文本，不再额外拉详情） */
    fun openSkillEdit(skill: Skill) {
        _uiState.update {
            it.copy(
                skillDialogOpen = true,
                skillEditingId = skill.id,
                skillName = skill.name,
                skillContent = skill.content,
                skillDescription = skill.description,
                skillTriggersText = skill.triggers.joinToString(separator = "，"),
                skillErrors = null,
                skillMetaFallback = false,
                skillError = null,
                skillFileTooLarge = false,
                skillFileTypeUnsupported = false,
            )
        }
    }

    fun dismissSkillDialog() {
        // 保存中不允许关：创建中途关掉再新建会撞「同用户下名称唯一」的 422
        if (_uiState.value.skillSaving) return
        _uiState.update { it.copy(skillDialogOpen = false) }
    }

    fun onSkillNameChange(v: String) = _uiState.update { it.copy(skillName = v, skillErrors = null, skillError = null) }
    fun onSkillContentChange(v: String) = _uiState.update { it.copy(skillContent = v, skillErrors = null, skillError = null) }
    fun onSkillDescriptionChange(v: String) = _uiState.update { it.copy(skillDescription = v, skillErrors = null) }
    fun onSkillTriggersChange(v: String) = _uiState.update { it.copy(skillTriggersText = v, skillErrors = null) }

    /**
     * 系统文件选择器选中的 .md 文件读入正文。[read] 在打开流之前已通过类型校验
     * （不接受的类型根本不读），由界面提供有界读取（至多 [SKILL_FILE_MAX_BYTES]
     * + 1 字节，不依赖提供方上报 SIZE）；解码、剥 BOM、长度校验都在这里收口，
     * 正文超限时按「正文超限」报错而不是把大文件塞进输入框。
     */
    fun onSkillFileSelected(fileName: String?, mimeType: String?, read: suspend () -> ByteArray?) {
        if (!SkillFormLogic.isAcceptableMarkdownFile(fileName, mimeType)) {
            _uiState.update {
                it.copy(
                    skillFileTypeUnsupported = true,
                    skillFileTooLarge = false,
                    skillFileReadFailed = false,
                )
            }
            return
        }
        viewModelScope.launch {
            _uiState.update {
                it.copy(skillFileTypeUnsupported = false, skillFileTooLarge = false, skillFileReadFailed = false)
            }
            val bytes = withContext(ioDispatcher) { runCatching { read() }.getOrNull() }
            when {
                // 读流失败（提供方异常 / 权限回收）与超限分开提示
                bytes == null -> _uiState.update { it.copy(skillFileReadFailed = true) }
                bytes.size > SKILL_FILE_MAX_BYTES -> _uiState.update { it.copy(skillFileTooLarge = true) }
                else -> {
                    val text = SkillFormLogic.stripBom(bytes.toString(Charsets.UTF_8))
                    if (text.length > SKILL_CONTENT_MAX) {
                        // 导入上限与正文上限对齐：超长不回填输入框
                        _uiState.update { it.copy(skillErrors = SkillFormErrors(contentTooLong = true)) }
                    } else {
                        _uiState.update { it.copy(skillContent = text) }
                    }
                }
            }
        }
    }

    /** 保存技能包（新建或编辑）：校验通过后提交，成功后刷新清单 */
    fun saveSkill() {
        val state = _uiState.value
        if (state.skillSaving) return
        val triggers = SkillFormLogic.parseTriggers(state.skillTriggersText)
        val errors = SkillFormLogic.validate(
            name = state.skillName,
            content = state.skillContent,
            description = state.skillDescription,
            triggers = triggers,
        )
        if (errors.hasError) {
            _uiState.update { it.copy(skillErrors = errors) }
            return
        }
        _uiState.update { it.copy(skillSaving = true, skillError = null) }
        viewModelScope.launch {
            val editingId = state.skillEditingId
            val result = if (editingId != null) {
                skillRepository.updateSkill(
                    skillId = editingId,
                    name = state.skillName,
                    content = state.skillContent,
                    // 表单里描述与触发词总在：空串 / 空数组即清空（编辑语义）
                    description = state.skillDescription,
                    triggers = triggers,
                    enabled = null,
                )
            } else {
                skillRepository.createSkill(
                    name = state.skillName,
                    content = state.skillContent,
                    // 描述与触发词留空不提交：由服务端用对话模型生成一次
                    description = state.skillDescription.ifBlank { null },
                    triggers = triggers.ifEmpty { null },
                )
            }
            result.fold(
                onSuccess = { saved ->
                    loadSkills()
                    if (editingId == null && !saved.metadataGenerated) {
                        // 元数据回退：留在表单里让用户补全（描述已回退为正文首段，直接回填）
                        _uiState.update {
                            it.copy(
                                skillSaving = false,
                                skillEditingId = saved.id,
                                skillName = saved.name,
                                skillContent = saved.content,
                                skillDescription = saved.description,
                                skillTriggersText = saved.triggers.joinToString(separator = "，"),
                                skillMetaFallback = true,
                            )
                        }
                    } else {
                        _uiState.update { it.copy(skillSaving = false, skillDialogOpen = false) }
                    }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(skillSaving = false, skillError = error.message) }
                },
            )
        }
    }

    fun confirmDeleteSkill(skill: Skill) {
        _uiState.update { it.copy(deletingSkill = skill) }
    }

    fun dismissDeleteSkill() {
        // 删除在途不允许关确认框（关了再开会出现重复删除请求）
        if (_uiState.value.skillDeleting) return
        _uiState.update { it.copy(deletingSkill = null) }
    }

    /** 删除技能包并从挂载清单移除（后端同时清理所有智能体上的挂载记录） */
    fun deleteSkill() {
        val target = _uiState.value.deletingSkill ?: return
        if (_uiState.value.skillDeleting) return
        _uiState.update { it.copy(skillDeleting = true, skillActionError = null) }
        viewModelScope.launch {
            skillRepository.deleteSkill(target.id).fold(
                onSuccess = {
                    _uiState.update {
                        it.copy(
                            skillDeleting = false,
                            deletingSkill = null,
                            fields = it.fields.copy(mountedSkillIds = it.fields.mountedSkillIds - target.id),
                        )
                    }
                    loadSkills()
                },
                onFailure = { error ->
                    // 确认框关掉再展示错误：提示不能被仍打开的确认框遮住
                    _uiState.update {
                        it.copy(skillDeleting = false, deletingSkill = null, skillActionError = error.message)
                    }
                },
            )
        }
    }

    /**
     * 启用 / 停用开关：只带 name / content / enabled，描述与触发词缺省保持原值
     * （也不影响 metadata_generated 的回退标记）。
     */
    fun toggleSkillEnabled(skill: Skill) {
        // 在途保护：同一时刻只允许一个启停请求，连点不叠加
        if (_uiState.value.skillTogglingId != null) return
        _uiState.update { it.copy(skillTogglingId = skill.id, skillActionError = null) }
        viewModelScope.launch {
            skillRepository.updateSkill(
                skillId = skill.id,
                name = skill.name,
                content = skill.content,
                description = null,
                triggers = null,
                enabled = !skill.enabled,
            ).fold(
                onSuccess = { saved ->
                    _uiState.update { st ->
                        st.copy(
                            skillTogglingId = null,
                            // 停用后不能再挂载（后端按 15103 拒绝）：从勾选集移除
                            fields = if (!saved.enabled) {
                                st.fields.copy(mountedSkillIds = st.fields.mountedSkillIds - saved.id)
                            } else {
                                st.fields
                            },
                        )
                    }
                    loadSkills()
                },
                onFailure = { error ->
                    _uiState.update { it.copy(skillTogglingId = null, skillActionError = error.message) }
                },
            )
        }
    }

    fun onNameChange(v: String) = updateFields { copy(name = v) }
    fun onDescriptionChange(v: String) = updateFields { copy(description = v) }
    fun onSystemPromptChange(v: String) = updateFields { copy(systemPrompt = v) }
    fun onGreetingChange(v: String) = updateFields { copy(greeting = v) }
    fun onSuggestedQuestionsChange(v: String) = updateFields { copy(suggestedQuestionsText = v) }
    fun onTemperatureChange(v: String) = updateFields { copy(temperatureText = v) }
    fun onTopPChange(v: String) = updateFields { copy(topPText = v) }
    fun onMaxTokensChange(v: String) = updateFields { copy(maxTokensText = v) }
    fun onModelIdChange(v: String) = updateFields { copy(modelId = v) }

    fun onProviderChange(providerId: String) {
        updateFields { copy(providerId = providerId) }
        // 切换渠道后模型默认取该渠道第一个模型
        val provider = _uiState.value.chatProviders.firstOrNull { it.id == providerId }
        val modelId = provider?.models?.firstOrNull()?.modelId.orEmpty()
        updateFields { copy(modelId = modelId) }
    }

    /** 工具引用勾选：内置裸名与 custom:/mcp: 引用统一处理 */
    fun onToolToggle(ref: String, checked: Boolean) {
        updateFields {
            copy(enabledTools = if (checked) enabledTools + ref else enabledTools - ref)
        }
    }

    /** 失效引用移除：只从勾选集中去掉，保存时不再携带 */
    fun onStaleToolRemove(ref: String) {
        updateFields { copy(enabledTools = enabledTools - ref) }
    }

    fun onKnowledgeBaseToggle(kbId: String, checked: Boolean) {
        updateFields {
            copy(knowledgeBaseIds = if (checked) knowledgeBaseIds + kbId else knowledgeBaseIds - kbId)
        }
    }

    fun onMemoryEnabledChange(enabled: Boolean) {
        updateFields { copy(memoryEnabled = enabled) }
    }

    /** 记忆范围切换（T1）：全局记忆 / 独立记忆，随保存提交 */
    fun onMemoryScopeChange(scope: MemoryScope) {
        updateFields { copy(memoryScope = scope) }
    }

    /** 语气切换：null = 跟随我的设置；错误标记随 updateFields 一并清掉 */
    fun onToneChange(tone: ReplyTone?) {
        updateFields { copy(tone = tone) }
    }

    /** 自定义语气描述输入：超过 100 字直接截断（服务端同上限，本地先行） */
    fun onToneCustomChange(text: String) {
        updateFields { copy(toneCustom = text.take(TONE_CUSTOM_MAX)) }
    }

    fun onAllowSubagentChange(enabled: Boolean) {
        updateFields { copy(allowSubagent = enabled) }
    }

    /** 选图后上传头像（字节已由界面层压到 2MB 以内并裁方） */
    fun onAvatarPicked(bytes: ByteArray) {
        if (_uiState.value.avatarUploading) return
        _uiState.update { it.copy(avatarUploading = true, avatarError = null, avatarQuotaExceeded = false) }
        viewModelScope.launch {
            agentRepository.uploadAvatar(bytes, "avatar_${System.currentTimeMillis()}.jpg", "image/jpeg")
                .onSuccess { fileId ->
                    _uiState.update {
                        it.copy(
                            avatarUploading = false,
                            avatarFileId = fileId,
                            avatarCleared = false,
                            // 预览所选图片：上传成功但还没有远端展示地址，先看本地字节
                            avatarPreviewModel = bytes,
                        )
                    }
                }
                .onFailure { error ->
                    _uiState.update {
                        it.copy(
                            avatarUploading = false,
                            avatarError = error.message,
                            avatarQuotaExceeded =
                                error is com.poachedegg.agentmate.data.remote.ApiException &&
                                    error.isStorageQuotaExceeded(),
                        )
                    }
                }
        }
    }

    /** 选图后本地压缩失败（界面用资源文案提示，不拼 "local" 之类的内部值） */
    fun onAvatarPickFailed() {
        _uiState.update { it.copy(avatarPickFailed = true) }
    }

    /** 清除头像：保存时显式携带 avatar_file_id=null */
    fun onAvatarClear() {
        _uiState.update {
            it.copy(
                avatarCleared = true,
                avatarFileId = null,
                avatarPreviewUrl = null,
                avatarPreviewModel = null,
                themeColor = null,
                avatarError = null,
                avatarQuotaExceeded = false,
            )
        }
    }

    // ---- 用 AI 生成头像（只对自己的自建智能体可用；服务端同步等待约 50 秒） ----

    fun openAvatarGenerateDialog() {
        if (!_uiState.value.canGenerateAvatar) return
        // 每次打开都是一次新的生成：清掉上一轮的描述与错误
        _uiState.update {
            it.copy(
                avatarGenerateDialogOpen = true,
                avatarGeneratePrompt = "",
                avatarGeneratePromptEmpty = false,
                avatarGenerateError = null,
            )
        }
    }

    fun dismissAvatarGenerateDialog() {
        // 生成请求在途不允许关：关了再开会撞同一段 50 秒等待，提示也难落位
        if (_uiState.value.avatarGenerateBusy) return
        _uiState.update { it.copy(avatarGenerateDialogOpen = false) }
    }

    /** 画面描述输入：契约上限 500 字，本地先行截断 */
    fun onAvatarGeneratePromptChange(text: String) {
        _uiState.update {
            it.copy(
                avatarGeneratePrompt = text.take(AVATAR_PROMPT_MAX),
                avatarGeneratePromptEmpty = false,
                avatarGenerateError = null,
            )
        }
    }

    fun submitAvatarGenerate() {
        val state = _uiState.value
        val agent = state.original ?: return
        if (state.avatarGenerateBusy || state.avatarGenerating) return
        val prompt = state.avatarGeneratePrompt.trim()
        if (prompt.isEmpty()) {
            _uiState.update { it.copy(avatarGeneratePromptEmpty = true, avatarGenerateError = null) }
            return
        }
        _uiState.update {
            it.copy(avatarGenerateBusy = true, avatarGenerateError = null, avatarGeneratePromptEmpty = false)
        }
        viewModelScope.launch {
            agentRepository.generateAvatar(agent.id, prompt).fold(
                onSuccess = { outcome ->
                    when (outcome) {
                        is AvatarGeneration.Completed -> {
                            // 头像已落在智能体上：表单头像状态同步为服务端值，
                            // 之后点保存不会把生成的头像覆盖掉
                            applyAgentAvatar(outcome.agent)
                            _notices.tryEmit(R.string.agent_avatar_generate_done)
                        }
                        AvatarGeneration.Pending -> {
                            startGeneratingWindow()
                            _notices.tryEmit(R.string.agent_avatar_generate_pending)
                        }
                    }
                    _uiState.update {
                        it.copy(
                            avatarGenerateBusy = false,
                            avatarGenerateDialogOpen = false,
                            avatarGeneratePrompt = "",
                        )
                    }
                },
                onFailure = { error ->
                    _uiState.update {
                        it.copy(avatarGenerateBusy = false, avatarGenerateError = failureOf(error))
                    }
                },
            )
        }
    }

    /** 把某次成功拿到的智能体头像状态同步进表单（生成 200 与 agent.updated 共用） */
    private fun applyAgentAvatar(agent: Agent) {
        generatingTimeoutJob?.cancel()
        generatingTimeoutJob = null
        _uiState.update {
            it.copy(
                original = agent,
                avatarFileId = agent.avatarFileId,
                avatarCleared = false,
                avatarPreviewUrl = agent.avatarUrl,
                avatarPreviewModel = null,
                themeColor = agent.themeColor,
                avatarGenerating = false,
                avatarError = null,
                avatarQuotaExceeded = false,
            )
        }
    }

    /** 202：进入「生成中」，超过 90 秒（约两个事件周期）还没等到事件就自动清除标记 */
    private fun startGeneratingWindow() {
        generatingTimeoutJob?.cancel()
        generatingTimeoutJob = viewModelScope.launch {
            delay(GENERATING_WINDOW_MS)
            if (_uiState.value.avatarGenerating) {
                _uiState.update { it.copy(avatarGenerating = false) }
            }
        }
        _uiState.update { it.copy(avatarGenerating = true) }
    }

    /**
     * agent.updated（智能体形象变更，载荷只有 agent_id）：重新拉取该智能体，
     * 就地换上头像与主题色并清除「生成中」。刷新是幂等的，重复事件无副作用；
     * 只认自己的目标智能体，别的智能体变更不打扰表单。
     */
    private fun observeAgentUpdates() {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                if (event is SyncEvent.AgentUpdated && agentId.isNotEmpty() && event.agentId == agentId) {
                    agentRepository.getAgent(agentId).onSuccess { agent ->
                        applyAgentAvatar(agent)
                    }
                }
            }
        }
    }

    /** 失败 → 类型化标记：界面据此出本地化文案（422 的后端说明原样透出） */
    private fun failureOf(error: Throwable): AvatarGenerateFailure {
        val api = error as? ApiException
        return when (api?.httpStatus) {
            null -> AvatarGenerateFailure.Other(api?.message)
            404 -> AvatarGenerateFailure.NotAllowed
            422 -> AvatarGenerateFailure.InvalidPrompt(api.message)
            429 -> AvatarGenerateFailure.RateLimited
            502 -> AvatarGenerateFailure.ServiceUnavailable
            else -> AvatarGenerateFailure.Other(api.message)
        }
    }

    fun submit() {
        val state = _uiState.value
        if (state.isSubmitting) return

        val name = state.fields.name.trim()
        var hasError = false
        if (name.isEmpty()) {
            _uiState.update { it.copy(nameError = true) }
            hasError = true
        }

        val temperature = state.fields.temperatureText.trim().toDoubleOrNull()
        val topP = state.fields.topPText.trim().toDoubleOrNull()
        val maxTokens = state.fields.maxTokensText.trim().toIntOrNull()
        val numericInvalid = temperature == null || topP == null || maxTokens == null ||
            temperature < 0 || temperature > 2 || topP < 0 || topP > 1 || maxTokens < 1
        if (numericInvalid) {
            _uiState.update { it.copy(numericError = true) }
            hasError = true
        }

        // 自定义语气必须填描述（去空白后非空，与服务端 422 同口径，本地先行）
        if (state.fields.tone == ReplyTone.CUSTOM && state.fields.toneCustom.isBlank()) {
            _uiState.update { it.copy(toneCustomError = true) }
            hasError = true
        }

        // 提示词里有格式不合法的占位符时提前拦截（后端同样 422，本地先行更友好）
        if (state.variables.hasInvalid) {
            _uiState.update { it.copy(invalidPlaceholders = state.variables.invalid) }
            return
        }

        // 编辑模式保持原渠道时 modelId 可能为空（内置智能体 model_id 为空串），
        // 此时按契约省略 model_config；新建/修改选择了渠道则要求模型非空
        val providerSelected = state.fields.providerId.isNotBlank()
        val modelConfig = if (providerSelected) {
            if (state.fields.modelId.isBlank()) {
                _uiState.update { it.copy(modelConfigError = true) }
                hasError = true
                null
            } else {
                AgentModelConfig(
                    providerId = state.fields.providerId,
                    modelId = state.fields.modelId.trim(),
                    temperature = temperature ?: DEFAULT_TEMPERATURE,
                    topP = topP ?: DEFAULT_TOP_P,
                    maxOutputTokens = maxTokens ?: DEFAULT_MAX_TOKENS,
                )
            }
        } else {
            null
        }

        if (hasError) return

        val form = AgentForm(
            name = name,
            description = state.fields.description.trim(),
            avatarFileId = if (state.avatarCleared) null else state.avatarFileId,
            clearAvatar = state.avatarCleared,
            systemPrompt = state.fields.systemPrompt.trim(),
            modelConfig = modelConfig,
            greeting = state.fields.greeting.trim(),
            suggestedQuestions = state.fields.suggestedQuestionsText
                .lines()
                .map { it.trim() }
                .filter { it.isNotEmpty() },
            enabledTools = state.fields.enabledTools.toList(),
            knowledgeBaseIds = state.fields.knowledgeBaseIds.toList(),
            memoryEnabled = state.fields.memoryEnabled,
            memoryScope = state.fields.memoryScope,
            // 跟随我的设置提交为 null；描述只在自定义时带值，其余传空串
            tone = state.fields.tone,
            toneCustom = if (state.fields.tone == ReplyTone.CUSTOM) {
                state.fields.toneCustom.trim()
            } else {
                ""
            },
            allowSubagent = state.fields.allowSubagent,
        )

        // 挂载清单按整体替换提交：勾选顺序去重、剔除停用项、截到上限 20
        val isBuiltin = state.original?.isBuiltin == true
        val mountIds = if (isBuiltin) {
            emptyList()
        } else {
            val disabled = state.skills.filter { !it.enabled }.map { it.id }.toSet()
            SkillFormLogic.buildMountList(state.fields.mountedSkillIds.toList(), disabled)
        }

        _uiState.update {
            it.copy(
                isSubmitting = true,
                submitError = null,
                mountFailed = false,
                mountNotSynced = false,
            )
        }
        viewModelScope.launch {
            // 本体已保存过（创建成功或上一轮更新成功）且表单未再改动：重按保存只补挂载，
            // 不再重复创建 / 更新智能体
            val bodyAlreadySaved = lastSavedForm == form
            val savedAgentId: String = when {
                createdAgentId != null && bodyAlreadySaved -> createdAgentId!!
                state.isEditMode && bodyAlreadySaved -> agentId
                else -> {
                    val result = if (state.isEditMode) {
                        agentRepository.updateAgent(agentId, form)
                    } else {
                        agentRepository.createAgent(form)
                    }
                    result.fold(
                        onSuccess = { agent ->
                            if (!state.isEditMode) {
                                // 记录创建结果：挂载失败后重按保存不再二次创建
                                createdAgentId = agent.id
                            }
                            lastSavedForm = form
                            agent.id
                        },
                        onFailure = { error ->
                            // 后端校验错误（如 11405 工具引用未知）的中文说明原样透出，不吞掉
                            _uiState.update { it.copy(isSubmitting = false, submitError = error.message) }
                            null
                        },
                    ) ?: return@launch
                }
            }

            // 挂载清单只在成功加载过时才整体替换：
            // - 加载中/失败时跳过 PUT（整体替换语义下，拿「没加载到」当「没挂载」
            //   会把智能体已有的挂载全部清掉），提示用户挂载未同步并给重试入口；
            // - 什么都没勾且服务端原本也没挂载、此前也没发起过 PUT 时同样跳过——
            //   别给既有保存流程新增一个可能失败的请求点。
            val mountSynced = !isBuiltin && _uiState.value.mountedSkillsState == CapabilityListState.READY
            val originallyEmpty = if (state.isEditMode) {
                serverMountedIds?.isEmpty() == true
            } else {
                true
            }
            val shouldPutMounts = mountSynced &&
                (mountIds.isNotEmpty() || !originallyEmpty || mountPutAttempted)
            if (shouldPutMounts) {
                mountPutAttempted = true
                val mounted = skillRepository.replaceAgentSkills(savedAgentId, mountIds)
                if (mounted.isFailure) {
                    _uiState.update {
                        it.copy(
                            isSubmitting = false,
                            mountFailed = true,
                            submitError = mounted.exceptionOrNull()?.message,
                        )
                    }
                    return@launch
                }
            } else if (!isBuiltin && !mountSynced) {
                // 挂载清单没同步成功：智能体已保存，但勾选区不反映服务端状态
                _uiState.update { it.copy(mountNotSynced = true) }
            }
            _uiState.update { it.copy(isSubmitting = false) }
            _saved.tryEmit(Unit)
        }
    }

    private fun updateFields(reducer: AgentEditorFields.() -> AgentEditorFields) {
        _uiState.update {
            it.copy(
                fields = it.fields.reducer(),
                nameError = false,
                modelConfigError = false,
                numericError = false,
                toneCustomError = false,
                submitError = null,
            )
        }
    }

    private fun defaultFields(chatProviders: List<Provider>) = AgentEditorFields(
        providerId = chatProviders.firstOrNull()?.id.orEmpty(),
        modelId = chatProviders.firstOrNull()?.models?.firstOrNull()?.modelId.orEmpty(),
        // 新建默认勾选六项内置工具（不含按张计费与写操作类），与网页端一致
        enabledTools = DEFAULT_ENABLED_TOOL_WIRES,
        memoryEnabled = true,
        memoryScope = MemoryScope.GLOBAL,
        // 新建默认跟随用户的对话偏好
        tone = null,
        allowSubagent = false,
    )

    private fun fieldsOf(agent: Agent, chatProviders: List<Provider>): AgentEditorFields {
        val config = agent.modelConfig
        val providerId = config.providerId.ifBlank { chatProviders.firstOrNull()?.id.orEmpty() }
        val selected = chatProviders.firstOrNull { it.id == providerId }
        val modelId = config.modelId.ifBlank { selected?.models?.firstOrNull()?.modelId.orEmpty() }
        return AgentEditorFields(
            name = agent.name,
            description = agent.description,
            systemPrompt = agent.systemPrompt,
            greeting = agent.greeting,
            suggestedQuestionsText = agent.suggestedQuestions.joinToString(separator = "\n"),
            providerId = providerId,
            modelId = modelId,
            temperatureText = config.temperature.toString(),
            topPText = config.topP.toString(),
            maxTokensText = config.maxOutputTokens.toString(),
            // 按 agent 保存的引用串原样回显（含 custom:/mcp: 与未知项），顺序不变
            enabledTools = agent.enabledTools.toCollection(LinkedHashSet()),
            knowledgeBaseIds = agent.knowledgeBaseIds.toCollection(LinkedHashSet()),
            memoryEnabled = agent.memoryEnabled,
            memoryScope = agent.memoryScope,
            // null（含未知取值兜底）= 跟随；自定义描述原样回显
            tone = agent.tone,
            toneCustom = agent.toneCustom,
            allowSubagent = agent.allowSubagent,
        )
    }

    private companion object {
        const val CAPABILITY_CHAT = "chat"
        const val DEFAULT_TEMPERATURE = 0.7
        const val DEFAULT_TOP_P = 1.0
        const val DEFAULT_MAX_TOKENS = 4096
        const val TONE_CUSTOM_MAX = 100

        /** 生成头像的画面描述上限（契约 AgentAvatarGenerateRequest.prompt maxLength） */
        const val AVATAR_PROMPT_MAX = 500

        /** 202 之后等待 agent.updated 的窗口：服务端同步等待约 50 秒，留足一倍冗余 */
        const val GENERATING_WINDOW_MS = 90_000L
    }
}
