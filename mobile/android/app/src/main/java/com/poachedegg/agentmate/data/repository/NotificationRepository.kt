package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.NotificationApi
import com.poachedegg.agentmate.data.remote.NotificationClearRequest
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import com.poachedegg.agentmate.data.remote.dto.AppNotificationPage
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.toDomain
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import retrofit2.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 站内通知仓库（契约 notifications 组）：分页列表（可只看未读）、标记已读、
 * 全部已读、删除、清空已读。
 */
interface NotificationRepository {

    /** [unreadOnly] 为 null 表示不筛（契约参数缺省）；unreadCount 不受筛选影响 */
    suspend fun list(unreadOnly: Boolean?, page: Int, pageSize: Int): Result<AppNotificationPage>

    suspend fun markRead(notificationId: String): Result<AppNotification>

    suspend fun markAllRead(): Result<Unit>

    /** 只清已读（契约缺省 read_only=true；未读是待办信号，不允许一键清掉） */
    suspend fun clearRead(): Result<Unit>

    suspend fun delete(notificationId: String): Result<Unit>
}

@Singleton
class NotificationRepositoryImpl @Inject constructor(
    private val api: NotificationApi,
    private val json: Json,
) : NotificationRepository {

    override suspend fun list(unreadOnly: Boolean?, page: Int, pageSize: Int): Result<AppNotificationPage> =
        runCatching {
            unwrap(json) { api.listNotifications(unreadOnly = unreadOnly, page = page, pageSize = pageSize) }.toDomain()
        }

    override suspend fun markRead(notificationId: String): Result<AppNotification> = runCatching {
        unwrap(json) { api.markNotificationRead(notificationId) }.toDomain()
    }

    override suspend fun markAllRead(): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            requireNoBody(api.markAllNotificationsRead())
        }
    }

    override suspend fun clearRead(): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            requireNoBody(api.clearNotifications(NotificationClearRequest()))
        }
    }

    override suspend fun delete(notificationId: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            requireNoBody(api.deleteNotification(notificationId))
        }
    }

    /** 204/非 2xx 的空响应体接口：错误体仍是统一错误包的形状，解析出中文说明 */
    private suspend fun requireNoBody(response: Response<Unit>) {
        if (response.isSuccessful) return
        val parsed = runCatching {
            val text = response.errorBody()?.string()
            if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
        }.getOrNull()
        throw ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
        )
    }
}
