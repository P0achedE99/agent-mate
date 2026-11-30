package com.poachedegg.agentmate.ui.knowledge

import androidx.annotation.StringRes
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateInput
import com.poachedegg.agentmate.data.repository.KnowledgeRepository
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 知识库列表页状态 */
data class KnowledgeBaseListUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 下拉刷新中（旧列表保持可见） */
    val isRefreshing: Boolean = false,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val items: List<KnowledgeBase> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 首屏失败说明（三态里的失败态），重试按钮清掉它 */
    val error: String? = null,
    /** 行内操作失败提示（刷新 / 翻页失败），Snackbar 展示后清除 */
    val actionError: String? = null,
    /** 操作成功提示的文案资源（创建 / 删除） */
    @StringRes val infoRes: Int? = null,
    /** 待确认删除的知识库 */
    val deleteTarget: KnowledgeBase? = null,
    val deleting: Boolean = false,
    /**
     * 删除被拒（仍被智能体挂载，409）时挂载它的智能体数：确认框里给出
     * 级联删除入口。删除成功或换目标时清掉。
     */
    val deleteBlockedAgentCount: Int? = null,
    // ---- 新建表单 ----
    /** 非 null 表示新建表单打开 */
    val form: KnowledgeFormState? = null,
    val formSaving: Boolean = false,
    val formValidationError: KnowledgeFormError? = null,
    /** 表单提交的后端错误说明 */
    val formError: String? = null,
)

/**
 * 知识库列表页 ViewModel（规划书 N14）：分页列表、下拉刷新、新建（只填
 * 名称、描述与可见范围，向量与分块配置缺省由服务端取默认）、删除（仍被
 * 智能体挂载时按业务码给出级联删除入口）。
 */
@HiltViewModel
class KnowledgeBaseListViewModel @Inject constructor(
    private val repository: KnowledgeRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(KnowledgeBaseListUiState())
    val uiState: StateFlow<KnowledgeBaseListUiState> = _uiState.asStateFlow()

    private var loadedPages = 0

    /** 列表的数据纪元序号：刷新时自增，使在途翻页结果失效 */
    private var listSeq = 0

    init {
        refresh()
    }

    // ---- 列表 ----

    /** 首屏 / 出错重试：回到第一页 */
    fun refresh() {
        val seq = ++listSeq
        _uiState.update { it.copy(isLoading = true, error = null) }
        viewModelScope.launch {
            val result = repository.list(page = 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) return@launch
            result.fold(
                onSuccess = { page ->
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            items = page.items,
                            total = page.total,
                            hasMore = page.total > page.items.size,
                        )
                    }
                },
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
            val result = repository.list(page = 1, pageSize = PAGE_SIZE)
            if (seq != listSeq) {
                _uiState.update { it.copy(isRefreshing = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    loadedPages = 1
                    _uiState.update {
                        it.copy(
                            isRefreshing = false,
                            items = page.items,
                            total = page.total,
                            hasMore = page.total > page.items.size,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(isRefreshing = false, actionError = e.message ?: "") }
                },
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
            val result = repository.list(page = loadedPages + 1, pageSize = PAGE_SIZE)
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

    // ---- 删除 ----

    fun requestDelete(item: KnowledgeBase) {
        _uiState.update { it.copy(deleteTarget = item, deleteBlockedAgentCount = null) }
    }

    fun dismissDelete() {
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleteTarget = null, deleteBlockedAgentCount = null) }
    }

    fun confirmDelete() = confirmDeleteInternal(cascade = false)

    /** 级联删除：先从挂载它的智能体上取消挂载再删（409 之后用户主动选择） */
    fun confirmDeleteCascade() = confirmDeleteInternal(cascade = true)

    private fun confirmDeleteInternal(cascade: Boolean) {
        val target = _uiState.value.deleteTarget ?: return
        if (_uiState.value.deleting) return
        _uiState.update { it.copy(deleting = true) }
        viewModelScope.launch {
            repository.delete(target.id, cascade = cascade).fold(
                onSuccess = {
                    _uiState.update { state ->
                        state.copy(
                            deleting = false,
                            deleteTarget = null,
                            deleteBlockedAgentCount = null,
                            infoRes = R.string.knowledge_deleted_toast,
                            items = state.items.filterNot { it.id == target.id },
                            total = (state.total - 1).coerceAtLeast(0),
                        )
                    }
                },
                onFailure = { e ->
                    val blocked = (e as? ApiException)?.agentCountOrNull()
                    _uiState.update {
                        it.copy(
                            deleting = false,
                            actionError = if (blocked == null) e.message ?: "" else null,
                            deleteBlockedAgentCount = blocked,
                        )
                    }
                },
            )
        }
    }

    // ---- 新建表单 ----

    fun openCreate() {
        _uiState.update {
            it.copy(form = KnowledgeFormState(), formValidationError = null, formError = null)
        }
    }

    fun dismissForm() {
        if (_uiState.value.formSaving) return
        _uiState.update { it.copy(form = null, formValidationError = null, formError = null) }
    }

    fun updateForm(transform: (KnowledgeFormState) -> KnowledgeFormState) {
        _uiState.update {
            val form = it.form ?: return@update it
            it.copy(form = transform(form), formValidationError = null)
        }
    }

    fun clearInfo() {
        _uiState.update { it.copy(infoRes = null) }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }

    /** 保存（新建）：先前置校验，通过后提交；后端错误保留表单原样提示 */
    fun saveForm() {
        val form = _uiState.value.form ?: return
        if (_uiState.value.formSaving) return
        val validationError = validateKnowledgeForm(form)
        if (validationError != null) {
            _uiState.update { it.copy(formValidationError = validationError) }
            return
        }
        _uiState.update { it.copy(formSaving = true, formError = null) }
        viewModelScope.launch {
            val input = toKnowledgeCreateInput(form)
            repository.create(input).fold(
                onSuccess = { created ->
                    _uiState.update {
                        it.copy(
                            formSaving = false,
                            form = null,
                            formValidationError = null,
                            formError = null,
                            infoRes = R.string.knowledge_created_toast,
                            items = listOf(created) + it.items,
                            total = it.total + 1,
                        )
                    }
                },
                onFailure = { e ->
                    _uiState.update { it.copy(formSaving = false, formError = e.message ?: "") }
                },
            )
        }
    }
}

/** 409 删除被拒时从错误包 data 里取挂载它的智能体数；取不到返回 null */
private fun ApiException.agentCountOrNull(): Int? = runCatching {
    data?.jsonObject?.get("agent_count")?.jsonPrimitive?.intOrNull
}.getOrNull()
