package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.SyncEvent
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.update
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 智能体详情页状态 */
data class AgentDetailUiState(
    val isLoading: Boolean = true,
    val agent: Agent? = null,
    val error: String? = null,
    /** 正在克隆/删除时的提交态 */
    val isWorking: Boolean = false,
    /** 操作失败的提示（后端中文说明） */
    val actionError: String? = null,
    /** 删除遇到 409 冲突时正在使用该智能体的会话数（界面弹确认框） */
    val deleteConflictCount: Int? = null,
)

@HiltViewModel
class AgentDetailViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val agentRepository: AgentRepository,
    // 同步事件（生产注入 SyncChannelManager；手工构造默认无事件，既有单测不感知）
    private val syncEventSource: SyncEventSource =
        com.poachedegg.agentmate.data.sync.NoopSyncEventSource,
) : ViewModel() {

    // 路由进入时来自 SavedStateHandle；双栏右栏挂载时没有路由参数，
    // 由 bind() 注入选中项（构造时为空则不加载，等 bind）
    private var boundAgentId: String = savedStateHandle.get<String>("agentId").orEmpty()

    val agentId: String get() = boundAgentId

    private val _uiState = MutableStateFlow(AgentDetailUiState())
    val uiState: StateFlow<AgentDetailUiState> = _uiState

    /** 一次性事件：克隆成功，携带新智能体 ID */
    private val _cloned = MutableSharedFlow<String>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val cloned: SharedFlow<String> = _cloned.asSharedFlow()

    /** 一次性事件：删除成功 */
    private val _deleted = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val deleted: SharedFlow<Unit> = _deleted.asSharedFlow()

    init {
        if (boundAgentId.isNotEmpty()) load()
        observeAgentUpdates()
    }

    /** 双栏右栏挂载：注入选中的智能体并加载（重复绑定同一 id 不重复请求） */
    fun bind(agentId: String) {
        if (boundAgentId == agentId) return
        boundAgentId = agentId
        load()
    }

    fun load() {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            agentRepository.getAgent(agentId).fold(
                onSuccess = { agent ->
                    _uiState.update { it.copy(isLoading = false, agent = agent, error = null) }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isLoading = false, error = error.message) }
                },
            )
        }
    }

    /**
     * agent.updated（智能体形象变更，载荷只有 agent_id）：与本页是同一智能体时
     * 重新拉取并就地替换，不转圈不回错误态；别人的智能体变更不打扰。重复事件幂等。
     */
    private fun observeAgentUpdates() {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                if (event is SyncEvent.AgentUpdated &&
                    boundAgentId.isNotEmpty() &&
                    event.agentId == boundAgentId
                ) {
                    agentRepository.getAgent(boundAgentId).onSuccess { agent ->
                        _uiState.update { it.copy(agent = agent, error = null) }
                    }
                }
            }
        }
    }

    /** 克隆内置智能体；没有对话渠道时后端返回引导提示，原样展示 */
    fun clone() {
        val current = _uiState.value.agent ?: return
        if (_uiState.value.isWorking) return
        _uiState.update { it.copy(isWorking = true, actionError = null) }
        viewModelScope.launch {
            agentRepository.cloneAgent(current.id, name = null).fold(
                onSuccess = { clonedAgent ->
                    _uiState.update { it.copy(isWorking = false) }
                    _cloned.tryEmit(clonedAgent.id)
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isWorking = false, actionError = error.message) }
                },
            )
        }
    }

    fun delete() = delete(force = false)

    /** 删除：409（有会话引用）时解析会话数供界面弹确认框；其余错误原样展示 */
    private fun delete(force: Boolean) {
        if (_uiState.value.isWorking) return
        _uiState.update { it.copy(isWorking = true, actionError = null) }
        viewModelScope.launch {
            agentRepository.deleteAgent(agentId, force = force).fold(
                onSuccess = {
                    _uiState.update { it.copy(isWorking = false, deleteConflictCount = null) }
                    _deleted.tryEmit(Unit)
                },
                onFailure = { error ->
                    val conflictCount = (error as? ApiException)
                        ?.takeIf { it.httpStatus == 409 }
                        ?.data?.let { data ->
                            (data as? JsonObject)?.get("conversation_count")
                                ?.let { (it as? JsonPrimitive)?.content?.toIntOrNull() }
                        }
                    if (conflictCount != null) {
                        _uiState.update { it.copy(isWorking = false, deleteConflictCount = conflictCount) }
                    } else {
                        _uiState.update { it.copy(isWorking = false, actionError = error.message) }
                    }
                },
            )
        }
    }

    /** 用户确认连同会话一起删除（force=true） */
    fun confirmForceDelete() {
        _uiState.update { it.copy(deleteConflictCount = null) }
        delete(force = true)
    }

    fun dismissDeleteConflict() {
        _uiState.update { it.copy(deleteConflictCount = null) }
    }

    fun dismissActionError() {
        _uiState.update { it.copy(actionError = null) }
    }
}
