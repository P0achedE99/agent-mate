package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FileApi
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory

/**
 * Worker 的 outcome → 动作映射（含 runAttemptCount 兜底上限）与下载通道的
 * 错误包解析（HTTP 状态与业务码的映射口径）。全程不连真实服务。
 */
class WorkerAndDownloaderErrorTest {

    // ---- workerDecisionFor：outcome → 动作 ----

    @Test
    fun `终态与作废都成功收尾不重试`() {
        assertEquals(WorkerDecision.SUCCEED, workerDecisionFor(MediaSaveOutcome.SAVED, runAttemptCount = 0))
        assertEquals(WorkerDecision.SUCCEED, workerDecisionFor(MediaSaveOutcome.EXPIRED, runAttemptCount = 0))
        assertEquals(WorkerDecision.SUCCEED, workerDecisionFor(MediaSaveOutcome.DISCARDED, runAttemptCount = 0))
    }

    @Test
    fun `RETRY 在仓库次数之内退避、达上限兜底为失败`() {
        // 仓库侧 attempt_count 是主要口径；这里兜住「写库失败导致计数丢失」的情况
        assertEquals(WorkerDecision.RETRY, workerDecisionFor(MediaSaveOutcome.RETRY, runAttemptCount = 0))
        assertEquals(
            WorkerDecision.RETRY,
            workerDecisionFor(MediaSaveOutcome.RETRY, runAttemptCount = MediaRepositoryImpl.MAX_ATTEMPTS - 2),
        )
        assertEquals(
            WorkerDecision.FAIL,
            workerDecisionFor(MediaSaveOutcome.RETRY, runAttemptCount = MediaRepositoryImpl.MAX_ATTEMPTS - 1),
        )
        assertEquals(
            WorkerDecision.FAIL,
            workerDecisionFor(MediaSaveOutcome.RETRY, runAttemptCount = MediaRepositoryImpl.MAX_ATTEMPTS),
        )
    }

    @Test
    fun `FAILED 直接失败收尾`() {
        assertEquals(WorkerDecision.FAIL, workerDecisionFor(MediaSaveOutcome.FAILED, runAttemptCount = 0))
    }

    // ---- FileApiMediaDownloader：错误包 → ApiException 的映射 ----

    private lateinit var server: MockWebServer
    private lateinit var downloader: MediaDownloader

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val json = kotlinx.serialization.json.Json {
            ignoreUnknownKeys = true
            explicitNulls = false
            encodeDefaults = true
        }
        val fileApi = Retrofit.Builder()
            .baseUrl(server.url("/api/v1/").toString())
            .client(OkHttpClient())
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(FileApi::class.java)
        downloader = FileApiMediaDownloader(fileApi, json)
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun enqueue(code: Int, body: String) {
        server.enqueue(MockResponse.Builder().code(code).body(body).build())
    }

    @Test
    fun `410 错误包解析出 410 与业务码 11309`() = runBlocking {
        enqueue(410, """{"code":11309,"message":"文件已过期"}""")
        val e = runCatching { downloader.open("f-1") }.exceptionOrNull()
        assertTrue(e is ApiException)
        e as ApiException
        assertEquals(410, e.httpStatus)
        assertEquals(11309, e.businessCode)
        assertEquals("文件已过期", e.message)
        // 请求路径与 disposition 查询参数
        assertEquals("/api/v1/files/f-1/content?disposition=attachment", server.takeRequest().target)
    }

    @Test
    fun `404 错误包解析出 404 与业务码 10004`() = runBlocking {
        enqueue(404, """{"code":10004,"message":"不存在或无权"}""")
        val e = runCatching { downloader.open("f-2") }.exceptionOrNull()
        assertTrue(e is ApiException)
        e as ApiException
        assertEquals(404, e.httpStatus)
        assertEquals(10004, e.businessCode)
    }

    @Test
    fun `错误体解析不出时业务码退化为 HTTP 状态码`() = runBlocking {
        enqueue(500, "not-json")
        val e = runCatching { downloader.open("f-3") }.exceptionOrNull()
        assertTrue(e is ApiException)
        e as ApiException
        assertEquals(500, e.httpStatus)
        assertEquals(500, e.businessCode)
    }

    @Test
    fun `成功响应带出流与声明长度`() = runBlocking {
        enqueue(200, "abc")
        val download = downloader.open("f-4")
        assertEquals(3L, download.contentLength)
        assertEquals("abc", download.stream.bufferedReader().readText())
    }
}
