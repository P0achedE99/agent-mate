package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.InboxActRequest
import com.poachedegg.agentmate.data.remote.dto.InboxArchiveAllDto
import com.poachedegg.agentmate.data.remote.dto.InboxArchiveAllRequest
import com.poachedegg.agentmate.data.remote.dto.InboxItemDto
import com.poachedegg.agentmate.data.remote.dto.InboxListDto
import com.poachedegg.agentmate.data.remote.dto.InboxSummaryDto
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
import retrofit2.http.GET
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query
import javax.inject.Singleton

/**
 * 收件箱接口（契约 inbox 组）：收件箱 = 未归档的通知，分页列表带分类 / 状态 /
 * 动作清单，另有计数摘要与已读、归档、移回、动作、全部已读、批量归档。
 */
interface InboxApi {

    @GET("inbox")
    suspend fun listInbox(
        @Query("kind") kind: String? = null,
        @Query("state") state: String? = null,
        @Query("type") type: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<InboxListDto>

    @GET("inbox/summary")
    suspend fun inboxSummary(): ApiEnvelope<InboxSummaryDto>

    @POST("inbox/{notificationId}/read")
    suspend fun markInboxRead(@Path("notificationId") notificationId: String): ApiEnvelope<InboxItemDto>

    @POST("inbox/{notificationId}/archive")
    suspend fun archiveInboxItem(@Path("notificationId") notificationId: String): ApiEnvelope<InboxItemDto>

    @POST("inbox/{notificationId}/restore")
    suspend fun restoreInboxItem(@Path("notificationId") notificationId: String): ApiEnvelope<InboxItemDto>

    @POST("inbox/{notificationId}/act")
    suspend fun actOnInboxItem(
        @Path("notificationId") notificationId: String,
        @Body body: InboxActRequest,
    ): ApiEnvelope<InboxItemDto>

    /** 204 无响应体，用 Response<Unit> 接（直接声明 ApiEnvelope 会在空响应体上抛空指针） */
    @POST("inbox/read-all")
    suspend fun markAllInboxRead(): Response<Unit>

    /** 请求体可整体省略（不限筛选）；全空字段序列化成 {} 与省略同义 */
    @POST("inbox/archive-all")
    suspend fun archiveAllInbox(@Body body: InboxArchiveAllRequest): ApiEnvelope<InboxArchiveAllDto>
}

/**
 * 收件箱接口的 Hilt 装配。与速记接口同一做法：接口绑定随本模块自带注册，
 * 复用 NetworkModule 提供的业务客户端与 Json，仅自建同配置的 Retrofit 实例。
 */
@Module
@InstallIn(SingletonComponent::class)
object InboxApiModule {

    @Provides
    @Singleton
    fun provideInboxApi(baseClient: OkHttpClient, json: Json): InboxApi =
        Retrofit.Builder()
            .baseUrl(BuildConfig.API_BASE_URL)
            .client(baseClient)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(InboxApi::class.java)
}
