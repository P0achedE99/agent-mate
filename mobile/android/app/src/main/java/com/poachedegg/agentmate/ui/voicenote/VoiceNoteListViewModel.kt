package com.poachedegg.agentmate.ui.voicenote

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.VoiceNoteRepository
import com.poachedegg.agentmate.model.VoiceNote
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 每页条数（与网站端一致） */
private const val PAGE_SIZE = 20

/** 搜索防抖间隔 */
private const val SEARCH_DEBOUNCE_MS = 300L

/** 速记列表页状态 */
data class VoiceNoteListUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val items: List<VoiceNote> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 首屏失败说明（三态里的失败态），重试按钮清掉它 */
    val error: String? = null,
    /** 搜索框实时输入值 */
    val searchInput: String = "",
    /** 防抖后真正下发到接口的搜索词 */
    val searchQuery: String = "",
    /** 行内操作失败提示（翻页失败等），Snackbar 展示后清除 */
    val actionError: String? = null,
    /** 写文字速记弹层：非 null 表示打开（标题可选、正文必填、标签可选） */
    val textForm: VoiceNoteTextFormState? = null,
    /** 文字速记表单提交中：提交按钮禁用防连点 */
    val textFormSaving: Boolean = false,
    /** 文字速记表单的本地校验错误 */
    val textFormValidationError: VoiceNoteTextFormError? = null,
    /** 文字速记表单的后端错误说明（如 422/13307） */
    val textFormError: String? = null,
)

/** 写文字速记表单的状态（标题可选、正文必填 ≤4000 字、标签逗号分隔可选） */
data class VoiceNoteTextFormState(
    val title: String = "",
    val text: String = "",
    val tagsInput: String = "",
)

/**
 * 速记列表页 ViewModel：搜索（300ms 防抖）、分页（按 id 去重，翻页期间
 * 条目漂移会让同一速记出现在相邻两页）、空/加载/失败三态；
 * 「写文字速记」弹层（正文直接存成速记，创建即就绪）。
 */
@HiltViewModel
class VoiceNoteListViewModel @Inject constructor(
    private val repository: VoiceNoteRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(VoiceNoteListUiState())
    val uiState: StateFlow<VoiceNoteListUiState> = _uiState.asStateFlow()

    /** 一次性事件：文字速记创建成功，携带新速记 ID（界面据此跳详情页） */
    private val _events = MutableSharedFlow<String>(extraBufferCapacity = 1)
    val events: SharedFlow<String> = _events.asSharedFlow()

    private var loadedPages = 0
    private var searchJob: Job? = null

    /**
     * 静默刷新在途标记：与并发翻页互斥——两边同时各自拉页再各自合并，
     * 互相覆盖会让已加载页数与列表错位、悄悄丢一页
     */
    private var silentRefreshing = false

    /**
     * 数据纪元序号：refresh（含换搜索词）时自增，使此前在途的翻页/静默刷新
     * 结果失效——否则旧关键词的第二页会在用户已经换了搜索词之后并进新列表
     */
    private var requestSeq = 0

    init {
        refresh()
    }

    /** 首屏/出错重试：回到第一页 */
    fun refresh() {
        val seq = ++requestSeq
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            val result = repository.listNotes(
                q = _uiState.value.searchQuery.takeIf { it.isNotBlank() },
                page = 1,
                pageSize = PAGE_SIZE,
            )
            // 序号已过期（更新的刷新已接管 loading）：丢弃结果，不碰状态
            if (seq != requestSeq) return@launch
            result.fold(
                onSuccess = { page ->
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            items = page.notes,
                            total = page.total,
                            hasMore = page.total > page.notes.size,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    /** 滑到底部加载下一页；按 id 去重后追加 */
    fun loadMore() {
        val s = _uiState.value
        // 静默刷新在途时直接放弃这次翻页：请求页号会基于旧的 loadedPages，
        // 返回后与静默刷新的合并结果互相覆盖
        if (!s.hasMore || s.isLoadingMore || s.isLoading || silentRefreshing) return
        val seq = requestSeq
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            val result = repository.listNotes(
                q = _uiState.value.searchQuery.takeIf { it.isNotBlank() },
                page = loadedPages + 1,
                pageSize = PAGE_SIZE,
            )
            if (seq != requestSeq) {
                // 期间换过搜索词/刷新：旧结果不得并进新列表，只把翻页指示复位
                _uiState.update { it.copy(isLoadingMore = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    loadedPages += 1
                    _uiState.update {
                        val (merged, freshCount) = mergeById(it.items, page.notes)
                        it.copy(
                            items = merged,
                            total = page.total,
                            hasMore = it.items.size + freshCount < page.total,
                            isLoadingMore = false,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoadingMore = false, actionError = e.message ?: "") }
                },
            )
        }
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
            refresh()
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    // ---- 写文字速记（契约 POST /voice-notes/from-text）----

    fun openTextForm() {
        _uiState.update {
            it.copy(
                textForm = VoiceNoteTextFormState(),
                textFormValidationError = null,
                textFormError = null,
            )
        }
    }

    fun dismissTextForm() {
        if (_uiState.value.textFormSaving) return
        _uiState.update {
            it.copy(textForm = null, textFormValidationError = null, textFormError = null)
        }
    }

    fun updateTextForm(transform: (VoiceNoteTextFormState) -> VoiceNoteTextFormState) {
        _uiState.update {
            val form = it.textForm ?: return@update it
            it.copy(textForm = transform(form), textFormValidationError = null)
        }
    }

    /** 保存文字速记：先本地校验（正文必填 ≤4000 字），通过后提交并回列表刷新 */
    fun saveTextForm() {
        val form = _uiState.value.textForm ?: return
        if (_uiState.value.textFormSaving) return
        val validationError = validateVoiceNoteTextForm(form.text)
        if (validationError != null) {
            _uiState.update { it.copy(textFormValidationError = validationError) }
            return
        }
        _uiState.update { it.copy(textFormSaving = true, textFormError = null) }
        viewModelScope.launch {
            repository.createTextNote(
                text = form.text.trim(),
                title = form.title.trim().takeIf { it.isNotEmpty() },
                tags = splitTagInput(form.tagsInput).takeIf { it.isNotEmpty() },
            ).fold(
                onSuccess = { note ->
                    _uiState.update {
                        it.copy(
                            textFormSaving = false,
                            textForm = null,
                            textFormValidationError = null,
                            textFormError = null,
                        )
                    }
                    _events.emit(note.id)
                },
                onFailure = { e ->
                    _uiState.update { it.copy(textFormSaving = false, textFormError = e.message ?: "") }
                },
            )
        }
    }

    /**
     * 详情页删除/新建后回到列表时的静默刷新：不整屏闪 loading、不重置回第一页，
     * 按已加载页数逐页补齐。失败保留现状（静默），首次进页或出错态不重复拉。
     */
    fun onResumed() {
        val s = _uiState.value
        if (s.isLoading || s.error != null || s.isLoadingMore || silentRefreshing) return
        val pages = loadedPages
        if (pages <= 0) return
        val seq = requestSeq
        silentRefreshing = true
        viewModelScope.launch {
            try {
                val results = (1..pages).map { page ->
                    repository.listNotes(
                        q = _uiState.value.searchQuery.takeIf { it.isNotBlank() },
                        page = page,
                        pageSize = PAGE_SIZE,
                    )
                }
                // 期间用户已触发 refresh（如换搜索词）或任一页失败：静默放弃，保留现有数据
                if (seq != requestSeq || results.any { it.isFailure }) return@launch
                val fetched = results.map { it.getOrThrow() }
                var merged: List<VoiceNote> = emptyList()
                fetched.forEach { page -> merged = mergeById(merged, page.notes).first }
                val total = fetched.first().total
                _uiState.update {
                    it.copy(
                        items = merged,
                        total = total,
                        hasMore = merged.size < total,
                        isLoading = false,
                        error = null,
                    )
                }
            } finally {
                // 标记必须复位：否则一次静默刷新异常中断后翻页永久失效
                silentRefreshing = false
            }
        }
    }

    /** 合并去重：同一速记只保留先出现的，返回合并结果与新增条数 */
    internal fun mergeById(existing: List<VoiceNote>, incoming: List<VoiceNote>): Pair<List<VoiceNote>, Int> {
        val knownIds = existing.mapTo(HashSet()) { it.id }
        val fresh = incoming.filterNot { it.id in knownIds }
        return (existing + fresh) to fresh.size
    }
}
