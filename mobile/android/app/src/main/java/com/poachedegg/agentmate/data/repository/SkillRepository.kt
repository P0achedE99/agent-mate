package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.SkillApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.AgentSkillsMountDto
import com.poachedegg.agentmate.data.remote.dto.SkillCreateRequest
import com.poachedegg.agentmate.data.remote.dto.SkillDto
import com.poachedegg.agentmate.data.remote.dto.SkillUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.model.Skill
import kotlinx.serialization.json.Json
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 技能包仓库：列表（分页拉满）、详情、创建、整份更新、删除，
 * 以及智能体挂载清单的查看与整体替换。
 */
interface SkillRepository {

    /** 当前用户的全部技能包（按 updated_at 倒序，服务端保证；分页拉满） */
    suspend fun listSkills(query: String? = null): Result<List<Skill>>

    suspend fun getSkill(skillId: String): Result<Skill>

    /**
     * 创建技能包：[description] / [triggers] 传 null 时由服务端用对话模型生成一次；
     * 生成失败走回退并在返回值里标 metadataGenerated=false。
     */
    suspend fun createSkill(
        name: String,
        content: String,
        description: String?,
        triggers: List<String>?,
    ): Result<Skill>

    /**
     * 整份更新：[description] / [triggers] 传 null 表示字段缺省（服务端保持原值，
     * 启停开关走这条不碰元数据）；空串 / 空数组会出现在请求里（即清空）；
     * [enabled] 传 null 表示保持原值。
     */
    suspend fun updateSkill(
        skillId: String,
        name: String,
        content: String,
        description: String?,
        triggers: List<String>?,
        enabled: Boolean?,
    ): Result<Skill>

    /** 删除（契约 204 无响应体），后端同时清理所有智能体上的挂载记录 */
    suspend fun deleteSkill(skillId: String): Result<Unit>

    /** 智能体当前挂载的技能包 ID 清单（按挂载顺序）；内置智能体 404 */
    suspend fun listAgentSkills(agentId: String): Result<List<String>>

    /** 整体替换挂载清单，返回替换后的清单（按挂载顺序） */
    suspend fun replaceAgentSkills(agentId: String, skillIds: List<String>): Result<List<String>>
}

@Singleton
class SkillRepositoryImpl @Inject constructor(
    private val skillApi: SkillApi,
    private val json: Json,
) : SkillRepository {

    override suspend fun listSkills(query: String?): Result<List<Skill>> = runCatching {
        val all = mutableListOf<SkillDto>()
        var page = FIRST_PAGE
        val q = query?.trim()?.takeIf { it.isNotEmpty() }
        while (true) {
            val data = unwrap(json) { skillApi.listSkills(q = q, page = page, pageSize = PAGE_SIZE_MAX) }
            all += data.list
            // 已取满 total，或服务端分页异常返回空页时结束，防御死循环
            if (all.size >= data.total || data.list.isEmpty()) break
            page += 1
        }
        all.map { it.toDomain() }
    }

    override suspend fun getSkill(skillId: String): Result<Skill> = runCatching {
        unwrap(json) { skillApi.getSkill(skillId) }.toDomain()
    }

    override suspend fun createSkill(
        name: String,
        content: String,
        description: String?,
        triggers: List<String>?,
    ): Result<Skill> = runCatching {
        // 描述与触发词留空不提交（null 即字段缺省）：服务端据此走自动生成
        unwrap(json) {
            skillApi.createSkill(
                SkillCreateRequest(
                    name = name.trim(),
                    content = content.trim(),
                    description = description?.trim()?.takeIf { it.isNotEmpty() },
                    triggers = triggers?.takeIf { it.isNotEmpty() },
                ),
            )
        }.toDomain()
    }

    override suspend fun updateSkill(
        skillId: String,
        name: String,
        content: String,
        description: String?,
        triggers: List<String>?,
        enabled: Boolean?,
    ): Result<Skill> = runCatching {
        unwrap(json) {
            skillApi.updateSkill(
                skillId,
                SkillUpdateRequest(
                    name = name.trim(),
                    content = content.trim(),
                    // null = 缺省保持原值；空串 / 空数组按契约出现即清空
                    description = description?.trim(),
                    triggers = triggers,
                    enabled = enabled,
                ),
            )
        }.toDomain()
    }

    override suspend fun deleteSkill(skillId: String): Result<Unit> = runCatching {
        // 契约是 204 无响应体：不走统一壳解包，只看 HTTP 状态
        val response = skillApi.deleteSkill(skillId)
        if (!response.isSuccessful) {
            throw deleteError(response)
        }
        Unit
    }

    override suspend fun listAgentSkills(agentId: String): Result<List<String>> = runCatching {
        unwrap(json) { skillApi.listAgentSkills(agentId) }.skillIds
    }

    override suspend fun replaceAgentSkills(
        agentId: String,
        skillIds: List<String>,
    ): Result<List<String>> = runCatching {
        unwrap(json) { skillApi.replaceAgentSkills(agentId, AgentSkillsMountDto(skillIds)) }.skillIds
    }

    /** 204 接口失败时没有统一壳的 HttpException 包装，这里按统一壳手工解析业务码 */
    private fun deleteError(response: retrofit2.Response<Unit>): ApiException {
        val body = runCatching { response.errorBody()?.string() }.getOrNull()
        val parsed = body?.let {
            runCatching { json.decodeFromString<ErrorEnvelope>(it) }.getOrNull()
        }
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }

    private fun SkillDto.toDomain() = Skill(
        id = id,
        name = name,
        description = description,
        content = content,
        triggers = triggers,
        enabled = enabled,
        metadataGenerated = metadataGenerated,
        createdAt = createdAt,
        updatedAt = updatedAt,
    )

    private companion object {
        const val FIRST_PAGE = 1
        const val PAGE_SIZE_MAX = 100
    }
}
