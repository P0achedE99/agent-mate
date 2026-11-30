package com.poachedegg.agentmate.data.local.cache

/**
 * 缓存淘汰的纯函数：决定「写穿 + 淘汰」事务里保留哪些行。只做挑选，
 * 删除由 DAO 的删除查询落地；挑选口径固定为「最近访问 / 最新在前」，JVM
 * 单测固化（31 个会话只留 30 个最近访问的；101 条消息只留 100 条最新的）。
 */
object CacheEviction {

    /** 只保留最近访问的 30 个会话 */
    const val MAX_CONVERSATIONS = 30

    /** 每个会话只保留最近 100 条消息 */
    const val MAX_MESSAGES_PER_CONVERSATION = 100

    /** 给我当前全部会话行，返回要保留的 ID 集（按最近访问倒序取前 [limit] 个） */
    fun conversationIdsToKeep(
        rows: List<CachedConversationEntity>,
        limit: Int = MAX_CONVERSATIONS,
    ): List<String> =
        rows.sortedByDescending { it.lastAccessAtMs }.take(limit).map { it.id }

    /** 给我当前会话的全部消息行，返回要保留的 ID 集（按创建时间倒序取前 [limit] 条） */
    fun messageIdsToKeep(
        rows: List<CachedMessageEntity>,
        limit: Int = MAX_MESSAGES_PER_CONVERSATION,
    ): List<String> =
        rows
            .sortedWith(
                compareByDescending<CachedMessageEntity> { it.createdAtMs }
                    .thenByDescending { it.cachedAtMs },
            )
            .take(limit)
            .map { it.id }
}
