package com.poachedegg.agentmate.ui.todo

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.data.repository.TodoRepository
import dagger.hilt.android.lifecycle.HiltViewModel
import java.time.ZoneId
import javax.inject.Inject
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** 每页条数（与其他列表页一致） */
private const val PAGE_SIZE = 20

/** 列表过滤（对应契约 status 的 pending / done） */
enum class TodoFilter(val wire: String) {
    PENDING("pending"),
    DONE("done"),
}

/** 待办页一次性事件 */
sealed interface TodoUiEvent {
    /** 保存了一条带提醒时间的任务：界面据此在首次时申请 POST_NOTIFICATIONS */
    data object ReminderTaskSaved : TodoUiEvent
}

/** 待办页状态 */
data class TodoUiState(
    /** 首屏加载中 */
    val isLoading: Boolean = true,
    /** 翻页加载中 */
    val isLoadingMore: Boolean = false,
    val filter: TodoFilter = TodoFilter.PENDING,
    val items: List<Task> = emptyList(),
    val total: Int = 0,
    val hasMore: Boolean = false,
    /** 首屏失败说明（三态里的失败态），重试按钮清掉它 */
    val error: String? = null,
    /** 行内操作失败提示（完成/重开/删除/翻页失败），Snackbar 展示后清除 */
    val actionError: String? = null,
    /** 顶部一句话输入的原文 */
    val parseInput: String = "",
    val parseRunning: Boolean = false,
    /** 解析失败说明（非 null 时展示「重试 / 手动填写」） */
    val parseError: String? = null,
    /** 输入为空（客户端拦截，不是后端错误） */
    val parseInputEmpty: Boolean = false,
    /** 非 null 表示表单打开（新建或编辑） */
    val form: TodoFormState? = null,
    val formSaving: Boolean = false,
    /** 表单的前置校验错误（就地提示） */
    val formValidationError: TodoFormError? = null,
    /** 表单提交的后端错误说明 */
    val formError: String? = null,
    /** 待确认删除的任务 */
    val deleteTarget: Task? = null,
)

/**
 * 待办页 ViewModel：状态过滤分页、一句话解析预填表单、新建 / 编辑 / 删除、
 * 完成 / 重开。行内操作按当前过滤就地增删，不整页刷新。
 */
@HiltViewModel
class TodoViewModel @Inject constructor(
    private val repository: TodoRepository,
    private val zone: ZoneId,
    // 应用内待办变化 → 桌面待办小组件的刷新信号（增删改完成成功后各发一次）
    private val widgetChangeSignal: com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal,
    // 小组件空态「新建」入口的一次性信号：进待办页后由页面消费并打开新建表单
    private val widgetActionBus: com.poachedegg.agentmate.entrypoints.WidgetActionBus,
) : ViewModel() {

    /** 待消费的小组件「新建」请求：页面可见时收集并触发 [consumePendingCreateRequest] */
    val pendingCreateRequest: StateFlow<Long?> get() = widgetActionBus.pendingCreateTodo

    private val _uiState = MutableStateFlow(TodoUiState())
    val uiState: StateFlow<TodoUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<TodoUiEvent>(extraBufferCapacity = 8)
    val events: SharedFlow<TodoUiEvent> = _events.asSharedFlow()

    private var loadedPages = 0

    /** 数据纪元序号：刷新（含换过滤）时自增，使在途翻页结果失效 */
    private var requestSeq = 0

    init {
        refresh()
    }

    /** 首屏 / 出错重试：回到第一页 */
    fun refresh() {
        val seq = ++requestSeq
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            val result = repository.list(status = _uiState.value.filter.wire, page = 1, pageSize = PAGE_SIZE)
            if (seq != requestSeq) return@launch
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

    /** 切换过滤（未完成 / 已完成）：回到第一页重拉 */
    fun setFilter(filter: TodoFilter) {
        if (_uiState.value.filter == filter) return
        _uiState.update { it.copy(filter = filter) }
        refresh()
    }

    /** 加载更多（列表尾部的「加载更多」按钮） */
    fun loadMore() {
        val s = _uiState.value
        if (!s.hasMore || s.isLoadingMore || s.isLoading) return
        val seq = requestSeq
        _uiState.update { it.copy(isLoadingMore = true) }
        viewModelScope.launch {
            val result = repository.list(
                status = _uiState.value.filter.wire,
                page = loadedPages + 1,
                pageSize = PAGE_SIZE,
            )
            if (seq != requestSeq) {
                _uiState.update { it.copy(isLoadingMore = false) }
                return@launch
            }
            result.fold(
                onSuccess = { page ->
                    loadedPages += 1
                    _uiState.update {
                        val known = it.items.mapTo(HashSet()) { task -> task.id }
                        val fresh = page.items.filterNot { task -> task.id in known }
                        it.copy(
                            items = it.items + fresh,
                            total = page.total,
                            hasMore = it.items.size + fresh.size < page.total,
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

    // ---- 一句话解析 ----

    fun onParseInputChanged(text: String) {
        _uiState.update { it.copy(parseInput = text) }
    }

    /** 帮我填好：解析当前输入并预填新建表单；失败保留原文给「重试 / 手动填写」 */
    fun parse() {
        if (_uiState.value.parseRunning) return
        val text = _uiState.value.parseInput.trim()
        if (text.isEmpty()) {
            _uiState.update { it.copy(parseInputEmpty = true) }
            return
        }
        _uiState.update { it.copy(parseRunning = true, parseError = null, parseInputEmpty = false) }
        viewModelScope.launch {
            val result = repository.parse(text)
            result.fold(
                onSuccess = { draft ->
                    _uiState.update {
                        it.copy(
                            parseRunning = false,
                            parseError = null,
                            parseInputEmpty = false,
                            form = formFromDraft(draft, zone),
                            formValidationError = null,
                            formError = null,
                        )
                    }
                },
                onFailure = { e ->
                    // 原文保留在输入框里，错误说明透传给「重试 / 手动填写」
                    _uiState.update { it.copy(parseRunning = false, parseError = e.message ?: "") }
                },
            )
        }
    }

    /** 解析失败后的手动填写：放弃草稿，开一张空表单 */
    fun manualFill() {
        _uiState.update {
            it.copy(
                parseError = null,
                parseInputEmpty = false,
                form = TodoFormState(),
                formValidationError = null,
                formError = null,
            )
        }
    }

    fun clearParseError() {
        _uiState.update { it.copy(parseError = null, parseInputEmpty = false) }
    }

    // ---- 表单 ----

    fun openCreate() {
        _uiState.update {
            it.copy(
                form = TodoFormState(),
                formValidationError = null,
                formError = null,
            )
        }
    }

    /**
     * 取走小组件的「新建」请求并打开新建表单（取走即清空，进程死亡恢复后
     * 不会重放）；没有待消费请求时不动表单。
     */
    fun consumePendingCreateRequest() {
        widgetActionBus.takeCreateTodo() ?: return
        // 用户正在填表单时不覆盖（小组件的「新建」不该清掉已输入的内容）
        if (_uiState.value.form == null) openCreate()
    }

    fun openEdit(task: Task) {
        _uiState.update {
            it.copy(
                form = formFromTask(task, zone),
                formValidationError = null,
                formError = null,
            )
        }
    }

    fun dismissForm() {
        if (_uiState.value.formSaving) return
        _uiState.update { it.copy(form = null, formValidationError = null, formError = null) }
    }

    fun updateForm(transform: (TodoFormState) -> TodoFormState) {
        _uiState.update {
            val form = it.form ?: return@update it
            it.copy(form = transform(form), formValidationError = null)
        }
    }

    /** 保存（新建或编辑）：先前置校验，通过后提交；后端错误保留表单原样提示 */
    fun saveForm() {
        val form = _uiState.value.form ?: return
        if (_uiState.value.formSaving) return
        val validationError = validateTodoForm(form)
        if (validationError != null) {
            _uiState.update { it.copy(formValidationError = validationError) }
            return
        }
        val input = toTaskFormInput(form, zone)
        val editingId = form.editingId
        _uiState.update { it.copy(formSaving = true, formError = null) }
        viewModelScope.launch {
            val result = if (editingId == null) {
                repository.create(input)
            } else {
                repository.update(editingId, input)
            }
            result.fold(
                onSuccess = { _ ->
                    _uiState.update {
                        it.copy(formSaving = false, form = null, formValidationError = null, formError = null)
                    }
                    // 带提醒时间的任务保存成功：通知界面在首次时申请通知权限（N7）
                    if (input.remindAt != null) _events.tryEmit(TodoUiEvent.ReminderTaskSaved)
                    // 全量刷新：新任务要按服务端排序（提醒时间升序）落位
                    refresh()
                    // 桌面待办小组件随之刷新（新增 / 修改都可能改变「今天」的条目）
                    widgetChangeSignal.notifyTodoChanged()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(formSaving = false, formError = e.message ?: "") }
                },
            )
        }
    }

    // ---- 行内操作 ----

    /** 完成 / 重开：pending 过滤下完成后移出列表，done 过滤下重开后移出列表 */
    fun toggleDone(task: Task) {
        viewModelScope.launch {
            val result = if (task.status == TaskStatus.PENDING) {
                repository.complete(task.id)
            } else {
                repository.reopen(task.id)
            }
            result.fold(
                onSuccess = { updated ->
                    _uiState.update { state ->
                        val expected = if (updated.status == TaskStatus.PENDING) TodoFilter.PENDING else TodoFilter.DONE
                        if (state.filter != expected) {
                            state.copy(items = state.items.filterNot { it.id == task.id }, total = state.total - 1)
                        } else {
                            state.copy(items = state.items.map { if (it.id == task.id) updated else it })
                        }
                    }
                    // 完成 / 重开都会改变小组件的「今天」列表，发刷新信号
                    widgetChangeSignal.notifyTodoChanged()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(actionError = e.message ?: "") }
                },
            )
        }
    }

    fun requestDelete(task: Task) {
        _uiState.update { it.copy(deleteTarget = task) }
    }

    fun dismissDelete() {
        _uiState.update { it.copy(deleteTarget = null) }
    }

    fun confirmDelete() {
        val target = _uiState.value.deleteTarget ?: return
        _uiState.update { it.copy(deleteTarget = null) }
        viewModelScope.launch {
            repository.delete(target.id).fold(
                onSuccess = {
                    _uiState.update { state ->
                        state.copy(
                            items = state.items.filterNot { it.id == target.id },
                            total = (state.total - 1).coerceAtLeast(0),
                        )
                    }
                    // 桌面待办小组件随之刷新（删掉的条目可能正显示在「今天」里）
                    widgetChangeSignal.notifyTodoChanged()
                },
                onFailure = { e ->
                    _uiState.update { it.copy(actionError = e.message ?: "") }
                },
            )
        }
    }

    fun clearActionError() {
        _uiState.update { it.copy(actionError = null) }
    }
}
