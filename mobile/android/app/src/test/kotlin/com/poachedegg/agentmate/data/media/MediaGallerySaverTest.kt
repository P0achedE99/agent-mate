package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.data.local.cache.CachedMediaEntity
import com.poachedegg.agentmate.data.local.cache.CachedMediaStatus
import com.poachedegg.agentmate.data.local.cache.CachedMediaStatus.READY
import com.poachedegg.agentmate.data.local.cache.MediaCacheStore
import com.poachedegg.agentmate.data.local.cache.MediaRenderRow
import com.poachedegg.agentmate.data.remote.ApiException
import java.io.ByteArrayInputStream
import java.io.File
import java.io.IOException
import java.util.UUID
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

/**
 * 长按「保存到相册」的编排行为（内存登记表 + 假下载器 / 假相册写入 + 临时目录，
 * 不连真实服务、不碰真实 MediaStore）：本地 ready 直接写、ready 行文件丢失或
 * 没有登记行走临时下载且用完即删、过期（行状态与 410/404/403 终态）不发请求、
 * 写入失败给 Failed 并清临时文件、非法文件 ID 直接拒绝。
 */
class MediaGallerySaverTest {

    @get:Rule
    val tmp = TemporaryFolder()

    /** 内存登记表：只覆盖本测试用到的读写 */
    private class FakeMediaCacheStore : MediaCacheStore {
        val rows = linkedMapOf<String, CachedMediaEntity>()

        override suspend fun putMedia(rows: List<CachedMediaEntity>) {
            rows.forEach { this.rows[it.fileId] = it }
        }

        override suspend fun mediaById(fileId: String): CachedMediaEntity? = rows[fileId]

        override suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity> =
            fileIds.mapNotNull { rows[it] }

        override suspend fun allMedia(): List<CachedMediaEntity> = rows.values.toList()

        override fun observeAll(): Flow<List<MediaRenderRow>> =
            flowOf(rows.values.map { MediaRenderRow(it.fileId, it.status, it.path) })

        override fun observeUsage(): Flow<com.poachedegg.agentmate.data.media.MediaUsage> =
            flowOf(com.poachedegg.agentmate.data.media.MediaUsage(0, 0L))

        override suspend fun touch(fileId: String, accessAtMs: Long) = Unit

        override suspend fun deleteByFileIds(fileIds: List<String>) {
            fileIds.forEach { rows.remove(it) }
        }

        override suspend fun clearAll() = rows.clear()
    }

    /** 下载器桩：按 fileId 给行为（内容 / 各种终态错误 / 网络失败） */
    private class FakeDownloader(
        private val behaviors: Map<String, FakeBehavior>,
    ) : MediaDownloader {
        val opened = mutableListOf<String>()

        sealed interface FakeBehavior

        data class Bytes(val content: String) : FakeBehavior

        data object Gone : FakeBehavior

        data object NotFound : FakeBehavior

        data object Forbidden : FakeBehavior

        data object NetworkError : FakeBehavior

        override suspend fun open(fileId: String): MediaDownload {
            opened += fileId
            return when (val behavior = behaviors[fileId] ?: Bytes("data-$fileId")) {
                is Bytes -> MediaDownload(
                    ByteArrayInputStream(behavior.content.toByteArray()),
                    behavior.content.length.toLong(),
                )
                Gone -> throw ApiException(businessCode = 11309, message = "文件已过期", httpStatus = 410)
                NotFound -> throw ApiException(businessCode = 10004, message = "不存在或无权", httpStatus = 404)
                Forbidden -> throw ApiException(businessCode = 10004, message = "无权访问", httpStatus = 403)
                NetworkError -> throw IOException("网络中断")
            }
        }
    }

    /** 相册写入桩：记录入参（内容在写入时捕获，临时文件随后会被清理）、可注入失败 */
    private class FakeGalleryWriter(
        var error: Exception? = null,
    ) : GalleryWriter {
        val written = mutableListOf<Written>()
        var cleanupPendingCalls = 0
        var resultName = "final.png"

        data class Written(
            val source: File,
            val kind: MediaKind,
            val mime: String?,
            val requestedName: String?,
            val content: String?,
        )

        override suspend fun write(source: File, kind: MediaKind, mime: String?, requestedName: String?): String {
            error?.let { throw it }
            written += Written(source, kind, mime, requestedName, source.takeIf { it.exists() }?.readText())
            return resultName
        }

        override suspend fun cleanupPendingEntries() {
            cleanupPendingCalls += 1
        }
    }

    private fun readyRow(fileId: String, path: String?) = CachedMediaEntity(
        fileId = fileId,
        kind = MediaKind.IMAGE.wire,
        path = path,
        mime = "image/png",
        sizeBytes = 3L,
        status = READY,
        errorMessage = null,
        attemptCount = 0,
        lastAccessAtMs = 1L,
        createdAtMs = 1L,
        updatedAtMs = 1L,
    )

    private fun rowOf(fileId: String, status: String) = CachedMediaEntity(
        fileId = fileId,
        kind = MediaKind.IMAGE.wire,
        path = null,
        mime = "image/png",
        sizeBytes = 0L,
        status = status,
        errorMessage = null,
        attemptCount = 0,
        lastAccessAtMs = 1L,
        createdAtMs = 1L,
        updatedAtMs = 1L,
    )

    private lateinit var lastTempDir: File

    private fun newSaver(
        store: FakeMediaCacheStore,
        downloader: MediaDownloader,
        writer: GalleryWriter,
    ): MediaGallerySaver = MediaGallerySaverImpl(
        tempDir = tmp.newFolder("gallery-${UUID.randomUUID()}").also { lastTempDir = it },
        mediaCacheStore = store,
        downloader = downloader,
        galleryWriter = writer,
    )

    @Test
    fun `本地已有文件直接写入相册，不发起下载也不删本地文件`() = runTest {
        val store = FakeMediaCacheStore()
        val localFile = tmp.newFile("local.png").apply { writeText("abc") }
        store.rows[FILE] = readyRow(FILE, localFile.absolutePath)
        val downloader = FakeDownloader(emptyMap())
        val writer = FakeGalleryWriter()
        val saver = newSaver(store, downloader, writer)

        val result = saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", "截图.png")

        assertEquals(GallerySaveResult.Saved("final.png"), result)
        assertEquals(1, writer.written.size)
        assertEquals(localFile.absolutePath, writer.written.single().source.absolutePath)
        assertEquals("截图.png", writer.written.single().requestedName)
        assertTrue(downloader.opened.isEmpty())
        assertTrue(localFile.exists())
    }

    @Test
    fun `ready 行的文件丢了走临时下载，写入后临时文件清理`() = runTest {
        val store = FakeMediaCacheStore()
        store.rows[FILE] = readyRow(FILE, path = tmp.root.resolve("missing.png").absolutePath)
        val downloader = FakeDownloader(mapOf(FILE to FakeDownloader.Bytes("cloud-bytes")))
        val writer = FakeGalleryWriter()
        val saver = newSaver(store, downloader, writer)

        val result = saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null)

        assertTrue(result is GallerySaveResult.Saved)
        assertEquals(listOf(FILE), downloader.opened)
        val written = writer.written.single()
        assertEquals("cloud-bytes", written.content)
        assertFalse(written.source.exists())
    }

    @Test
    fun `没有登记行也能临时下载后写入相册`() = runTest {
        val store = FakeMediaCacheStore()
        val downloader = FakeDownloader(emptyMap())
        val writer = FakeGalleryWriter()
        val saver = newSaver(store, downloader, writer)

        val result = saver.saveToGallery(FILE, MediaKind.VIDEO, "video/mp4", "clip.mp4")

        assertTrue(result is GallerySaveResult.Saved)
        assertEquals(listOf(FILE), downloader.opened)
        assertEquals(MediaKind.VIDEO, writer.written.single().kind)
        assertFalse(writer.written.single().source.exists())
    }

    @Test
    fun `登记行已过期直接给过期结论不发请求`() = runTest {
        val store = FakeMediaCacheStore()
        store.rows[FILE] = rowOf(FILE, CachedMediaStatus.EXPIRED)
        val downloader = FakeDownloader(emptyMap())
        val writer = FakeGalleryWriter()
        val saver = newSaver(store, downloader, writer)

        val result = saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null)

        assertEquals(GallerySaveResult.Expired, result)
        assertTrue(downloader.opened.isEmpty())
        assertTrue(writer.written.isEmpty())
    }

    @Test
    fun `下载遇 410 终态给过期结论`() = runTest {
        val store = FakeMediaCacheStore()
        val downloader = FakeDownloader(mapOf(FILE to FakeDownloader.Gone))
        val saver = newSaver(store, downloader, FakeGalleryWriter())

        val result = saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null)

        assertEquals(GallerySaveResult.Expired, result)
    }

    @Test
    fun `404 与 403 终态等同过期`() = runTest {
        val store = FakeMediaCacheStore()
        val writer = FakeGalleryWriter()
        val saver = newSaver(
            store,
            FakeDownloader(mapOf(FILE to FakeDownloader.NotFound)),
            writer,
        )
        val saver403 = newSaver(
            store,
            FakeDownloader(mapOf(FILE to FakeDownloader.Forbidden)),
            writer,
        )

        assertEquals(GallerySaveResult.Expired, saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null))
        assertEquals(GallerySaveResult.Expired, saver403.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null))
    }

    @Test
    fun `网络失败给失败结论并带原因`() = runTest {
        val store = FakeMediaCacheStore()
        val downloader = FakeDownloader(mapOf(FILE to FakeDownloader.NetworkError))
        val saver = newSaver(store, downloader, FakeGalleryWriter())

        val result = saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null)

        val failed = result as GallerySaveResult.Failed
        assertTrue(failed.message?.contains("网络") == true)
    }

    @Test
    fun `相册写入失败给失败结论且临时目录清空`() = runTest {
        val store = FakeMediaCacheStore()
        val writer = FakeGalleryWriter().apply { error = IOException("相册写入被拒") }
        val saver = newSaver(store, FakeDownloader(emptyMap()), writer)

        val result = saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null)

        assertTrue(result is GallerySaveResult.Failed)
        assertTrue(writer.written.isEmpty())
        // 临时目录里不残留任何文件（含改名后的整份副本与 .part 残片）
        assertTrue(lastTempDir.listFiles().isNullOrEmpty())
    }

    @Test
    fun `保存流程被取消也清空临时目录后再抛出`() = runTest {
        val store = FakeMediaCacheStore()
        val writer = FakeGalleryWriter().apply { error = java.util.concurrent.CancellationException("调用方取消") }
        val saver = newSaver(store, FakeDownloader(emptyMap()), writer)

        try {
            saver.saveToGallery(FILE, MediaKind.IMAGE, "image/png", null)
            org.junit.Assert.fail("取消应向上抛出")
        } catch (expected: java.util.concurrent.CancellationException) {
            // 预期路径
        }
        // 临时副本不在了：写相册被取消时不能把下载副本留在 cacheDir 里无人清
        assertTrue(lastTempDir.listFiles().isNullOrEmpty())
    }

    @Test
    fun `cleanupPending 委托给相册写入器`() = runTest {
        val store = FakeMediaCacheStore()
        val writer = FakeGalleryWriter()
        val saver = newSaver(store, FakeDownloader(emptyMap()), writer)

        saver.cleanupPending()

        assertEquals(1, writer.cleanupPendingCalls)
    }

    @Test
    fun `非法文件 ID 直接拒绝不触发下载`() = runTest {
        val store = FakeMediaCacheStore()
        val downloader = FakeDownloader(emptyMap())
        val saver = newSaver(store, downloader, FakeGalleryWriter())

        val result = saver.saveToGallery("../etc/passwd", MediaKind.IMAGE, "image/png", null)

        assertTrue(result is GallerySaveResult.Failed)
        assertTrue(downloader.opened.isEmpty())
    }

    private companion object {
        val FILE = UUID.randomUUID().toString()
    }
}

/** 展示名纯函数的固化测试：原始名沿用与清洗、回退名、冲突加序号 */
class GalleryDisplayNameTest {

    @Test
    fun `有原始文件名就沿用，扩展名一律以 MIME 为准`() {
        // 扩展名与 MIME 一致：原样沿用
        assertEquals("照片.jpg", galleryDisplayName("照片.jpg", MediaKind.IMAGE, "image/jpeg", nowMs = 0L))
        // 扩展名与 MIME 不一致：换成 MIME 对应的扩展名（系统按扩展名认图片 / 视频）
        assertEquals("我的截图.jpg", galleryDisplayName("我的截图.png", MediaKind.IMAGE, "image/jpeg", nowMs = 0L))
    }

    @Test
    fun `清洗后没有可用词干的名字回退成时间戳名`() {
        // 点开头的隐藏名剥掉扩展名后词干为空：不可用，走回退
        val name = galleryDisplayName(".hidden", MediaKind.IMAGE, "image/jpeg", nowMs = 1_791_734_400_000L)
        assertTrue(name.startsWith("AgentMate_"))
    }

    @Test
    fun `原始名的路径分量被剥掉`() {
        val name = galleryDisplayName("..\\..\\evil/照片.jpg", MediaKind.IMAGE, "image/jpeg", nowMs = 0L)
        assertEquals("照片.jpg", name)
    }

    @Test
    fun `原始名里的非法字符换成下划线`() {
        val name = galleryDisplayName("a:b*c?.jpg", MediaKind.IMAGE, "image/jpeg", nowMs = 0L)
        assertEquals("a_b_c_.jpg", name)
    }

    @Test
    fun `原始名缺扩展名按 MIME 补`() {
        assertEquals("photo.jpg", galleryDisplayName("photo", MediaKind.IMAGE, "image/jpeg", 0L))
        assertEquals("clip.mp4", galleryDisplayName("clip", MediaKind.VIDEO, "video/mp4", 0L))
        // 残缺的「名字以点结尾」同样按缺扩展名处理
        assertEquals("photo.jpg", galleryDisplayName("photo.", MediaKind.IMAGE, "image/jpeg", 0L))
    }

    @Test
    fun `没有原始名回退成 AgentMate_时间戳加扩展名`() {
        // 只验形状（AgentMate_yyyyMMdd_HHmmss.ext），具体时刻随本地时区落位
        val name = galleryDisplayName(null, MediaKind.VIDEO, "video/mp4", nowMs = 1_791_734_400_000L)
        assertTrue(name.startsWith("AgentMate_"))
        assertTrue(name.endsWith(".mp4"))
        assertTrue(Regex("^AgentMate_\\d{8}_\\d{6}\\.mp4$").matches(name))
    }

    @Test
    fun `未知或缺失的 MIME 按媒体类型给兜底扩展名`() {
        assertEquals("a.jpg", galleryDisplayName("a", MediaKind.IMAGE, "weird/thing", 0L))
        assertEquals("a.mp4", galleryDisplayName("a", MediaKind.VIDEO, null, 0L))
        assertEquals("a.png", galleryDisplayName("a", MediaKind.IMAGE, "IMAGE/PNG", 0L))
    }

    @Test
    fun `表外未知 MIME 保留原始扩展名不改名`() {
        // image/avif 不在已知表里：photo.avif 保持 .avif，不再被强改成 .jpg
        assertEquals("photo.avif", galleryDisplayName("photo.avif", MediaKind.IMAGE, "image/avif", 0L))
        assertEquals("clip.mkv", galleryDisplayName("clip.mkv", MediaKind.VIDEO, "video/x-matroska", 0L))
        // 未知 MIME 且原名没有扩展名：才按媒体类型兜底
        assertEquals("photo.jpg", galleryDisplayName("photo", MediaKind.IMAGE, "image/avif", 0L))
    }

    @Test
    fun `备选名在扩展名前插序号，无扩展名则接在末尾`() {
        assertEquals("photo (1).jpg", indexedGalleryName("photo.jpg", 1))
        assertEquals("photo (12).jpg", indexedGalleryName("photo.jpg", 12))
        assertEquals("noext (3)", indexedGalleryName("noext", 3))
    }

    @Test
    fun `冲突名自动找空位，保证不覆盖别人已有的文件`() {
        assertEquals("photo.jpg", uniqueGalleryName("photo.jpg", taken = setOf("other.jpg")))
        assertEquals("photo (1).jpg", uniqueGalleryName("photo.jpg", taken = setOf("photo.jpg")))
        assertEquals(
            "photo (2).jpg",
            uniqueGalleryName("photo.jpg", taken = setOf("photo.jpg", "photo (1).jpg")),
        )
    }
}
