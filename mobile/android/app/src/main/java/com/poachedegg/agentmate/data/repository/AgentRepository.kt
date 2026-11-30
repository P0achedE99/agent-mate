package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.AgentApi
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.unwrapUnit
import com.poachedegg.agentmate.data.remote.dto.AgentAvatarGenerateRequest
import com.poachedegg.agentmate.data.remote.dto.AgentCloneRequest
import com.poachedegg.agentmate.data.remote.dto.AgentCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AgentDto
import com.poachedegg.agentmate.data.remote.dto.AgentModelConfigDto
import com.poachedegg.agentmate.data.remote.dto.AgentUpdateRequest
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.MemoryScope
import com.poachedegg.agentmate.model.ReplyTone
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 生成头像的两种落点（契约同一接口的两个 2xx）：
 * - [Completed]：200，头像已生成并换上，携带更新后的智能体（含新 avatar_url 与 theme_color）；
 * - [Pending]：202，同步等待窗口（约 50 秒）内没有确认换上，任务仍在后台跑，
 *   结果经 `agent.updated` 事件（或重新拉详情）送达。
 */
sealed interface AvatarGeneration {
    data class Completed(val agent: Agent) : AvatarGeneration
    data object Pending : AvatarGeneration
}

/** 智能体仓库：列表、详情、新建、编辑、删除（可强制）、克隆、头像上传、AI 生成头像 */
interface AgentRepository {

    /** 全量列表（内置 + 我的），分页拉满为止 */
    suspend fun listAgents(): Result<List<Agent>>

    suspend fun getAgent(agentId: String): Result<Agent>

    suspend fun createAgent(form: AgentForm): Result<Agent>

    suspend fun updateAgent(agentId: String, form: AgentForm): Result<Agent>

    /** 删除智能体；[force] 为 true 时连同引用它的会话一起删除（有会话引用且不带 force 时返回 409） */
    suspend fun deleteAgent(agentId: String, force: Boolean = false): Result<Unit>

    /** 克隆（含内置智能体）为当前用户的私有副本 */
    suspend fun cloneAgent(agentId: String, name: String?): Result<Agent>

    /** 上传头像（purpose=avatar），返回文件 ID */
    suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String): Result<String>

    /** 用 AI 生成并更换头像（只对自己的自建智能体可用；每用户每小时 5 次） */
    suspend fun generateAvatar(agentId: String, prompt: String): Result<AvatarGeneration>
}

@Singleton
class AgentRepositoryImpl @Inject constructor(
    private val agentApi: AgentApi,
    private val agentAvatarApi: com.poachedegg.agentmate.data.remote.AgentAvatarApi,
    private val fileApi: FileApi,
    private val json: Json,
) : AgentRepository {

    override suspend fun listAgents(): Result<List<Agent>> = runCatching {
        val all = mutableListOf<AgentDto>()
        var page = FIRST_PAGE
        while (true) {
            val data = unwrap(json) { agentApi.listAgents(page = page, pageSize = PAGE_SIZE_MAX) }
            all += data.list
            // 已取满 total，或服务端分页异常返回空页时结束，防御死循环
            if (all.size >= data.total || data.list.isEmpty()) break
            page += 1
        }
        // 翻页期间条目漂移会让同一智能体出现在相邻两页，按 id 去重（保留先出现的）
        all.map { it.toDomain() }.distinctBy { it.id }
    }

    override suspend fun getAgent(agentId: String): Result<Agent> = runCatching {
        unwrap(json) { agentApi.getAgent(agentId) }.toDomain()
    }

    override suspend fun createAgent(form: AgentForm): Result<Agent> = runCatching {
        unwrap(json) {
            agentApi.createAgent(form.toCreateRequest())
        }.toDomain()
    }

    override suspend fun updateAgent(agentId: String, form: AgentForm): Result<Agent> = runCatching {
        val request = form.toUpdateRequest()
        // 整对象提交统一走裸对象路径：tone 与「清除头像」都需要显式携带 null，
        // 而 explicitNulls=false 会把 null 字段整个省略（更新接口「不传 = 不修改」）
        val obj = json.encodeToJsonElement(AgentUpdateRequest.serializer(), request)
            .jsonObject
            .toMutableMap()
        obj["tone"] = form.tone?.let { JsonPrimitive(it.wire) } ?: JsonNull
        if (form.clearAvatar) {
            obj["avatar_file_id"] = JsonNull
        }
        unwrap(json) { agentApi.updateAgentRaw(agentId, JsonObject(obj)) }.toDomain()
    }

    override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> = runCatching {
        unwrapUnit(json) { agentApi.deleteAgent(agentId, force = force) }
    }

    override suspend fun cloneAgent(agentId: String, name: String?): Result<Agent> = runCatching {
        unwrap(json) { agentApi.cloneAgent(agentId, AgentCloneRequest(name = name)) }.toDomain()
    }

    override suspend fun uploadAvatar(
        bytes: ByteArray,
        fileName: String,
        mimeType: String,
    ): Result<String> = runCatching {
        val part = okhttp3.MultipartBody.Part.createFormData(
            "file",
            fileName,
            bytes.toRequestBody(mimeType.toMediaType()),
        )
        val purpose = "avatar".toRequestBody("text/plain".toMediaType())
        unwrap(json) { fileApi.uploadFile(part, purpose) }.id
    }

    override suspend fun generateAvatar(
        agentId: String,
        prompt: String,
    ): Result<AvatarGeneration> = runCatching {
        // 200 与 202 都是 2xx（Retrofit 不抛错），data 按形状判别：
        // 带(job_id, status) 是 202 的受理回执，否则是更新后的智能体
        val data = unwrap(json) {
            agentAvatarApi.generateAvatar(agentId, AgentAvatarGenerateRequest(prompt = prompt))
        }
        val isPending = data.containsKey("job_id")
        if (isPending) {
            AvatarGeneration.Pending
        } else {
            AvatarGeneration.Completed(
                json.decodeFromJsonElement(AgentDto.serializer(), data).toDomain(),
            )
        }
    }

    private fun AgentForm.toCreateRequest() = AgentCreateRequest(
        name = name,
        description = description.ifBlank { null },
        avatarFileId = avatarFileId,
        systemPrompt = systemPrompt.ifBlank { null },
        modelConfig = modelConfig?.toDto(),
        greeting = greeting.ifBlank { null },
        suggestedQuestions = cleanedQuestions().ifEmpty { null },
        enabledTools = enabledTools.ifEmpty { null },
        knowledgeBaseIds = knowledgeBaseIds.ifEmpty { null },
        memoryEnabled = memoryEnabled,
        memoryScope = memoryScope.wire,
        tone = tone?.wire,
        toneCustom = cleanedToneCustom(),
        allowSubagent = allowSubagent,
    )

    private fun AgentForm.toUpdateRequest() = AgentUpdateRequest(
        name = name,
        description = description,
        avatarFileId = avatarFileId,
        systemPrompt = systemPrompt,
        modelConfig = modelConfig?.toDto(),
        greeting = greeting,
        suggestedQuestions = cleanedQuestions(),
        // 编辑页是整对象提交：勾选集恒携带（空数组即清空工具），新增三项同理，
        // 值来自详情回显，改哪项就变哪项，不会冲掉未触碰的字段。
        // tone 的显式 null（改回跟随）由 updateAgent 注入，这里只填非空 wire。
        enabledTools = enabledTools,
        knowledgeBaseIds = knowledgeBaseIds,
        memoryEnabled = memoryEnabled,
        memoryScope = memoryScope.wire,
        tone = tone?.wire,
        toneCustom = cleanedToneCustom(),
        allowSubagent = allowSubagent,
    )

    /** 语气描述只在自定义语气时携带值，其余一律空串（与网站同一口径） */
    private fun AgentForm.cleanedToneCustom(): String =
        if (tone == ReplyTone.CUSTOM) toneCustom.trim() else ""

    /** 推荐问题去掉空白行（表单里每行一个问题，数据层兜底清理） */
    private fun AgentForm.cleanedQuestions(): List<String> =
        suggestedQuestions.map { it.trim() }.filter { it.isNotEmpty() }

    private fun AgentModelConfig.toDto() = AgentModelConfigDto(
        providerId = providerId,
        modelId = modelId,
        temperature = temperature,
        topP = topP,
        maxOutputTokens = maxOutputTokens,
    )

    private fun AgentDto.toDomain() = Agent(
        id = id,
        name = name,
        description = description,
        avatarFileId = avatarFileId,
        avatarUrl = avatarUrl,
        themeColor = themeColor,
        variables = variables,
        systemPrompt = systemPrompt,
        modelConfig = AgentModelConfig(
            providerId = modelConfig.providerId,
            modelId = modelConfig.modelId,
            temperature = modelConfig.temperature,
            topP = modelConfig.topP,
            maxOutputTokens = modelConfig.maxOutputTokens,
        ),
        greeting = greeting,
        suggestedQuestions = suggestedQuestions,
        enabledTools = enabledTools,
        knowledgeBaseIds = knowledgeBaseIds,
        memoryEnabled = memoryEnabled,
        memoryScope = MemoryScope.fromWire(memoryScope),
        // 未知 / 空 wire 返回 null（跟随），由 fromWire 记警告
        tone = ReplyTone.fromWire(tone),
        toneCustom = toneCustom,
        allowSubagent = allowSubagent,
        isBuiltin = isBuiltin,
    )

    private companion object {
        const val FIRST_PAGE = 1
        const val PAGE_SIZE_MAX = 100
    }
}
