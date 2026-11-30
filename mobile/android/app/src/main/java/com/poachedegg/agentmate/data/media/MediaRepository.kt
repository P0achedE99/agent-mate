package com.poachedegg.agentmate.data.media

import android.content.Context
import com.poachedegg.agentmate.data.local.cache.CachedMediaEntity
import com.poachedegg.agentmate.data.local.cache.CachedMediaStatus
import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.local.cache.MediaCacheStore
import com.poachedegg.agentmate.data.local.cache.MediaEviction
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.model.SyncEvent
import dagger.Binds
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong
import javax.inject.Inject
import javax.inject.Singleton
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json

/**
 * 本地媒体仓库（对话里图片 / 视频的自动保存）：登记、下载收口、淘汰、清理
 * 与占用统计。服务端媒体只保留 7 天，所以「收到即登记下载」；过期（410 /
 * 11309）与拿不到（404/10004、403）都是终态、不再重试。登出 / 注销 / 设备
 * 被下线清空本地媒体（先取消在途下载）；会话删除尽力删除该会话引用的文件。
 */
interface MediaRepository {

    /**
     * 登记要保存的媒体引用。已 ready / 正在下载 / 已过期 / 超上限（too_large）/
     * 被淘汰的墓碑（evicted）不重复入队；[retryFailed] 为 true 时（用户进入
     * 会话的刷新）failed 行允许重开一轮尝试，同步事件与启动扫描传 false（跳过
     * failed，避免无限重试）。服务端已标 expired 的直接登记 expired 状态行，
     * 不发下载。
     */
    suspend fun register(references: List<MediaReference>, retryFailed: Boolean)

    /** Worker 入口：实际下载一个文件并落盘；状态流转与重试计数在这里收口 */
    suspend fun saveNow(fileId: String, kind: MediaKind, mime: String?): MediaSaveOutcome

    /** 渲染观察流（只投影状态与路径）：对话页据此把图片 / 视频切到本地文件 */
    fun observeAll(): Flow<List<com.poachedegg.agentmate.data.local.cache.MediaRenderRow>>

    /** 占用观察流（ready 的文件数与字节数）：设置页的空间行随数据变化刷新 */
    fun observeUsage(): Flow<MediaUsage>

    /** 渲染本地文件时回填最近访问时间（节流：短时间内重复渲染不反复写表） */
    suspend fun markAccessed(fileId: String)

    /** 占用统计（ready 的文件数与字节数）的一次性读取 */
    suspend fun usage(): MediaUsage

    /** 登出 / 注销 / 设备被下线：取消在途下载、清空 media/ 目录与整张登记表 */
    suspend fun clearAll()

    /**
     * 设置页调整上限后立即按新上限淘汰（复用容量淘汰口径）：上限 ≤ 0 不动，
     * 淘汰只删文件、行留墓碑（evicted）。墓碑的恢复走 [restoreEvictedMedia]
     * 与下次进入会话的登记重评（too_large 同口径）。
     */
    suspend fun enforceCap()

    /**
     * 上调或取消上限后清除淘汰墓碑：被淘汰的行删除，下次进入会话的登记把
     * 它们当「从未登记」重新下载（调低上限不调用，避免重新陷入互挤重下）。
     */
    suspend fun restoreEvictedMedia()

    /**
     * 「视频仅在 Wi-Fi 下自动保存」开关变化：给排队中的视频任务换上新网络
     * 约束（KEEP 去重不更新约束，开关必须显式重排）；正在下载的不打断——
     * 中断只浪费已传字节，落盘结果不受约束影响。
     */
    suspend fun onVideoNetworkPreferenceChanged(videoUnmeteredOnly: Boolean)

    /** 会话被删除 / 清空：尽力删除该会话引用的本地文件 */
    suspend fun deleteForConversation(conversationId: String)

    /** 启动对账：清孤儿文件与残片、修复失效行、给丢失任务的下载行补挂任务 */
    suspend fun reconcile()

    /** 同步事件入口：新消息登记下载；会话删除清文件（与缓存写穿同一收集循环） */
    suspend fun onSyncEvent(event: SyncEvent)
}

/** 兜底空实现：给手工构造（既有单测默认参数）的调用方兜底 */
object NoopMediaRepository : MediaRepository {
    override suspend fun register(references: List<MediaReference>, retryFailed: Boolean) = Unit
    override suspend fun saveNow(fileId: String, kind: MediaKind, mime: String?): MediaSaveOutcome =
        MediaSaveOutcome.FAILED
    override fun observeAll(): Flow<List<com.poachedegg.agentmate.data.local.cache.MediaRenderRow>> =
        kotlinx.coroutines.flow.flowOf(emptyList())
    override fun observeUsage(): Flow<MediaUsage> = kotlinx.coroutines.flow.flowOf(MediaUsage(0, 0L))
    override suspend fun markAccessed(fileId: String) = Unit
    override suspend fun usage(): MediaUsage = MediaUsage(0, 0L)
    override suspend fun clearAll() = Unit
    override suspend fun enforceCap() = Unit
    override suspend fun restoreEvictedMedia() = Unit
    override suspend fun onVideoNetworkPreferenceChanged(videoUnmeteredOnly: Boolean) = Unit
    override suspend fun deleteForConversation(conversationId: String) = Unit
    override suspend fun reconcile() = Unit
    override suspend fun onSyncEvent(event: SyncEvent) = Unit
}

/** 一次打开的下载流：调用方用完关流 */
class MediaDownload(
    val stream: InputStream,
    /** Content-Length 字节数；服务端未给时为 -1，落盘后按实际文件大小记 */
    val contentLength: Long,
)

/** 下载通道抽象：Worker 链路的 JVM 单测注入桩（不连真实服务） */
interface MediaDownloader {

    /** 打开文件内容流；非 2xx 按错误包抛 [ApiException]（410/11309 = 已过期） */
    suspend fun open(fileId: String): MediaDownload
}

/** 生产实现：带鉴权客户端的 files/{id}/content 接口，disposition=attachment */
@Singleton
class FileApiMediaDownloader @Inject constructor(
    private val fileApi: FileApi,
    private val json: Json,
) : MediaDownloader {

    override suspend fun open(fileId: String): MediaDownload {
        val response = fileApi.downloadContent(fileId, DISPOSITION_ATTACHMENT)
        if (!response.isSuccessful) throw contentError(response)
        val body = response.body() ?: throw IOException("文件内容响应为空")
        return MediaDownload(body.byteStream(), body.contentLength())
    }

    /** 非 2xx：错误体仍是统一错误包形状，解析出业务码与中文说明（410/11309 = 已过期） */
    private suspend fun contentError(response: retrofit2.Response<okhttp3.ResponseBody>): ApiException {
        val parsed = withContext(Dispatchers.IO) {
            runCatching {
                val text = response.errorBody()?.string()
                if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
            }.getOrNull()
        }
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }

    private companion object {
        const val DISPOSITION_ATTACHMENT = "attachment"
    }
}

class MediaRepositoryImpl internal constructor(
    /** 应用私有媒体目录（filesDir/media，不进相册、不需要权限）；测试注入临时目录 */
    private val mediaDir: File,
    private val mediaCacheStore: MediaCacheStore,
    // 会话被删除 / 清空时，从缓存的消息载荷里找该会话引用的文件 ID（尽力而为）
    private val conversationCacheStore: ConversationCacheStore,
    private val settings: MediaSettingsRepository,
    private val scheduler: MediaSaveScheduler,
    private val downloader: MediaDownloader,
    /** 毫秒时钟（测试注入可控时钟） */
    private val clock: () -> Long = System::currentTimeMillis,
    /**
     * 长按保存到相册的临时下载目录（cacheDir/gallery_export）。进程在临时
     * 下载 / 写相册中途被杀会留下无人认领的残片，启动对账与清空都要清它；
     * 测试不关心时给 null（跳过清理）
     */
    private val galleryTempDir: File? = null,
) : MediaRepository {

    /** 渲染访问的节流表：fileId → 最近一次写库的时间（毫秒） */
    private val lastTouched = ConcurrentHashMap<String, Long>()

    /**
     * 清空代数：每次 clearAll 自增。saveNow 全程记着开始时的代数，收尾比对
     * 不一致就丢弃结果——堵住「任务恰好在入队到落盘之间登出，上一个账号的
     * 文件以 ready 留在设备上」的窗口。
     */
    private val generation = AtomicLong(0)

    /** 单测注入点：READY 行写库后、代数复核前的间隙回调（模拟清空竞态；生产恒 null） */
    internal var readyRowWrittenForTest: (suspend () -> Unit)? = null

    override suspend fun register(references: List<MediaReference>, retryFailed: Boolean) {
        // 文件 ID 直接当本地路径分量（纵深防御）：不是合法 UUID 的引用一律丢弃
        val distinct = references
            .filter { isUuid(it.fileId) }
            .distinctBy { it.fileId }
        if (distinct.isEmpty()) return
        val cap = settings.mediaCapBytes.first()
        val unmeteredOnly = settings.videoUnmeteredOnly.first()
        // 读表失败（Room 异常等）时 existing 取不到，宁可放弃本次登记，也绝不能
        // 把已 ready 的行误判成「未登记」覆盖成 downloading 造成全量重下
        val existing = try {
            mediaCacheStore.mediaByFileIds(distinct.map { it.fileId }).associateBy { it.fileId }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            return
        }
        val now = clock()
        val rows = mutableListOf<CachedMediaEntity>()
        val toEnqueue = mutableListOf<MediaReference>()
        // 墓碑恢复用的现有 ready 总量：惰性读一次。恢复的行先变 downloading（落盘
        // 才计入 ready），所以本次批量里恢复多个墓碑时彼此都按同一总量评估
        var readyTotalCache: Long? = null
        suspend fun readyTotalBytes(): Long {
            readyTotalCache?.let { return it }
            val total = mediaCacheStore.allMedia()
                .filter { it.status == CachedMediaStatus.READY }
                .sumOf { it.sizeBytes }
            readyTotalCache = total
            return total
        }
        for (ref in distinct) {
            val current = existing[ref.fileId]
            // 单文件超过容量上限：直接标终态不下载（否则下完即被淘汰，下次又重下）。
            // 声明大小缺失时退回登记行里记下的 Content-Length（下载期写回的）
            val declaredBytes = ref.sizeBytes
                ?: current?.sizeBytes?.takeIf { it > 0L }
                ?: 0L
            if (!ref.expired && cap > 0L && declaredBytes > cap) {
                if (current?.status != CachedMediaStatus.TOO_LARGE) {
                    // ready 行改判超限：本地文件一并删，不留不计入占用的孤儿
                    current?.path?.let { path -> deleteLocalFile(path) }
                    rows += statusRow(current, ref, CachedMediaStatus.TOO_LARGE, now)
                }
                continue
            }
            when {
                // 服务端已过期：能转就转 expired（ready 的本地文件保留，还能照常渲染）
                ref.expired -> when (current?.status) {
                    null, CachedMediaStatus.FAILED, CachedMediaStatus.DOWNLOADING ->
                        rows += statusRow(current, ref, CachedMediaStatus.EXPIRED, now)
                    else -> Unit
                }
                // 还没登记过：开一张 downloading 行并入队
                current == null -> {
                    rows += downloadingRow(ref, now)
                    toEnqueue += ref
                }
                // 已就绪 / 正在下载 / 已过期：不重复入队
                current.status == CachedMediaStatus.READY ||
                    current.status == CachedMediaStatus.DOWNLOADING ||
                    current.status == CachedMediaStatus.EXPIRED -> Unit
                // 被上限淘汰的墓碑：同步事件 / 启动扫描（retryFailed=false）一律不动，
                // 避免被同步循环反复重下。用户进入会话的登记（retryFailed=true）按需
                // 恢复：现有 ready 总量腾得出这个文件才清墓碑重新入队——空间够时不会
                // 白走流量（服务端只留 7 天）；两个大文件互挤的场景永远装不下，不会
                // 回到「互相挤掉又互相重下」的循环。装不下保持墓碑：界面走在线地址，
                // 长按保存仍可按需下载；上限上调 / 取消、清空、登出走墓碑整体清除
                current.status == CachedMediaStatus.EVICTED ->
                    if (retryFailed && !ref.expired) {
                        val tombstoneBytes = current.sizeBytes.takeIf { it > 0L } ?: 0L
                        if (cap <= 0L || readyTotalBytes() + tombstoneBytes <= cap) {
                            rows += downloadingRow(ref, now)
                            toEnqueue += ref
                        }
                    }
                // 之前超上限被跳过：走到这里说明新上限（可能已调高或取消）不再拦它，
                // 与 failed 同口径只在用户进入会话的登记时重开（retryFailed=false 的
                // 同步/启动路径不反复重置，避免 size 未知的超限文件被同步事件循环重下；
                // 声明大小缺失但记了 Content-Length 的在上方预判处直接拦回 too_large）
                current.status == CachedMediaStatus.TOO_LARGE ->
                    if (retryFailed && !ref.expired) {
                        rows += current.copy(
                            status = CachedMediaStatus.DOWNLOADING,
                            path = null,
                            sizeBytes = 0L,
                            errorMessage = null,
                            attemptCount = 0,
                            updatedAtMs = now,
                        )
                        toEnqueue += ref
                    }
                // 之前失败的：只在用户进入会话的刷新时重开一轮（计数清零），
                // 同步事件与启动扫描跳过——否则 failed 会被所有触发点无限重置
                current.status == CachedMediaStatus.FAILED ->
                    if (retryFailed && !ref.expired) {
                        rows += current.copy(
                            status = CachedMediaStatus.DOWNLOADING,
                            errorMessage = null,
                            attemptCount = 0,
                            updatedAtMs = now,
                        )
                        toEnqueue += ref
                    }
            }
        }
        if (rows.isNotEmpty()) mediaCacheStore.putMedia(rows)
        // 入队放在表写入之后：Worker 跑起来时行一定已存在（KEEP 去重不依赖它，但状态查询依赖）
        toEnqueue.forEach { scheduler.enqueue(it, unmeteredOnly) }
    }

    override suspend fun saveNow(fileId: String, kind: MediaKind, mime: String?): MediaSaveOutcome {
        if (!isUuid(fileId)) return MediaSaveOutcome.FAILED
        val gen = generation.get()
        val cap = settings.mediaCapBytes.first()
        val existing = try {
            mediaCacheStore.mediaById(fileId)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            return MediaSaveOutcome.FAILED
        }
        // 登记行不存在：不下载不写行（登记是唯一入口，Worker 直接触发说明行已被清掉）
        val row = existing ?: return MediaSaveOutcome.DISCARDED
        if (row.status == CachedMediaStatus.READY) return MediaSaveOutcome.SAVED
        if (row.status == CachedMediaStatus.EXPIRED) return MediaSaveOutcome.EXPIRED
        // too_large / failed / evicted 都不为 Worker 下载：evicted 是淘汰墓碑，
        // 排队中的陈旧任务不得把已淘汰的文件重新落盘（按需下载走相册保存路径）
        if (row.status == CachedMediaStatus.TOO_LARGE ||
            row.status == CachedMediaStatus.FAILED ||
            row.status == CachedMediaStatus.EVICTED
        ) {
            return MediaSaveOutcome.DISCARDED
        }
        // 下载开始前先按上限淘汰一次（腾空间；下载中的不计、不删）
        evictOverCap(cap)
        if (generation.get() != gen) return MediaSaveOutcome.DISCARDED
        return try {
            val downloaded = withContext(Dispatchers.IO) { downloadToMediaDir(fileId, cap) }
            val file = downloaded.file
            if (file == null) {
                // Content-Length 超上限：内容没下载，把长度记进行里（声明大小缺失的
                // 超限文件据此在登记预判被拦住，不再每次刷新重开一次请求）。
                // 清空恰落在下载完成与写行之间时不写行：不给上一个账号留无文件的残行
                if (generation.get() == gen) {
                    markTerminalStatus(fileId, row, CachedMediaStatus.TOO_LARGE, downloaded.contentLength)
                }
                MediaSaveOutcome.DISCARDED
            } else {
                // 写 READY 行前重读上限：下载途中调低上限时，新文件按收尾时的新上限
                // 淘汰与判超限（开始时读的旧上限只够做下载前的预判）。写行前同样校验
                // 清空代数（与下方异常分支同一口径）
                val finalCap = settings.mediaCapBytes.first()
                if (finalCap > 0L && downloaded.contentLength > finalCap) {
                    withContext(Dispatchers.IO) { runCatching { file.delete() } }
                    if (generation.get() == gen) {
                        markTerminalStatus(fileId, row, CachedMediaStatus.TOO_LARGE, downloaded.contentLength)
                    }
                    MediaSaveOutcome.DISCARDED
                } else {
                    // 改名之后复核：登记行仍是 downloading 且代数没变（登出清空中途放弃）。
                    // 不一致就删掉落盘文件并丢弃结果，绝不覆盖清理后的状态
                    val current = mediaCacheStore.mediaById(fileId)
                    if (generation.get() != gen || current?.status != CachedMediaStatus.DOWNLOADING) {
                        runCatching { file.delete() }
                        MediaSaveOutcome.DISCARDED
                    } else {
                        // 行写入后复核代数（见 writeReadyRow）：清空抢了先就不算保存成功
                        if (writeReadyRow(fileId, kind, mime, file, current, finalCap, gen)) {
                            MediaSaveOutcome.SAVED
                        } else {
                            MediaSaveOutcome.DISCARDED
                        }
                    }
                }
            }
        } catch (e: ApiException) {
            // 清空中途失败：不写任何状态行（不给已清空的上一个账号留下残行）
            if (generation.get() != gen) return MediaSaveOutcome.DISCARDED
            when {
                e.httpStatus == HTTP_GONE || e.businessCode == BUSINESS_EXPIRED ||
                    e.httpStatus == HTTP_NOT_FOUND || e.businessCode == BUSINESS_NOT_FOUND ||
                    e.httpStatus == HTTP_FORBIDDEN -> {
                    // 410/11309 过期、404/10004 不存在或无权、403：终态，等同过期
                    markTerminalStatus(fileId, row, CachedMediaStatus.EXPIRED)
                    MediaSaveOutcome.EXPIRED
                }
                else -> failOrRetry(fileId, row, e.message)
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // 清空中途失败：同上，丢弃而不写回 downloading 残行
            if (generation.get() != gen) return MediaSaveOutcome.DISCARDED
            // 网络类失败（IOException 等）：按可重试收口，次数上限在 failOrRetry 里判
            failOrRetry(fileId, row, e.message ?: "下载失败")
        }
    }

    override fun observeAll(): Flow<List<com.poachedegg.agentmate.data.local.cache.MediaRenderRow>> =
        mediaCacheStore.observeAll()

    override suspend fun markAccessed(fileId: String) {
        val now = clock()
        val last = lastTouched[fileId]
        if (last != null && now - last < TOUCH_THROTTLE_MS) return
        // put 的返回值是覆盖前的旧值：并发 touch 只有第一个（旧值久远的）会写库
        val prev = lastTouched.put(fileId, now)
        if (prev != null && now - prev < TOUCH_THROTTLE_MS) return
        mediaCacheStore.touch(fileId, now)
    }

    override fun observeUsage(): Flow<MediaUsage> = mediaCacheStore.observeUsage()

    override suspend fun usage(): MediaUsage {
        val ready = mediaCacheStore.allMedia().filter { it.status == CachedMediaStatus.READY }
        return MediaUsage(fileCount = ready.size, totalBytes = ready.sumOf { it.sizeBytes })
    }

    override suspend fun clearAll() {
        // 先取消在途与排队的下载、抬代数：登出后绝不能再为上一个账号写文件 / 建行
        scheduler.cancelAll()
        generation.incrementAndGet()
        lastTouched.clear()
        // 先清表再删目录：中途崩溃不会留下指向不存在文件的 ready 行（宁可重下，不可悬空）
        mediaCacheStore.clearAll()
        withContext(Dispatchers.IO) {
            runCatching { mediaDir.deleteRecursively() }
            // 相册导出的临时目录一并清掉：登出后上一个账号的残留不留在本机缓存
            runCatching { galleryTempDir?.deleteRecursively() }
        }
    }

    override suspend fun deleteForConversation(conversationId: String) {
        // 尽力而为：从缓存里的消息载荷找文件 ID；缓存被清过就无从查起，放弃
        val messages = conversationCacheStore.readMessages(conversationId, beforeId = null)?.messages ?: return
        deleteByFileIds(MediaReferenceExtractor.allReferencedFileIds(messages))
    }

    override suspend fun enforceCap() {
        // 上限每次现读：设置页写入偏好后立即调用，拿到的就是新值
        evictOverCap(settings.mediaCapBytes.first())
    }

    override suspend fun restoreEvictedMedia() {
        // 墓碑整体清除：这些行的本地文件早已随淘汰删除，行删掉后它们回到
        // 「从未登记」，下次进入会话的登记按新上限重新入队
        val tombstones = mediaCacheStore.allMedia()
            .filter { it.status == CachedMediaStatus.EVICTED }
            .map { it.fileId }
        mediaCacheStore.deleteByFileIds(tombstones)
    }

    override suspend fun onVideoNetworkPreferenceChanged(videoUnmeteredOnly: Boolean) {
        // 只重排视频任务（图片任何网络都下）。KEEP 去重不会更新既有任务的约束，
        // 开关变化必须显式重排：开「仅 Wi-Fi」后等在移动网络上的任务改挂 Wi-Fi
        // 约束；关掉后等 Wi-Fi 的任务立刻按任何网络开跑
        val rows = mediaCacheStore.allMedia().filter { it.status == CachedMediaStatus.DOWNLOADING }
        for (row in rows) {
            val kind = MediaKind.fromWire(row.kind) ?: continue
            if (kind != MediaKind.VIDEO) continue
            withContext(Dispatchers.IO) {
                runCatching {
                    scheduler.reenqueue(
                        MediaReference(
                            fileId = row.fileId,
                            kind = kind,
                            mime = row.mime,
                            sizeBytes = null,
                            expired = false,
                        ),
                        videoUnmeteredOnly,
                    )
                }
            }
        }
    }

    override suspend fun reconcile() {
        val all = mediaCacheStore.allMedia()
        val unmeteredOnly = settings.videoUnmeteredOnly.first()
        val now = clock()
        val referenced = mutableSetOf<String>()
        // 墓碑 / 终态行的同名残留（淘汰与判超限的删文件都是尽力而为）顺手清掉
        val leftoverIds = mutableListOf<String>()
        for (row in all) {
            when (row.status) {
                CachedMediaStatus.READY -> {
                    // path 失效（文件被手动清掉等）：行重置为未登记，让下一次登记重新下载
                    if (row.path == null || !File(row.path).exists()) {
                        mediaCacheStore.deleteByFileIds(listOf(row.fileId))
                    } else {
                        referenced += row.fileId
                    }
                }
                CachedMediaStatus.DOWNLOADING -> {
                    // KEEP 幂等：任务还在就原样返回，任务丢了（进程被杀清队）就补挂
                    referenced += row.fileId
                    runCatching {
                        scheduler.enqueue(
                            MediaReference(
                                fileId = row.fileId,
                                kind = MediaKind.fromWire(row.kind) ?: MediaKind.IMAGE,
                                mime = row.mime,
                                sizeBytes = null,
                                expired = false,
                            ),
                            unmeteredOnly,
                        )
                    }
                }
                else -> {
                    // 墓碑 / 终态行（expired / failed / too_large / evicted）都无本地文件；
                    // 行本身保留（墓碑区分「从未登记」、终态免重试），只有磁盘上的
                    // 同名残留（删文件失败留下的）要顺手清掉——不计占用又没人清
                    referenced += row.fileId
                    if (File(mediaDir, row.fileId).exists()) leftoverIds += row.fileId
                }
            }
        }
        withContext(Dispatchers.IO) {
            // 相册导出临时目录整体清空：进程在临时下载或写相册中途被杀时，
            // .part 与整份文件无人认领（正常路径写完即删，不依赖这里）
            runCatching { galleryTempDir?.deleteRecursively() }
            for (id in leftoverIds) {
                runCatching { File(mediaDir, id).delete() }
            }
            runCatching {
                for (file in mediaDir.listFiles() ?: emptyArray()) {
                    // 孤儿清理：没有登记行引用的文件与半成品残片一并删除
                    if (file.name.endsWith(PART_SUFFIX) || file.name !in referenced) {
                        file.delete()
                    }
                }
            }
        }
    }

    override suspend fun onSyncEvent(event: SyncEvent) {
        when (event) {
            is SyncEvent.MessageCreated -> registerMessage(event.message)
            is SyncEvent.MessageAppended -> registerMessage(event.message)
            is SyncEvent.MessageUpdated -> registerMessage(event.message)
            // 会话被删除 / 清空：删该会话引用的本地文件（尽力而为）
            is SyncEvent.ConversationUpdated ->
                if (event.action == ACTION_DELETED) deleteForConversation(event.conversationId)
            else -> Unit
        }
    }

    /** 同步事件路径的登记：不重试 failed 行（重试只留给用户进入会话的刷新） */
    private suspend fun registerMessage(message: com.poachedegg.agentmate.model.ChatMessage) {
        register(
            MediaReferenceExtractor.mediaReferences(message) +
                MediaReferenceExtractor.expiredMediaReferences(message),
            retryFailed = false,
        )
    }

    /**
     * 流式下载到 <fileId>.part、fsync 后原子改名；失败清残片。
     * Content-Length 超过上限时返回 [DownloadResult.file] = null（内容未下载，
     * [DownloadResult.contentLength] 仍带出响应头长度供登记预判复用）。整段跑在
     * 调用方的 IO 上下文里（Worker 默认在 Default 调度器，阻塞读写不能占它）。
     */
    private class DownloadResult(val file: File?, val contentLength: Long)

    private suspend fun downloadToMediaDir(fileId: String, capBytes: Long): DownloadResult {
        mediaDir.mkdirs()
        val target = File(mediaDir, fileId)
        val partial = File(mediaDir, "$fileId${PART_SUFFIX}")
        try {
            val download = downloader.open(fileId)
            download.stream.use { input ->
                // 上限预判发生在读内容之前：流式接口在响应头返回后即可中断，
                // 超限文件不必下载任何字节
                if (capBytes > 0L && download.contentLength > 0L && download.contentLength > capBytes) {
                    return DownloadResult(file = null, contentLength = download.contentLength)
                }
                FileOutputStream(partial).use { output ->
                    input.copyTo(output)
                    // 改名前 fsync：掉电 / 崩溃后不留半截但「看起来完整」的文件
                    output.fd.sync()
                }
            }
            if (target.exists()) target.delete()
            if (!partial.renameTo(target)) error("媒体文件改名失败")
            return DownloadResult(file = target, contentLength = download.contentLength)
        } catch (e: Throwable) {
            // 半成品不留在目录里（重试从零开始）
            runCatching { partial.delete() }
            throw e
        }
    }

    /**
     * 上限生效时按最近最少访问淘汰超限的 ready 文件：文件删掉、行留墓碑
     * （evicted，path 清空）——保留行以区分「从未登记」，上限不变时不再自动
     * 重下（否则两个大文件互相挤掉会每次进会话互相重下）；恢复走墓碑清除。
     */
    private suspend fun evictOverCap(capBytes: Long) {
        if (capBytes <= 0L) return
        val all = mediaCacheStore.allMedia()
        val toEvict = MediaEviction.fileIdsToDelete(all, capBytes)
        if (toEvict.isEmpty()) return
        val victims = try {
            mediaCacheStore.mediaByFileIds(toEvict)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // 读不到行就没法写墓碑：放弃本次（下次触发再淘汰）
            return
        }
        val now = clock()
        mediaCacheStore.putMedia(
            victims.map { victim ->
                victim.copy(
                    status = CachedMediaStatus.EVICTED,
                    path = null,
                    errorMessage = null,
                    updatedAtMs = now,
                )
            },
        )
        withContext(Dispatchers.IO) {
            victims.forEach { victim -> victim.path?.let { path -> deleteLocalFile(path) } }
        }
    }

    private suspend fun deleteByFileIds(fileIds: List<String>) {
        if (fileIds.isEmpty()) return
        val rows = try {
            mediaCacheStore.mediaByFileIds(fileIds)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // 读不到行就删不了文件：放弃本次（孤儿文件由启动对账兜底清理）
            return
        }
        withContext(Dispatchers.IO) {
            rows.forEach { row -> row.path?.let { path -> runCatching { File(path).delete() } } }
        }
        mediaCacheStore.deleteByFileIds(fileIds)
    }

    /** 删一个本地文件（尽力而为；IO 上下文） */
    private suspend fun deleteLocalFile(path: String) {
        withContext(Dispatchers.IO) { runCatching { File(path).delete() } }
    }

    /**
     * 落盘成功后的 ready 行写入 + 按现有全部行（含本文件）淘汰最近最少访问的。
     * [gen] 是本次下载开始时的清空代数：写完行再比对一次，堵住「行检查通过后、
     * 写入前恰逢 clearAll 清表删目录」的窗口——否则会留下指向已删文件的 ready 行。
     * 返回 false 表示行已因清空竞态撤回（调用方按 DISCARDED 收口）
     */
    private suspend fun writeReadyRow(
        fileId: String,
        kind: MediaKind,
        mime: String?,
        file: File,
        current: CachedMediaEntity,
        cap: Long,
        gen: Long,
    ): Boolean {
        val now = clock()
        mediaCacheStore.putMedia(
            listOf(
                CachedMediaEntity(
                    fileId = fileId,
                    kind = kind.wire,
                    path = file.absolutePath,
                    mime = mime,
                    sizeBytes = file.length(),
                    status = CachedMediaStatus.READY,
                    errorMessage = null,
                    attemptCount = current.attemptCount,
                    lastAccessAtMs = current.lastAccessAtMs,
                    createdAtMs = current.createdAtMs,
                    updatedAtMs = now,
                ),
            ),
        )
        // 单测注入点：模拟「清空落在行写入与代数复核之间」的窄竞态（生产为 null）
        readyRowWrittenForTest?.invoke()
        if (generation.get() != gen) {
            // 清空抢先完成：撤掉刚写的行与文件，不给上一个账号留悬空登记
            mediaCacheStore.deleteByFileIds(listOf(fileId))
            deleteLocalFile(file.absolutePath)
            return false
        }
        evictOverCap(cap)
        return true
    }

    /** 状态行写入（expired / too_large）：保留原行的登记时间，清掉路径；[sizeBytes] 记下载期拿到的长度（可为 0） */
    private suspend fun markTerminalStatus(
        fileId: String,
        existing: CachedMediaEntity,
        status: String,
        sizeBytes: Long = 0L,
    ) {
        mediaCacheStore.putMedia(
            listOf(
                existing.copy(
                    status = status,
                    path = null,
                    sizeBytes = sizeBytes,
                    errorMessage = null,
                    updatedAtMs = clock(),
                ),
            ),
        )
    }

    /** 一次失败：未达上限保持 downloading 让 WorkManager 退避重试；达上限标 failed */
    private suspend fun failOrRetry(
        fileId: String,
        existing: CachedMediaEntity,
        errorMessage: String?,
    ): MediaSaveOutcome {
        val attempts = existing.attemptCount + 1
        val terminal = attempts >= MAX_ATTEMPTS
        mediaCacheStore.putMedia(
            listOf(
                existing.copy(
                    status = if (terminal) CachedMediaStatus.FAILED else CachedMediaStatus.DOWNLOADING,
                    path = null,
                    sizeBytes = 0L,
                    errorMessage = errorMessage?.takeIf { it.isNotBlank() },
                    attemptCount = attempts,
                    updatedAtMs = clock(),
                ),
            ),
        )
        return if (terminal) MediaSaveOutcome.FAILED else MediaSaveOutcome.RETRY
    }

    /** 给一个可能不存在的旧行建状态行（expired / too_large 登记） */
    private fun statusRow(
        current: CachedMediaEntity?,
        ref: MediaReference,
        status: String,
        now: Long,
    ) = CachedMediaEntity(
        fileId = ref.fileId,
        kind = ref.kind.wire,
        path = null,
        mime = ref.mime,
        sizeBytes = 0L,
        status = status,
        errorMessage = null,
        attemptCount = current?.attemptCount ?: 0,
        lastAccessAtMs = current?.lastAccessAtMs ?: now,
        createdAtMs = current?.createdAtMs ?: now,
        updatedAtMs = now,
    )

    private fun downloadingRow(ref: MediaReference, now: Long) = CachedMediaEntity(
        fileId = ref.fileId,
        kind = ref.kind.wire,
        path = null,
        mime = ref.mime,
        sizeBytes = 0L,
        status = CachedMediaStatus.DOWNLOADING,
        errorMessage = null,
        attemptCount = 0,
        lastAccessAtMs = now,
        createdAtMs = now,
        updatedAtMs = now,
    )

    companion object {
        /** 应用私有媒体目录名（filesDir/media，不进相册、不需要权限） */
        const val MEDIA_DIR_NAME = "media"

        /** 原子改名的半成品后缀 */
        const val PART_SUFFIX = ".part"

        /** 下载失败的重试上限（含首次），超过标记 failed 不再退避 */
        const val MAX_ATTEMPTS = 5

        /** 渲染访问的写表节流窗口：窗口内的重复渲染不反复写表（避免全表观察流频繁重查） */
        const val TOUCH_THROTTLE_MS = 5 * 60 * 1000L

        /** 文件已过期 / 拿不到的 HTTP 状态与业务码（契约） */
        const val HTTP_GONE = 410
        const val BUSINESS_EXPIRED = 11309
        const val HTTP_NOT_FOUND = 404
        const val BUSINESS_NOT_FOUND = 10004
        const val HTTP_FORBIDDEN = 403

        /** 会话删除动作（契约 conversation.updated.action） */
        const val ACTION_DELETED = "deleted"

        /** 业务实体 ID 的形状（字符串形式 UUID）：路径分量用它做纵深防御 */
        val UUID_REGEX = Regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

        fun isUuid(value: String): Boolean = UUID_REGEX.matches(value)
    }
}

/** Hilt 装配：随本文件自带注册（与 VoiceDataModule 同一先例） */
@Module
@InstallIn(SingletonComponent::class)
abstract class MediaBindingsModule {

    @Binds
    abstract fun bindMediaDownloader(impl: FileApiMediaDownloader): MediaDownloader

    @Binds
    abstract fun bindMediaSaveScheduler(impl: com.poachedegg.agentmate.data.media.WorkManagerMediaSaveScheduler): MediaSaveScheduler
}

@Module
@InstallIn(SingletonComponent::class)
object MediaProvidedModule {

    /** 媒体目录在装配点定死为 filesDir/media；仓库只认 File，JVM 单测注入临时目录 */
    @Provides
    @Singleton
    fun provideMediaRepository(
        @ApplicationContext context: Context,
        mediaCacheStore: MediaCacheStore,
        conversationCacheStore: ConversationCacheStore,
        settings: MediaSettingsRepository,
        scheduler: MediaSaveScheduler,
        downloader: MediaDownloader,
    ): MediaRepository = MediaRepositoryImpl(
        mediaDir = File(context.filesDir, MediaRepositoryImpl.MEDIA_DIR_NAME),
        mediaCacheStore = mediaCacheStore,
        conversationCacheStore = conversationCacheStore,
        settings = settings,
        scheduler = scheduler,
        downloader = downloader,
        galleryTempDir = File(context.cacheDir, GALLERY_TEMP_DIR),
    )
}
