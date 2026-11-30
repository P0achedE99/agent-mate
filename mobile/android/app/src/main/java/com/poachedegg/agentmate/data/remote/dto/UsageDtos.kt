package com.poachedegg.agentmate.data.remote.dto

import com.poachedegg.agentmate.model.UsageBusinessTypeCount
import com.poachedegg.agentmate.model.UsageDayCount
import com.poachedegg.agentmate.model.UsageDayTrend
import com.poachedegg.agentmate.model.UsageHourCount
import com.poachedegg.agentmate.model.UsageModelCount
import com.poachedegg.agentmate.model.UsageProfile
import com.poachedegg.agentmate.model.UsageProviderCount
import com.poachedegg.agentmate.model.UsageSummary
import com.poachedegg.agentmate.model.UsageTopAgent
import com.poachedegg.agentmate.model.UsageWeekdayCount
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 使用画像与用量汇总（契约 usage 组）的传输对象：日期一律 YYYY-MM-DD
 * （UTC+8 日历日，后端按此分桶并补零）、费用一律十进制字符串（元）。
 * 领域模型（UsageProfile / UsageSummary）放在 model/UsageModels.kt，
 * 映射扩展在文件末尾。
 */

// ---- 使用画像 ----

/** 使用画像的统计区间（UTC+8 日历日，含两端） */
@Serializable
data class UsageProfileRangeDto(
    @SerialName("start_date") val startDate: String,
    @SerialName("end_date") val endDate: String,
)

/** 区间内的消息合计 */
@Serializable
data class UsageProfileTotalsDto(
    @SerialName("user_messages") val userMessages: Int,
    @SerialName("assistant_messages") val assistantMessages: Int,
    val conversations: Int,
    @SerialName("proactive_messages") val proactiveMessages: Int,
    @SerialName("tool_calls") val toolCalls: Int,
)

/** 热力图的一天（没有消息的日子补零） */
@Serializable
data class UsageProfileDayCountDto(
    val date: String,
    val count: Int,
)

/** 一个小时桶的消息数（区间内合计，恒 24 个元素） */
@Serializable
data class UsageProfileHourCountDto(
    val hour: Int,
    val count: Int,
)

/** 一周分布的一天（ISO 序：1=周一 … 7=周日，恒 7 个元素） */
@Serializable
data class UsageProfileWeekdayCountDto(
    val weekday: Int,
    val count: Int,
)

/** 常用智能体榜单的一行（按消息数降序，最多 10 个） */
@Serializable
data class UsageProfileAgentDto(
    val id: String,
    val name: String,
    @SerialName("is_builtin") val isBuiltin: Boolean,
    val messages: Int,
    val conversations: Int,
)

/** 使用画像主体 */
@Serializable
data class UsageProfileDto(
    val range: UsageProfileRangeDto,
    val totals: UsageProfileTotalsDto,
    val heatmap: List<UsageProfileDayCountDto>,
    @SerialName("by_hour") val byHour: List<UsageProfileHourCountDto>,
    @SerialName("by_weekday") val byWeekday: List<UsageProfileWeekdayCountDto>,
    @SerialName("top_agents") val topAgents: List<UsageProfileAgentDto>,
)

// ---- 用量汇总 ----

/** 按业务类型的用量 */
@Serializable
data class UsageByBusinessTypeDto(
    @SerialName("business_type") val businessType: String,
    val calls: Int,
    val tokens: Int? = null,
    val cost: String,
)

/** 按服务渠道的用量 */
@Serializable
data class UsageByProviderDto(
    @SerialName("provider_id") val providerId: String,
    @SerialName("provider_name") val providerName: String,
    val calls: Int,
    val tokens: Int? = null,
    val cost: String,
)

/** 按日聚合的用量（区间内无用量补零） */
@Serializable
data class UsageByDayDto(
    val date: String,
    val calls: Int,
    val tokens: Int? = null,
    val cost: String,
)

/** 按模型聚合的用量（费用降序；model 为空串表示无模型用量） */
@Serializable
data class UsageByModelDto(
    val model: String,
    @SerialName("business_type") val businessType: String,
    val calls: Int,
    val tokens: Int? = null,
    val cost: String,
)

/** 用量汇总主体 */
@Serializable
data class UsageSummaryDto(
    @SerialName("start_date") val startDate: String,
    @SerialName("end_date") val endDate: String,
    @SerialName("total_input_tokens") val totalInputTokens: Long,
    @SerialName("total_output_tokens") val totalOutputTokens: Long,
    @SerialName("total_cost") val totalCost: String,
    @SerialName("billed_calls") val billedCalls: Int,
    @SerialName("unbilled_calls") val unbilledCalls: Int,
    @SerialName("by_business_type") val byBusinessType: List<UsageByBusinessTypeDto>,
    @SerialName("by_provider") val byProvider: List<UsageByProviderDto>,
    @SerialName("by_day") val byDay: List<UsageByDayDto>,
    @SerialName("by_model") val byModel: List<UsageByModelDto>,
)

// ---- DTO → 领域模型映射 ----

fun UsageProfileDto.toDomain() = UsageProfile(
    startDate = range.startDate,
    endDate = range.endDate,
    userMessages = totals.userMessages,
    assistantMessages = totals.assistantMessages,
    conversations = totals.conversations,
    proactiveMessages = totals.proactiveMessages,
    toolCalls = totals.toolCalls,
    heatmap = heatmap.map { UsageDayCount(it.date, it.count) },
    byHour = byHour.map { UsageHourCount(it.hour, it.count) },
    byWeekday = byWeekday.map { UsageWeekdayCount(it.weekday, it.count) },
    topAgents = topAgents.map {
        UsageTopAgent(it.id, it.name, it.isBuiltin, it.messages, it.conversations)
    },
)

fun UsageSummaryDto.toDomain() = UsageSummary(
    startDate = startDate,
    endDate = endDate,
    totalInputTokens = totalInputTokens,
    totalOutputTokens = totalOutputTokens,
    totalCost = totalCost,
    billedCalls = billedCalls,
    unbilledCalls = unbilledCalls,
    byBusinessType = byBusinessType.map {
        UsageBusinessTypeCount(it.businessType, it.calls, it.cost)
    },
    byProvider = byProvider.map {
        UsageProviderCount(it.providerId, it.providerName, it.calls, it.cost)
    },
    byDay = byDay.map { UsageDayTrend(it.date, it.calls, it.cost) },
    byModel = byModel.map { UsageModelCount(it.model, it.businessType, it.calls, it.cost) },
)
