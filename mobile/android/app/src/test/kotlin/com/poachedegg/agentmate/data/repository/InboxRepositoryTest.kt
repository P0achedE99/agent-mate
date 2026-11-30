package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.InboxApi
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxState
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 收件箱仓库请求形状测试（契约 inbox 组）：列表查询参数、动作请求体、
 * 全部已读 204 无响应体、批量归档的空筛选体与条数解析、409 业务码透传。
 */
class InboxRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: InboxRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repository = InboxRepositoryImpl(
            api = TestRetrofit.inboxApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private val itemJson = """
        {"id":"i-1","type":"reminder_due","kind":"reminder","state":"open",
         "resolution":null,"title":"到点提醒","body":"该做这件事了","data":null,
         "read_at":null,"resolved_at":null,"archived_at":null,
         "created_at":"2026-11-28T09:00:00+08:00","actions":["complete","snooze"]}
    """.trimIndent()

    @Test
    fun `列表携带kind与state筛选参数并解析领域模型`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$itemJson],"total":1,"page":2,"page_size":20,"unread_count":3}}""")
                .build(),
        )

        val page = repository.list(kind = InboxKind.REMINDER, state = InboxState.OPEN, page = 2, pageSize = 20).getOrThrow()

        assertEquals(1, page.items.size)
        assertEquals(InboxKind.REMINDER, page.items[0].kind)
        assertEquals(InboxState.OPEN, page.items[0].state)
        assertEquals(3, page.unreadCount)
        assertEquals(
            "/api/v1/inbox?kind=reminder&state=open&page=2&page_size=20",
            server.takeRequest().target,
        )
    }

    @Test
    fun `筛选为null时查询参数省略`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[],"total":0,"page":1,"page_size":20,"unread_count":0}}""")
                .build(),
        )
        repository.list(kind = null, state = null, page = 1, pageSize = 20).getOrThrow()
        assertEquals("/api/v1/inbox?page=1&page_size=20", server.takeRequest().target)
    }

    @Test
    fun `摘要端点与解析`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"unread":2,"open_total":1,"open_confirms":0,"open_reminders":1,"by_kind":{"reminder":1}}}""")
                .build(),
        )
        val summary = repository.summary().getOrThrow()
        assertEquals(2, summary.unread)
        assertEquals(1, summary.openReminders)
        assertEquals("/api/v1/inbox/summary", server.takeRequest().target)
    }

    @Test
    fun `动作请求体带action与snooze_minutes_路径正确`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":$itemJson}""").build(),
        )
        repository.act(notificationId = "i-1", action = InboxAction.SNOOZE, snoozeMinutes = INBOX_SNOOZE_PATH_MINUTES).getOrThrow()

        val request = server.takeRequest()
        assertEquals("/api/v1/inbox/i-1/act", request.target)
        val body = TestRetrofit.json.parseToJsonElement(request.body!!.utf8()).jsonObject
        assertEquals("snooze", body["action"]!!.jsonPrimitive.content)
        assertEquals(INBOX_SNOOZE_PATH_MINUTES.toString(), body["snooze_minutes"]!!.jsonPrimitive.content)
    }

    @Test
    fun `已读归档移回都是POST路径`() = runBlocking {
        repeat(3) {
            server.enqueue(
                MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":$itemJson}""").build(),
            )
        }
        repository.markRead("i-1").getOrThrow()
        repository.archive("i-1").getOrThrow()
        repository.restore("i-1").getOrThrow()

        assertEquals("/api/v1/inbox/i-1/read", server.takeRequest().target)
        assertEquals("/api/v1/inbox/i-1/archive", server.takeRequest().target)
        assertEquals("/api/v1/inbox/i-1/restore", server.takeRequest().target)
    }

    @Test
    fun `全部已读204无响应体可正常返回`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(204).build())
        repository.markAllRead().getOrThrow()
        assertEquals("/api/v1/inbox/read-all", server.takeRequest().target)
    }

    @Test
    fun `批量归档_无筛选时空对象体_解析归档条数`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"archived_count":4}}""")
                .build(),
        )
        val count = repository.archiveAll(kind = null, state = null).getOrThrow()
        assertEquals(4, count)
        val request = server.takeRequest()
        assertEquals("/api/v1/inbox/archive-all", request.target)
        val body = TestRetrofit.json.parseToJsonElement(request.body!!.utf8()).jsonObject
        assertTrue(body.isEmpty())
    }

    @Test
    fun `批量归档_带筛选时体里只带给出的维度`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"archived_count":1}}""")
                .build(),
        )
        repository.archiveAll(kind = InboxKind.REMINDER, state = InboxState.RESOLVED).getOrThrow()
        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("reminder", body["kind"]!!.jsonPrimitive.content)
        assertEquals("resolved", body["state"]!!.jsonPrimitive.content)
    }

    @Test
    fun `409业务错误透传业务码与中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409)
                .body("""{"code":13905,"message":"这条确认已过期，请回到对话里重新发起","data":null}""")
                .build(),
        )
        val result = repository.act(notificationId = "i-9", action = InboxAction.APPROVE)
        val e = result.exceptionOrNull() as ApiException
        assertEquals(13905, e.businessCode)
        assertEquals("这条确认已过期，请回到对话里重新发起", e.message)
        assertEquals(409, e.httpStatus)
    }

    /** 动作测试用的推迟分钟数（与 UI 固定档位一致，这里只为路径形状） */
    private companion object {
        const val INBOX_SNOOZE_PATH_MINUTES = 60
    }
}
