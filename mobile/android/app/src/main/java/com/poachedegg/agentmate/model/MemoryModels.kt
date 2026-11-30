package com.poachedegg.agentmate.model

/**
 * 长期记忆的领域模型（N15）。取值与 server/api/openapi.yaml 的 memory 组一致：
 * 一句话一条记忆，四种类型、三种状态，带溯源与敏感标记。
 */

/** 记忆类型：画像 / 偏好 / 进行中的事 / 事件 */
enum class MemoryType(val wire: String) {
    PROFILE("profile"),
    PREFERENCE("preference"),
    ONGOING("ongoing"),
    EVENT("event");

    companion object {
        /** 未知取值兜底为画像，避免脏数据让界面崩溃 */
        fun fromWire(wire: String?): MemoryType =
            entries.firstOrNull { it.wire == wire } ?: PROFILE
    }
}

/** 记忆状态：生效中 / 已归档 / 已禁用 */
enum class MemoryStatus(val wire: String) {
    ACTIVE("active"),
    ARCHIVED("archived"),
    DISABLED("disabled");

    companion object {
        /** 未知取值兜底为生效中 */
        fun fromWire(wire: String?): MemoryStatus =
            entries.firstOrNull { it.wire == wire } ?: ACTIVE
    }
}

/** 一条长期记忆 */
data class Memory(
    val id: String,
    val type: MemoryType,
    /** 一句话正文（带时间锚点） */
    val content: String,
    /** 敏感信息（健康、财务、感情、他人隐私等），召回时带敏感标记 */
    val sensitive: Boolean,
    /** 用户明确要求保存（说了「记住」之类的话） */
    val explicit: Boolean,
    /** 置顶的记忆在召回时优先保留 */
    val pinned: Boolean,
    val status: MemoryStatus,
    /** 来源会话 ID；手动新增的记忆为 null */
    val sourceConversationId: String?,
    /** 创建时间（ISO-8601，带时区） */
    val createdAt: String,
    /** 最近一次更新时间（ISO-8601，带时区） */
    val updatedAt: String,
    /** 最近一次在回答中被用到的时间；从未被用过为 null */
    val lastUsedAt: String?,
)

/** 记忆分页数据 */
data class MemoryPage(
    val memories: List<Memory>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 各类型生效中的记忆条数 */
data class MemoryCounts(
    val profile: Int,
    val preference: Int,
    val ongoing: Int,
    val event: Int,
    val total: Int,
)

/** 记忆设置：关闭总开关后不再召回、不再抽取，已有记忆保留 */
data class MemorySettings(
    val enabled: Boolean,
    val counts: MemoryCounts,
)

/** 一条记忆的来源：从哪个会话、哪条消息提炼而来 */
data class MemorySource(
    /** 来源会话 ID；手动新增的记忆为空串 */
    val conversationId: String,
    /** 来源会话标题；会话已删除时为空串 */
    val conversationTitle: String,
    val conversationDeleted: Boolean,
    val messageId: String,
    /** 依据消息的原文片段（最多 200 字）；无法取回时为空串 */
    val snippet: String,
)

/** 全部清空的结果 */
data class MemoryClearResult(
    val deleted: Int,
)

/** 用户画像（Markdown 纯文本，由全局池生效记忆汇总生成，可手动修正） */
data class UserProfile(
    /** 尚无画像时为空串 */
    val content: String,
    /** auto 自动生成 / manual 用户手动修正（手动修正后每日整理不覆盖） */
    val source: String,
    /** 最近一次模型自动生成时间；从未生成过为 null */
    val generatedAt: String?,
    /** 最近一次更新时间；尚无画像记录为 null */
    val updatedAt: String?,
)
