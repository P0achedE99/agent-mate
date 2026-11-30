package com.poachedegg.agentmate.data.local.cache

import androidx.room.Dao
import androidx.room.Query
import androidx.room.Transaction
import androidx.room.Upsert

/**
 * 离线缓存库的 DAO。抽象方法都是单条 SQL；「写穿 + 淘汰」用 @Transaction
 * 的非抽象方法封装（写入、按纯函数挑保留集、删除查询在同一事务提交）。
 * 未连真实 Room 的 JVM 单测继承本类重写抽象方法（内存实现），事务方法
 * 原样复用——SQL 本身未被自动化测试覆盖（仓库无 Robolectric），见测试清单。
 */
@Dao
abstract class AgentmateCacheDao {

    @Upsert
    abstract suspend fun upsertConversations(rows: List<CachedConversationEntity>)

    @Upsert
    abstract suspend fun upsertMessages(rows: List<CachedMessageEntity>)

    /** 全部会话按最近访问倒序（淘汰挑选与离线列表共用） */
    @Query("SELECT * FROM cached_conversations WHERE user_id = :userId ORDER BY last_access_at_ms DESC")
    abstract suspend fun conversationsByRecency(userId: String): List<CachedConversationEntity>

    @Query("SELECT * FROM cached_conversations WHERE user_id = :userId AND id = :id LIMIT 1")
    abstract suspend fun conversationById(userId: String, id: String): CachedConversationEntity?

    /** 某会话是否有缓存消息（离线引导挑「有内容」的会话用，EXISTS 不取数据） */
    @Query("SELECT EXISTS(SELECT 1 FROM cached_messages WHERE user_id = :userId AND conversation_id = :conversationId)")
    abstract suspend fun hasMessages(userId: String, conversationId: String): Boolean

    /** 某会话的消息，最新在前（创建时间为主键序，写缓存时间兜底同刻次序） */
    @Query(
        "SELECT * FROM cached_messages WHERE user_id = :userId AND conversation_id = :conversationId " +
            "ORDER BY created_at_ms DESC, cached_at_ms DESC",
    )
    abstract suspend fun messagesNewestFirst(userId: String, conversationId: String): List<CachedMessageEntity>

    /** 删除保留集之外的会话（最近访问 30 个以外） */
    @Query("DELETE FROM cached_conversations WHERE user_id = :userId AND id NOT IN (:keepIds)")
    abstract suspend fun deleteConversationIdsNotIn(userId: String, keepIds: List<String>)

    /** 删除某会话保留集之外的消息（最新 100 条以外） */
    @Query(
        "DELETE FROM cached_messages WHERE user_id = :userId AND conversation_id = :conversationId " +
            "AND id NOT IN (:keepIds)",
    )
    abstract suspend fun deleteMessageIdsNotIn(userId: String, conversationId: String, keepIds: List<String>)

    /** 孤儿消息清理：会话被淘汰后，其消息一并删除（无跨模块外键，靠本查询收口） */
    @Query(
        "DELETE FROM cached_messages WHERE user_id = :userId AND conversation_id NOT IN " +
            "(SELECT id FROM cached_conversations WHERE user_id = :userId)",
    )
    abstract suspend fun deleteMessagesWithoutConversation(userId: String)

    /** 写穿会话时回填最近访问时间与最后一条消息摘要 */
    @Query(
        "UPDATE cached_conversations SET last_access_at_ms = :accessAtMs, " +
            "last_message_summary = :lastMessageSummary WHERE user_id = :userId AND id = :id",
    )
    abstract suspend fun touchConversation(
        userId: String,
        id: String,
        accessAtMs: Long,
        lastMessageSummary: String?,
    )

    @Query("DELETE FROM cached_conversations")
    abstract suspend fun clearConversations()

    @Query("DELETE FROM cached_messages")
    abstract suspend fun clearMessages()

    @Upsert
    abstract suspend fun upsertProfile(row: CachedProfileEntity)

    /** 当前用户的资料行（每用户一行）；没有时返回 null */
    @Query("SELECT * FROM cached_profile WHERE user_id = :userId LIMIT 1")
    abstract suspend fun profileByUserId(userId: String): CachedProfileEntity?

    @Query("DELETE FROM cached_profile")
    abstract suspend fun clearProfiles()

    /**
     * 会话写穿事务：先落行，再按「最近访问保留 30 个」淘汰，最后清理被淘汰
     * 会话的孤儿消息。保留集为空（用户无任何会话）时直接清表。
     */
    @Transaction
    open suspend fun saveConversationsAndEvict(rows: List<CachedConversationEntity>, userId: String) {
        if (rows.isNotEmpty()) upsertConversations(rows)
        val all = conversationsByRecency(userId)
        val keep = CacheEviction.conversationIdsToKeep(all)
        // 库里没有任何会话时无事可做（NOT IN () 也不是合法 SQL），直接返回
        if (keep.isEmpty()) return
        deleteConversationIdsNotIn(userId, keep)
        deleteMessagesWithoutConversation(userId)
    }

    /**
     * 消息写穿事务：先落行，再按「最新保留 100 条」淘汰该会话的消息。
     * 保留集为空时清空该会话的消息。
     */
    @Transaction
    open suspend fun saveMessagesAndEvict(
        conversationId: String,
        userId: String,
        rows: List<CachedMessageEntity>,
    ) {
        if (rows.isNotEmpty()) upsertMessages(rows)
        val all = messagesNewestFirst(userId, conversationId)
        val keep = CacheEviction.messageIdsToKeep(all)
        // 库里没有该会话的消息时无事可做，直接返回（理由同上）
        if (keep.isEmpty()) return
        deleteMessageIdsNotIn(userId, conversationId, keep)
    }
}
