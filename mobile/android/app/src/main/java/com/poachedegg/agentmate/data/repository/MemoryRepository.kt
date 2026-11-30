package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.MemoryApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.unwrapUnit
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.MemoryCreateRequest
import com.poachedegg.agentmate.data.remote.dto.MemorySettingsUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.MemoryUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.UserProfileRegenerateRequest
import com.poachedegg.agentmate.data.remote.dto.UserProfileUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.model.Memory
import com.poachedegg.agentmate.model.MemoryClearResult
import com.poachedegg.agentmate.model.MemoryPage
import com.poachedegg.agentmate.model.MemorySettings
import com.poachedegg.agentmate.model.MemorySource
import com.poachedegg.agentmate.model.MemoryStatus
import com.poachedegg.agentmate.model.MemoryType
import com.poachedegg.agentmate.model.UserProfile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import java.io.File
import java.io.IOException
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 长期记忆仓库：列表（按类型/状态/关键词分页）、单条增改删、全部清空、
 * 导出、来源查看与总开关读写。导出接口的响应不是统一响应包，
 * 在这里落盘成文件后返回路径，界面层只负责把文件交给系统分享面板。
 */
interface MemoryRepository {

    suspend fun listMemories(
        type: MemoryType? = null,
        status: MemoryStatus? = null,
        q: String? = null,
        pinned: Boolean? = null,
        /** 记忆池：null 为全局池；传自建智能体 ID 为其独立池 */
        agentId: String? = null,
        page: Int,
        pageSize: Int,
    ): Result<MemoryPage>

    /** 手动新增：视为明确要求保存，保存后立即生效并置顶；命中硬拦截返回 422；agentId 指定独立池 */
    suspend fun createMemory(type: MemoryType, content: String, agentId: String? = null): Result<Memory>

    /** 修改内容/类型/置顶/状态，至少提供一项；改正文会重新计算向量 */
    suspend fun updateMemory(
        memoryId: String,
        content: String? = null,
        type: MemoryType? = null,
        pinned: Boolean? = null,
        status: MemoryStatus? = null,
    ): Result<Memory>

    suspend fun deleteMemory(memoryId: String): Result<Unit>

    /** 全部清空（含归档与禁用状态），返回实际删除的条数 */
    suspend fun clearMemories(): Result<MemoryClearResult>

    /** 导出生效中的记忆为 JSON 文件，写入 [exportDir] 后返回文件路径 */
    suspend fun exportMemories(exportDir: File): Result<File>

    /** 记忆来源：从哪个会话、哪条消息提炼而来 */
    suspend fun getMemorySource(memoryId: String): Result<MemorySource>

    suspend fun getSettings(): Result<MemorySettings>

    suspend fun updateSettings(enabled: Boolean): Result<MemorySettings>

    /** 用户画像（T1）：尚未生成时 content 为空串，不返回 404 */
    suspend fun getProfile(): Result<UserProfile>

    /** 手动修正画像：source 置为 manual，每日整理不再覆盖 */
    suspend fun updateProfile(content: String): Result<UserProfile>

    /** 立即重新生成画像；source=manual 时需 force=true，否则 409/11606 */
    suspend fun regenerateProfile(force: Boolean): Result<UserProfile>
}

@Singleton
class MemoryRepositoryImpl @Inject constructor(
    private val memoryApi: MemoryApi,
    private val json: Json,
) : MemoryRepository {

    override suspend fun listMemories(
        type: MemoryType?,
        status: MemoryStatus?,
        q: String?,
        pinned: Boolean?,
        agentId: String?,
        page: Int,
        pageSize: Int,
    ): Result<MemoryPage> = runCatching {
        unwrap(json) {
            memoryApi.listMemories(
                type = type?.wire,
                status = status?.wire,
                q = q?.takeIf { it.isNotBlank() },
                pinned = pinned,
                agentId = agentId,
                page = page,
                pageSize = pageSize,
            )
        }.toDomain()
    }

    override suspend fun createMemory(type: MemoryType, content: String, agentId: String?): Result<Memory> = runCatching {
        unwrap(json) {
            memoryApi.createMemory(MemoryCreateRequest(type = type.wire, content = content, agentId = agentId))
        }.toDomain()
    }

    override suspend fun updateMemory(
        memoryId: String,
        content: String?,
        type: MemoryType?,
        pinned: Boolean?,
        status: MemoryStatus?,
    ): Result<Memory> = runCatching {
        val body = MemoryUpdateRequest(
            content = content,
            type = type?.wire,
            pinned = pinned,
            status = status?.wire,
        )
        // 契约要求至少一项；全空的调用是上游 bug，在客户端先拦住
        check(body != MemoryUpdateRequest()) { "更新记忆至少要提供一项字段" }
        unwrap(json) { memoryApi.updateMemory(memoryId, body) }.toDomain()
    }

    override suspend fun deleteMemory(memoryId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { memoryApi.deleteMemory(memoryId) }
    }

    override suspend fun clearMemories(): Result<MemoryClearResult> = runCatching {
        unwrap(json) { memoryApi.clearMemories() }.toDomain()
    }

    override suspend fun exportMemories(exportDir: File): Result<File> = withContext(Dispatchers.IO) {
        runCatching {
            exportDir.mkdirs()
            val target = File(exportDir, EXPORT_FILE_NAME)
            val response = memoryApi.exportMemories()
            if (!response.isSuccessful) {
                // 导出接口不走统一响应包的解包，非 2xx 在这里按错误包解析出中文说明
                throw exportError(response)
            }
            val body = response.body() ?: throw IOException("导出响应为空")
            target.outputStream().use { out -> body.byteStream().copyTo(out) }
            target
        }
    }

    override suspend fun getMemorySource(memoryId: String): Result<MemorySource> = runCatching {
        unwrap(json) { memoryApi.getMemorySource(memoryId) }.toDomain()
    }

    override suspend fun getSettings(): Result<MemorySettings> = runCatching {
        unwrap(json) { memoryApi.getMemorySettings() }.toDomain()
    }

    override suspend fun updateSettings(enabled: Boolean): Result<MemorySettings> = runCatching {
        unwrap(json) { memoryApi.updateMemorySettings(MemorySettingsUpdateRequest(enabled = enabled)) }.toDomain()
    }

    override suspend fun getProfile(): Result<UserProfile> = runCatching {
        unwrap(json) { memoryApi.getProfile() }.toDomain()
    }

    override suspend fun updateProfile(content: String): Result<UserProfile> = runCatching {
        unwrap(json) { memoryApi.updateProfile(UserProfileUpdateRequest(content = content)) }.toDomain()
    }

    override suspend fun regenerateProfile(force: Boolean): Result<UserProfile> = runCatching {
        unwrap(json) { memoryApi.regenerateProfile(UserProfileRegenerateRequest(force = force)) }.toDomain()
    }

    /** 导出失败：错误体仍是统一错误包的形状，解析出业务码与中文说明 */
    private fun exportError(response: retrofit2.Response<okhttp3.ResponseBody>): ApiException {
        val parsed = runCatching {
            val text = response.errorBody()?.string()
            if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
        }.getOrNull()
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }

    private companion object {
        const val EXPORT_FILE_NAME = "memories.json"
    }
}
