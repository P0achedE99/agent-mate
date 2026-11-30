package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AttachmentDto
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.serializer
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 媒体保留期契约的解码与请求形状：附件的 expires_at（有值 / null / 缺省）
 * 与 expired（缺省 false）；content 接口的请求路径与 disposition 查询参数。
 */
class MediaExpiryDecodeTest {

    private lateinit var server: MockWebServer
    private lateinit var api: FileApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        api = TestRetrofit.fileApi(server.url("/api/v1/").toString())
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun decodeAttachments(json: String): List<AttachmentDto> =
        TestRetrofit.json.decodeFromString(ListSerializer(AttachmentDto.serializer()), json)

    @Test
    fun `expires_at 有值与 expired 为 true 正常解码`() {
        val dtos = decodeAttachments(
            """
            [{"file_id":"f-1","file_name":"a.png","mime_type":"image/png",
              "expires_at":"2026-01-08T00:00:00Z","expired":false},
             {"file_id":"f-2","file_name":"b.mp4","mime_type":"video/mp4",
              "expires_at":"2026-01-08T00:00:00Z","expired":true}]
            """.trimIndent(),
        )
        assertEquals("2026-01-08T00:00:00Z", dtos[0].expiresAt)
        assertFalse(dtos[0].expired)
        assertTrue(dtos[1].expired)
    }

    @Test
    fun `expires_at 显式 null 与缺省解码为 null，expired 缺省 false`() {
        val dtos = decodeAttachments(
            """
            [{"file_id":"f-1","file_name":"doc.pdf","mime_type":"application/pdf",
              "expires_at":null,"expired":false},
             {"file_id":"f-2","file_name":"old.png","mime_type":"image/png"}]
            """.trimIndent(),
        )
        assertNull(dtos[0].expiresAt)
        assertFalse(dtos[0].expired)
        assertNull(dtos[1].expiresAt)
        assertFalse(dtos[1].expired)
    }

    @Test
    fun `content 接口请求路径与 disposition 查询参数`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body("file-bytes").build(),
        )
        val response = api.downloadContent("f-123", "attachment")
        assertTrue(response.isSuccessful)
        assertEquals("file-bytes", response.body()?.string())
        val request = server.takeRequest()
        assertEquals("/api/v1/files/f-123/content?disposition=attachment", request.target)
        assertEquals("GET", request.method)
    }

    @Test
    fun `content 接口不带 disposition 时无查询参数`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(404).body("""{"code":10004,"message":"不存在"}""").build())
        val response = api.downloadContent("f-x", null)
        assertFalse(response.isSuccessful)
        assertEquals("/api/v1/files/f-x/content", server.takeRequest().target)
    }
}
