package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.AgentApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.AgentFamiliarityDto
import com.poachedegg.agentmate.model.AgentFamiliarity
import com.poachedegg.agentmate.model.FamiliarityLevel
import com.poachedegg.agentmate.model.FamiliarityMetrics
import com.poachedegg.agentmate.model.FamiliarityTip
import kotlinx.serialization.json.Json
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 熟悉度仓库：只读的「智能体有多了解你」查询。独立于 AgentRepository——
 * 详情页卡片与列表徽标各自按需加载，失败互不影响（徽标失败直接静默），
 * 不与智能体增删改查的仓库耦合。
 */
interface AgentFamiliarityRepository {

    /** 查询某智能体对当前用户的熟悉度；别人的智能体与不存在的一律 404 */
    suspend fun getFamiliarity(agentId: String): Result<AgentFamiliarity>
}

@Singleton
class AgentFamiliarityRepositoryImpl @Inject constructor(
    private val agentApi: AgentApi,
    private val json: Json,
) : AgentFamiliarityRepository {

    override suspend fun getFamiliarity(agentId: String): Result<AgentFamiliarity> = runCatching {
        unwrap(json) { agentApi.getFamiliarity(agentId) }.toDomain()
    }

    private fun AgentFamiliarityDto.toDomain() = AgentFamiliarity(
        score = score,
        level = FamiliarityLevel.fromWire(level),
        metrics = FamiliarityMetrics(
            memoriesOwn = metrics.memoriesOwn,
            memoriesShared = metrics.memoriesShared,
            profileReady = metrics.profileReady,
            conversations = metrics.conversations,
            messages = metrics.messages,
            firstChattedAt = metrics.firstChattedAt,
            lastActiveAt = metrics.lastActiveAt,
        ),
        // 契约外的建议取值跳过，不展示裸枚举名
        tips = tips.mapNotNull { FamiliarityTip.fromWire(it) },
    )
}
