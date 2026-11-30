package com.poachedegg.agentmate.data.repository

import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.emptyPreferences
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.VoiceApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.util.concurrent.TimeUnit
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory

/**
 * 语音仓库请求形状测试（契约 voice 组）：识别 multipart 的 file 部件与
 * audio/wav 类型、合成请求体（text/voice/format=pcm）与流式响应体、
 * 429 限流的错误包解析、音色清单解析。全程不真实调用计费接口。
 */
class VoiceRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repository: VoiceRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val json = Json {
            ignoreUnknownKeys = true
            explicitNulls = false
            encodeDefaults = true
        }
        val api = Retrofit.Builder()
            .baseUrl(server.url("/api/v1/").toString())
            .client(OkHttpClient())
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(VoiceApi::class.java)
        repository = VoiceRepositoryImpl(api, json)
    }

    @After
    fun tearDown() {
        server.close()
    }

    @Test
    fun `识别按 multipart 上传 WAV 并解析文字`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "application/json")
                .body("""{"code":0,"message":"ok","data":{"text":"帮我查天气","language":null,"duration_ms":null}}""")
                .build(),
        )

        val text = repository.transcribe(byteArrayOf(1, 2, 3, 4), "voice-input.wav").getOrThrow()

        assertEquals("帮我查天气", text)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/voice/transcriptions", recorded.target)
        assertTrue(recorded.headers["Content-Type"]!!.contains("multipart"))
        val body = recorded.body!!.utf8()
        assertTrue("应有 file 部件", body.contains("name=\"file\""))
        assertTrue("应带 WAV 文件名", body.contains("filename=\"voice-input.wav\""))
        assertTrue("MIME 应为 audio/wav", body.contains("Content-Type: audio/wav") || body.contains("content-type: audio/wav"))
    }

    @Test
    fun `识别失败解析错误包中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(422)
                .setHeader("Content-Type", "application/json")
                .body("""{"code":13200,"message":"音频文件 file 不合法：仅支持 16 位 PCM WAV 或 Ogg Opus 格式","data":null}""")
                .build(),
        )

        val error = repository.transcribe(byteArrayOf(1), "voice-input.wav").exceptionOrNull() as ApiException

        assertEquals(13200, error.businessCode)
        assertEquals("音频文件 file 不合法：仅支持 16 位 PCM WAV 或 Ogg Opus 格式", error.message)
        assertEquals(422, error.httpStatus)
    }

    @Test
    fun `合成请求按 PCM 格式并返回流式音频`() = runBlocking {
        val pcm = byteArrayOf(1, 2, 3, 4, 5, 6, 7, 8)
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "audio/pcm")
                .setHeader("X-Audio-Format", "pcm_s16le_24000_mono")
                .body(okio.Buffer().write(pcm))
                .build(),
        )

        val stream = repository.synthesizeSpeech("第一句", "stella").getOrThrow()

        assertEquals("audio/pcm", stream.contentType)
        val read = ByteArray(pcm.size)
        var offset = 0
        while (offset < pcm.size) {
            val n = stream.input.read(read, offset, pcm.size - offset)
            if (n <= 0) break
            offset += n
        }
        assertTrue("音频流应可分块读出 PCM 数据", read contentEquals pcm)
        stream.input.close()

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/voice/speech", recorded.target)
        val body = TestJson.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        assertEquals("第一句", body["text"]!!.jsonPrimitive.content)
        assertEquals("stella", body["voice"]!!.jsonPrimitive.content)
        assertEquals("pcm", body["format"]!!.jsonPrimitive.content)
    }

    @Test
    fun `合成响应流式返回 body 未读完即可用`() = runBlocking {
        val pcm = ByteArray(2048) { (it % 256).toByte() }
        // 分块体且整体延迟 30s 才开始写：@Streaming 下响应头一到就返回；
        // 若丢掉 @Streaming，Retrofit 会把整个 body 读进内存，本用例要等满 30s
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "audio/pcm")
                .chunkedBody(okio.Buffer().write(pcm), 512)
                .bodyDelay(30, TimeUnit.SECONDS)
                .build(),
        )

        val startedAt = System.nanoTime()
        val stream = repository.synthesizeSpeech("第一句", "stella").getOrThrow()
        val elapsedMs = (System.nanoTime() - startedAt) / 1_000_000

        assertTrue("应在 body 送达前返回（实际 ${elapsedMs}ms）", elapsedMs < 15_000)
        assertEquals("audio/pcm", stream.contentType)
        // 不读 body，直接关闭提前终止本次交换
        stream.input.close()
    }

    @Test
    fun `合成限流 429 解析业务码与中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(429)
                .setHeader("Content-Type", "application/json")
                .body("""{"code":10006,"message":"请求太频繁了，请稍后再试","data":null}""")
                .build(),
        )

        val error = repository.synthesizeSpeech("第一句", "stella").exceptionOrNull() as ApiException

        assertEquals(10006, error.businessCode)
        assertEquals("请求太频繁了，请稍后再试", error.message)
        assertEquals(429, error.httpStatus)
    }

    @Test
    fun `音色清单解析为领域模型`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "application/json")
                .body(
                    """
                    {"code":0,"message":"ok","data":{"voices":[
                      {"id":"stella","name":"星遥","description":"温柔女声"},
                      {"id":"tide","name":"潮汐"}]}}
                    """.trimIndent(),
                )
                .build(),
        )

        val voices = repository.listVoices().getOrThrow()

        assertEquals(2, voices.size)
        assertEquals("stella", voices[0].id)
        assertEquals("星遥", voices[0].name)
        assertEquals("温柔女声", voices[0].description)
        assertEquals("tide", voices[1].id)
        assertEquals("潮汐", voices[1].name)
        assertEquals(null, voices[1].description)
        assertEquals("/api/v1/voice/voices", server.takeRequest().target)
    }

    @Test
    fun `跟随渠道时合成请求不带 voice 字段`() = runBlocking {
        val pcm = byteArrayOf(1, 2, 3, 4)
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "audio/pcm")
                .body(okio.Buffer().write(pcm))
                .build(),
        )
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "audio/pcm")
                .body(okio.Buffer().write(pcm))
                .build(),
        )

        repository.synthesizeSpeech("第一句", null).getOrThrow().input.close()
        val rawNull = server.takeRequest().body!!.utf8()
        val bodyNull = TestJson.parseToJsonElement(rawNull).jsonObject
        assertEquals("第一句", bodyNull["text"]!!.jsonPrimitive.content)
        assertEquals("pcm", bodyNull["format"]!!.jsonPrimitive.content)
        assertFalse("voice 为 null 时请求体不应出现 voice 字段：$rawNull", bodyNull.containsKey("voice"))

        // 空白字符串也规整为不带 voice，避免服务端按非法值拒收或误解
        repository.synthesizeSpeech("第二句", "  ").getOrThrow().input.close()
        val bodyBlank = TestJson.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertFalse("voice 为空白时请求体不应出现 voice 字段", bodyBlank.containsKey("voice"))
    }

    /** 内存 DataStore：在 Windows JVM 上绕开 FileStorage.renameTo 不能覆盖已存在文件的限制，仍完整执行仓库的读写与键清除逻辑 */
    private class InMemoryPreferencesDataStore(
        initial: Preferences = emptyPreferences(),
    ) : DataStore<Preferences> {
        private val state = MutableStateFlow(initial)
        override val data: Flow<Preferences> = state
        override suspend fun updateData(transform: suspend (t: Preferences) -> Preferences): Preferences {
            val next = transform(state.value)
            state.value = next
            return next
        }
    }

    @Test
    fun `音色偏好存储未设置默认跟随渠道并支持写值与清除`() = runBlocking {
        val settings = VoiceSettingsRepositoryImpl(InMemoryPreferencesDataStore())

        // 首次读取（从未存过键）：null 表示跟随渠道默认
        assertNull(settings.ttsVoice.first())

        // 指定音色：持久化生效
        settings.setTtsVoice("tide")
        assertEquals("tide", settings.ttsVoice.first())

        // 已存旧音色 stella 同样有效
        settings.setTtsVoice("stella")
        assertEquals("stella", settings.ttsVoice.first())

        // 切回跟随渠道：移除键后回到 null
        settings.setTtsVoice(null)
        assertNull(settings.ttsVoice.first())
    }

    @Test
    fun `音色偏好与合成请求串联：跟随渠道不带 voice，指定音色带 voice`() = runBlocking {
        val settings = VoiceSettingsRepositoryImpl(InMemoryPreferencesDataStore())
        val pcm = byteArrayOf(1, 2, 3, 4)
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "audio/pcm")
                .body(okio.Buffer().write(pcm))
                .build(),
        )
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "audio/pcm")
                .body(okio.Buffer().write(pcm))
                .build(),
        )

        // 跟随渠道（偏好未设置）→ 不带 voice
        repository.synthesizeSpeech("你好", settings.ttsVoice.first()).getOrThrow().input.close()
        val firstBody = TestJson.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertFalse(firstBody.containsKey("voice"))

        // 切到潮汐 → 带 voice=tide
        settings.setTtsVoice("tide")
        repository.synthesizeSpeech("你好", settings.ttsVoice.first()).getOrThrow().input.close()
        val secondBody = TestJson.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("tide", secondBody["voice"]!!.jsonPrimitive.content)
    }

    private companion object {
        val TestJson = Json { ignoreUnknownKeys = true }
    }
}
