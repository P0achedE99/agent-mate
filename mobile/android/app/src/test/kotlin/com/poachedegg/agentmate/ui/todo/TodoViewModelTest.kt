package com.poachedegg.agentmate.ui.todo

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskDraft
import com.poachedegg.agentmate.data.remote.dto.TaskFormInput
import com.poachedegg.agentmate.data.remote.dto.TaskPage
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.data.repository.TodoRepository
import java.time.ZoneId
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.coroutines.test.resetMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 待办页 ViewModel 单测（假仓库，不连真实服务）：三态、分页、状态过滤、
 * 行内完成 / 重开 / 删除、一句话解析的成功预填与失败原文保留、保存流程。
 */
/** 假仓库与用例共用的任务构造（顶层：嵌套的 FakeRepository 看不到外部类成员） */
private fun task(id: String, status: TaskStatus = TaskStatus.PENDING) = Task(
    id = id,
    title = "任务 $id",
    notes = "",
    dueAt = null,
    remindAt = null,
    repeatRule = null,
    status = status,
    completedAt = null,
    createdAt = "2026-11-27T00:00:00+08:00",
)

@OptIn(ExperimentalCoroutinesApi::class)
class TodoViewModelTest {

    private fun listTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        kotlinx.coroutines.Dispatchers.setMain(main)
        try {
            return kotlinx.coroutines.test.runTest(main) { block() }
        } finally {
            kotlinx.coroutines.Dispatchers.resetMain()
        }
    }

    /** 记录调用的假仓库；结果按队列吐出，队列空时返回成功空页 */
    private class FakeRepository : TodoRepository {
        val listCalls = mutableListOf<Pair<String, Int>>() // status to page
        val listResults = ArrayDeque<Result<TaskPage>>()
        val parseCalls = mutableListOf<String>()
        val parseResults = ArrayDeque<Result<TaskDraft>>()
        val createdInputs = mutableListOf<TaskFormInput>()
        val createResults = ArrayDeque<Result<Task>>()
        val updatedCalls = mutableListOf<Pair<String, TaskFormInput>>()
        val updateResults = ArrayDeque<Result<Task>>()
        val deletedIds = mutableListOf<String>()
        val deleteResults = ArrayDeque<Result<Unit>>()
        val toggledIds = mutableListOf<String>()
        val toggleResults = ArrayDeque<Result<Task>>()

        override suspend fun list(status: String, page: Int, pageSize: Int): Result<TaskPage> {
            listCalls += status to page
            return listResults.removeFirstOrNull() ?: Result.success(TaskPage(emptyList(), 0, page, pageSize))
        }

        override suspend fun create(form: TaskFormInput): Result<Task> {
            createdInputs += form
            return createResults.removeFirstOrNull() ?: Result.success(task("new"))
        }

        override suspend fun update(taskId: String, form: TaskFormInput): Result<Task> {
            updatedCalls += taskId to form
            return updateResults.removeFirstOrNull() ?: Result.success(task(taskId))
        }

        override suspend fun delete(taskId: String): Result<Unit> {
            deletedIds += taskId
            return deleteResults.removeFirstOrNull() ?: Result.success(Unit)
        }

        override suspend fun complete(taskId: String): Result<Task> {
            toggledIds += taskId
            return toggleResults.removeFirstOrNull() ?: Result.success(task(taskId, status = TaskStatus.DONE))
        }

        override suspend fun reopen(taskId: String): Result<Task> {
            toggledIds += taskId
            return toggleResults.removeFirstOrNull() ?: Result.success(task(taskId, status = TaskStatus.PENDING))
        }

        override suspend fun snooze(taskId: String, minutes: Int): Result<Task> = TODO("本页不使用")

        override suspend fun parse(text: String): Result<TaskDraft> {
            parseCalls += text
            return parseResults.removeFirstOrNull() ?: Result.failure(IllegalStateException("未配置解析结果"))
        }
    }

    private val zone = ZoneId.of("Asia/Shanghai")

    private fun pageOf(ids: List<String>, total: Int, status: TaskStatus = TaskStatus.PENDING) =
        TaskPage(items = ids.map { task(it, status) }, total = total, page = 1, pageSize = 20)

    private lateinit var repo: FakeRepository

    @Before
    fun setUp() {
        repo = FakeRepository()
    }

    @Test
    fun `首屏失败进失败态并透传后端中文说明_重试成功`() = listTest {
        repo.listResults += Result.failure(ApiException(13701, "请求参数不合法"))
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())

        assertFalse(vm.uiState.value.isLoading)
        assertEquals("请求参数不合法", vm.uiState.value.error)
        assertTrue("items=" + vm.uiState.value.items.map { it.id to it.status }, vm.uiState.value.items.isEmpty())

        repo.listResults += Result.success(pageOf(listOf("a"), total = 1))
        vm.refresh()
        assertNull(vm.uiState.value.error)
        assertEquals(listOf("a"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `空列表进空态`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        assertFalse(vm.uiState.value.isLoading)
        assertTrue("items=" + vm.uiState.value.items.map { it.id to it.status }, vm.uiState.value.items.isEmpty())
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `列表请求带状态过滤且翻页页号递增`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 4))
        repo.listResults += Result.success(pageOf(listOf("c", "d"), total = 4))
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())

        assertEquals(listOf("pending" to 1), repo.listCalls)
        vm.loadMore()

        assertEquals(listOf("pending" to 1, "pending" to 2), repo.listCalls)
        assertEquals(listOf("a", "b", "c", "d"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `切换过滤回到第一页并换状态参数`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        repo.listResults += Result.success(pageOf(emptyList(), 0, status = TaskStatus.DONE))
        vm.setFilter(TodoFilter.DONE)

        assertEquals(listOf("pending" to 1, "done" to 1), repo.listCalls)
        assertEquals(TodoFilter.DONE, vm.uiState.value.filter)
    }

    @Test
    fun `完成待办在未完成过滤下移出列表`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 2))
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())

        vm.toggleDone(vm.uiState.value.items.first())

        assertEquals("a", repo.toggledIds.single())
        assertEquals(listOf("b"), vm.uiState.value.items.map { it.id })
        assertEquals(1, vm.uiState.value.total)
    }

    @Test
    fun `重开待办在已完成过滤下移出列表`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("d1"), total = 1, status = TaskStatus.DONE))
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        // 显式切到已完成过滤（setFilter 会重拉一次），行内操作才按该过滤就地移除
        repo.listResults += Result.success(pageOf(listOf("d1"), total = 1, status = TaskStatus.DONE))
        vm.setFilter(TodoFilter.DONE)

        repo.toggleResults += Result.success(task("d1", status = TaskStatus.PENDING))
        vm.toggleDone(vm.uiState.value.items.first())

        assertTrue("items=" + vm.uiState.value.items.map { it.id to it.status }, vm.uiState.value.items.isEmpty())
    }

    @Test
    fun `删除确认后移除条目_失败提示后端中文说明`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 2))
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())

        vm.requestDelete(vm.uiState.value.items.first())
        vm.confirmDelete()
        assertEquals(listOf("b"), vm.uiState.value.items.map { it.id })

        // 第二次删除失败：条目保留，错误进 actionError（Snackbar 通道）
        repo.deleteResults += Result.failure(ApiException(500, "网络开小差了"))
        vm.requestDelete(vm.uiState.value.items.first())
        vm.confirmDelete()
        assertEquals("b", vm.uiState.value.items.single().id)
        assertEquals("网络开小差了", vm.uiState.value.actionError)
    }

    @Test
    fun `解析成功预填新建表单`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        repo.parseResults += Result.success(
            TaskDraft(
                title = "交报告",
                notes = null,
                dueAt = "2026-11-28T15:00:00+08:00",
                remindAt = "2026-11-28T14:55:00+08:00",
                repeatRule = null,
            ),
        )

        vm.onParseInputChanged("明天下午三点提醒我交报告")
        vm.parse()

        assertEquals("明天下午三点提醒我交报告", repo.parseCalls.single())
        val form = vm.uiState.value.form
        assertEquals("交报告", form?.title)
        assertFalse(vm.uiState.value.parseRunning)
        assertNull(vm.uiState.value.parseError)
    }

    @Test
    fun `解析失败保留原文并给出重试与手动填写`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        repo.parseResults += Result.failure(ApiException(13703, "暂时无法解析，请换个说法或手动填写"))

        vm.onParseInputChanged("明天提醒我喝水")
        vm.parse()

        assertEquals("明天提醒我喝水", vm.uiState.value.parseInput)
        assertEquals("暂时无法解析，请换个说法或手动填写", vm.uiState.value.parseError)
        assertNull(vm.uiState.value.form)

        // 重试成功后预填表单
        repo.parseResults += Result.success(TaskDraft(title = "喝水", notes = null, dueAt = null, remindAt = null, repeatRule = null))
        vm.parse()
        assertEquals("喝水", vm.uiState.value.form?.title)
        assertNull(vm.uiState.value.parseError)

        // 手动填写放弃草稿：开空表单
        vm.dismissForm()
        vm.onParseInputChanged("随便写点什么")
        repo.parseResults += Result.failure(ApiException(13703, "暂时无法解析，请换个说法或手动填写"))
        vm.parse()
        vm.manualFill()
        assertEquals("", vm.uiState.value.form?.title)
        assertNull(vm.uiState.value.parseError)
    }

    @Test
    fun `保存前置校验不通过时不调仓库`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.openCreate()
        vm.updateForm { it.copy(title = "") }
        vm.saveForm()

        assertTrue(repo.createdInputs.isEmpty())
        assertEquals(TodoFormError.TITLE_REQUIRED, vm.uiState.value.formValidationError)
    }

    @Test
    fun `保存成功关表单并刷新列表`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.openCreate()
        vm.updateForm { it.copy(title = "新任务") }
        repo.createResults += Result.success(task("new"))
        repo.listResults += Result.success(pageOf(listOf("new"), total = 1))
        vm.saveForm()

        assertEquals("新任务", repo.createdInputs.single().title)
        assertNull(vm.uiState.value.form)
        assertFalse(vm.uiState.value.isLoading)
    }

    @Test
    fun `保存失败保留表单并透传后端中文说明`() = listTest {
        val vm = TodoViewModel(repo, zone, com.poachedegg.agentmate.widgets.TodoWidgetChangeSignal.NONE, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.openCreate()
        vm.updateForm { it.copy(title = "会冲突的任务") }
        repo.createResults += Result.failure(ApiException(13701, "提醒时间不能晚于截止时间"))
        vm.saveForm()

        assertEquals("会冲突的任务", vm.uiState.value.form?.title)
        assertEquals("提醒时间不能晚于截止时间", vm.uiState.value.formError)
    }
}
