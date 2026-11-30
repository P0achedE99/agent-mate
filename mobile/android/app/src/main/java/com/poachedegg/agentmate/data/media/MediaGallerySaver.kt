package com.poachedegg.agentmate.data.media

import android.content.ContentValues
import android.content.Context
import android.media.MediaScannerConnection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import com.poachedegg.agentmate.data.local.cache.CachedMediaStatus
import com.poachedegg.agentmate.data.local.cache.MediaCacheStore
import com.poachedegg.agentmate.data.remote.ApiException
import dagger.Binds
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import javax.inject.Inject
import javax.inject.Singleton
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * 长按「保存到相册」的编排：本地已有（ready）直接写相册；本地没有就经内容
 * 接口临时下载（写到 cacheDir 的临时目录，不进自动保存的状态机、不碰
 * cached_media 行，与后台下载互不干扰）；过期（行状态 expired 或 410/11309/
 * 404/403 终态）与失败各自收口成结果，界面据此给中文提示。写入相册的是独立
 * 副本：之后清空缓存或登出清理本地媒体都不影响相册里的文件。
 */
interface MediaGallerySaver {

    /** 取到文件内容并写入系统相册；结果由界面映射提示文案 */
    suspend fun saveToGallery(
        fileId: String,
        kind: MediaKind,
        mime: String?,
        originalName: String?,
    ): GallerySaveResult

    /** 清理本应用遗留在相册里的待定（IS_PENDING）条目；启动对账时调用 */
    suspend fun cleanupPending()
}

/** 兜底空实现：手工构造（既有单测默认参数）的调用方兜底 */
object NoopMediaGallerySaver : MediaGallerySaver {
    override suspend fun saveToGallery(
        fileId: String,
        kind: MediaKind,
        mime: String?,
        originalName: String?,
    ): GallerySaveResult = GallerySaveResult.Failed()

    override suspend fun cleanupPending() = Unit
}

/** 保存到相册的收口结果（纯数据，界面据此弹提示；不含 Android 类型，JVM 可测） */
sealed interface GallerySaveResult {
    /** 写入成功，[displayName] 是最终落相册的展示名 */
    data class Saved(val displayName: String) : GallerySaveResult

    /** 云端已过期或拿不到（410/11309/404/403 终态） */
    data object Expired : GallerySaveResult

    /** 其他失败；[message] 尽量带后端 / 系统的中文说明，可能为空 */
    data class Failed(val message: String? = null) : GallerySaveResult
}

/** 展示名生成的纯函数（生产与 JVM 单测共用） */

/** 相册里的 AgentMate 子目录（图片 Pictures/AgentMate、视频 Movies/AgentMate） */
const val GALLERY_IMAGE_DIR = "Pictures/AgentMate"
const val GALLERY_VIDEO_DIR = "Movies/AgentMate"
const val GALLERY_SUBDIR = "AgentMate"

/** 保存到相册的临时下载目录（cacheDir 下，写入相册后即删） */
const val GALLERY_TEMP_DIR = "gallery_export"

/** 文件名里不允许出现的字符（Windows 风格黑名单，Android 同样会拒）：一律换成下划线 */
private val ILLEGAL_NAME_CHARS = Regex("[\\\\/:*?\"<>|]")

/** 已知 MIME → 扩展名；表外的 MIME 返回 null（展示名保留原始扩展名，见 galleryDisplayName） */
private val MIME_EXTENSIONS = mapOf(
    "image/jpeg" to ".jpg",
    "image/png" to ".png",
    "image/webp" to ".webp",
    "image/gif" to ".gif",
    "image/heic" to ".heic",
    "video/mp4" to ".mp4",
    "video/webm" to ".webm",
    "video/3gpp" to ".3gp",
    "video/quicktime" to ".mov",
)

/** [mime] 对应的扩展名；没给或表外未知 MIME 返回 null */
private fun knownGalleryExtension(mime: String?): String? {
    val normalized = mime?.trim()?.lowercase()?.substringBefore(';')
    return MIME_EXTENSIONS[normalized]
}

/** 未知 MIME 且原名没有可用扩展名时的兜底（图片 .jpg、视频 .mp4） */
private fun fallbackGalleryExtension(kind: MediaKind): String =
    if (kind == MediaKind.VIDEO) ".mp4" else ".jpg"

/**
 * 相册展示名：有原始文件名就清洗后沿用（带路径分量则取末段，非法字符换成
 * 下划线）。扩展名口径：已知 MIME 以 MIME 为准（缺则补、与 MIME 不一致的
 * 也替换掉——系统按扩展名认图片 / 视频，错扩展名会导致相册里打不开）；表外
 * 未知 MIME 保留原始扩展名（如 image/avif 的 photo.avif 保持 .avif），原名
 * 没有扩展名才按媒体类型兜底。清洗后没有可用词干（点开头的隐藏名等）就
 * 回退成 AgentMate_日期时间.扩展名。
 */
fun galleryDisplayName(originalName: String?, kind: MediaKind, mime: String?, nowMs: Long): String {
    val fallback = "AgentMate_${SimpleDateFormat("yyyyMMdd_HHmmss", Locale.US).format(Date(nowMs))}" +
        fallbackGalleryExtension(kind)
    val cleaned = originalName?.trim()
        ?.substringAfterLast('/')
        ?.substringAfterLast('\\')
        ?.replace(ILLEGAL_NAME_CHARS, "_")
        ?.trimEnd('.')
        ?.takeIf { it.isNotBlank() && it != "_" }
        ?: return fallback
    // 词干为空（如 .hidden）说明原名不可用，走回退
    val stem = cleaned.substringBeforeLast('.', missingDelimiterValue = cleaned)
    if (stem.isBlank()) return fallback
    val ext = knownGalleryExtension(mime)
        ?: cleaned.substringAfterLast('.', "").takeIf { it.isNotBlank() }?.let { ".$it" }
        ?: fallbackGalleryExtension(kind)
    return "$stem$ext"
}

/** 第 index 个备选名（index ≥ 1）：在扩展名前插「 (n)」，无扩展名则接在末尾 */
fun indexedGalleryName(baseName: String, index: Int): String {
    val dot = baseName.lastIndexOf('.')
    return if (dot <= 0) "$baseName ($index)" else "${baseName.substring(0, dot)} ($index)${baseName.substring(dot)}"
}

/** 与已有名字集合冲突时自动加序号，保证不覆盖别人已有的文件 */
fun uniqueGalleryName(baseName: String, taken: Set<String>): String {
    if (baseName !in taken) return baseName
    var index = 1
    while (indexedGalleryName(baseName, index) in taken) index++
    return indexedGalleryName(baseName, index)
}

/**
 * 相册写入抽象：把本地文件作为独立副本写进系统相册，返回最终展示名。
 * 生产实现走 MediaStore（API 29+ 免权限）；接口化是为了把 MediaStore 交互
 * 挡在 JVM 单测之外，编排逻辑用假件测。
 */
interface GalleryWriter {

    suspend fun write(source: File, kind: MediaKind, mime: String?, requestedName: String?): String

    /** 清理本应用遗留在相册里的待定（IS_PENDING=1）条目；启动对账时调用 */
    suspend fun cleanupPendingEntries()
}

/** 兜底空实现：无 MediaStore 的场合（JVM 单测等）用 */
object NoopGalleryWriter : GalleryWriter {
    override suspend fun write(source: File, kind: MediaKind, mime: String?, requestedName: String?): String =
        requestedName ?: "agentmate"

    override suspend fun cleanupPendingEntries() = Unit
}

/** 生产实现：MediaStore 插入公共媒体集合，图片落 Pictures/AgentMate、视频落 Movies/AgentMate */
@Singleton
class MediaStoreGalleryWriter @Inject constructor(
    @ApplicationContext private val context: Context,
) : GalleryWriter {

    override suspend fun write(source: File, kind: MediaKind, mime: String?, requestedName: String?): String =
        withContext(Dispatchers.IO) {
            val resolver = context.contentResolver
            val isVideo = kind == MediaKind.VIDEO
            val resolvedMime = mime?.trim()?.takeIf { it.isNotEmpty() }
                ?: if (isVideo) "video/mp4" else "image/jpeg"
            val baseName = galleryDisplayName(requestedName, kind, resolvedMime, System.currentTimeMillis())

            @Suppress("DEPRECATION") // DATA 与老集合常量在 API 26~28 是唯一写法，29+ 的弃用提示可忽略
            val collection: Uri
            val displayName: String
            val values = ContentValues()
            values.put(MediaStore.MediaColumns.MIME_TYPE, resolvedMime)
            var legacyPath: String? = null
            if (Build.VERSION.SDK_INT >= 29) {
                // Android 10+ 免权限：RELATIVE_PATH 指定子目录；先查重避免覆盖同名文件
                collection = if (isVideo) {
                    MediaStore.Video.Media.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY)
                } else {
                    MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY)
                }
                val relativePath = if (isVideo) GALLERY_VIDEO_DIR else GALLERY_IMAGE_DIR
                displayName = uniqueGalleryName(baseName, queryTakenNames(resolver, isVideo, relativePath))
                values.put(MediaStore.MediaColumns.DISPLAY_NAME, displayName)
                values.put(MediaStore.MediaColumns.RELATIVE_PATH, relativePath)
                values.put(MediaStore.MediaColumns.IS_PENDING, 1)
            } else {
                // Android 9 及以下：界面已申请到写存储权限；路径自选，按文件存在性避开重名
                collection = if (isVideo) MediaStore.Video.Media.EXTERNAL_CONTENT_URI
                else MediaStore.Images.Media.EXTERNAL_CONTENT_URI
                val target = uniqueLegacyTarget(baseName, isVideo)
                displayName = target.name
                legacyPath = target.absolutePath
                values.put(MediaStore.MediaColumns.DISPLAY_NAME, displayName)
                values.put(MediaStore.MediaColumns.DATA, legacyPath)
            }
            val uri = resolver.insert(collection, values) ?: throw IOException("系统拒绝了相册写入")
            try {
                resolver.openOutputStream(uri)?.use { output ->
                    source.inputStream().use { input -> input.copyTo(output) }
                } ?: throw IOException("相册写入流打开失败")
            } catch (e: Throwable) {
                // 半截记录不留在相册里（IS_PENDING 未清的残行会一直占名字）
                runCatching { resolver.delete(uri, null, null) }
                throw e
            }
            if (Build.VERSION.SDK_INT >= 29) {
                // 收尾失败（返回 0 行）条目会永久停在 IS_PENDING，相册里永远不可见：
                // 与写流失败同一处理——删行报失败，让用户看到「保存到相册失败」
                val done = ContentValues()
                done.put(MediaStore.MediaColumns.IS_PENDING, 0)
                if (resolver.update(uri, done, null, null) <= 0) {
                    runCatching { resolver.delete(uri, null, null) }
                    throw IOException("相册条目收尾失败")
                }
            } else {
                // Android 9 及以下不走 MediaStore 的扫描机制：写完主动触发媒体扫描，
                // 否则相册 App 要等系统慢扫描后才看得到文件
                MediaScannerConnection.scanFile(context, arrayOf(legacyPath), arrayOf(resolvedMime), null)
            }
            displayName
        }

    /**
     * 清理本应用遗留的 IS_PENDING=1 条目：写流中途被杀会留下永久待定的残行，
     * 相册里不可见还占着名字。IS_PENDING 条目对本应用之外不可见，查得到的就是
     * 自己的，删除不会误伤别人（老系统无 IS_PENDING 概念，跳过）
     */
    override suspend fun cleanupPendingEntries() {
        if (Build.VERSION.SDK_INT < 29) return
        withContext(Dispatchers.IO) {
            runCatching {
                val resolver = context.contentResolver
                val collections = listOf(
                    MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY),
                    MediaStore.Video.Media.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY),
                )
                for (collection in collections) {
                    resolver.query(
                        collection,
                        arrayOf(MediaStore.MediaColumns._ID),
                        "${MediaStore.MediaColumns.IS_PENDING} = 1",
                        null,
                        null,
                    )?.use { cursor ->
                        val idColumn = cursor.getColumnIndexOrThrow(MediaStore.MediaColumns._ID)
                        while (cursor.moveToNext()) {
                            val rowUri = Uri.withAppendedPath(
                                collection,
                                cursor.getLong(idColumn).toString(),
                            )
                            runCatching { resolver.delete(rowUri, null, null) }
                        }
                    }
                }
            }
        }
    }

    /** API 29+：查出 AgentMate 子目录里已有的展示名（查询失败按空集处理，交给系统去重） */
    @androidx.annotation.RequiresApi(29)
    private fun queryTakenNames(resolver: android.content.ContentResolver, isVideo: Boolean, relativePath: String): Set<String> {
        val taken = mutableSetOf<String>()
        val collection = if (isVideo) {
            MediaStore.Video.Media.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY)
        } else {
            MediaStore.Images.Media.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY)
        }
        runCatching {
            resolver.query(
                collection,
                arrayOf(MediaStore.MediaColumns.DISPLAY_NAME),
                "${MediaStore.MediaColumns.RELATIVE_PATH} = ?",
                arrayOf("$relativePath/"),
                null,
            )?.use { cursor ->
                val column = cursor.getColumnIndexOrThrow(MediaStore.MediaColumns.DISPLAY_NAME)
                while (cursor.moveToNext()) {
                    cursor.getString(column)?.let { taken += it }
                }
            }
        }
        return taken
    }

    /** API 26~28：在公共目录的 AgentMate 子目录里挑一个不存在的文件路径 */
    private fun uniqueLegacyTarget(baseName: String, isVideo: Boolean): File {
        val publicDir = Environment.getExternalStoragePublicDirectory(
            if (isVideo) Environment.DIRECTORY_MOVIES else Environment.DIRECTORY_PICTURES,
        )
        val dir = File(publicDir, GALLERY_SUBDIR)
        if (!dir.isDirectory && !dir.mkdirs()) throw IOException("无法创建相册目录")
        var candidate = File(dir, baseName)
        var index = 1
        while (candidate.exists()) {
            candidate = File(dir, indexedGalleryName(baseName, index))
            index++
        }
        return candidate
    }
}

/** 生产编排：本地优先、临时下载兜底、写入相册后清临时文件 */
class MediaGallerySaverImpl internal constructor(
    /** 相册临时下载目录（cacheDir/gallery_export）；测试注入临时目录（仓库无 Robolectric） */
    private val tempDir: File,
    private val mediaCacheStore: MediaCacheStore,
    private val downloader: MediaDownloader,
    private val galleryWriter: GalleryWriter,
) : MediaGallerySaver {

    override suspend fun saveToGallery(
        fileId: String,
        kind: MediaKind,
        mime: String?,
        originalName: String?,
    ): GallerySaveResult {
        if (!MediaRepositoryImpl.isUuid(fileId)) return GallerySaveResult.Failed()
        // 登记行读不到时按「没有本地文件」继续（走临时下载），不让缓存故障阻断保存
        val row = try {
            mediaCacheStore.mediaById(fileId)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            null
        }
        // 服务端早已标记过期：本地也没有 ready 文件，直接给过期结论不发请求
        if (row?.status == CachedMediaStatus.EXPIRED) return GallerySaveResult.Expired
        val localFile = row?.takeIf { it.status == CachedMediaStatus.READY }
            ?.path?.takeIf { it.isNotBlank() }
            ?.let(::File)?.takeIf { it.exists() }
        val source: File
        var isTemp = false
        if (localFile != null) {
            source = localFile
        } else {
            try {
                source = downloadToTemp(fileId)
                isTemp = true
            } catch (e: CancellationException) {
                throw e
            } catch (e: ApiException) {
                // 与自动保存同一口径：410/11309 过期，404/10004、403 也是终态等同过期
                val expired = e.httpStatus == MediaRepositoryImpl.HTTP_GONE ||
                    e.businessCode == MediaRepositoryImpl.BUSINESS_EXPIRED ||
                    e.httpStatus == MediaRepositoryImpl.HTTP_NOT_FOUND ||
                    e.businessCode == MediaRepositoryImpl.BUSINESS_NOT_FOUND ||
                    e.httpStatus == MediaRepositoryImpl.HTTP_FORBIDDEN
                return if (expired) GallerySaveResult.Expired else GallerySaveResult.Failed(e.message)
            } catch (e: Exception) {
                return GallerySaveResult.Failed(e.message ?: "下载失败")
            }
        }
        return try {
            GallerySaveResult.Saved(galleryWriter.write(source, kind, mime, originalName))
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            GallerySaveResult.Failed(e.message)
        } finally {
            // 临时副本写完即删；本地 ready 文件不动（它还服务渲染与省流量）
            if (isTemp) runCatching { source.delete() }
        }
    }

    /** 下载到临时目录的 <fileId>（先写 .part、刷盘后原子改名），失败清残片 */
    private suspend fun downloadToTemp(fileId: String): File {
        val dir = tempDir
        val target = File(dir, fileId)
        val partial = File(dir, "$fileId${MediaRepositoryImpl.PART_SUFFIX}")
        try {
            withContext(Dispatchers.IO) {
                dir.mkdirs()
                val download = downloader.open(fileId)
                download.stream.use { input ->
                    FileOutputStream(partial).use { output ->
                        input.copyTo(output)
                        output.fd.sync()
                    }
                }
                if (target.exists()) target.delete()
                if (!partial.renameTo(target)) error("临时文件改名失败")
            }
            return target
        } catch (e: Throwable) {
            runCatching { partial.delete() }
            throw e
        }
    }

    override suspend fun cleanupPending() {
        galleryWriter.cleanupPendingEntries()
    }
}

/** Hilt 装配：随本文件自带注册（与 MediaBindingsModule 同一先例） */
@Module
@InstallIn(SingletonComponent::class)
abstract class MediaGalleryModule {

    @Binds
    abstract fun bindGalleryWriter(impl: MediaStoreGalleryWriter): GalleryWriter
}

@Module
@InstallIn(SingletonComponent::class)
object MediaGalleryProvidedModule {

    /** 临时目录在装配点定死为 cacheDir/gallery_export；仓库只认 File，JVM 单测注入临时目录 */
    @Provides
    @Singleton
    fun provideMediaGallerySaver(
        @ApplicationContext context: Context,
        mediaCacheStore: MediaCacheStore,
        downloader: MediaDownloader,
        galleryWriter: GalleryWriter,
    ): MediaGallerySaver = MediaGallerySaverImpl(
        tempDir = File(context.cacheDir, GALLERY_TEMP_DIR),
        mediaCacheStore = mediaCacheStore,
        downloader = downloader,
        galleryWriter = galleryWriter,
    )
}
