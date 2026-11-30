package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.SpeechSynthesisRequestDto
import com.poachedegg.agentmate.data.remote.dto.TranscriptionDto
import com.poachedegg.agentmate.data.remote.dto.VoiceListDto
import com.poachedegg.agentmate.BuildConfig
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import kotlinx.serialization.json.Json
import okhttp3.Interceptor
import okhttp3.MultipartBody
import okhttp3.RequestBody
import okhttp3.ResponseBody
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import retrofit2.Response
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import retrofit2.http.Body
import retrofit2.http.GET
import retrofit2.http.Multipart
import retrofit2.http.POST
import retrofit2.http.Part
import retrofit2.http.Streaming
import java.util.concurrent.TimeUnit
import javax.inject.Singleton

/**
 * 语音接口（契约 voice 组）：识别（multipart 上传 WAV）、合成（响应体是
 * 持续写出的音频流，调用方从 ResponseBody 流式读取，读完/中断关闭即断开
 * 连接并通知服务端取消上游合成）、音色清单。
 */
interface VoiceApi {

    @Multipart
    @POST("voice/transcriptions")
    suspend fun createTranscription(
        @Part file: MultipartBody.Part,
        /** 预留语种提示（zh/en/auto）；上游自动检测，客户端不传 */
        @Part("language") language: RequestBody?,
    ): ApiEnvelope<TranscriptionDto>

    /** @Streaming 必不可少：没有它 Retrofit 会把整个音频读进内存才返回，「边收边播」失效 */
    @Streaming
    @POST("voice/speech")
    suspend fun synthesizeSpeech(@Body body: SpeechSynthesisRequestDto): Response<ResponseBody>

    @GET("voice/voices")
    suspend fun listVoices(): ApiEnvelope<VoiceListDto>
}

/** 合成接口的读超时（秒）：只约束「块间隔」，流僵死时在句内及时报错，不必等业务客户端的 60s */
private const val SPEECH_READ_TIMEOUT_SECONDS = 15

/**
 * 为语音接口派生客户端：仅在 voice/speech 路径上把读超时调短（识别与音色
 * 清单保持业务客户端的超时）。方案说明：简报给出 Retrofit @Tag 或自建客户端
 * 两种选择，选后者——@Tag 要改接口方法签名、每个调用方都得传 tag；这里用
 * newBuilder 派生（共享连接池与令牌拦截器）+ 按路径的拦截器，契约与调用方
 * 零改动，di/ 下的既有装配也不用动。OkHttp 的读超时按「单次 socket 读」
 * 生效，对流式响应即块间隔超时，不会掐断总时长正常的长音频。
 */
internal fun speechStreamingClient(baseClient: OkHttpClient): OkHttpClient =
    baseClient.newBuilder()
        .addInterceptor(
            object : Interceptor {
                override fun intercept(chain: Interceptor.Chain): okhttp3.Response {
                    val request = chain.request()
                    if (request.url.encodedPath.endsWith("/voice/speech")) {
                        return chain
                            .withReadTimeout(SPEECH_READ_TIMEOUT_SECONDS, TimeUnit.SECONDS)
                            .proceed(request)
                    }
                    return chain.proceed(request)
                }
            },
        )
        .build()

/**
 * 语音接口的 Hilt 装配。切片简报固定了改动文件清单（不含 di/ 下的既有装配
 * 文件），所以接口绑定随本模块自带注册：复用 NetworkModule 提供的业务客户端
 * 与 Json，仅自建同配置的 Retrofit 实例（与 VoiceNoteApiModule 同一先例）。
 */
@Module
@InstallIn(SingletonComponent::class)
object VoiceApiModule {

    @Provides
    @Singleton
    fun provideVoiceApi(baseClient: OkHttpClient, json: Json): VoiceApi =
        Retrofit.Builder()
            .baseUrl(BuildConfig.API_BASE_URL)
            .client(speechStreamingClient(baseClient))
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(VoiceApi::class.java)
}
