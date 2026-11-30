package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.NotificationListDto
import com.poachedegg.agentmate.data.remote.dto.NotificationDto
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/** 「清理旧通知」的请求体；缺省只清已读、不限时间（契约 NotificationClearRequest） */
@kotlinx.serialization.Serializable
data class NotificationClearRequest(
    val before: String? = null,
    @kotlinx.serialization.SerialName("read_only") val readOnly: Boolean? = null,
)

/**
 * 站内通知接口（契约 notifications 组）。删除 / 全部已读 / 清空返回 204
 * 无响应体，用 Response<Unit> 接（直接声明 ApiEnvelope 会在空响应体上抛空指针）。
 */
interface NotificationApi {

    @GET("notifications")
    suspend fun listNotifications(
        @Query("unread_only") unreadOnly: Boolean? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<NotificationListDto>

    @PATCH("notifications/{notificationId}/read")
    suspend fun markNotificationRead(
        @Path("notificationId") notificationId: String,
    ): ApiEnvelope<NotificationDto>

    @POST("notifications/read-all")
    suspend fun markAllNotificationsRead(): Response<Unit>

    @POST("notifications/clear")
    suspend fun clearNotifications(
        @Body body: NotificationClearRequest = NotificationClearRequest(),
    ): Response<Unit>

    @DELETE("notifications/{notificationId}")
    suspend fun deleteNotification(
        @Path("notificationId") notificationId: String,
    ): Response<Unit>
}
