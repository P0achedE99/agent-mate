package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TestRetrofit
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.File
import java.time.ZoneId

/**
 * 账号与数据仓库单测（MockWebServer，不连真实后端）：
 * 导出流式落盘到缓存草稿文件、错误按统一壳解析业务码；清空与注销走统一壳。
 */
class AccountRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repo: AccountRepository
    private lateinit var cache: FakeExportCache

    /** 缓存桩：草稿写到临时目录（仓库的 IO 块里流式写入） */
    private class FakeExportCache : ExportCache {
        val created = mutableListOf<File>()
        val deleted = mutableListOf<File>()

        override fun newDraftFile(): File =
            File.createTempFile("export_test_", ".json").also { created += it }

        override fun delete(file: File?) {
            if (file == null) return
            file.delete()
            deleted += file
        }
    }

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        cache = FakeExportCache()
        repo = AccountRepositoryImpl(
            accountApi = TestRetrofit.accountApi(server.url("/api/v1/").toString()),
            exportCache = cache,
            json = TestRetrofit.json,
            zoneId = ZoneId.of("Asia/Shanghai"),
        )
    }

    @After
    fun tearDown() {
        server.close()
        cache.created.forEach { it.delete() }
    }

    @Test
    fun `导出成功流式落盘并解析附件头文件名`() = runBlocking {
        val body = """{"format":"agentmate-export","version":1,"exported_at":"2026-01-01T00:00:00Z","notes":[],"sections":[]}"""
        server.enqueue(
            MockResponse.Builder().code(200)
                .addHeader("Content-Disposition", """attachment; filename="agentmate-export-2026-01-01.json"""")
                .body(body)
                .build(),
        )

        val draft = repo.exportData("pw").getOrThrow()

        // 建议文件名取附件头
        assertEquals("agentmate-export-2026-01-01.json", draft.fileName)
        // 响应体完整流式写入缓存草稿（不物化成内存数组）
        assertEquals(body, draft.draftFile.readText())
        assertEquals(1, cache.created.size)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/account/export", recorded.target)
    }

    @Test
    fun `导出缺附件头时用缺省名`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body("{}").build(),
        )

        val draft = repo.exportData("pw").getOrThrow()

        assertTrue("缺省名应带日期与 .json 后缀", draft.fileName.matches(Regex("agentmate-export-\\d{4}-\\d{2}-\\d{2}\\.json")))
    }

    @Test
    fun `密码不正确按统一壳解析为15200`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(400)
                .body("""{"code":15200,"message":"密码不正确","data":null}""")
                .build(),
        )

        val error = repo.exportData("wrong").exceptionOrNull()

        assertTrue(error is ApiException)
        assertEquals(15200, (error as ApiException).businessCode)
        assertEquals("密码不正确", error.message)
        assertEquals(400, (error as ApiException).httpStatus)
    }

    @Test
    fun `限频错误透出15203与中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(429)
                .body("""{"code":15203,"message":"操作太频繁，请一小时后再试","data":null}""")
                .build(),
        )

        val error = repo.clearConversations("pw").exceptionOrNull()

        assertEquals(15203, (error as ApiException).businessCode)
        assertEquals("操作太频繁，请一小时后再试", error.message)
    }

    @Test
    fun `清空对话返回删除的会话数`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":{"deleted_conversations":7}}""")
                .build(),
        )

        assertEquals(7, repo.clearConversations("pw").getOrThrow())

        val recorded = server.takeRequest()
        assertEquals("/api/v1/account/clear-conversations", recorded.target)
        assertTrue(recorded.body!!.utf8().contains("\"password\""))
    }

    @Test
    fun `注销账号解析受理结果`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"成功","data":{"deleted":true,"message":"后台清理进行中"}}""")
                .build(),
        )

        repo.deleteAccount("pw").getOrThrow()

        assertEquals("/api/v1/account/delete", server.takeRequest().target)
    }

    @Test
    fun `注销密码不正确不吊销本地登录态`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(400)
                .body("""{"code":15200,"message":"密码不正确","data":null}""")
                .build(),
        )

        val result = repo.deleteAccount("wrong")

        assertTrue(result.isFailure)
        assertFalse("失败路径不应产生副作用", cache.deleted.isNotEmpty())
    }

    @Test
    fun `存储概览解析总额度与四类别小计`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"成功","data":{
                      "limit_bytes":524288000,"used_bytes":1048576,
                      "categories":{
                        "conversation":{"bytes":600000,"count":12},
                        "voice":{"bytes":300000,"count":3},
                        "knowledge_base":{"bytes":100000,"count":2},
                        "avatar":{"bytes":148576,"count":1}
                      }}}
                    """.trimIndent(),
                )
                .build(),
        )

        val summary = repo.storageSummary().getOrThrow()

        assertEquals(524288000L, summary.limitBytes)
        assertEquals(1048576L, summary.usedBytes)
        assertEquals(12L, summary.categories.getValue("conversation").count)
        assertEquals(3L, summary.categories.getValue("voice").count)
        assertEquals(2L, summary.categories.getValue("knowledge_base").count)
        assertEquals(148576L, summary.categories.getValue("avatar").bytes)

        val recorded = server.takeRequest()
        assertEquals("GET", recorded.method)
        assertEquals("/api/v1/account/storage", recorded.target)
    }

    @Test
    fun `存储概览缺类别键按0小计`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"成功","data":{"limit_bytes":524288000,"used_bytes":0,"categories":{}}}""",
                )
                .build(),
        )

        val summary = repo.storageSummary().getOrThrow()

        assertEquals(0, summary.categories.size)
    }

    @Test
    fun `一键清除发密码请求体并解析轮次结果`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """{"code":0,"message":"成功","data":{"released_bytes":900000,"released_count":15,"remaining":0}}""",
                )
                .build(),
        )

        val outcome = repo.clearStorage("pw-1").getOrThrow()

        assertEquals(900000L, outcome.releasedBytes)
        assertEquals(15L, outcome.releasedCount)
        assertEquals(0L, outcome.remaining)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/account/storage/clear", recorded.target)
        val bodyText = recorded.body!!.utf8()
        assertTrue(bodyText.contains("\"password\":\"pw-1\""))
    }

    @Test
    fun `清除密码不正确按15200透出`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(400)
                .body("""{"code":15200,"message":"密码不正确","data":null}""")
                .build(),
        )

        val error = repo.clearStorage("wrong").exceptionOrNull()

        assertTrue(error is ApiException)
        assertEquals(15200, (error as ApiException).businessCode)
        assertEquals("密码不正确", error.message)
    }
}
