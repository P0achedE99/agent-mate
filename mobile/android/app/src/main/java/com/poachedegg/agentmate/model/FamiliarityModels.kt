package com.poachedegg.agentmate.model

import android.util.Log

/**
 * 智能体对当前用户的熟悉度（契约 AgentFamiliarity）：0–100 整数分 + 五级分级
 * + 原始指标 + 至多 3 条改进建议。展示层的文案换算在 ui/agents/AgentFamiliarityLogic。
 */

/** 熟悉度分级（契约枚举）：0–19 初识、20–39 认识、40–59 了解、60–79 熟悉、80–100 默契 */
enum class FamiliarityLevel(val wire: String) {
    STRANGER("stranger"),
    ACQUAINTED("acquainted"),
    FAMILIAR_WITH("familiar_with"),
    CLOSE("close"),
    KINDRED("kindred");

    companion object {
        private const val TAG = "FamiliarityLevel"

        /**
         * 契约 wire 值转枚举：未知取值（服务端后续新增、老版本 App 不认识）
         * 兜底为最低档初识并记一条警告——按最低档展示最保守，不会把新等级
         * 误标成「默契」这类高估关系的高档。
         */
        fun fromWire(wire: String?): FamiliarityLevel {
            if (wire.isNullOrEmpty()) return STRANGER
            val hit = entries.firstOrNull { it.wire == wire }
            if (hit == null) {
                Log.w(TAG, "未知的熟悉度等级取值，按初识处理")
            }
            return hit ?: STRANGER
        }
    }
}

/** 改进建议枚举（契约 tips）：文案由客户端翻译 */
enum class FamiliarityTip(val wire: String) {
    ENABLE_MEMORY("enable_memory"),
    CHAT_MORE("chat_more"),
    BUILD_PROFILE("build_profile");

    companion object {
        /** wire 值转枚举；未知取值返回 null（调用方跳过，不展示裸枚举名） */
        fun fromWire(wire: String?): FamiliarityTip? =
            entries.firstOrNull { it.wire == wire }
    }
}

/** 熟悉度的原始指标（契约 AgentFamiliarityMetrics） */
data class FamiliarityMetrics(
    /** 该智能体独立记忆池的生效条数；全局范围的智能体恒为 0 */
    val memoriesOwn: Long = 0,
    /** 全局记忆池的总条数（全局范围的智能体按此口径展示） */
    val memoriesShared: Long = 0,
    /** 用户画像是否存在且非空 */
    val profileReady: Boolean = false,
    /** 会话数（只数至少有一条对话消息的） */
    val conversations: Long = 0,
    /** 对话消息数（origin = chat，用户与助手两侧都算） */
    val messages: Long = 0,
    /** 第一条对话消息时间（ISO 8601）；从未对话过为 null */
    val firstChattedAt: String? = null,
    /** 最后一条对话消息时间（ISO 8601）；从未对话过为 null */
    val lastActiveAt: String? = null,
)

/** 熟悉度查询结果 */
data class AgentFamiliarity(
    /** 熟悉度分数（0–100 整数） */
    val score: Int,
    val level: FamiliarityLevel,
    val metrics: FamiliarityMetrics,
    /** 至多 3 条改进建议（已过滤契约外的取值） */
    val tips: List<FamiliarityTip>,
)
