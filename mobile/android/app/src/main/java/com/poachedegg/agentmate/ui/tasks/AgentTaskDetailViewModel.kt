package com.poachedegg.agentmate.ui.tasks

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskDetail
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.remote.dto.isTerminal
import com.poachedegg.agentmate.data.repository.AgentTaskRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.SyncEvent
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 自主任务详情页状态 */
data class AgentTaskDetailUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 轮询 / 事件刷新中（不打扰已有内容） */
    val isRefreshing: Boolean = false,
    /** 首屏失败说明，重试按钮清掉它 */
    val error: String? = null,
    /** 任务详情（含步骤）；首屏成功后非 null */
    val detail: AgentTaskDetail? = null,
    /** 干预操作失败的提示（Snackbar 展示后清除） */
    val actionError: String? = null,
    /** 干预操作在途：防连点 */
    val actionRunning: Boolean = false,
    /** 「恢复」对话框：非 null 表示打开 */
    val resumeForm: AgentTaskResumeFormState? = null,
    /** 恢复表单的前置校验错误 */
    val resumeFormError: AgentTaskResumeFormError? = null,
    /** 本机已请求暂停（运行中任务的暂停是标记，执行侧轮间才收口成 paused） */
    val pauseRequested: Boolean = false,
    /** 主对话会话 ID（无会话任务的确认入口回退到主对话，与网站端同口径） */
    val mainConversationId: String? = null,
    /** 删除成功：界面导航返回后由 ViewModel 消费 */
    val deleted: Boolean = false,
)

/**
 * 自主任务详情页 ViewModel：详情（内嵌步骤）、进行中任务的 5 秒静默轮询
 * （由界面按 [shouldPoll] 驱动）、`agent_task.progress` 事件（步骤整页替换，
 * 事件先于在途轮询时旧响应作废 + 补拉）、暂停（排队直接暂停 / 运行中请求
 * 暂停，失败回滚标记）、恢复（可附指示并放宽轮数 / 费用上限）、取消与删除
 * （仅终态）。
 */
@HiltViewModel
class AgentTaskDetailViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val repository: AgentTaskRepository,
    syncEventSource: SyncEventSource,
    // 无会话任务的确认入口回退到主对话（服务端对这类任务的确认卡也发在主对话）
    private val mainConversationCache: com.poachedegg.agentmate.ui.main.MainConversationCache,
) : ViewModel() {

    // 路由进入时来自 SavedStateHandle；双栏右栏挂载时没有路由参数，
    // 由 bind() 注入选中项（构造时为空则不加载，等 bind）
    private var taskId: String = savedStateHandle.get<String>("taskId").orEmpty()

    private val _uiState = MutableStateFlow(AgentTaskDetailUiState())
    val uiState: StateFlow<AgentTaskDetailUiState> = _uiState.asStateFlow()

    /** 详情的数据纪元序号：刷新与事件自增，使在途结果失效（防旧响应覆盖新事件） */
    private var detailSeq = 0

    /** 刷新在途时又收到刷新请求（事件 / 轮询）：当前请求结束后补拉一轮 */
    private var refreshQueued = false

    /**
     * 终态事件后的补拉尚未成功：终态后界面轮询即停，但 result / usage 可能
     * 尚未回填，失败要限次重试直到成功一次。
     */
    private var terminalRefreshPending = false
    private var terminalRetryAttempts = 0

    init {
        _uiState.update { it.copy(mainConversationId = mainConversationCache.conversationId) }
        if (taskId.isNotEmpty()) refresh()
        observeSync(syncEventSource)
    }

    /** 双栏右栏挂载：注入选中的任务并刷新（重复绑定同一 id 不重复请求） */
    fun bind(taskId: String) {
        if (this.taskId == taskId) return
        this.taskId = taskId
        refresh()
    }

    /**
     * 同步事件分发入口：本任务的 `agent_task.progress` 到达即把事件里的步骤
     * 与状态就地整页替换（快于重新拉详情）；随后作废在途轮询、补拉一次拿
     * 暂停原因 / 用量等事件里没有的字段。
     */
    private fun observeSync(syncEventSource: SyncEventSource) {
        viewModelScope.launch {
            syncEventSource.events.collect { event ->
                if (event is SyncEvent.AgentTaskProgress && event.taskId == taskId) applyProgress(event)
            }
        }
    }

    /** progress 事件：状态与步骤整页替换；已落库的详情没有对应任务时忽略 */
    private fun applyProgress(event: SyncEvent.AgentTaskProgress) {
        // 在途轮询的旧响应作废：先到的事件（新）不能被先发出、后返回的旧数据覆盖
        detailSeq += 1
        val status = AgentTaskStatus.fromWire(event.status)
        _uiState.update { state ->
            val detail = state.detail ?: return@update state
            state.copy(
                // 事件不带 pause_reason 等字段：只覆盖状态与步骤，其余靠紧随的补拉
                detail = detail.copy(
                    task = detail.task.copy(status = status),
                    steps = sortSteps(event.steps).ifEmpty { detail.steps },
                ),
                // 请求暂停收口成 paused（事件状态不再是 running）后本地「暂停请求中」标记失效
                pauseRequested = state.pauseRequested && status == AgentTaskStatus.RUNNING,
            )
        }
        // 终态后界面轮询即停：至少要成功刷新一次拿 result / usage 回填
        if (status.isTerminal) {
            terminalRefreshPending = true
            terminalRetryAttempts = 0
        }
        silentRefresh()
    }

    /** 首屏 / 出错重试 */
    fun refresh() {
        detailSeq += 1
        _uiState.update { it.copy(isLoading = true, error = null) }
        loadDetail()
    }

    /**
     * 轮询与 progress 事件共用的静默刷新：不点亮加载态，失败静默。在途时
     * 只记「需要再刷新」，当前请求结束后补拉——事件到达时若轮询在途，直接
     * 返回会让事件结果被随后返回的旧响应覆盖。
     */
    fun silentRefresh() {
        if (_uiState.value.isLoading || _uiState.value.isRefreshing || _uiState.value.actionRunning) {
            refreshQueued = true
            return
        }
        val seq = detailSeq
        _uiState.update { it.copy(isRefreshing = true) }
        viewModelScope.launch {
            val result = repository.detail(taskId)
            if (seq != detailSeq) {
                // 在途结果已被事件 / 手动刷新作废：只收尾加载态，下面按需补拉
                _uiState.update { it.copy(isRefreshing = false) }
            } else {
                result.fold(
                    onSuccess = { detail ->
                        _uiState.update {
                            it.copy(
                                isRefreshing = false,
                                detail = detail,
                                error = null,
                                pauseRequested = it.pauseRequested && isPauseRequested(detail.task),
                            )
                        }
                        // 终态任务成功刷新一次：补拉完成，不再重试
                        if (detail.task.status.isTerminal) {
                            terminalRefreshPending = false
                            terminalRetryAttempts = 0
                        }
                    },
                    onFailure = { _ ->
                        _uiState.update { it.copy(isRefreshing = false) }
                    },
                )
            }
            if (refreshQueued) {
                refreshQueued = false
                silentRefresh()
            } else if (terminalRefreshPending && _uiState.value.resumeForm == null) {
                scheduleTerminalRetry()
            }
        }
    }

    /** 终态补拉失败后的限次重试（任务可能已被删除：最多 3 次，间隔 5 秒） */
    private fun scheduleTerminalRetry() {
        if (terminalRetryAttempts >= TERMINAL_RETRY_MAX) return
        terminalRetryAttempts += 1
        viewModelScope.launch {
            delay(TERMINAL_RETRY_DELAY_MS)
            silentRefresh()
        }
    }

    private fun loadDetail() {
        val seq = detailSeq
        viewModelScope.launch {
            repository.detail(taskId).fold(
                onSuccess = { detail ->
                    if (seq != detailSeq) return@launch
                    if (detail.task.status.isTerminal) {
                        terminalRefreshPending = false
                        terminalRetryAttempts = 0
                    }
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            detail = detail,
                            error = null,
                            pauseRequested = it.pauseRequested && isPauseRequested(detail.task),
                        )
                    }
                },
                onFailure = { e ->
                    if (seq != detailSeq) return@launch
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    // ---- 干预 ----

    /** 暂停：排队直接 paused；运行中置请求暂停标记（按钮立即进入「请求中」态） */
    fun pause() {
        if (_uiState.value.actionRunning) return
        if (_uiState.value.detail?.task?.status == AgentTaskStatus.RUNNING) {
            _uiState.update { it.copy(pauseRequested = true) }
        }
        runAction { repository.pause(taskId, guidance = null) }
    }

    /** 打开「恢复」对话框：paused(limit) 预填放宽上限（轮数取已用 + 5 与当前上限的较大者） */
    fun openResume() {
        val detail = _uiState.value.detail
        val relaxLimit = detail?.task?.pauseReason == AgentTaskPauseReason.LIMIT
        _uiState.update {
            it.copy(
                resumeForm = if (relaxLimit) {
                    // 预填当前约束让用户在其上放宽（轮数必大于已用；费用按现状），
                    // 否则按默认表单恢复会立刻再次撞上限
                    AgentTaskResumeFormState(
                        maxRounds = suggestedResumeMaxRounds(
                            roundsUsed = detail.task.roundsUsed,
                            currentMaxRounds = detail.task.maxRounds,
                        ).toString(),
                        costLimit = detail.task.costLimitCents?.let { cents -> formatCostCents(cents.toLong()) }
                            .orEmpty(),
                    )
                } else {
                    AgentTaskResumeFormState()
                },
                resumeFormError = null,
            )
        }
    }

    fun dismissResume() {
        if (_uiState.value.actionRunning) return
        _uiState.update { it.copy(resumeForm = null, resumeFormError = null) }
    }

    fun updateResumeForm(transform: (AgentTaskResumeFormState) -> AgentTaskResumeFormState) {
        _uiState.update {
            val form = it.resumeForm ?: return@update it
            it.copy(resumeForm = transform(form), resumeFormError = null)
        }
    }

    /** 恢复（仅已暂停）：先前置校验，通过后提交并关对话框 */
    fun resume() {
        val form = _uiState.value.resumeForm ?: return
        if (_uiState.value.actionRunning) return
        val roundsUsed = _uiState.value.detail?.task?.roundsUsed ?: 0
        val validationError = validateResumeForm(form, roundsUsed)
        if (validationError != null) {
            _uiState.update { it.copy(resumeFormError = validationError) }
            return
        }
        val input = toAgentTaskResumeInput(form)
        _uiState.update { it.copy(resumeForm = null, resumeFormError = null) }
        runAction { repository.resume(taskId, input) }
    }

    /** 取消（排队中 / 运行中） */
    fun cancel() {
        runAction { repository.cancel(taskId) }
    }

    /** 删除（仅终态；非终态由界面隐藏入口，409 时透出后端中文说明） */
    fun delete() {
        if (_uiState.value.actionRunning) return
        _uiState.update { it.copy(actionRunning = true) }
        viewModelScope.launch {
            repository.delete(taskId).fold(
                onSuccess = {
                    _uiState.update { it.copy(actionRunning = false, deleted = true) }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(actionRunning = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    private fun runAction(call: suspend () -> Result<AgentTask>) {
        if (_uiState.value.actionRunning) return
        _uiState.update { it.copy(actionRunning = true) }
        viewModelScope.launch {
            call().fold(
                onSuccess = { task ->
                    _uiState.update { state ->
                        state.copy(
                            actionRunning = false,
                            detail = state.detail?.let { d -> d.copy(task = task) },
                            pauseRequested = isPauseRequested(task),
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update {
                        it.copy(
                            actionRunning = false,
                            actionError = e.message ?: "",
                            // 暂停请求失败：乐观置上的「请求中」标记按当前详情回滚
                            pauseRequested = it.detail?.task?.let { task -> isPauseRequested(task) } ?: false,
                        )
                    }
                },
            )
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    /** 界面消费掉「删除成功」标记，避免返回后再触发 */
    fun consumeDeleted() {
        _uiState.update { it.copy(deleted = false) }
    }

    private companion object {
        const val TERMINAL_RETRY_MAX = 3
        const val TERMINAL_RETRY_DELAY_MS = 5_000L
    }
}
