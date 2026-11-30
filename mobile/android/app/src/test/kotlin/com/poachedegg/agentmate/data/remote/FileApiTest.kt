package com.poachedegg.agentmate.data.remote

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.RequestBody.Companion.toRequestBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/** 文件接口形状测试：头像上传走 multipart 且 purpose=avatar */
class FileApiTest {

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

    private fun RecordedRequest.bodyText(): String = body!!.utf8()

    @Test
    fun `头像上传为 multipart 且 purpose 为 avatar`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"id":"f-1","file_name":"avatar.png",
                     "mime_type":"image/png","size_bytes":3,"purpose":"avatar",
                     "created_at":"2026-01-01T00:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val filePart = MultipartBody.Part.createFormData(
            name = "file",
            filename = "avatar.png",
            body = "abc".toRequestBody("image/png".toMediaType()),
        )
        val purpose = "avatar".toRequestBody("text/plain".toMediaType())

        val envelope = api.uploadFile(filePart, purpose)

        assertEquals("f-1", envelope.data!!.id)
        assertEquals("avatar", envelope.data!!.purpose.name.lowercase())

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/files", recorded.target)
        val text = recorded.bodyText()
        assertTrue("应含 multipart 分界", text.contains("multipart") || recorded.headers["Content-Type"]!!.contains("multipart"))
        assertTrue(text.contains("name=\"file\""))
        assertTrue(text.contains("filename=\"avatar.png\""))
        assertTrue(text.contains("name=\"purpose\""))
        assertTrue(text.contains("avatar"))
    }

    @Test
    fun `预签名地址请求带 expires_in 并解析 url`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .body(
                    """
                    {"code":0,"message":"ok","data":{"url":"https://oss.example.com/signed",
                     "expires_at":"2026-01-01T01:00:00Z"}}
                    """.trimIndent(),
                )
                .build(),
        )

        val envelope = api.createPresignedUrl(
            "f-1",
            com.poachedegg.agentmate.data.remote.PresignedUrlRequest(expiresIn = 3600),
        )

        assertEquals("https://oss.example.com/signed", envelope.data!!.url)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/files/f-1/url", recorded.target)
        assertEquals("3600", recorded.bodyText().let {
            TestRetrofit.json.parseToJsonElement(it).jsonObject["expires_in"]!!.jsonPrimitive.content
        })
    }
}
