package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.data.local.cache.CachedMediaEntity
import com.poachedegg.agentmate.data.local.cache.CachedMediaStatus
import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.local.cache.MediaCacheDao
import com.poachedegg.agentmate.data.local.cache.MediaRenderRow
import com.poachedegg.agentmate.data.local.cache.RoomMediaCacheStore
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.SyncEvent
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.util.UUID
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

/**
 * 媒体仓库的行为测试（内存 DAO + 假下载器/调度器 + 临时目录，不连真实服务）：
 * 登记去重（ready / 下载中不重复入队、并发登记只入队一次）、登记行缺失与
 * 清空中途的丢弃、404/403 终态等同过期、failed 行的重试口径、单文件超上限
 * 的两个预判点、占用统计、清空、按会话删除、启动对账与 touch 节流。
 */
class MediaRepositoryTest {

    @get:Rule
    val tmp = TemporaryFolder()

    // ---- 假件 ----

    private class InMemoryMediaDao : MediaCacheDao() {
        val rows = linkedMapOf<String, CachedMediaEntity>()
        var touchCount = 0

        override suspend fun upsertMedia(rows: List<CachedMediaEntity>) {
            rows.forEach { this.rows[it.fileId] = it }
        }

        override suspend fun mediaById(fileId: String): CachedMediaEntity? = rows[fileId]

        override suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity> =
            fileIds.mapNotNull { rows[it] }

        override suspend fun allMedia(): List<CachedMediaEntity> = rows.values.toList()

        override fun observeRenderRows(): Flow<List<MediaRenderRow>> =
            flowOf(rows.values.map { MediaRenderRow(it.fileId, it.status, it.path) })

        override fun observeUsageRows(): Flow<List<com.poachedegg.agentmate.data.local.cache.MediaUsageRow>> =
            flowOf(
                rows.values.map {
                    com.poachedegg.agentmate.data.local.cache.MediaUsageRow(it.fileId, it.status, it.sizeBytes)
                },
            )

        override suspend fun touchMedia(fileId: String, accessAtMs: Long) {
            touchCount += 1
            rows[fileId]?.let { rows[fileId] = it.copy(lastAccessAtMs = accessAtMs) }
        }

        override suspend fun deleteMediaIds(fileIds: List<String>) {
            fileIds.forEach { rows.remove(it) }
        }

        override suspend fun clearMedia() = rows.clear()
    }

    /** 只服务 readMessages 的会话缓存桩（登记路径用不到其余方法） */
    private class FakeConversationCache : ConversationCacheStore {
        val messagesByConversation = mutableMapOf<String, List<ChatMessage>>()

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
        override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? =
            messagesByConversation[conversationId]?.let { MessagePage(messages = it, hasMore = false) }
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
        val enqueued = mutableListOf<Triple<String, MediaKind, Boolean>>()
        val reenqueued = mutableListOf<Pair<String, Boolean>>()
        var cancelAllCalls = 0

        override fun enqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) {
            enqueued += Triple(reference.fileId, reference.kind, videoUnmeteredOnly)
        }

        override suspend fun reenqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) {
            reenqueued += reference.fileId to videoUnmeteredOnly
        }

        override fun cancelAll() {
            cancelAllCalls += 1
        }
    }

    /** 下载器桩：按 fileId 给行为（字节内容与声明长度 / 各种错误） */
    private class FakeDownloader(
        private val behaviors: Map<String, FakeBehavior>,
    ) : MediaDownloader {

        sealed interface FakeBehavior

        data class Bytes(val content: String, val declaredLength: Long = -1L) : FakeBehavior

        data object Gone : FakeBehavior

        data object NotFound : FakeBehavior

        data object Forbidden : FakeBehavior

        data object NetworkError : FakeBehavior

        /** 门控行为：open 挂起直到门放行（模拟「清空落在下载中途」的竞态） */
        data class Gated(val gate: kotlinx.coroutines.CompletableDeferred<Unit>) : FakeBehavior

        var calls = 0

        override suspend fun open(fileId: String): MediaDownload {
            calls += 1
            return when (val behavior = behaviors[fileId] ?: Bytes("data-$fileId")) {
                is Bytes -> MediaDownload(
                    ByteArrayInputStream(behavior.content.toByteArray()),
                    behavior.declaredLength.takeIf { it > 0 } ?: behavior.content.length.toLong(),
                )
                is Gone ->
                    throw ApiException(businessCode = 11309, message = "文件已过期", httpStatus = 410)
                is NotFound ->
                    throw ApiException(businessCode = 10004, message = "不存在或无权", httpStatus = 404)
                is Forbidden ->
                    throw ApiException(businessCode = 403, message = "无权访问", httpStatus = 403)
                is NetworkError -> throw IOException("网络断开")
                is Gated -> {
                    behavior.gate.await()
                    MediaDownload(ByteArrayInputStream("late".toByteArray()), 4L)
                }
            }
        }
    }

    private class ByteArrayInputStream(private val bytes: ByteArray) : InputStream() {
        private var pos = 0
        override fun read(): Int = if (pos < bytes.size) bytes[pos++].toInt() and 0xff else -1
    }

    // ---- 装配 ----

    private fun message(vararg attachments: MessageAttachment): ChatMessage = ChatMessage(
        id = "m-" + attachments.joinToString { it.fileId },
        conversationId = "c-1",
        role = MessageRole.USER,
        content = "",
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = attachments.toList(),
        status = MessageStatus.COMPLETED,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = null,
        createdAt = "2026-01-01T00:00:00Z",
    )

    private fun image(fileId: String, expired: Boolean = false, sizeBytes: Long? = 10L) = MessageAttachment(
        fileId = fileId,
        fileName = "$fileId.png",
        mimeType = "image/png",
        sizeBytes = sizeBytes,
        expired = expired,
    )

    private fun ref(
        fileId: String,
        kind: MediaKind = MediaKind.IMAGE,
        sizeBytes: Long? = null,
        expired: Boolean = false,
        mime: String? = "image/png",
    ) = MediaReference(fileId, kind, mime, sizeBytes, expired)

    private class Fixture(
        val repo: MediaRepositoryImpl,
        val dao: InMemoryMediaDao,
        val settings: FakeSettings,
        val scheduler: RecordingScheduler,
        val downloader: FakeDownloader,
        val dir: File,
    )

    private fun fixture(
        behaviors: Map<String, FakeDownloader.FakeBehavior> = emptyMap(),
        capBytes: Long = 0L,
        unmeteredOnly: Boolean = false,
        clock: () -> Long = { 1_000L },
        galleryTempDir: File? = null,
    ): Fixture {
        val dao = InMemoryMediaDao()
        val settings = FakeSettings(unmeteredOnly = unmeteredOnly, capBytes = capBytes)
        val scheduler = RecordingScheduler()
        val downloader = FakeDownloader(behaviors)
        val dir = tmp.newFolder("media-${UUID.randomUUID()}")
        val repo = MediaRepositoryImpl(
            mediaDir = dir,
            mediaCacheStore = RoomMediaCacheStore(dao),
            conversationCacheStore = FakeConversationCache(),
            settings = settings,
            scheduler = scheduler,
            downloader = downloader,
            clock = clock,
            galleryTempDir = galleryTempDir,
        )
        return Fixture(repo, dao, settings, scheduler, downloader, dir)
    }

    // ---- 登记 ----

    @Test
    fun `登记后下载成功状态流转为 ready 且文件落盘`() = runTest {
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Bytes("png-bytes")))
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        assertEquals(listOf(UUID_SOME), f.scheduler.enqueued.map { it.first })
        assertEquals(MediaSaveOutcome.SAVED, f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png"))
        val row = f.dao.rows[UUID_SOME]!!
        assertEquals(CachedMediaStatus.READY, row.status)
        assertEquals(9L, row.sizeBytes)
        assertEquals(File(f.dir, UUID_SOME).absolutePath, row.path)
        assertTrue(File(f.dir, UUID_SOME).exists())
        // 半成品不残留
        assertFalse(File(f.dir, "$UUID_SOME.part").exists())
    }

    @Test
    fun `已 ready 与下载中的登记不重复入队`() = runTest {
        val f = fixture()
        val id = "11111111-1111-4111-8111-111111111111"
        f.repo.register(listOf(ref(id)), retryFailed = false)
        assertEquals(1, f.scheduler.enqueued.size)
        // 首次失败重试中（downloading）：再次登记不重复入队
        f.dao.rows[id] = f.dao.rows[id]!!.copy(status = CachedMediaStatus.DOWNLOADING)
        f.repo.register(listOf(ref(id)), retryFailed = true)
        assertEquals(1, f.scheduler.enqueued.size)
        // ready：同样不重复入队
        f.dao.rows[id] = f.dao.rows[id]!!.copy(status = CachedMediaStatus.READY)
        f.repo.register(listOf(ref(id)), retryFailed = true)
        assertEquals(1, f.scheduler.enqueued.size)
    }

    @Test
    fun `并发登记只入队一次`() = runTest {
        val f = fixture()
        val id = "22222222-2222-4222-8222-222222222222"
        coroutineScope {
            listOf(
                async { f.repo.register(listOf(ref(id)), retryFailed = false) },
                async { f.repo.register(listOf(ref(id)), retryFailed = false) },
            ).awaitAll()
        }
        assertEquals(1, f.scheduler.enqueued.size)
        assertEquals(1, f.dao.rows.size)
    }

    @Test
    fun `非 UUID 的引用直接丢弃不做路径分量`() = runTest {
        val f = fixture()
        f.repo.register(listOf(ref("../evil")), retryFailed = false)
        assertTrue(f.dao.rows.isEmpty())
        assertTrue(f.scheduler.enqueued.isEmpty())
    }

    @Test
    fun `服务端已过期的登记只标 expired 不发下载`() = runTest {
        val f = fixture()
        f.repo.register(listOf(ref("33333333-3333-4333-8333-333333333333", expired = true)), retryFailed = false)
        assertTrue(f.scheduler.enqueued.isEmpty())
        assertEquals(CachedMediaStatus.EXPIRED, f.dao.rows["33333333-3333-4333-8333-333333333333"]?.status)
    }

    @Test
    fun `failed 行默认跳过、刷新路径允许重开一轮`() = runTest {
        val f = fixture(behaviors = mapOf(BAD_ONE to FakeDownloader.NetworkError))
        val id = BAD_ONE
        f.repo.register(listOf(ref(id)), retryFailed = false)
        repeat(MediaRepositoryImpl.MAX_ATTEMPTS) { attempt ->
            assertEquals(
                if (attempt == MediaRepositoryImpl.MAX_ATTEMPTS - 1) MediaSaveOutcome.FAILED else MediaSaveOutcome.RETRY,
                f.repo.saveNow(id, MediaKind.IMAGE, "image/png"),
            )
        }
        assertEquals(CachedMediaStatus.FAILED, f.dao.rows[id]?.status)
        val callsWhenFailed = f.downloader.calls
        val enqueuedWhenFailed = f.scheduler.enqueued.size
        // 同步事件 / 启动扫描路径：failed 不重置不重试
        f.repo.register(listOf(ref(id)), retryFailed = false)
        assertEquals(CachedMediaStatus.FAILED, f.dao.rows[id]?.status)
        assertEquals(enqueuedWhenFailed, f.scheduler.enqueued.size)
        assertEquals(callsWhenFailed, f.downloader.calls)
        // 用户进入会话的刷新：允许重开一轮（计数清零、重新入队）
        f.repo.register(listOf(ref(id)), retryFailed = true)
        assertEquals(0, f.dao.rows[id]?.attemptCount)
        assertEquals(CachedMediaStatus.DOWNLOADING, f.dao.rows[id]?.status)
        assertEquals(enqueuedWhenFailed + 1, f.scheduler.enqueued.size)
    }

    // ---- 下载收口 ----

    @Test
    fun `登记行不存在时不下载不写行`() = runTest {
        val f = fixture()
        val id = "44444444-4444-4444-8444-444444444444"
        assertEquals(MediaSaveOutcome.DISCARDED, f.repo.saveNow(id, MediaKind.IMAGE, "image/png"))
        assertEquals(0, f.downloader.calls)
        assertTrue(f.dao.rows.isEmpty())
        assertFalse(File(f.dir, id).exists())
    }

    @Test
    fun `下载遇 410 标 expired 且不再重试`() = runTest {
        val f = fixture(behaviors = mapOf(GONE_ONE to FakeDownloader.Gone))
        f.repo.register(listOf(ref(GONE_ONE)), retryFailed = false)
        assertEquals(MediaSaveOutcome.EXPIRED, f.repo.saveNow(GONE_ONE, MediaKind.IMAGE, "image/png"))
        assertEquals(CachedMediaStatus.EXPIRED, f.dao.rows[GONE_ONE]?.status)
        // 再次执行直接返回 expired，不再发请求
        val callsAfterFirst = f.downloader.calls
        assertEquals(MediaSaveOutcome.EXPIRED, f.repo.saveNow(GONE_ONE, MediaKind.IMAGE, "image/png"))
        assertEquals(callsAfterFirst, f.downloader.calls)
    }

    @Test
    fun `404 与 403 都是终态等同过期`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                NOT_FOUND_ONE to FakeDownloader.NotFound,
                FORBIDDEN_ONE to FakeDownloader.Forbidden,
            ),
        )
        f.repo.register(listOf(ref(NOT_FOUND_ONE), ref(FORBIDDEN_ONE)), retryFailed = false)
        assertEquals(MediaSaveOutcome.EXPIRED, f.repo.saveNow(NOT_FOUND_ONE, MediaKind.IMAGE, "image/png"))
        assertEquals(MediaSaveOutcome.EXPIRED, f.repo.saveNow(FORBIDDEN_ONE, MediaKind.IMAGE, "image/png"))
        assertEquals(CachedMediaStatus.EXPIRED, f.dao.rows[NOT_FOUND_ONE]?.status)
        assertEquals(CachedMediaStatus.EXPIRED, f.dao.rows[FORBIDDEN_ONE]?.status)
        // 终态后再执行不发请求
        val calls = f.downloader.calls
        f.repo.saveNow(NOT_FOUND_ONE, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(FORBIDDEN_ONE, MediaKind.IMAGE, "image/png")
        assertEquals(calls, f.downloader.calls)
    }

    @Test
    fun `登记时声明超上限直接标 too_large 不入队`() = runTest {
        val f = fixture(capBytes = 100L)
        f.repo.register(listOf(ref(BIG_ONE, sizeBytes = 200L)), retryFailed = false)
        assertTrue(f.scheduler.enqueued.isEmpty())
        assertEquals(0, f.downloader.calls)
        assertEquals(CachedMediaStatus.TOO_LARGE, f.dao.rows[BIG_ONE]?.status)
    }

    @Test
    fun `Content-Length 超上限中断下载标 too_large`() = runTest {
        val f = fixture(
            behaviors = mapOf(BIG_ONE to FakeDownloader.Bytes("x", declaredLength = 200L)),
            capBytes = 100L,
        )
        f.repo.register(listOf(ref(BIG_ONE)), retryFailed = false)
        assertEquals(MediaSaveOutcome.DISCARDED, f.repo.saveNow(BIG_ONE, MediaKind.IMAGE, "image/png"))
        assertEquals(CachedMediaStatus.TOO_LARGE, f.dao.rows[BIG_ONE]?.status)
        assertFalse(File(f.dir, BIG_ONE).exists())
    }

    @Test
    fun `Content-Length 记入登记行后刷新不再重开下载请求`() = runTest {
        val f = fixture(
            behaviors = mapOf(BIG_ONE to FakeDownloader.Bytes("x", declaredLength = 200L)),
            capBytes = 100L,
        )
        // 声明大小缺失（sizeBytes=null）：登记期拦不住，先入队
        f.repo.register(listOf(ref(BIG_ONE)), retryFailed = false)
        assertEquals(1, f.scheduler.enqueued.size)
        assertEquals(MediaSaveOutcome.DISCARDED, f.repo.saveNow(BIG_ONE, MediaKind.IMAGE, "image/png"))
        // 下载期拿到的 Content-Length 已记入行
        assertEquals(200L, f.dao.rows[BIG_ONE]?.sizeBytes)

        // 用户进入会话的刷新：登记预判用行里记的长度拦截，不再翻回 downloading 重开请求
        f.repo.register(listOf(ref(BIG_ONE)), retryFailed = true)

        assertEquals(1, f.scheduler.enqueued.size)
        assertEquals(CachedMediaStatus.TOO_LARGE, f.dao.rows[BIG_ONE]?.status)
    }

    @Test
    fun `ready 行改判超限时本地文件一并删除不留孤儿`() = runTest {
        val f = fixture(capBytes = 0L)
        f.repo.register(listOf(ref(BIG_ONE, sizeBytes = 10L)), retryFailed = false)
        f.repo.saveNow(BIG_ONE, MediaKind.IMAGE, "image/png")
        assertTrue(File(f.dir, BIG_ONE).exists())

        // 上限调低后重新登记：声明大小超限，行改 too_large 且文件删除
        f.settings.capBytes = 5L
        f.repo.register(listOf(ref(BIG_ONE, sizeBytes = 10L)), retryFailed = false)

        assertEquals(CachedMediaStatus.TOO_LARGE, f.dao.rows[BIG_ONE]?.status)
        assertFalse(File(f.dir, BIG_ONE).exists())
        // 孤儿不计入占用
        assertEquals(MediaUsage(0, 0L), f.repo.usage())
    }

    @Test
    fun `占用观察流只统计 ready 行`() = runTest {
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Bytes("1234")))
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        assertEquals(MediaUsage(0, 0L), f.repo.observeUsage().first())
        f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png")
        assertEquals(MediaUsage(1, 4L), f.repo.observeUsage().first())
    }

    @Test
    fun `clearAll 取消任务并在途结果被丢弃`() = runTest {
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Bytes("y")))
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        assertEquals(0, f.scheduler.cancelAllCalls)
        // 登出清空：先取消在途与排队的下载任务
        f.repo.clearAll()
        assertEquals(1, f.scheduler.cancelAllCalls)
        // 登出后任务才启动：登记行已清空，结果必须丢弃，不得为上一个账号重建行
        assertEquals(MediaSaveOutcome.DISCARDED, f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png"))
        assertTrue(f.dao.rows.isEmpty())
        assertFalse(File(f.dir, UUID_SOME).exists())
    }

    // ---- 渲染访问与统计 ----

    @Test
    fun `markAccessed 节流窗口内不反复写表`() = runTest {
        val f = fixture()
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        f.repo.markAccessed(UUID_SOME)
        assertEquals(1, f.dao.touchCount)
        // 同一毫秒（时钟固定）内的重复访问不再写库
        f.repo.markAccessed(UUID_SOME)
        f.repo.markAccessed(UUID_SOME)
        assertEquals(1, f.dao.touchCount)
    }

    @Test
    fun `占用统计只算 ready`() = runTest {
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Bytes("1234")))
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        assertEquals(MediaUsage(0, 0L), f.repo.usage())
        f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png")
        assertEquals(MediaUsage(1, 4L), f.repo.usage())
    }

    @Test
    fun `上限生效时超限淘汰最近最少访问的 ready 文件并留墓碑`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        // 总量 6 > 上限 5：时钟恒定时按登记序（稳定排序）先淘汰 a，删到 2 <= 5 停。
        // 淘汰留墓碑（evicted，path 清空）而不是删行：区分「从未登记」，避免重下
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)
        assertNull(f.dao.rows[idA]?.path)
        assertFalse(File(f.dir, idA).exists())
        assertEquals(CachedMediaStatus.READY, f.dao.rows[idB]?.status)
        assertTrue(File(f.dir, idB).exists())
        // 墓碑不计入占用
        assertEquals(MediaUsage(1, 2L), f.repo.usage())
    }

    @Test
    fun `被淘汰的文件进会话不重下（墓碑区分于未登记）`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        val enqueuedAfterEviction = f.scheduler.enqueued.size

        // 用户重新进入会话（retryFailed=true）：墓碑不重开下载，ready 的 b 也不重复入队
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = true)

        assertEquals(enqueuedAfterEviction, f.scheduler.enqueued.size)
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)
        assertEquals(2, f.downloader.calls) // 除已完成的两次落盘外没有新请求
    }

    @Test
    fun `上调上限清除墓碑后恢复自动入队`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)

        f.repo.restoreEvictedMedia()

        // 墓碑清除：回到「从未登记」，下次进入会话的登记重新入队
        assertNull(f.dao.rows[idA])
        assertEquals(CachedMediaStatus.READY, f.dao.rows[idB]?.status)
        f.repo.register(listOf(ref(idA)), retryFailed = true)
        assertEquals(idA, f.scheduler.enqueued.last().first)
    }

    @Test
    fun `淘汰后腾出空间再进会话会恢复自动缓存`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)

        // 挤掉 A 的内容被删掉（B 让出字节）：现有 ready 1B + A 的 4B = 5 装得下 → 恢复
        f.dao.rows[idB] = f.dao.rows[idB]!!.copy(sizeBytes = 1L)
        val enqueuedBefore = f.scheduler.enqueued.size
        f.repo.register(listOf(ref(idA)), retryFailed = true)

        assertEquals(CachedMediaStatus.DOWNLOADING, f.dao.rows[idA]?.status)
        assertEquals(enqueuedBefore + 1, f.scheduler.enqueued.size)
        assertEquals(idA, f.scheduler.enqueued.last().first)
    }

    @Test
    fun `淘汰后空间仍不够则保持墓碑不重下`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)

        // B 还是 2B：2 + 4 = 6 > 5 装不下 → 墓碑保持（两个大文件互挤永远装不下）
        val enqueuedBefore = f.scheduler.enqueued.size
        f.repo.register(listOf(ref(idA)), retryFailed = true)

        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)
        assertEquals(enqueuedBefore, f.scheduler.enqueued.size)
        assertEquals(2, f.downloader.calls)
    }

    @Test
    fun `上限降到低于墓碑大小时墓碑转 too_large`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)

        // 上限降到 2B：墓碑里记下的 4B 超过新上限 → 转 too_large，不再入队
        f.settings.capBytes = 2L
        val enqueuedBefore = f.scheduler.enqueued.size
        f.repo.register(listOf(ref(idA)), retryFailed = true)

        assertEquals(CachedMediaStatus.TOO_LARGE, f.dao.rows[idA]?.status)
        assertEquals(enqueuedBefore, f.scheduler.enqueued.size)
    }

    @Test
    fun `上限取消后墓碑按需恢复不再卡住`() = runTest {
        val f = fixture(
            behaviors = mapOf(
                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" to FakeDownloader.Bytes("aaaa"),
                "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" to FakeDownloader.Bytes("bb"),
            ),
            capBytes = 5L,
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        f.repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        f.repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        f.repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idA]?.status)

        // 取消上限（0 = 不限）：一定装得下 → 恢复
        f.settings.capBytes = 0L
        val enqueuedBefore = f.scheduler.enqueued.size
        f.repo.register(listOf(ref(idA)), retryFailed = true)

        assertEquals(CachedMediaStatus.DOWNLOADING, f.dao.rows[idA]?.status)
        assertEquals(enqueuedBefore + 1, f.scheduler.enqueued.size)
    }

    @Test
    fun `saveNow 遇淘汰墓碑直接丢弃不下载`() = runTest {
        val f = fixture()
        f.dao.rows[UUID_SOME] = CachedMediaEntity(
            fileId = UUID_SOME, kind = "image", path = null, mime = "image/png",
            sizeBytes = 4L, status = CachedMediaStatus.EVICTED, errorMessage = null, attemptCount = 0,
            lastAccessAtMs = 1L, createdAtMs = 1L, updatedAtMs = 1L,
        )

        // 墓碑不是 Worker 的下载对象（排队中的陈旧任务不得把淘汰文件重新落盘）
        assertEquals(MediaSaveOutcome.DISCARDED, f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png"))
        assertEquals(0, f.downloader.calls)
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[UUID_SOME]?.status)
    }

    @Test
    fun `启动对账保留墓碑并清掉淘汰残留的同名文件`() = runTest {
        val f = fixture()
        val idTomb = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        f.dao.rows[idTomb] = CachedMediaEntity(
            fileId = idTomb, kind = "image", path = null, mime = "image/png",
            sizeBytes = 4L, status = CachedMediaStatus.EVICTED, errorMessage = null, attemptCount = 0,
            lastAccessAtMs = 1L, createdAtMs = 1L, updatedAtMs = 1L,
        )
        // 淘汰删文件是尽力而为：失败残留的 <fileId> 不计占用又没人清，对账顺手清掉
        File(f.dir, idTomb).writeText("leftover")

        f.repo.reconcile()

        // 墓碑行保留（区分「从未登记」），残留文件清掉
        assertEquals(CachedMediaStatus.EVICTED, f.dao.rows[idTomb]?.status)
        assertFalse(File(f.dir, idTomb).exists())
    }

    // ---- 清空竞态 ----

    @Test
    fun `在途下载在清空之后完成时不留 ready 行与文件`() = runTest {
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Gated(gate)))
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        val result = async { f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png") }
        runCurrent() // 下载挂到门上：此刻清空（抬代数、清表、删目录）完整先跑
        f.repo.clearAll()
        gate.complete(Unit)

        // 清空之后才完成的下载必须整体丢弃：不写行、不留文件
        assertEquals(MediaSaveOutcome.DISCARDED, result.await())
        assertTrue(f.dao.rows.isEmpty())
        assertFalse(File(f.dir, UUID_SOME).exists())
    }

    @Test
    fun `清空落在 ready 行写入与代数复核之间时撤回行与文件`() = runTest {
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Bytes("z")))
        f.repo.register(listOf(ref(UUID_SOME)), retryFailed = false)
        // 注入窄竞态：READY 行写库之后、代数复核之前，clearAll 抢先完整执行
        f.repo.readyRowWrittenForTest = {
            f.repo.readyRowWrittenForTest = null
            f.repo.clearAll()
        }

        assertEquals(MediaSaveOutcome.DISCARDED, f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png"))
        // 不留下指向已删文件的 ready 行
        assertTrue(f.dao.rows.isEmpty())
        assertFalse(File(f.dir, UUID_SOME).exists())
    }

    // ---- 相册导出临时目录 ----

    @Test
    fun `启动对账与清空都清掉相册导出临时目录`() = runTest {
        val tempDir = tmp.newFolder("gallery_export-${UUID.randomUUID()}")
        File(tempDir, "leftover${MediaRepositoryImpl.PART_SUFFIX}").writeText("p")
        File(tempDir, UUID_SOME).writeText("w")
        val f = fixture(galleryTempDir = tempDir)

        f.repo.reconcile()
        assertFalse(File(tempDir, "leftover${MediaRepositoryImpl.PART_SUFFIX}").exists())
        assertFalse(File(tempDir, UUID_SOME).exists())

        // 进程被杀遗留的整份临时文件，随下次清空一并删除（目录一并被删）
        tempDir.mkdirs()
        File(tempDir, UUID_SOME).writeText("w")
        f.repo.clearAll()
        assertFalse(tempDir.exists())
    }

    // ---- Wi-Fi 开关重排 ----

    @Test
    fun `视频网络偏好变化只重排下载中的视频任务`() = runTest {
        val f = fixture(unmeteredOnly = false)
        val videoId = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
        val imageId = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
        f.repo.register(
            listOf(ref(videoId, kind = MediaKind.VIDEO, mime = "video/mp4"), ref(imageId)),
            retryFailed = false,
        )
        // 两行都是 downloading（任务在队）：只有视频需要换约束（图片任何网络都下）
        f.repo.onVideoNetworkPreferenceChanged(videoUnmeteredOnly = true)

        assertEquals(listOf(videoId to true), f.scheduler.reenqueued)
        assertEquals(0, f.scheduler.cancelAllCalls) // 不整批取消，不打断在途下载
    }

    // ---- 清理 ----

    @Test
    fun `按会话删除清理该会话消息引用的本地文件且不误删其他会话`() = runTest {
        val cache = FakeConversationCache()
        val dao = InMemoryMediaDao()
        val dir = tmp.newFolder("media-del-${UUID.randomUUID()}")
        val repo = MediaRepositoryImpl(
            mediaDir = dir,
            mediaCacheStore = RoomMediaCacheStore(dao),
            conversationCacheStore = cache,
            settings = FakeSettings(),
            scheduler = RecordingScheduler(),
            downloader = FakeDownloader(emptyMap()),
            clock = { 1_000L },
        )
        val idA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        repo.register(listOf(ref(idA), ref(idB)), retryFailed = false)
        repo.saveNow(idA, MediaKind.IMAGE, "image/png")
        repo.saveNow(idB, MediaKind.IMAGE, "image/png")
        cache.messagesByConversation["c-1"] = listOf(message(image(idA), image("doc-z")))
        repo.deleteForConversation("c-1")
        assertFalse(File(dir, idA).exists())
        assertNull(dao.rows[idA])
        // 其他会话引用的文件不受影响
        assertTrue(File(dir, idB).exists())
        assertEquals(CachedMediaStatus.READY, dao.rows[idB]?.status)
    }

    @Test
    fun `同步事件驱动登记与会话删除清文件`() = runTest {
        val f = fixture(behaviors = mapOf(UUID_SOME to FakeDownloader.Bytes("y")))
        f.repo.onSyncEvent(
            SyncEvent.MessageAppended(conversationId = "c-1", message = message(image(UUID_SOME))),
        )
        assertEquals(listOf(UUID_SOME), f.scheduler.enqueued.map { it.first })
        f.repo.saveNow(UUID_SOME, MediaKind.IMAGE, "image/png")
        assertTrue(File(f.dir, UUID_SOME).exists())
        // 会话删除：无缓存载荷时尽力而为（静默不抛）；删除事件本身不炸
        f.repo.onSyncEvent(
            SyncEvent.ConversationUpdated(conversationId = "c-1", action = "deleted", conversation = null),
        )
    }

    // ---- 启动对账 ----

    @Test
    fun `启动对账清理孤儿残片修复失效行并补挂丢失任务`() = runTest {
        val f = fixture(unmeteredOnly = true)
        val idReady = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val idBroken = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        val idBusy = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
        // ready 行：文件在 → 保留；path 失效 → 行删除
        f.dao.rows[idReady] = CachedMediaEntity(
            fileId = idReady, kind = "image", path = File(f.dir, idReady).absolutePath, mime = "image/png",
            sizeBytes = 3L, status = CachedMediaStatus.READY, errorMessage = null, attemptCount = 0,
            lastAccessAtMs = 1L, createdAtMs = 1L, updatedAtMs = 1L,
        )
        f.dao.rows[idBroken] = f.dao.rows[idReady]!!.copy(fileId = idBroken, path = File(f.dir, idBroken).absolutePath)
        f.dao.rows[idBusy] = f.dao.rows[idReady]!!.copy(
            fileId = idBusy, path = null, status = CachedMediaStatus.DOWNLOADING, sizeBytes = 0L,
        )
        File(f.dir, idReady).writeText("abc")
        // 孤儿文件与半成品残片
        File(f.dir, "orphan").writeText("x")
        File(f.dir, "$idBusy.part").writeText("p")

        f.repo.reconcile()

        // 孤儿与残片被清掉
        assertFalse(File(f.dir, "orphan").exists())
        assertFalse(File(f.dir, "$idBusy.part").exists())
        // ready 完好行保留；path 失效行被重置（可重新登记下载）
        assertEquals(CachedMediaStatus.READY, f.dao.rows[idReady]?.status)
        assertNull(f.dao.rows[idBroken])
        // downloading 行补挂任务（KEEP 幂等）
        assertEquals(idBusy, f.scheduler.enqueued.single().first)
        assertTrue(File(f.dir, idReady).exists())
    }

    private companion object {
        const val UUID_SOME = "55555555-5555-4555-8555-555555555555"
        const val BAD_ONE = "66666666-6666-4666-8666-666666666666"
        const val GONE_ONE = "77777777-7777-4777-8777-777777777777"
        const val NOT_FOUND_ONE = "88888888-8888-4888-8888-888888888888"
        const val FORBIDDEN_ONE = "99999999-9999-4999-8999-999999999999"
        const val BIG_ONE = "aaaaaaaa-aaaa-4aaa-8aaa-bbbbbbbbbbbb"
    }
}
