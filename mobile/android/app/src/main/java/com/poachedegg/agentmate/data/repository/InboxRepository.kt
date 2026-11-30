package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.InboxApi
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.InboxActRequest
import com.poachedegg.agentmate.data.remote.dto.InboxAction
import com.poachedegg.agentmate.data.remote.dto.InboxArchiveAllRequest
import com.poachedegg.agentmate.data.remote.dto.InboxItem
import com.poachedegg.agentmate.data.remote.dto.InboxKind
import com.poachedegg.agentmate.data.remote.dto.InboxPage
import com.poachedegg.agentmate.data.remote.dto.InboxState
import com.poachedegg.agentmate.data.remote.dto.InboxSummary
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.data.remote.unwrap
import dagger.Binds
import dagger.Module
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import retrofit2.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 收件箱仓库（契约 inbox 组）：分页列表（分类 / 状态 / 类型筛选）、计数摘要、
 * 单条已读、归档、移回、执行动作、全部已读、批量归档。排序由服务端定
 * （未处理的待确认与提醒置顶），客户端不再排。
 */
interface InboxRepository {

    /** [kind] / [state] 为 null 表示不筛（契约参数缺省） */
    suspend fun list(
        kind: InboxKind? = null,
        state: InboxState? = null,
        type: String? = null,
        page: Int,
        pageSize: Int,
    ): Result<InboxPage>

    suspend fun summary(): Result<InboxSummary>

    suspend fun markRead(notificationId: String): Result<InboxItem>

    suspend fun archive(notificationId: String): Result<InboxItem>

    suspend fun restore(notificationId: String): Result<InboxItem>

    /** 执行动作；snoozeMinutes 仅 SNOOZE 用（缺省 60，最大 1440） */
    suspend fun act(notificationId: String, action: InboxAction, snoozeMinutes: Int? = null): Result<InboxItem>

    suspend fun markAllRead(): Result<Unit>

    /** 批量归档，返回本次归档条数；筛选为 null 的维度不传（语义是「不限」） */
    suspend fun archiveAll(kind: InboxKind? = null, state: InboxState? = null): Result<Int>
}

@Singleton
class InboxRepositoryImpl @Inject constructor(
    private val api: InboxApi,
    private val json: Json,
) : InboxRepository {

    override suspend fun list(
        kind: InboxKind?,
        state: InboxState?,
        type: String?,
        page: Int,
        pageSize: Int,
    ): Result<InboxPage> = runCatching {
        unwrap(json) {
            api.listInbox(
                kind = kind?.wire,
                state = state?.wire,
                type = type?.takeIf { it.isNotBlank() },
                page = page,
                pageSize = pageSize,
            )
        }.toDomain()
    }

    override suspend fun summary(): Result<InboxSummary> = runCatching {
        unwrap(json) { api.inboxSummary() }.toDomain()
    }

    override suspend fun markRead(notificationId: String): Result<InboxItem> = runCatching {
        unwrap(json) { api.markInboxRead(notificationId) }.toDomain()
    }

    override suspend fun archive(notificationId: String): Result<InboxItem> = runCatching {
        unwrap(json) { api.archiveInboxItem(notificationId) }.toDomain()
    }

    override suspend fun restore(notificationId: String): Result<InboxItem> = runCatching {
        unwrap(json) { api.restoreInboxItem(notificationId) }.toDomain()
    }

    override suspend fun act(
        notificationId: String,
        action: InboxAction,
        snoozeMinutes: Int?,
    ): Result<InboxItem> = runCatching {
        unwrap(json) {
            api.actOnInboxItem(
                notificationId,
                InboxActRequest(action = action.wire, snoozeMinutes = snoozeMinutes),
            )
        }.toDomain()
    }

    override suspend fun markAllRead(): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            requireNoBody(api.markAllInboxRead())
        }
    }

    override suspend fun archiveAll(kind: InboxKind?, state: InboxState?): Result<Int> = runCatching {
        // 契约允许请求体整体省略；全空字段序列化成 {}，与省略同义
        unwrap(json) {
            api.archiveAllInbox(InboxArchiveAllRequest(kind = kind?.wire, state = state?.wire))
        }.archivedCount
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

/**
 * 收件箱仓库的 Hilt 绑定。与速记仓库同一做法：绑定随本文件自带注册，
 * 不动 di/ 下的既有装配文件。
 */
@Module
@InstallIn(SingletonComponent::class)
abstract class InboxDataModule {

    @Binds
    abstract fun bindInboxRepository(impl: InboxRepositoryImpl): InboxRepository
}
