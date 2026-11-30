package com.poachedegg.agentmate.data.local.cache

import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 媒体容量淘汰的纯函数口径与媒体缓存门面（内存 DAO，不连真实 Room）：
 * 不设上限不删；超限按最近最少访问删 ready 的，删到不超为止；
 * 下载中的不计总量也不删。淘汰的落地（行与文件一起删）在仓库层，
 * DAO 只提供单条 SQL 的读写。
 */
class MediaEvictionAndCacheTest {

    private fun row(
        fileId: String,
        sizeBytes: Long,
        status: String = CachedMediaStatus.READY,
        lastAccessAtMs: Long = 0L,
        path: String? = null,
    ) = CachedMediaEntity(
        fileId = fileId,
        kind = "image",
        path = path,
        mime = "image/png",
        sizeBytes = sizeBytes,
        status = status,
        errorMessage = null,
        attemptCount = 0,
        lastAccessAtMs = lastAccessAtMs,
        createdAtMs = 0L,
        updatedAtMs = 0L,
    )

    // ---- 纯函数：MediaEviction ----

    @Test
    fun `不设上限不删`() {
        val rows = listOf(row("a", 100), row("b", 100))
        assertTrue(MediaEviction.fileIdsToDelete(rows, capBytes = 0L).isEmpty())
        assertTrue(MediaEviction.fileIdsToDelete(rows, capBytes = -1L).isEmpty())
    }

    @Test
    fun `未超上限不删`() {
        val rows = listOf(row("a", 100), row("b", 50))
        assertTrue(MediaEviction.fileIdsToDelete(rows, capBytes = 150L).isEmpty())
    }

    @Test
    fun `超限按最近最少访问删除直到不超`() {
        val rows = listOf(
            row("old-1", 60, lastAccessAtMs = 1),
            row("old-2", 60, lastAccessAtMs = 2),
            row("new", 30, lastAccessAtMs = 3),
        )
        // 上限 100：总量 150，删最久未访问的 old-1（剩 90）即达标
        assertEquals(listOf("old-1"), MediaEviction.fileIdsToDelete(rows, capBytes = 100L))
        // 上限 50：old-1、old-2 都要删（删 old-1 后仍 90 > 50）
        assertEquals(listOf("old-1", "old-2"), MediaEviction.fileIdsToDelete(rows, capBytes = 50L))
    }

    @Test
    fun `下载中的不计总量也不删`() {
        val rows = listOf(
            row("old", 60, lastAccessAtMs = 1),
            row("busy", 1000, status = CachedMediaStatus.DOWNLOADING, lastAccessAtMs = 0),
        )
        // 总量只算 ready 的 60：不超过 100 不删；busy 体积再大也不参与
        assertTrue(MediaEviction.fileIdsToDelete(rows, capBytes = 100L).isEmpty())
        // 上限压到 50：删的是 ready 的 old，而不是体积大的 busy
        assertEquals(listOf("old"), MediaEviction.fileIdsToDelete(rows, capBytes = 50L))
    }

    // ---- 门面：MediaCacheStore（内存 DAO）----

    /** 内存版 DAO：只实现抽象方法（单条 SQL），仓库层在此之上做淘汰 */
    private class InMemoryMediaDao : MediaCacheDao() {
        val rows = linkedMapOf<String, CachedMediaEntity>()

        override suspend fun upsertMedia(rows: List<CachedMediaEntity>) {
            rows.forEach { this.rows[it.fileId] = it }
        }

        override suspend fun mediaById(fileId: String): CachedMediaEntity? = rows[fileId]

        override suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity> =
            fileIds.mapNotNull { rows[it] }

        override suspend fun allMedia(): List<CachedMediaEntity> = rows.values.toList()

        override fun observeRenderRows(): kotlinx.coroutines.flow.Flow<List<MediaRenderRow>> =
            flowOf(rows.values.map { MediaRenderRow(it.fileId, it.status, it.path) })

        override fun observeUsageRows(): kotlinx.coroutines.flow.Flow<List<MediaUsageRow>> =
            flowOf(rows.values.map { MediaUsageRow(it.fileId, it.status, it.sizeBytes) })

        override suspend fun touchMedia(fileId: String, accessAtMs: Long) {
            rows[fileId]?.let { rows[fileId] = it.copy(lastAccessAtMs = accessAtMs, updatedAtMs = accessAtMs) }
        }

        override suspend fun deleteMediaIds(fileIds: List<String>) {
            fileIds.forEach { rows.remove(it) }
        }

        override suspend fun clearMedia() = rows.clear()
    }

    @Test
    fun `写入 upsert 幂等覆盖`() = runTest {
        val dao = InMemoryMediaDao()
        val store = RoomMediaCacheStore(dao)
        store.putMedia(listOf(row("a", 10, status = CachedMediaStatus.DOWNLOADING)))
        store.putMedia(listOf(row("a", 10)))
        assertEquals(CachedMediaStatus.READY, store.mediaById("a")?.status)
    }

    @Test
    fun `touch 回填最近访问且删除与清空生效`() = runTest {
        val dao = InMemoryMediaDao()
        val store = RoomMediaCacheStore(dao)
        store.putMedia(listOf(row("a", 10, lastAccessAtMs = 1), row("b", 10)))
        store.touch("a", accessAtMs = 99L)
        assertEquals(99L, store.mediaById("a")?.lastAccessAtMs)
        store.deleteByFileIds(listOf("a"))
        assertNull(store.mediaById("a"))
        assertEquals(1, store.allMedia().size)
        store.clearAll()
        assertTrue(store.allMedia().isEmpty())
    }

    @Test
    fun `观察流投影为渲染行`() = runTest {
        val dao = InMemoryMediaDao()
        val store = RoomMediaCacheStore(dao)
        store.putMedia(listOf(row("a", 10, path = "/tmp/a")))
        val rows = store.observeAll().first()
        assertEquals(listOf(MediaRenderRow("a", CachedMediaStatus.READY, "/tmp/a")), rows)
    }
}
