package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** 后台补拉的「新通知」判定与见过集合的合并（有界去重） */
class NotificationSeenLogicTest {

    private fun notification(id: String) = AppNotification(
        id = id,
        type = "system",
        title = "标题$id",
        body = "",
        data = emptyMap(),
        readAt = null,
        createdAt = "2026-11-28T09:00:00+08:00",
    )

    @Test
    fun `没见过的留下见过的过滤`() {
        val fetched = listOf(notification("a"), notification("b"), notification("c"))
        val unseen = filterNewNotifications(fetched, seenIds = setOf("b"))
        assertEquals(listOf("a", "c"), unseen.map { it.id })
    }

    @Test
    fun `空见过集合全部视为新`() {
        val fetched = listOf(notification("a"), notification("b"))
        assertEquals(fetched, filterNewNotifications(fetched, seenIds = emptySet()))
    }

    @Test
    fun `合并去重且新的在前`() {
        val merged = mergeSeenIds(
            previous = listOf("old-1", "old-2"),
            processedNewestFirst = listOf("new-1", "old-1", "new-1"),
        )
        assertEquals(listOf("new-1", "old-1", "old-2"), merged)
    }

    @Test
    fun `合并时保住上限淘汰最旧的`() {
        val previous = (1..100).map { "old-$it" }
        val merged = mergeSeenIds(previous, processedNewestFirst = listOf("new-1", "new-2"), maxSize = 101)
        assertEquals("new-1", merged.first())
        assertEquals("new-2", merged[1])
        assertEquals(101, merged.size)
        // 最旧的 old-100 被淘汰
        assertTrue(!merged.contains("old-100"))
    }

    @Test
    fun `默认上限足够覆盖一轮补拉`() {
        assertTrue(SEEN_IDS_MAX >= 200)
    }
}
