package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.SyncEvent
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 智能体列表页状态：加载、错误（后端中文说明）、内置与我的两个分组 */
data class AgentsUiState(
    val isLoading: Boolean = true,
    val isRefreshing: Boolean = false,
    val error: String? = null,
    val builtinAgents: List<Agent> = emptyList(),
    val myAgents: List<Agent> = emptyList(),
    /** 是否已有具备对话能力的渠道；没有时展示引导 */
    val hasChatProvider: Boolean = true,
) {
    val isEmpty: Boolean get() = builtinAgents.isEmpty() && myAgents.isEmpty()
}

@HiltViewModel
class AgentsViewModel @Inject constructor(
    private val agentRepository: AgentRepository,
    private val providerRepository: ProviderRepository,
    // 同步事件（生产注入 SyncChannelManager；手工构造默认无事件，既有单测不感知）
    private val syncEventSource: SyncEventSource =
        com.poachedegg.agentmate.data.sync.NoopSyncEventSource,
) : ViewModel() {

    private val _uiState = MutableStateFlow(AgentsUiState())
    val uiState: StateFlow<AgentsUiState> = _uiState

    init {
        refresh()
        observeAgentUpdates()
    }

    /** 首次加载与返回列表页时的刷新共用 */
    fun refresh() {
        if (_uiState.value.isRefreshing) return
        _uiState.update { it.copy(isRefreshing = true) }
        viewModelScope.launch {
            val agents = agentRepository.listAgents()
            val providers = providerRepository.listProviders()
            agents.fold(
                onSuccess = { list ->
                    _uiState.update { state ->
                        state.copy(
                            isLoading = false,
                            isRefreshing = false,
                            error = null,
                            builtinAgents = list.filter { it.isBuiltin },
                            myAgents = list.filter { !it.isBuiltin },
                        )
                    }
                },
                onFailure = { error ->
                    _uiState.update {
                        it.copy(isLoading = false, isRefreshing = false, error = error.message)
                    }
                },
            )
            // 渠道查询失败只影响引导展示，不作为列表错误
            providers.onSuccess { providers ->
                _uiState.update { state ->
                    state.copy(hasChatProvider = providers.any { p -> p.capabilities.any { it.wire == "chat" } })
                }
            }
        }
    }

    /**
     * agent.updated（智能体形象变更，载荷只有 agent_id）：重新拉取该智能体，
     * 只替换同 id 的那一条（内置 / 自建两个分组都可能命中）；重复事件幂等。
     */
    private fun observeAgentUpdates() {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                if (event is SyncEvent.AgentUpdated) refreshAgent(event.agentId)
            }
        }
    }

    private fun refreshAgent(agentId: String) {
        viewModelScope.launch {
            agentRepository.getAgent(agentId).onSuccess { agent ->
                _uiState.update { state ->
                    state.copy(
                        builtinAgents = state.builtinAgents.map { if (it.id == agentId) agent else it },
                        myAgents = state.myAgents.map { if (it.id == agentId) agent else it },
                    )
                }
            }
        }
    }
}
