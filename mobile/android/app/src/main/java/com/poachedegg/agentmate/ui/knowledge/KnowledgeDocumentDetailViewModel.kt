package com.poachedegg.agentmate.ui.knowledge

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.dto.KnowledgeChunk
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.repository.KnowledgeRepository
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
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

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 文档详情页状态 */
data class KnowledgeDocumentDetailUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 首屏失败说明，重试按钮清掉它 */
    val error: String? = null,
    val doc: KnowledgeDocument? = null,
    /** 分块列表（预览），按 chunk_index 升序累计 */
    val chunks: List<KnowledgeChunk> = emptyList(),
    val chunkTotal: Int = 0,
    val hasMoreChunks: Boolean = false,
    /** 翻页加载中 */
    val isLoadingMoreChunks: Boolean = false,
    /** 分块加载失败说明（文档信息已在页面上，失败只提示分块区域） */
    val chunksError: String? = null,
    /** 删除等操作的失败提示，Snackbar 展示后清除 */
    val actionError: String? = null,
    val deleting: Boolean = false,
    /** 待确认删除（弹窗文案用） */
    val deletePending: Boolean = false,
)

/** 文档详情页的一次性事件 */
sealed interface KnowledgeDocumentDetailEvent {
    /** 删除成功，回到文档列表 */
    data object Deleted : KnowledgeDocumentDetailEvent
}

/**
 * 文档详情页 ViewModel（规划书 N14）：文档信息（处理状态、进度、失败原因）
 * 与分块预览（分页）。文档处理中时经 [polling] 每 3 秒静默刷新详情（界面
 * 在 STARTED 以上收集，离开页面即停），处理完成后分块再拉一次。
 */
@HiltViewModel
class KnowledgeDocumentDetailViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val repository: KnowledgeRepository,
) : ViewModel() {

    private val kbId: String = savedStateHandle.get<String>("kbId").orEmpty()
    private val docId: String = savedStateHandle.get<String>("docId").orEmpty()

    private val _uiState = MutableStateFlow(KnowledgeDocumentDetailUiState())
    val uiState: StateFlow<KnowledgeDocumentDetailUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<KnowledgeDocumentDetailEvent>(extraBufferCapacity = 4)
    val events: SharedFlow<KnowledgeDocumentDetailEvent> = _events.asSharedFlow()

    /** 分块翻页按下一次要取的页码 */
    private var chunksNextPage = 1

    init {
        refresh()
    }

    /** 首屏 / 出错重试：拉文档详情 + 第一页分块 */
    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            val docResult = repository.getDocument(kbId, docId)
            docResult.fold(
                onSuccess = { doc ->
                    chunksNextPage = 1
                    _uiState.update { it.copy(isLoading = false, doc = doc) }
                    loadFirstChunks()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    /**
     * 处理状态轮询流（界面在 STARTED 以上经 repeatOnLifecycle 收集）：
     * 文档在排队或处理中时每 3 秒静默重拉详情；等轮询把文档推进 ready /
     * failed 后，若分块还没拉到就补拉一次（处理完成才有分块）。离开页面
     * 收集被取消即停。轮询单次失败静默跳过。
     */
    fun polling() = flow<Unit> {
        while (true) {
            _uiState.first { it.doc != null && hasDocumentInFlight(listOf(it.doc)) }
            delay(KNOWLEDGE_POLL_INTERVAL_MS)
            repository.getDocument(kbId, docId).fold(
                onSuccess = { doc ->
                    _uiState.update { it.copy(doc = doc) }
                    if (doc.status == com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatus.READY &&
                        _uiState.value.chunks.isEmpty() && doc.chunkCount > 0
                    ) {
                        loadFirstChunks()
                    }
                },
                onFailure = { /* 轮询单次失败不打断 */ },
            )
        }
    }

    /** 首页分块；失败只提示分块区域，不整屏报错 */
    private suspend fun loadFirstChunks() {
        _uiState.update { it.copy(chunksError = null) }
        repository.listChunks(kbId, docId, page = 1, pageSize = PAGE_SIZE).fold(
            onSuccess = { page ->
                chunksNextPage = 2
                _uiState.update {
                    it.copy(
                        chunks = page.items,
                        chunkTotal = page.total,
                        hasMoreChunks = page.items.size < page.total && page.items.isNotEmpty(),
                    )
                }
            },
            onFailure = { e ->
                _uiState.update { it.copy(chunksError = e.message ?: "") }
            },
        )
    }

    /** 分块预览加载更多 */
    fun loadMoreChunks() {
        val s = _uiState.value
        if (!s.hasMoreChunks || s.isLoadingMoreChunks) return
        viewModelScope.launch {
            _uiState.update { it.copy(isLoadingMoreChunks = true) }
            val page = chunksNextPage
            repository.listChunks(kbId, docId, page = page, pageSize = PAGE_SIZE).fold(
                onSuccess = { result ->
                    chunksNextPage = page + 1
                    _uiState.update {
                        val merged = appendUnique(it.chunks, result.items) { chunk -> chunk.id }
                        it.copy(
                            chunks = merged,
                            chunkTotal = result.total,
                            hasMoreChunks = merged.size < result.total && result.items.isNotEmpty(),
                            isLoadingMoreChunks = false,
                            chunksError = null,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoadingMoreChunks = false, chunksError = e.message ?: "") }
                },
            )
        }
    }

    fun retryChunks() {
        viewModelScope.launch { loadFirstChunks() }
    }

    // ---- 删除 ----

    fun requestDelete() {
        _uiState.update { it.copy(deletePending = true) }
    }

    fun dismissDelete() {
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deletePending = false) }
    }

    fun confirmDelete() {
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleting = true) }
        viewModelScope.launch {
            repository.deleteDocument(kbId, docId).fold(
                onSuccess = {
                    _uiState.update { it.copy(deleting = false, deletePending = false) }
                    _events.tryEmit(KnowledgeDocumentDetailEvent.Deleted)
                },
                onFailure = { e ->
                    // 409/12102「处理中不允许删除」等业务码由后端中文说明直接展示
                    _uiState.update { it.copy(deleting = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }
}
