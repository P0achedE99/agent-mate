package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.data.local.cache.CachedMediaEntity
import com.poachedegg.agentmate.data.local.cache.CachedMediaStatus
import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.local.cache.MediaCacheDao
import com.poachedegg.agentmate.data.local.cache.MediaCacheStore
import com.poachedegg.agentmate.data.local.cache.MediaRenderRow
import com.poachedegg.agentmate.data.local.cache.MediaUsageRow
import com.poachedegg.agentmate.data.local.cache.RoomMediaCacheStore
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.SyncEvent
import java.io.ByteArrayInputStream
import java.io.File
import java.util.UUID
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

/**
 * 「图片与视频」设置行为在仓库侧的落点（内存 DAO + 临时目录，不连真实服务）：
 * 调低上限后 enforceCap 立即按最近最少访问淘汰到上限以内（淘汰留 evicted 墓碑，
 * 上限不变时不自动重下）；上限取消不淘汰；too_large 的登记行在上限放宽 /
 * 取消后（用户进入会话的登记）重新入队，同步事件路径不重置；声明大小缺失的
 * 文件重新登记后，凭下载期记下的 Content-Length 在登记预判被拦回 too_large。
 */
class MediaCapAdjustTest {

    @get:Rule
    val tmp = TemporaryFolder()

    // ---- 假件（与 MediaRepositoryTest 同一套最小桩） ----

    private class InMemoryMediaDao : MediaCacheDao() {
        val rows = linkedMapOf<String, CachedMediaEntity>()

        override suspend fun upsertMedia(rows: List<CachedMediaEntity>) {
            rows.forEach { this.rows[it.fileId] = it }
        }

        override suspend fun mediaById(fileId: String): CachedMediaEntity? = rows[fileId]

        override suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity> =
            fileIds.mapNotNull { rows[it] }

        override suspend fun allMedia(): List<CachedMediaEntity> = rows.values.toList()

        override fun observeRenderRows(): Flow<List<MediaRenderRow>> =
            flowOf(rows.values.map { MediaRenderRow(it.fileId, it.status, it.path) })

        override fun observeUsageRows(): Flow<List<MediaUsageRow>> =
            flowOf(rows.values.map { MediaUsageRow(it.fileId, it.status, it.sizeBytes) })

        override suspend fun touchMedia(fileId: String, accessAtMs: Long) {
            rows[fileId]?.let { rows[fileId] = it.copy(lastAccessAtMs = accessAtMs) }
        }

        override suspend fun deleteMediaIds(fileIds: List<String>) {
            fileIds.forEach { rows.remove(it) }
        }

        override suspend fun clearMedia() = rows.clear()
    }

    private class FakeConversationCache : ConversationCacheStore {
        override suspend fun putConversations(conversations: List<Conversation>) = Unit
        override suspend fun putMessages(conversationId: String, messages: List<ChatMessage>) = Unit
        override suspend fun onSyncEvent(event: SyncEvent) = Unit
        override suspend fun clearAll() = Unit
        override suspend fun hasCachedContent(): Boolean = false
        override suspend fun readConversations(
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
            search: String?,
        ): ConversationPage? = null

        override suspend fun readConversation(conversationId: String): Conversation? = null
        override suspend fun readMainConversation(): Conversation? = null
        override suspend fun readEntryConversation(): Conversation? = null
        override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? = null
    }

    private class FakeSettings(
        var unmeteredOnly: Boolean = false,
        var capBytes: Long = 0L,
    ) : MediaSettingsRepository {
        override val videoUnmeteredOnly: Flow<Boolean> get() = flowOf(unmeteredOnly)
        override val mediaCapBytes: Flow<Long> get() = flowOf(capBytes)
        override suspend fun setVideoUnmeteredOnly(enabled: Boolean) {
            unmeteredOnly = enabled
        }

        override suspend fun setMediaCapBytes(capBytes: Long) {
            this.capBytes = capBytes
        }
    }

    private class RecordingScheduler : MediaSaveScheduler {
        val enqueued = mutableListOf<String>()
        var cancelAllCalls = 0

        override fun enqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) {
            enqueued += reference.fileId
        }

        override suspend fun reenqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) {
            enqueued += reference.fileId
        }

        override fun cancelAll() {
            cancelAllCalls += 1
        }
    }

    /** 全部返回固定内容的下载器（本测试只关心登记与淘汰，不关心内容） */
    private class StubDownloader : MediaDownloader {
        val opened = mutableListOf<String>()
        var nextLength = -1L

        override suspend fun open(fileId: String): MediaDownload {
            opened += fileId
            val content = "data-$fileId".toByteArray()
            return MediaDownload(
                ByteArrayInputStream(content),
                nextLength.takeIf { it >= 0 } ?: content.size.toLong(),
            )
        }
    }

    private class Harness(settings: FakeSettings, mediaDir: File) {
        val store: MediaCacheStore = RoomMediaCacheStore(InMemoryMediaDao())
        val scheduler = RecordingScheduler()
        val downloader = StubDownloader()
        val repo = MediaRepositoryImpl(
            mediaDir = mediaDir,
            mediaCacheStore = store,
            conversationCacheStore = FakeConversationCache(),
            settings = settings,
            scheduler = scheduler,
            downloader = downloader,
        )
    }

    private fun newHarness(settings: FakeSettings): Harness =
        Harness(settings, tmp.newFolder("media-${UUID.randomUUID()}"))

    private fun ref(fileId: String, sizeBytes: Long? = 100L) = MediaReference(
        fileId = fileId,
        kind = MediaKind.IMAGE,
        mime = "image/png",
        sizeBytes = sizeBytes,
        expired = false,
    )

    private fun readyEntity(fileId: String, sizeBytes: Long, lastAccessAtMs: Long) = CachedMediaEntity(
        fileId = fileId,
        kind = MediaKind.IMAGE.wire,
        path = null,
        mime = "image/png",
        sizeBytes = sizeBytes,
        status = CachedMediaStatus.READY,
        errorMessage = null,
        attemptCount = 0,
        lastAccessAtMs = lastAccessAtMs,
        createdAtMs = lastAccessAtMs,
        updatedAtMs = lastAccessAtMs,
    )

    @Test
    fun `调低上限后 enforceCap 立即淘汰最久未访问的文件到上限以内`() = runTest {
        val settings = FakeSettings(capBytes = 0L)
        val h = newHarness(settings)
        h.store.putMedia(
            listOf(
                readyEntity(FILE_A, 100L, lastAccessAtMs = 1_000L),
                readyEntity(FILE_B, 100L, lastAccessAtMs = 2_000L),
            ),
        )
        settings.capBytes = 150L

        h.repo.enforceCap()

        val rows = h.store.allMedia()
        // 淘汰留下墓碑（evicted、path 清空），不再自动重下；b 保持 ready
        assertEquals(CachedMediaStatus.EVICTED, rows.first { it.fileId == FILE_A }.status)
        assertNull(rows.first { it.fileId == FILE_A }.path)
        assertEquals(CachedMediaStatus.READY, rows.first { it.fileId == FILE_B }.status)
    }

    @Test
    fun `上限取消时 enforceCap 不淘汰`() = runTest {
        val settings = FakeSettings(capBytes = 0L)
        val h = newHarness(settings)
        h.store.putMedia(
            listOf(readyEntity(FILE_A, 100L, 1_000L), readyEntity(FILE_B, 100L, 2_000L)),
        )

        h.repo.enforceCap()

        assertEquals(2, h.store.allMedia().size)
    }

    @Test
    fun `enforceCap 后占用统计拿到的是淘汰后的口径`() = runTest {
        val settings = FakeSettings(capBytes = 0L)
        val h = newHarness(settings)
        h.store.putMedia(
            listOf(readyEntity(FILE_A, 100L, 1_000L), readyEntity(FILE_B, 100L, 2_000L)),
        )
        settings.capBytes = 150L

        h.repo.enforceCap()

        val usage = h.repo.usage()
        assertEquals(1, usage.fileCount)
        assertEquals(100L, usage.totalBytes)
    }

    @Test
    fun `超上限登记进 too_large 终态不入队`() = runTest {
        val settings = FakeSettings(capBytes = 100L)
        val h = newHarness(settings)

        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = false)

        val row = h.store.mediaById(FILE_BIG)!!
        assertEquals(CachedMediaStatus.TOO_LARGE, row.status)
        assertTrue(h.scheduler.enqueued.isEmpty())
    }

    @Test
    fun `上限放宽后进入会话（retryFailed）重新入队`() = runTest {
        val settings = FakeSettings(capBytes = 100L)
        val h = newHarness(settings)
        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = false)
        settings.capBytes = 1_000L

        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = true)

        val row = h.store.mediaById(FILE_BIG)!!
        assertEquals(CachedMediaStatus.DOWNLOADING, row.status)
        assertEquals(FILE_BIG, h.scheduler.enqueued.single())
    }

    @Test
    fun `上限取消后 too_large 同样可以重新入队`() = runTest {
        val settings = FakeSettings(capBytes = 100L)
        val h = newHarness(settings)
        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = false)
        settings.capBytes = 0L

        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = true)

        assertEquals(CachedMediaStatus.DOWNLOADING, h.store.mediaById(FILE_BIG)!!.status)
        assertTrue(h.scheduler.enqueued.contains(FILE_BIG))
    }

    @Test
    fun `同步事件路径（retryFailed=false）不重置 too_large`() = runTest {
        val settings = FakeSettings(capBytes = 100L)
        val h = newHarness(settings)
        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = false)
        settings.capBytes = 0L

        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = false)

        assertEquals(CachedMediaStatus.TOO_LARGE, h.store.mediaById(FILE_BIG)!!.status)
        assertTrue(h.scheduler.enqueued.isEmpty())
    }

    @Test
    fun `声明大小缺失的 too_large 重新登记后下载期被 Content-Length 再拦回`() = runTest {
        val settings = FakeSettings(capBytes = 100L)
        val h = newHarness(settings)
        // 服务端没给声明大小（sizeBytes=null），登记期拦不住，只能在下载期按响应头拦
        h.downloader.nextLength = 500L
        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = null)), retryFailed = true)
        assertEquals(FILE_BIG, h.scheduler.enqueued.single())

        val outcome = h.repo.saveNow(FILE_BIG, MediaKind.IMAGE, "image/png")

        assertEquals(MediaSaveOutcome.DISCARDED, outcome)
        assertEquals(CachedMediaStatus.TOO_LARGE, h.store.mediaById(FILE_BIG)!!.status)
    }

    @Test
    fun `too_large 恢复后新上限装得下就能下载成功`() = runTest {
        val settings = FakeSettings(capBytes = 100L)
        val h = newHarness(settings)
        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = false)
        settings.capBytes = 1_000L
        h.repo.register(listOf(ref(FILE_BIG, sizeBytes = 500L)), retryFailed = true)

        val outcome = h.repo.saveNow(FILE_BIG, MediaKind.IMAGE, "image/png")

        assertEquals(MediaSaveOutcome.SAVED, outcome)
        val row = h.store.mediaById(FILE_BIG)!!
        assertEquals(CachedMediaStatus.READY, row.status)
        assertFalse(row.path.isNullOrBlank())
        assertTrue(File(row.path!!).exists())
    }

    private companion object {
        val FILE_A = UUID.randomUUID().toString()
        val FILE_B = UUID.randomUUID().toString()
        val FILE_BIG = UUID.randomUUID().toString()
    }
}
