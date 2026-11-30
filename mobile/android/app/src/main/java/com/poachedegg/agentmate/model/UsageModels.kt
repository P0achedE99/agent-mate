package com.poachedegg.agentmate.model

/**
 * 使用画像与用量汇总的领域模型（契约 usage 组）：日期一律 YYYY-MM-DD
 * （UTC+8 日历日）、费用一律十进制字符串（元）。ViewModel 与界面只认这里的形状。
 */

/** 使用画像（活跃维度）：后端按日补零的序列 + 分桶分布 + 常用智能体榜单 */
data class UsageProfile(
    val startDate: String,
    val endDate: String,
    /** 区间合计 */
    val userMessages: Int,
    val assistantMessages: Int,
    val conversations: Int,
    val proactiveMessages: Int,
    val toolCalls: Int,
    /** 热力图的按日序列（连续、无消息补零） */
    val heatmap: List<UsageDayCount>,
    /** 一天中的活跃时段（恒 24 桶） */
    val byHour: List<UsageHourCount>,
    /** 一周分布（ISO 序 1=周一 … 7=周日，恒 7 桶） */
    val byWeekday: List<UsageWeekdayCount>,
    /** 常用智能体（按消息数降序，最多 10 个） */
    val topAgents: List<UsageTopAgent>,
)

/** 热力图的一天 */
data class UsageDayCount(
    val date: String,
    val count: Int,
)

/** 一个小时桶（0-23） */
data class UsageHourCount(
    val hour: Int,
    val count: Int,
)

/** 一周分布的一天（weekday: 1=周一 … 7=周日） */
data class UsageWeekdayCount(
    val weekday: Int,
    val count: Int,
)

/** 常用智能体榜单的一行 */
data class UsageTopAgent(
    val id: String,
    val name: String,
    val isBuiltin: Boolean,
    val messages: Int,
    val conversations: Int,
)

/** 用量汇总（费用维度）：调用次数、Token、费用与三个分组维度 */
data class UsageSummary(
    val startDate: String,
    val endDate: String,
    val totalInputTokens: Long,
    val totalOutputTokens: Long,
    /** 费用总计（元，十进制字符串） */
    val totalCost: String,
    val billedCalls: Int,
    val unbilledCalls: Int,
    val byBusinessType: List<UsageBusinessTypeCount>,
    val byProvider: List<UsageProviderCount>,
    val byDay: List<UsageDayTrend>,
    val byModel: List<UsageModelCount>,
)

/** 按业务类型的用量行 */
data class UsageBusinessTypeCount(
    /** 契约固定清单（chat / embedding / asr …），展示名由界面映射 */
    val businessType: String,
    val calls: Int,
    val cost: String,
)

/** 按服务渠道的用量行 */
data class UsageProviderCount(
    val providerId: String,
    val providerName: String,
    val calls: Int,
    val cost: String,
)

/** 按天的用量趋势行 */
data class UsageDayTrend(
    val date: String,
    val calls: Int,
    val cost: String,
)

/** 按模型的用量行（model 为空串表示无模型用量） */
data class UsageModelCount(
    val model: String,
    val businessType: String,
    val calls: Int,
    val cost: String,
)
