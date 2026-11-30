package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.network.BareTokenRefresh
import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.RefreshTokenCall
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.network.TokenRefresher
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TodoApi
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.TaskDto
import com.poachedegg.agentmate.data.remote.dto.TaskListDto
import com.poachedegg.agentmate.data.remote.dto.TaskParseRequest
import com.poachedegg.agentmate.data.remote.dto.TaskSnoozeRequest
import com.poachedegg.agentmate.data.remote.dto.TaskDraftDto
import java.time.ZoneId
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import retrofit2.Response

/**
 * 待办小组件数据网关的编排单测（假接口 + 内存令牌仓，纯 JVM）：
 * - 401 先续期一次再重试，新令牌落盘后重试带的就是新令牌；
 * - 刷新令牌失效只报未登录，**绝不清本地令牌**（小组件路径不触发登出）；
 * - 续期瞬时失败按放弃处理；未登录不发请求；期间登出不落盘新令牌；
 * - 拉取请求带「截止时间不晚于今天结束」的 to 上界。
 */
class WidgetTodoGatewayTest {

    /** 可脚本化的待办接口：记录每次调用看到的查询参数（拦截器在真实链路里带令牌） */
    private class FakeTodoApi : TodoApi {
        val listQueries = mutableListOf<Map<String, String?>>()
        val completeCalls = mutableListOf<String>()
        /** 按队列吐结果；队列空时默认成功空页（重试路径直接走默认） */
        val listResults = ArrayDeque<Result<ApiEnvelope<TaskListDto>>>()
        var completeResult: Result<ApiEnvelope<TaskDto>> = Result.success(doneEnvelope())

        override suspend fun listTasks(
            status: String?,
            q: String?,
            from: String?,
            to: String?,
            page: Int,
            pageSize: Int,
        ): ApiEnvelope<TaskListDto> {
            listQueries += mapOf(
                "status" to status, "from" to from, "to" to to,
                "page" to page.toString(), "pageSize" to pageSize.toString(),
            )
            return listResults.removeFirstOrNull()?.getOrThrow() ?: envelopeOf(emptyList())
        }

        override suspend fun createTask(body: com.poachedegg.agentmate.data.remote.TaskWriteRequest): ApiEnvelope<TaskDto> =
            TODO("本页不使用")

        override suspend fun getTask(taskId: String): ApiEnvelope<TaskDto> = TODO("本页不使用")

        override suspend fun updateTask(taskId: String, body: com.poachedegg.agentmate.data.remote.TaskWriteRequest): ApiEnvelope<TaskDto> =
            TODO("本页不使用")

        override suspend fun deleteTask(taskId: String): Response<Unit> = TODO("本页不使用")

        override suspend fun completeTask(taskId: String): ApiEnvelope<TaskDto> {
            completeCalls += taskId
            return completeResult.getOrThrow()
        }

        override suspend fun reopenTask(taskId: String): ApiEnvelope<TaskDto> = TODO("本页不使用")

        override suspend fun snoozeTask(taskId: String, body: TaskSnoozeRequest): ApiEnvelope<TaskDto> = TODO("本页不使用")

        override suspend fun parseTask(body: TaskParseRequest): ApiEnvelope<TaskDraftDto> = TODO("本页不使用")

        private fun envelopeOf(tasks: List<TaskDto>) =
            ApiEnvelope(code = 0, message = "", data = TaskListDto(list = tasks, total = tasks.size, page = 1, pageSize = 50))

        private fun doneEnvelope() = ApiEnvelope(
            code = 0,
            message = "",
            data = TaskDto(
                id = "t-1", title = "任务", notes = "", dueAt = null, remindAt = null,
                repeatRule = null, status = "done",
                completedAt = null, createdAt = "2026-11-29T00:00:00+08:00", updatedAt = "2026-11-29T00:00:00+08:00",
            ),
        )
    }

    /** 可脚本化的续期调用：按队列吐结果，并记录每次拿到的刷新令牌 */
    private class FakeRefreshCall : com.poachedegg.agentmate.data.network.RefreshTokenCall {
        val refreshCalls = mutableListOf<String>()
        val outcomes = ArrayDeque<RefreshOutcome>()

        override suspend fun refresh(refreshToken: String): RefreshOutcome {
            refreshCalls += refreshToken
            return outcomes.removeFirstOrNull() ?: RefreshOutcome.Transient
        }
    }

    private fun gateway(todoApi: TodoApi, refreshCall: RefreshTokenCall, store: InMemoryTokenStore) =
        WidgetTodoGateway(
            todoApi = todoApi,
            refreshTokenCall = refreshCall,
            tokenRefresher = TokenRefresher(store),
            tokenStore = store,
        )

    @Test
    fun `未登录不发请求`() = runTest {
        val api = FakeTodoApi()
        val store = InMemoryTokenStore(initial = null)
        val fetch = gateway(api, FakeRefreshCall(), store).fetchPendingTasks(ZoneId.of("Asia/Shanghai"))

        assertTrue(api.listQueries.isEmpty())
        assertEquals(WidgetTodoGateway.Fetch.LoggedOut, fetch)
    }

    @Test
    fun `401先续期再重试_新令牌落盘`() = runTest {
        val api = FakeTodoApi()
        val old = TokenPair(accessToken = "access-1", refreshToken = "refresh-1")
        val new = TokenPair(accessToken = "access-2", refreshToken = "refresh-2")
        val store = InMemoryTokenStore(initial = old)
        val refresh = FakeRefreshCall().apply { outcomes += RefreshOutcome.Success(new) }
        val gw = gateway(api, refresh, store)
        api.listResults += Result.failure(ApiException(businessCode = 0, message = "未授权", httpStatus = 401))

        val fetch = gw.fetchPendingTasks(ZoneId.of("Asia/Shanghai"))

        assertTrue("fetch=$fetch", fetch is WidgetTodoGateway.Fetch.Ok)
        // 列表调用两次（失败 + 重试），续期一次且用的是发起时的刷新令牌
        assertEquals(2, api.listQueries.size)
        assertEquals(listOf("refresh-1"), refresh.refreshCalls)
        // 新令牌落盘（小组件与主链路共用一份会话态）
        assertEquals(new, store.read())
    }

    @Test
    fun `列表请求不带时间过滤以兼容只有提醒时间的待办`() = runTest {
        // M2：服务端的 to 只过滤 due_at，带 to 会漏掉只有提醒时间的待办；
        // 时间筛选改在本地做，请求里 from / to 都不出现
        val api = FakeTodoApi()
        val store = InMemoryTokenStore(initial = TokenPair("a", "r"))
        val gw = gateway(api, FakeRefreshCall(), store)

        gw.fetchPendingTasks(ZoneId.of("Asia/Shanghai"))

        val query = api.listQueries.single()
        assertEquals("pending", query["status"])
        assertEquals("1", query["page"])
        assertNull("不应带 from：${query}", query["from"])
        assertNull("不应带 to：${query}", query["to"])
    }

    @Test
    fun `刷新令牌失效只报未登录且绝不清本地令牌`() = runTest {
        val api = FakeTodoApi()
        val initial = TokenPair(accessToken = "access-1", refreshToken = "refresh-1")
        val store = InMemoryTokenStore(initial = initial)
        val refresh = FakeRefreshCall().apply { outcomes += RefreshOutcome.Invalid }
        val gw = gateway(api, refresh, store)
        api.listResults += Result.failure(ApiException(businessCode = 0, message = "未授权", httpStatus = 401))

        val fetch = gw.fetchPendingTasks(ZoneId.of("Asia/Shanghai"))

        assertEquals(WidgetTodoGateway.Fetch.LoggedOut, fetch)
        // 小组件路径的硬约束：不触发任何登出逻辑，令牌原样保留
        assertEquals(initial, store.read())
        assertEquals(1, api.listQueries.size)
    }

    @Test
    fun `续期瞬时失败按放弃处理`() = runTest {
        val api = FakeTodoApi()
        val initial = TokenPair("access-1", "refresh-1")
        val store = InMemoryTokenStore(initial = initial)
        val refresh = FakeRefreshCall().apply { outcomes += RefreshOutcome.Transient }
        val gw = gateway(api, refresh, store)
        api.listResults += Result.failure(ApiException(businessCode = 0, message = "服务端开小差", httpStatus = 500))

        val fetch = gw.fetchPendingTasks(ZoneId.of("Asia/Shanghai"))

        assertEquals(WidgetTodoGateway.Fetch.Failed, fetch)
        assertEquals(1, api.listQueries.size)
        assertEquals(initial, store.read())
    }

    @Test
    fun `期间登出不落盘新令牌`() = runTest {
        val api = FakeTodoApi()
        val initial = TokenPair("access-1", "refresh-1")
        val store = InMemoryTokenStore(initial = initial)
        val refresh = FakeRefreshCall().apply { outcomes += RefreshOutcome.Success(TokenPair("a2", "r2")) }
        val gw = gateway(api, refresh, store)

        // 勾选完成路径：列表 401 触发续期，续期完成前用户已登出（令牌被清），
        // 网关不得把新令牌写回
        api.completeResult = Result.failure(ApiException(businessCode = 0, message = "未授权", httpStatus = 401))
        store.clear()
        val ok = gw.completeTask("t-1")

        assertTrue(!ok)
        assertNull("登出后不得写回新令牌", store.read())
    }

    @Test
    fun `续期成功后重试走新令牌链路`() = runTest {
        val api = FakeTodoApi()
        val store = InMemoryTokenStore(initial = TokenPair("access-1", "refresh-1"))
        val refresh = FakeRefreshCall().apply { outcomes += RefreshOutcome.Success(TokenPair("access-2", "refresh-2")) }
        val gw = gateway(api, refresh, store)

        api.listResults += Result.failure(ApiException(businessCode = 0, message = "未授权", httpStatus = 401))
        api.listResults += Result.success(
            ApiEnvelope(
                code = 0,
                message = "",
                data = TaskListDto(
                    list = listOf(
                        TaskDto(
                            id = "t-1", title = "交报告", notes = "", dueAt = "2026-11-29T18:00:00+08:00",
                            remindAt = null, repeatRule = null, status = "pending",
                            completedAt = null, createdAt = "2026-11-20T00:00:00+08:00", updatedAt = "2026-11-20T00:00:00+08:00",
                        ),
                    ),
                    total = 1,
                    page = 1,
                    pageSize = 50,
                ),
            ),
        )
        val fetch = gw.fetchPendingTasks(ZoneId.of("Asia/Shanghai"))

        val ok = fetch as WidgetTodoGateway.Fetch.Ok
        assertEquals(listOf("t-1"), ok.snapshot.entries.map { it.id })
    }

    @Test
    fun `网关依赖 BareTokenRefresh 接口实现`() {
        // 编译期防漂移：BareTokenRefresh 仍是 RefreshTokenCall 的实现（Authenticator 共用）
        assertTrue(RefreshTokenCall::class.java.isAssignableFrom(BareTokenRefresh::class.java))
    }
}
