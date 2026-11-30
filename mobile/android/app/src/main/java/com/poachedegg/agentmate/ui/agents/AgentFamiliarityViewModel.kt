package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AgentFamiliarityRepository
import com.poachedegg.agentmate.model.AgentFamiliarity
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 熟悉度加载状态：数据与错误互斥出现，空态由「data 有值但分数为 0」承载 */
data class AgentFamiliarityUiState(
    val isLoading: Boolean = true,
    val data: AgentFamiliarity? = null,
    /** 失败说明（后端中文信息）；徽标用它判断「静默不显示」 */
    val error: String? = null,
)

/**
 * 熟悉度加载：详情页卡片与列表徽标共用一份逻辑，各自按 agentId 分 key 取
 * VM（每个智能体一份，互不串数据、互不阻塞）。路由进入时没有 id 参数，
 * 由 bind() 注入选中项；重复绑定同一 id 不重复请求。
 */
@HiltViewModel
class AgentFamiliarityViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val familiarityRepository: AgentFamiliarityRepository,
) : ViewModel() {

    private var boundAgentId: String = savedStateHandle.get<String>("agentId").orEmpty()

    val agentId: String get() = boundAgentId

    private val _uiState = MutableStateFlow(AgentFamiliarityUiState())
    val uiState: StateFlow<AgentFamiliarityUiState> = _uiState

    init {
        if (boundAgentId.isNotEmpty()) load()
    }

    /** 注入要展示的智能体并加载（挂在 hiltViewModel(key = …) 下，通常首次就绪） */
    fun bind(agentId: String) {
        if (boundAgentId == agentId) return
        boundAgentId = agentId
        load()
    }

    /** 首次加载与失败重试共用；失败清掉旧数据，界面回到失败态（与网站一致） */
    fun load() {
        if (boundAgentId.isEmpty()) return
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            familiarityRepository.getFamiliarity(boundAgentId).fold(
                onSuccess = { data ->
                    _uiState.update { it.copy(isLoading = false, data = data, error = null) }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isLoading = false, data = null, error = error.message) }
                },
            )
        }
    }
}
