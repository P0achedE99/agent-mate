package com.poachedegg.agentmate.ui.voicenote

import androidx.annotation.StringRes
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest
import com.poachedegg.agentmate.data.repository.VoiceNoteRepository
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 详情页轮询间隔：非终态每 3 秒拉一次（与任务口径一致） */
internal const val DETAIL_POLL_INTERVAL_MS = 3_000L

/** 详情页状态 */
data class VoiceNoteDetailUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 首屏失败说明 */
    val error: String? = null,
    val note: VoiceNote? = null,
    /** 拿到 audio_urls 的墙钟时间：回听过期判断与重拉详情用 */
    val audioFetchedAtMs: Long = 0L,
    /** 行内操作（重试/整理/保存/删除）进行中 */
    val busy: Boolean = false,
    /** 行内操作失败提示（后端中文说明），Snackbar 展示后清除 */
    val actionError: String? = null,
    // ---- 会议纪要（S17） ----
    /** 会议纪要；还没有（或已删除）为 null */
    val minutes: com.poachedegg.agentmate.model.VoiceNoteMinutes? = null,
    /** 纪要「存在与否」是否已确认：拉到过内容、或确认了没有（hasMinutes=false / 已删除） */
    val minutesReady: Boolean = false,
    /** 纪要拉取中（hasMinutes=true 但还没拿到内容：此时绝不能出「生成」入口） */
    val minutesLoading: Boolean = false,
    /** 纪要拉取失败（可重试；确认不了存在与否，同样不出「生成」入口） */
    val minutesLoadError: Boolean = false,
    /** 生成中（同步接口可能几十秒；按钮 loading 防重复点击） */
    val generatingMinutes: Boolean = false,
    /** 纪要编辑态草稿；null = 浏览态 */
    val minutesDraft: MinutesDraft? = null,
    /** 草稿本地校验错误（保存按钮点击时判） */
    val minutesDraftError: MinutesDraftError? = null,
    /** 保存纪要中 */
    val savingMinutes: Boolean = false,
    /** 建待办进行中 */
    val creatingTodos: Boolean = false,
    /** 删除纪要进行中（防连点） */
    val deletingMinutes: Boolean = false,
    /** 勾选的待办事项 ID 集合（只勾还没建成待办的才有意义） */
    val checkedItemIds: Set<String> = emptySet(),
    /** 最近一次建待办的逐条结果（失败的条目在卡片上就地显示原因） */
    val todosResults: List<VoiceNoteMinutesTodoItemResult> = emptyList(),
    /** 操作成功提示的文案资源（生成/保存/删除/建待办），Snackbar 展示后清除 */
    @StringRes val infoRes: Int? = null,
    /** 提示的数字参数（建成待办的条数） */
    val infoArg: Int? = null,
)

/** 一次性界面事件 */
sealed interface VoiceNoteDetailUiEvent {
    /** 删除成功，回到列表 */
    data object Deleted : VoiceNoteDetailUiEvent
}

/**
 * 速记详情页 ViewModel（V2/V3/S17）：详情加载、非终态 3 秒轮询（经
 * repeatOnLifecycle 收集，离开页面即停）、逐段回听地址的新鲜度维护、
 * 交给助手整理、失败重试、编辑标题与标签、删除；会议纪要的生成 / 查看 /
 * 编辑整份保存 / 勾选建待办 / 重新生成 / 删除。
 */
@HiltViewModel
class VoiceNoteDetailViewModel @Inject constructor(
    private val repository: VoiceNoteRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(VoiceNoteDetailUiState())
    val uiState: StateFlow<VoiceNoteDetailUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<VoiceNoteDetailUiEvent>(extraBufferCapacity = 4)
    val events: SharedFlow<VoiceNoteDetailUiEvent> = _events.asSharedFlow()

    /** 首屏加载；成功后把 note 与回听地址时间写进状态，已有纪要的拉一次纪要 */
    fun refresh(noteId: String) {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            repository.getNote(noteId).fold(
                onSuccess = { note -> applyNote(note) },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    /** 只为换新的回听地址拉一次详情（不带整屏 loading，不打断播放中的页面） */
    fun refreshAudioUrls(noteId: String) {
        viewModelScope.launch {
            repository.getNote(noteId).fold(
                onSuccess = { note -> applyNote(note) },
                onFailure = { /* 静默：界面侧已有失败反馈，用户可再点一次 */ },
            )
        }
    }

    /**
     * 非终态轮询流。第一版在这里直接读 note，null 就结束——但页面与首屏
     * 请求在同一帧启动轮询，那时 note 还没回来，流立刻结束；到终态也结束，
     * 重试/整理把它推回非终态后无人再拉。改成响应状态：先等首个非空详情，
     * 到终态不结束，挂起等下一次详情变化（重试/整理成功）再继续；离开页面
     * 时收集被取消（repeatOnLifecycle），即停。单次拉取失败静默跳过。
     */
    fun polling(noteId: String) = flow {
        while (true) {
            val current = _uiState.first { it.note != null && shouldPoll(it.note) }.note!!
            delay(DETAIL_POLL_INTERVAL_MS)
            repository.getNote(current.id).fold(
                onSuccess = { note ->
                    applyNote(note)
                    emit(note)
                },
                onFailure = { /* 轮询单次失败不打断 */ },
            )
        }
    }

    /** 交给助手整理：要求可空（服务端用默认要求） */
    fun refine(noteId: String, instruction: String?) {
        submitAction {
            repository.refineNote(noteId, instruction?.trim()?.takeIf { it.isNotEmpty() })
        }
    }

    /** 转写失败重试（转写/润色失败都走这个入口，服务端按失败类型续传） */
    fun retry(noteId: String) {
        submitAction { repository.retryNote(noteId) }
    }

    /** 保存标题与标签（整组替换） */
    fun updateMeta(noteId: String, title: String, tags: List<String>) {
        submitAction {
            repository.updateNote(
                noteId = noteId,
                title = title.trim().takeIf { it.isNotEmpty() },
                tags = tags.map { it.trim() }.filter { it.isNotEmpty() }.distinct(),
            )
        }
    }

    /** 删除（界面先二次确认），成功后发事件回列表 */
    fun delete(noteId: String) {
        if (_uiState.value.busy) return
        _uiState.update { it.copy(busy = true, actionError = null) }
        viewModelScope.launch {
            repository.deleteNote(noteId).fold(
                onSuccess = {
                    _uiState.update { it.copy(busy = false) }
                    _events.tryEmit(VoiceNoteDetailUiEvent.Deleted)
                },
                onFailure = { e ->
                    _uiState.update { it.copy(busy = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 会议纪要（S17） ----

    /**
     * 拉一次纪要；还没有（404/13311）按「没有」处理确认缺席，不报错。
     * 失败时进入「加载失败」态（不确认存在与否，界面不出「生成」入口），可重试。
     * 自动重试（轮询详情触发）只保留行内错误，不弹提示；用户点「重试」失败时才弹。
     */
    fun loadMinutes(noteId: String) {
        loadMinutesInternal(noteId, fromUser = false)
    }

    /** 纪要拉取失败后的重试：清掉失败标记再拉（此时仍未确认存在与否） */
    fun retryMinutesLoad(noteId: String) {
        if (_uiState.value.minutesLoading) return
        _uiState.update { it.copy(minutesLoadError = false) }
        loadMinutesInternal(noteId, fromUser = true)
    }

    private fun loadMinutesInternal(noteId: String, fromUser: Boolean) {
        val s = _uiState.value
        if (s.minutesReady || s.minutesLoading) return
        _uiState.update { it.copy(minutesLoading = true, minutesLoadError = false) }
        viewModelScope.launch {
            repository.getMinutes(noteId).fold(
                onSuccess = { minutes ->
                    _uiState.update {
                        it.copy(
                            minutes = minutes,
                            minutesReady = true,
                            minutesLoading = false,
                            minutesLoadError = false,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { st ->
                        st.copy(
                            minutesLoading = false,
                            minutesLoadError = true,
                            // 自动重试不弹（轮询每 3 秒会再来一次，弹窗会连环响）；
                            // 用户点「重试」失败时给后端中文说明
                            actionError = if (fromUser) e.message ?: "" else st.actionError,
                        )
                    }
                },
            )
        }
    }

    /**
     * 生成或重新生成（同步，可能几十秒）。前置校验：只在「确认还没有纪要」
     * （生成入口）或「已有纪要的重新生成」（界面已二次确认会覆盖）两种前提下
     * 发请求——纪要还在加载中 / 加载失败未确认存在与否时绝不发，防止加载结果
     * 回来是「已有纪要」被无条件覆盖。
     */
    fun generateMinutes(noteId: String) {
        val s = _uiState.value
        if (s.generatingMinutes) return
        val confirmedAbsent = s.minutesReady && s.minutes == null && !s.minutesLoading
        if (s.minutes == null && !confirmedAbsent) return
        _uiState.update { it.copy(generatingMinutes = true, actionError = null) }
        viewModelScope.launch {
            repository.generateMinutes(noteId).fold(
                onSuccess = { minutes ->
                    _uiState.update { st ->
                        st.copy(
                            generatingMinutes = false,
                            minutes = minutes,
                            minutesReady = true,
                            minutesLoading = false,
                            minutesLoadError = false,
                            minutesDraft = null,
                            minutesDraftError = null,
                            checkedItemIds = emptySet(),
                            todosResults = emptyList(),
                            note = st.note?.copy(hasMinutes = true),
                            infoRes = R.string.voicenote_minutes_generated_toast,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(generatingMinutes = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /** 进入编辑态：纪要转草稿 */
    fun startMinutesEdit() {
        val minutes = _uiState.value.minutes ?: return
        _uiState.update { it.copy(minutesDraft = minutesToDraft(minutes), minutesDraftError = null) }
    }

    /** 取消编辑：丢弃草稿回浏览态 */
    fun cancelMinutesEdit() {
        _uiState.update { it.copy(minutesDraft = null, minutesDraftError = null) }
    }

    /** 编辑草稿的任意字段（整份替换，界面持有草稿副本改完交回） */
    fun updateMinutesDraft(draft: MinutesDraft) {
        _uiState.update { it.copy(minutesDraft = draft, minutesDraftError = null) }
    }

    /** 保存编辑（整份提交）；本地校验不过不发请求，给具体字段错误 */
    fun saveMinutes(noteId: String) {
        val s = _uiState.value
        val draft = s.minutesDraft ?: return
        if (s.savingMinutes) return
        val (body, draftError) = draftToMinutesUpdate(draft)
        if (body == null) {
            _uiState.update { it.copy(minutesDraftError = draftError) }
            return
        }
        _uiState.update { it.copy(savingMinutes = true, actionError = null) }
        viewModelScope.launch {
            repository.updateMinutes(noteId, body).fold(
                onSuccess = { minutes ->
                    _uiState.update { st ->
                        st.copy(
                            savingMinutes = false,
                            minutes = minutes,
                            minutesDraft = null,
                            minutesDraftError = null,
                            note = st.note?.copy(hasMinutes = true),
                            infoRes = R.string.voicenote_minutes_saved_toast,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(savingMinutes = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /** 勾选 / 取消勾选一条待办事项（已建成待办的条目界面会禁用勾选框） */
    fun toggleItemChecked(itemId: String) {
        _uiState.update { it.copy(checkedItemIds = toggleSelection(it.checkedItemIds, itemId)) }
    }

    /**
     * 把勾选的事项建为待办；没勾选 = 全部还没有建成的事项（契约口径：请求体
     * 省略）。勾了但勾的全是已建条目时没有要建的东西，直接不发请求（此时
     * 绝不能省略请求体——省略的语义是「全部未建」，会建出一堆没勾的）。
     * 部分失败仍是 200：逐条结果显示在卡片上，纪要取返回的最新状态。
     */
    fun createMinutesTodos(noteId: String) {
        val s = _uiState.value
        val minutes = s.minutes ?: return
        if (s.creatingTodos) return
        val itemIds = buildMinutesTodosBody(minutes.actionItems, s.checkedItemIds)
        if (itemIds != null && itemIds.isEmpty()) return
        _uiState.update { it.copy(creatingTodos = true, actionError = null) }
        viewModelScope.launch {
            repository.createMinutesTodos(noteId, itemIds).fold(
                onSuccess = { data ->
                    val outcome = summarizeTodosResults(data.results)
                    _uiState.update { st ->
                        st.copy(
                            creatingTodos = false,
                            minutes = data.minutes,
                            checkedItemIds = emptySet(),
                            todosResults = data.results,
                            note = st.note?.copy(hasMinutes = true),
                            infoRes = if (outcome.failures.isEmpty()) {
                                R.string.voicenote_minutes_todos_ok_toast
                            } else {
                                R.string.voicenote_minutes_todos_partial_toast
                            },
                            infoArg = outcome.okCount,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(creatingTodos = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /** 删除纪要（界面先二次确认）：已建成的待办不受影响；回到「生成」入口 */
    fun deleteMinutes(noteId: String) {
        val s = _uiState.value
        if (s.deletingMinutes || s.generatingMinutes || s.savingMinutes || s.creatingTodos) return
        _uiState.update { it.copy(deletingMinutes = true, actionError = null) }
        viewModelScope.launch {
            repository.deleteMinutes(noteId).fold(
                onSuccess = {
                    _uiState.update { st ->
                        st.copy(
                            deletingMinutes = false,
                            minutes = null,
                            minutesReady = true,
                            minutesLoading = false,
                            minutesLoadError = false,
                            minutesDraft = null,
                            minutesDraftError = null,
                            checkedItemIds = emptySet(),
                            todosResults = emptyList(),
                            note = st.note?.copy(hasMinutes = false),
                            infoRes = R.string.voicenote_minutes_deleted_toast,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(deletingMinutes = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /** 行内操作公共流程：busy 防双击，成功用返回的最新详情刷状态 */
    private fun submitAction(call: suspend () -> Result<VoiceNote>) {
        if (_uiState.value.busy) return
        _uiState.update { it.copy(busy = true, actionError = null) }
        viewModelScope.launch {
            call().fold(
                onSuccess = { note ->
                    applyNote(note)
                    _uiState.update { it.copy(busy = false) }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(busy = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    /** 用最新详情刷状态；带回了回听地址就刷新地址时间戳 */
    private fun applyNote(note: VoiceNote) {
        _uiState.update {
            it.copy(
                isLoading = false,
                error = null,
                note = note,
                audioFetchedAtMs = System.currentTimeMillis(),
            )
        }
        // 纪要跟随详情：有纪要且还没确认过（没有在途加载、也没拿到过内容）就拉；
        // 明确没有纪要的确认缺席并清掉本地残留
        if (note.hasMinutes) {
            val s = _uiState.value
            if (!s.minutesReady && !s.minutesLoading && s.minutes == null) {
                loadMinutes(note.id)
            }
        } else if (_uiState.value.minutes != null || !_uiState.value.minutesReady) {
            _uiState.update { st ->
                st.copy(
                    minutes = null,
                    minutesReady = true,
                    minutesLoading = false,
                    minutesLoadError = false,
                    minutesDraft = null,
                    checkedItemIds = emptySet(),
                )
            }
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    fun clearInfo() {
        _uiState.update { it.copy(infoRes = null, infoArg = null) }
    }
}
