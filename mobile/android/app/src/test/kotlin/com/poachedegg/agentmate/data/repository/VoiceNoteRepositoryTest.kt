package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.VoiceNoteRefineStatus
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import com.poachedegg.agentmate.model.VoiceNoteSource
import com.poachedegg.agentmate.model.VoiceNoteStatus
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 速记仓库请求形状测试（契约 voice-notes 组）：列表查询参数、创建 202 与
 * segments 请求体、PATCH 省略 null 字段、删除 204、retry/refine 路径、
 * 音频段上传走 multipart purpose=audio。
 */
class VoiceNoteRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: VoiceNoteRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repository = VoiceNoteRepositoryImpl(
            voiceNoteApi = TestRetrofit.voiceNoteApi(server.url("/api/v1/").toString()),
            fileApi = TestRetrofit.fileApi(server.url("/api/v1/").toString()),
            json = TestRetrofit.json,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private val noteJson = """
        {"id":"n-1","title":"速记 12月1日 1","status":"pending","error_message":null,
         "segment_count":2,"duration_ms":180000,"text":"",
         "refined_text":null,"refine_status":"none","refine_instruction":null,
         "tags":["工作"],"audio_urls":["http://a","http://b"],
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z",
         "transcribed_at":null}
    """.trimIndent()

    private fun envelope(note: String = noteJson) =
        """{"code":0,"message":"ok","data":$note}"""

    @Test
    fun `列表携带搜索与分页参数并解析领域模型`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[$noteJson],"total":1,"page":1,"page_size":20}}""")
                .build(),
        )

        val page = repository.listNotes(q = "会议", page = 2, pageSize = 20).getOrThrow()

        assertEquals(1, page.notes.size)
        assertEquals("n-1", page.notes[0].id)
        assertEquals(VoiceNoteStatus.PENDING, page.notes[0].status)
        assertEquals(VoiceNoteRefineStatus.NONE, page.notes[0].refineStatus)
        assertEquals(listOf("http://a", "http://b"), page.notes[0].audioUrls)
        assertEquals(
            "/api/v1/voice-notes?q=%E4%BC%9A%E8%AE%AE&page=2&page_size=20",
            server.takeRequest().target,
        )
    }

    @Test
    fun `状态过滤取值按契约传 wire 名`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"list":[],"total":0,"page":1,"page_size":20}}""")
                .build(),
        )

        repository.listNotes(status = VoiceNoteStatus.FAILED, page = 1, pageSize = 20).getOrThrow()

        assertEquals("/api/v1/voice-notes?status=failed&page=1&page_size=20", server.takeRequest().target)
    }

    @Test
    fun `创建速记按段序提交 file_id 与时长并解析 202 受理`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(202).body(envelope()).build(),
        )

        val note = repository.createNote(
            segments = listOf(
                VoiceNoteSegmentPayload("f-1", 90_000),
                VoiceNoteSegmentPayload("f-2", 90_000),
            ),
            title = "会议纪要",
            tags = listOf(" 工作 ", ""),
        ).getOrThrow()

        assertEquals("n-1", note.id)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/voice-notes", recorded.target)
        val body = TestRetrofit.json.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        val segments = body["segments"]!!.jsonArray
        assertEquals(2, segments.size)
        assertEquals("f-1", segments[0].jsonObject["file_id"]!!.jsonPrimitive.content)
        assertEquals("90000", segments[0].jsonObject["duration_ms"]!!.jsonPrimitive.content)
        assertEquals("会议纪要", body["title"]!!.jsonPrimitive.content)
        // 空白标签过滤后只剩一个
        assertEquals(1, body["tags"]!!.jsonArray.size)
        assertEquals("工作", body["tags"]!!.jsonArray[0].jsonPrimitive.content)
    }

    @Test
    fun `创建速记标题留空则字段省略`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(202).body(envelope()).build(),
        )

        repository.createNote(segments = listOf(VoiceNoteSegmentPayload("f-1", 1_000))).getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertTrue("title 省略", !body.containsKey("title"))
        assertTrue("tags 省略", !body.containsKey("tags"))
    }

    @Test
    fun `空段列表在客户端被拦住不发请求`() = runBlocking {
        val result = repository.createNote(segments = emptyList())

        assertTrue(result.isFailure)
        assertEquals(0, server.requestCount)
    }

    // ---- 文字速记（POST /voice-notes/from-text）----

    private val textNoteJson = """
        {"id":"n-t","title":"粘贴的会议记录","status":"ready","source":"text","error_message":null,
         "segment_count":0,"duration_ms":0,"text":"会议记录全文",
         "refined_text":null,"refine_status":"none","refine_instruction":null,
         "tags":["工作"],"audio_urls":[],
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z",
         "transcribed_at":"2026-01-01T00:00:00Z"}
    """.trimIndent()

    @Test
    fun `文字速记走 from-text 路径并解析为就绪的来源`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201)
                .body("""{"code":0,"message":"ok","data":$textNoteJson}""")
                .build(),
        )

        val note = repository.createTextNote(
            text = "会议记录全文",
            title = "粘贴的会议记录",
            tags = listOf(" 工作 ", ""),
        ).getOrThrow()

        assertEquals("n-t", note.id)
        assertEquals(VoiceNoteSource.TEXT, note.source)
        assertEquals(VoiceNoteStatus.READY, note.status)
        assertEquals(0, note.segmentCount)
        assertEquals(0L, note.durationMs)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/voice-notes/from-text", recorded.target)
        val body = TestRetrofit.json.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        assertEquals("会议记录全文", body["text"]!!.jsonPrimitive.content)
        assertEquals("粘贴的会议记录", body["title"]!!.jsonPrimitive.content)
        assertEquals(1, body["tags"]!!.jsonArray.size)
    }

    @Test
    fun `文字速记标题与标签留空则字段省略`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201)
                .body("""{"code":0,"message":"ok","data":$textNoteJson}""")
                .build(),
        )

        repository.createTextNote(text = "随手记一笔").getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertTrue("title 省略", !body.containsKey("title"))
        assertTrue("tags 省略", !body.containsKey("tags"))
    }

    @Test
    fun `空白正文在客户端被拦住不发请求`() = runBlocking {
        val result = repository.createTextNote(text = "   ")

        assertTrue(result.isFailure)
        assertEquals(0, server.requestCount)
    }

    @Test
    fun `详情走路径参数`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(envelope()).build())

        repository.getNote("n-1").getOrThrow()

        assertEquals("/api/v1/voice-notes/n-1", server.takeRequest().target)
    }

    @Test
    fun `修改只带出现的字段`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(envelope()).build())

        repository.updateNote("n-1", tags = listOf("工作", "生活")).getOrThrow()

        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        val body = TestRetrofit.json.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        assertEquals(2, body["tags"]!!.jsonArray.size)
        assertTrue("title 省略", !body.containsKey("title"))
        assertTrue("text 省略", !body.containsKey("text"))
    }

    @Test
    fun `修改传空数组表示清空标签`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(envelope()).build())

        repository.updateNote("n-1", title = "新标题", tags = emptyList()).getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("新标题", body["title"]!!.jsonPrimitive.content)
        assertEquals(0, body["tags"]!!.jsonArray.size)
    }

    @Test
    fun `修改不提供标签则字段省略`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(envelope()).build())

        repository.updateNote("n-1", text = "修正后的全文").getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertTrue("tags 省略", !body.containsKey("tags"))
        assertEquals("修正后的全文", body["text"]!!.jsonPrimitive.content)
    }

    @Test
    fun `全空修改被客户端拦住`() = runBlocking {
        val result = repository.updateNote("n-1")

        assertTrue(result.isFailure)
        assertEquals(0, server.requestCount)
    }

    @Test
    fun `删除走 DELETE 且 204 无响应体视为成功`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(204).build())

        repository.deleteNote("n-1").getOrThrow()

        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/voice-notes/n-1", recorded.target)
    }

    @Test
    fun `删除失败解析错误包中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(404)
                .body("""{"code":13302,"message":"这条速记不存在","data":null}""")
                .build(),
        )

        val error = repository.deleteNote("n-1").exceptionOrNull() as ApiException

        assertEquals(13302, error.businessCode)
        assertEquals("这条速记不存在", error.message)
        assertEquals(404, error.httpStatus)
    }

    @Test
    fun `重试走 retry 路径`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(202).body(envelope()).build())

        repository.retryNote("n-1").getOrThrow()

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/voice-notes/n-1/retry", recorded.target)
    }

    @Test
    fun `整理带要求走 refine 路径`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(202).body(envelope()).build())

        repository.refineNote("n-1", "总结成三句话要点").getOrThrow()

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/voice-notes/n-1/refine", recorded.target)
        val body = TestRetrofit.json.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        assertEquals("总结成三句话要点", body["instruction"]!!.jsonPrimitive.content)
    }

    @Test
    fun `整理要求留空则字段省略`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(202).body(envelope()).build())

        repository.refineNote("n-1", "   ").getOrThrow()

        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertTrue("空白要求应省略字段", !body.containsKey("instruction"))
    }

    @Test
    fun `音频段上传为 multipart 且 purpose 为 audio`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"id":"f-9","file_name":"voice-note-1-seg1.wav",
                     "mime_type":"audio/wav","size_bytes":4,"purpose":"audio",
                     "created_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val fileId = repository.uploadAudioSegment(byteArrayOf(1, 2, 3, 4), "voice-note-1-seg1.wav").getOrThrow()

        assertEquals("f-9", fileId)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/files", recorded.target)
        assertTrue(recorded.headers["Content-Type"]!!.contains("multipart"))
        val text = recorded.body!!.utf8()
        assertTrue(text.contains("name=\"file\""))
        assertTrue(text.contains("filename=\"voice-note-1-seg1.wav\""))
        assertTrue(text.contains("name=\"purpose\""))
        assertTrue(text.contains("audio"))
    }

    // ---- 会议纪要（S17） ----

    private val minutesJson = """
        {"note_id":"n-1","title":"周会","summary":"讨论了排期",
         "topics":["排期"],"decisions":["下周一上线"],
         "action_items":[{"id":"i-1","title":"写周报","owner":null,"due_date":null,"todo_id":null}],
         "source":"auto","usage":null,
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
    """.trimIndent()

    @Test
    fun `纪要还没有时404_13311转成null而不是失败`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(404)
                .body("""{"code":13311,"message":"会议纪要不存在","data":null}""")
                .build(),
        )
        val minutes = repository.getMinutes("n-1").getOrThrow()
        assertNull(minutes)
        assertEquals("/api/v1/voice-notes/n-1/minutes", server.takeRequest().target)
    }

    @Test
    fun `纪要404但业务码不同时不吞错误`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(404)
                .body("""{"code":13304,"message":"速记不存在","data":null}""")
                .build(),
        )
        val result = repository.getMinutes("n-404")
        assertTrue(result.isFailure)
    }

    @Test
    fun `生成纪要走generate路径并解析纪要与领域模型`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body("""{"code":0,"message":"ok","data":{"minutes":$minutesJson,"dropped_todo_links":2}}""")
                .build(),
        )
        val minutes = repository.generateMinutes("n-1").getOrThrow()
        assertEquals("周会", minutes.title)
        assertEquals(1, minutes.actionItems.size)
        assertEquals("/api/v1/voice-notes/n-1/minutes/generate", server.takeRequest().target)
    }

    @Test
    fun `删除纪要204无响应体`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(204).build())
        repository.deleteMinutes("n-1").getOrThrow()
        assertEquals("DELETE", server.takeRequest().method)
    }

    @Test
    fun `建待办勾选时带item_ids没勾选时省略请求体`() = runBlocking {
        val todosData = """{"results":[{"item_id":"i-1","ok":true,"todo_id":"t-9","reason":null}],
            "minutes":$minutesJson}"""
        server.enqueue(MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":$todosData}""").build())
        server.enqueue(MockResponse.Builder().code(200).body("""{"code":0,"message":"ok","data":$todosData}""").build())

        val data = repository.createMinutesTodos("n-1", listOf("i-1")).getOrThrow()
        assertEquals(1, data.results.size)
        assertEquals("周会", data.minutes.title)

        val withIds = server.takeRequest()
        assertEquals("/api/v1/voice-notes/n-1/minutes/todos", withIds.target)
        assertTrue(TestRetrofit.json.parseToJsonElement(withIds.body!!.utf8()).jsonObject.containsKey("item_ids"))

        repository.createMinutesTodos("n-1", null).getOrThrow()
        val omitted = server.takeRequest()
        assertTrue(TestRetrofit.json.parseToJsonElement(omitted.body!!.utf8()).jsonObject.isEmpty())
    }
}
