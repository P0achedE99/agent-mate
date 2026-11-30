package com.poachedegg.agentmate.data.local.cache

import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 淘汰纯函数的单测：31 个会话只留 30 个且留的是最近访问的；101 条消息只留
 * 100 条最新的。验收口径在任务简报里固定，这里逐条固化。
 */
class CacheEvictionTest {

    private fun conversation(id: String, lastAccessAtMs: Long) = CachedConversationEntity(
        id = id,
        userId = "u-1",
        title = id,
        agentId = "a-1",
        agentName = "通用助手",
        isMain = false,
        pinned = false,
        archived = false,
        folderId = null,
        lastMessageAt = null,
        lastMessageSummary = null,
        updatedAt = "2026-01-01T00:00:00Z",
        lastAccessAtMs = lastAccessAtMs,
        payloadJson = "",
    )

    private fun message(id: String, createdAtMs: Long, cachedAtMs: Long = 0) = CachedMessageEntity(
        id = id,
        conversationId = "c-1",
        userId = "u-1",
        role = "assistant",
        content = id,
        status = "completed",
        createdAt = "2026-01-01T00:00:00Z",
        createdAtMs = createdAtMs,
        parentMessageId = null,
        attachmentsJson = null,
        payloadJson = "",
        cachedAtMs = cachedAtMs,
    )

    @Test
    fun `31 个会话只留 30 个且留的是最近访问的`() {
        // 31 个会话：c-31 访问时间最近，c-1 最老
        val rows = (1..31).map { i -> conversation("c-$i", lastAccessAtMs = i.toLong()) }
        val keep = CacheEviction.conversationIdsToKeep(rows).toSet()

        assertEquals(30, keep.size)
        assertEquals(false, "c-1" in keep) // 最老的被淘汰
        assertEquals(true, "c-31" in keep) // 最近访问的保留
        assertEquals(true, "c-30" in keep)
    }

    @Test
    fun `不足上限的会话全保留`() {
        val rows = (1..5).map { i -> conversation("c-$i", lastAccessAtMs = i.toLong()) }
        assertEquals(5, CacheEviction.conversationIdsToKeep(rows).size)
    }

    @Test
    fun `101 条消息只留 100 条`() {
        val rows = (0..100).map { i -> message("m-$i", createdAtMs = i.toLong()) }
        val keep = CacheEviction.messageIdsToKeep(rows).toSet()

        assertEquals(100, keep.size)
        assertEquals(false, "m-0" in keep) // 最旧一条被淘汰
        assertEquals(true, "m-100" in keep) // 最新一条保留
    }

    @Test
    fun `创建时间相同按写缓存时间兜底排序`() {
        val rows = listOf(
            message("m-old", createdAtMs = 100, cachedAtMs = 1),
            message("m-new", createdAtMs = 100, cachedAtMs = 2),
        )
        assertEquals(listOf("m-new"), CacheEviction.messageIdsToKeep(rows, limit = 1))
    }

    @Test
    fun `上限常量与任务口径一致`() {
        assertEquals(30, CacheEviction.MAX_CONVERSATIONS)
        assertEquals(100, CacheEviction.MAX_MESSAGES_PER_CONVERSATION)
    }
}
