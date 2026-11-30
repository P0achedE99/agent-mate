package com.poachedegg.agentmate.ui.knowledge

import androidx.annotation.StringRes
import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.repository.KnowledgeRepository
import com.poachedegg.agentmate.ui.chat.documentMimeType
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 知识库文档列表页状态 */
data class KnowledgeDocumentsUiState(
    val kbId: String,
    /** 知识库本身（页头标题与状态计数）；加载失败不阻塞文档列表 */
    val kb: KnowledgeBase? = null,
    val kbLoading: Boolean = false,
    /** 文档列表首屏加载中 */
    val isLoading: Boolean = true,
    /** 下拉刷新中（旧列表保持可见） */
    val isRefreshing: Boolean = false,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val items: List<KnowledgeDocument> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 首屏失败说明（三态里的失败态），重试按钮清掉它 */
    val error: String? = null,
    /** 行内操作失败提示（删除 / 刷新 / 翻页失败），Snackbar 展示后清除 */
    val actionError: String? = null,
    /**
     * 上传超存储总额（413/11310）时的就地提示：确定性失败，界面在提示旁给
     * 「去清理」引导（进设置「账号与数据」的存储卡片），Snackbar 展示后清除
     */
    val storageQuotaError: String? = null,
    /** 操作成功提示的文案资源（上传成功 / 删除成功） */
    @StringRes val infoRes: Int? = null,
    /** 选文件的本地预判失败（类型不支持 / 超过大小上限） */
    @StringRes val uploadErrorRes: Int? = null,
    /** 正在上传（读字节 → 上传文件 → 加入知识库） */
    val uploading: Boolean = false,
    /** 待确认删除的文档 */
    val deleteTarget: KnowledgeDocument? = null,
    val deleting: Boolean = false,
)

/**
 * 知识库文档列表页 ViewModel（规划书 N14）：文档分页列表、上传（先传文件
 * 再加入知识库）、删除、处理状态轮询（有排队或处理中的文档时，页面在前台
 * 每 3 秒静默重拉已加载的页；离开页面 repeatOnLifecycle 取消收集即停）。
 */
@HiltViewModel
class KnowledgeDocumentsViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val repository: KnowledgeRepository,
) : ViewModel() {

    private val kbId: String = savedStateHandle.get<String>("kbId").orEmpty()

    private val _uiState = MutableStateFlow(KnowledgeDocumentsUiState(kbId = kbId))
    val uiState: StateFlow<KnowledgeDocumentsUiState> = _uiState.asStateFlow()

    private var loadedPages = 0

    /** 列表的数据纪元序号：刷新时自增，使在途翻页结果失效 */
    private var listSeq = 0

    init {
        refresh()
        loadKb()
    }

    /** 页头用的知识库信息（标题、文档数、状态计数）；失败不阻塞文档列表 */
    private fun loadKb() {
        _uiState.update { it.copy(kbLoading = true) }
        viewModelScope.launch {
            repository.get(kbId).fold(
                onSuccess = { kb -> _uiState.update { it.copy(kbLoading = false, kb = kb) } },
                onFailure = { _ -> _uiState.update { it.copy(kbLoading = false) } },
            )
        }
    }

    // ---- 列表 ----

    /** 首屏 / 出错重试：回到第一页 */
    fun refresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isLoading = true, error = null) }
        viewModelScope.launch {
            val result = repository.listDocuments(kbId, page = 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) return@launch
            result.fold(
                onSuccess = { page -> applyFirstPage(page.items, page.total) },
                onFailure = { e ->
                    _uiState.update { it.copy(isLoading = false, error = e.message ?: "") }
                },
            )
        }
    }

    /** 下拉刷新：回到第一页，旧列表保持可见 */
    fun pullRefresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isRefreshing = true) }
        viewModelScope.launch {
            val result = repository.listDocuments(kbId, page = 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) {
                _uiState.update { it.copy(isRefreshing = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    applyFirstPage(page.items, page.total)
                    _uiState.update { it.copy(isRefreshing = false) }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isRefreshing = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    private fun applyFirstPage(items: List<KnowledgeDocument>, total: Int) {
        loadedPages = 1
        _uiState.update {
            it.copy(
                isLoading = false,
                items = items,
                total = total,
                hasMore = total > items.size,
            )
        }
    }

    /** 加载更多（列表尾部的「加载更多」按钮） */
    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoading || s.isLoadingMore) return
        val seq = listSeq
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            val result = repository.listDocuments(kbId, page = loadedPages + 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) {
                _uiState.update { it.copy(isLoadingMore = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    loadedPages += 1
                    _uiState.update {
                        val merged = appendUnique(it.items, page.items) { item -> item.id }
                        it.copy(
                            items = merged,
                            total = page.total,
                            hasMore = merged.size < page.total && page.items.isNotEmpty(),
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

    /**
     * 处理状态轮询流（界面在 STARTED 以上经 repeatOnLifecycle 收集）：
     * 有排队或处理中的文档时每 3 秒静默重拉已加载的页，全部到终态即挂起
     * 等下一次变化（上传成功把新文档推进来再恢复）；离开页面收集被取消即停。
     * 轮询单次失败静默跳过，不打断循环。
     */
    fun polling() = flow<Unit> {
        while (true) {
            _uiState.first { !it.isLoading && hasDocumentInFlight(it.items) }
            delay(KNOWLEDGE_POLL_INTERVAL_MS)
            val pages = loadedPages
            // 只重拉已加载的页：不动用户已翻到的位置，全部到终态自然停止
            val refreshed = (1..pages.coerceAtLeast(1)).fold(emptyList<KnowledgeDocument>()) { acc, page ->
                repository.listDocuments(kbId, page = page, pageSize = PAGE_SIZE)
                    .getOrNull()?.let { appendUnique(acc, it.items) { item -> item.id } } ?: acc
            }
            if (refreshed.isEmpty()) continue
            _uiState.update {
                it.copy(items = refreshed)
            }
        }
    }

    // ---- 上传 ----

    /**
     * 文件选择器回调（字节已在 IO 协程读好）：本地预判 → 上传文件 → 加入
     * 知识库 → 刷新列表。预判失败给本地文案，上传 / 加入失败给后端中文说明。
     */
    fun onFilePicked(fileName: String, sizeBytes: Long, bytes: ByteArray?) {
        if (_uiState.value.uploading) return
        when (validatePickedFile(fileName, sizeBytes)) {
            PickedFileError.UNSUPPORTED_TYPE -> {
                _uiState.update { it.copy(uploadErrorRes = R.string.knowledge_error_file_type) }
                return
            }
            PickedFileError.TOO_LARGE -> {
                _uiState.update { it.copy(uploadErrorRes = R.string.knowledge_error_file_too_large) }
                return
            }
            null -> Unit
        }
        if (bytes == null) {
            _uiState.update { it.copy(uploadErrorRes = R.string.knowledge_error_file_read) }
            return
        }
        _uiState.update { it.copy(uploading = true, uploadErrorRes = null, actionError = null, storageQuotaError = null) }
        viewModelScope.launch {
            repository.uploadFile(bytes, fileName, documentMimeType(fileName)).fold(
                onSuccess = { fileId ->
                    // 标题省略，服务端缺省取文件名（与网站端一致）
                    repository.addDocument(kbId, fileId, title = null).fold(
                        onSuccess = {
                            _uiState.update { state ->
                                state.copy(uploading = false, infoRes = R.string.knowledge_uploaded_toast)
                            }
                            refresh()
                        },
                        onFailure = { e ->
                            _uiState.update {
                                it.copy(uploading = false, actionError = e.message ?: "")
                            }
                        },
                    )
                },
                onFailure = { e ->
                    if (e is com.poachedegg.agentmate.data.remote.ApiException && e.isStorageQuotaExceeded()) {
                        // 存储超限是确定性失败：原样展示服务端说明并引导去清理，不提示重试
                        _uiState.update {
                            it.copy(uploading = false, storageQuotaError = e.message)
                        }
                    } else {
                        _uiState.update { it.copy(uploading = false, actionError = e.message ?: "") }
                    }
                },
            )
        }
    }

    fun clearUploadError() {
        _uiState.update { it.copy(uploadErrorRes = null) }
    }

    /** 存储超限提示展示后清除 */
    fun clearStorageQuotaError() {
        _uiState.update { it.copy(storageQuotaError = null) }
    }

    // ---- 删除 ----

    fun requestDelete(item: KnowledgeDocument) {
        _uiState.update { it.copy(deleteTarget = item) }
    }

    fun dismissDelete() {
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleteTarget = null) }
    }

    fun confirmDelete() {
        val target = _uiState.value.deleteTarget ?: return
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleting = true) }
        viewModelScope.launch {
            repository.deleteDocument(kbId, target.id).fold(
                onSuccess = {
                    _uiState.update { state ->
                        state.copy(
                            deleting = false,
                            deleteTarget = null,
                            infoRes = R.string.knowledge_doc_deleted_toast,
                            items = state.items.filterNot { it.id == target.id },
                            total = (state.total - 1).coerceAtLeast(0),
                        )
                    }
                },
                onFailure = { e ->
                    // 409/12102「处理中不允许删除」等业务码由后端中文说明直接展示
                    _uiState.update { it.copy(deleting = false, actionError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 提示 ----

    fun clearInfo() {
        _uiState.update { it.copy(infoRes = null) }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }
}
