package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteCreateRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteListDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesGenerateDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesTodosDataDto
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesTodosRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteRefineRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteTextCreateRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteUpdateRequest
import com.poachedegg.agentmate.BuildConfig
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import retrofit2.Response
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.PUT
import retrofit2.http.Path
import retrofit2.http.Query
import javax.inject.Singleton

/**
 * 口述速记接口（契约 voice-notes 组）。删除接口返回 204 无响应体，
 * 用 Response<Unit> 接（直接声明 ApiEnvelope 会在空响应体上抛空指针）。
 */
interface VoiceNoteApi {

    @GET("voice-notes")
    suspend fun listVoiceNotes(
        @Query("q") q: String? = null,
        @Query("tag") tag: String? = null,
        @Query("status") status: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<VoiceNoteListDto>

    @POST("voice-notes")
    suspend fun createVoiceNote(@Body body: VoiceNoteCreateRequest): ApiEnvelope<VoiceNoteDto>

    /** 以一段文字创建速记（无录音，创建即就绪）；正文空白或超 4000 字 422/13307 */
    @POST("voice-notes/from-text")
    suspend fun createVoiceNoteFromText(@Body body: VoiceNoteTextCreateRequest): ApiEnvelope<VoiceNoteDto>

    @GET("voice-notes/{noteId}")
    suspend fun getVoiceNote(@Path("noteId") noteId: String): ApiEnvelope<VoiceNoteDto>

    @PATCH("voice-notes/{noteId}")
    suspend fun updateVoiceNote(
        @Path("noteId") noteId: String,
        @Body body: VoiceNoteUpdateRequest,
    ): ApiEnvelope<VoiceNoteDto>

    @DELETE("voice-notes/{noteId}")
    suspend fun deleteVoiceNote(@Path("noteId") noteId: String): Response<Unit>

    @POST("voice-notes/{noteId}/retry")
    suspend fun retryVoiceNote(@Path("noteId") noteId: String): ApiEnvelope<VoiceNoteDto>

    @POST("voice-notes/{noteId}/refine")
    suspend fun refineVoiceNote(
        @Path("noteId") noteId: String,
        @Body body: VoiceNoteRefineRequest,
    ): ApiEnvelope<VoiceNoteDto>

    // ---- 会议纪要（S17） ----

    /** 同步生成（可能几十秒）；503/13309 可重试、429/13310 太频繁 */
    @POST("voice-notes/{noteId}/minutes/generate")
    suspend fun generateVoiceNoteMinutes(@Path("noteId") noteId: String): ApiEnvelope<VoiceNoteMinutesGenerateDto>

    /** 还没有生成过返回 404/13311 */
    @GET("voice-notes/{noteId}/minutes")
    suspend fun getVoiceNoteMinutes(@Path("noteId") noteId: String): ApiEnvelope<VoiceNoteMinutesDto>

    /** 整份提交（整体替换） */
    @PUT("voice-notes/{noteId}/minutes")
    suspend fun updateVoiceNoteMinutes(
        @Path("noteId") noteId: String,
        @Body body: VoiceNoteMinutesUpdateRequest,
    ): ApiEnvelope<VoiceNoteMinutesDto>

    /** 204 无响应体；已建成的待办不受影响 */
    @DELETE("voice-notes/{noteId}/minutes")
    suspend fun deleteVoiceNoteMinutes(@Path("noteId") noteId: String): Response<Unit>

    /** 建待办：item_ids 省略或空 = 全部未建；部分失败仍是 200，明细逐条给出 */
    @POST("voice-notes/{noteId}/minutes/todos")
    suspend fun createVoiceNoteMinutesTodos(
        @Path("noteId") noteId: String,
        @Body body: VoiceNoteMinutesTodosRequest,
    ): ApiEnvelope<VoiceNoteMinutesTodosDataDto>
}

/**
 * 速记接口的 Hilt 装配。简报固定了本切片的改动文件清单（不含 di/ 下的既有
 * 装配文件），所以接口绑定随本模块自带注册：复用 NetworkModule 提供的业务
 * 客户端与 Json，仅自建同配置的 Retrofit 实例。
 */
@Module
@InstallIn(SingletonComponent::class)
object VoiceNoteApiModule {

    @Provides
    @Singleton
    fun provideVoiceNoteApi(baseClient: OkHttpClient, json: Json): VoiceNoteApi =
        Retrofit.Builder()
            .baseUrl(BuildConfig.API_BASE_URL)
            .client(baseClient)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(VoiceNoteApi::class.java)
}
