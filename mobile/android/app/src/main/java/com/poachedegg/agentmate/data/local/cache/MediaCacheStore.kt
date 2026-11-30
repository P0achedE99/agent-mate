package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.data.media.MediaUsage
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.map
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 本地媒体登记的门面：仓库层的读写都从这里走。接口化的目的与会话缓存同一套——
 * JVM 单测注入内存实现（仓库无 Robolectric），以及给无 Room 的场景一个
 * [NoopMediaCacheStore] 兜底。
 *
 * 读失败的处理是刻意的：mediaById / mediaByFileIds 读不到行会被当成「未登记」
 * 而覆盖重下，所以这两个读**抛出异常**交给仓库决定放弃；其余写（upsert /
 * 删除 / touch）失败静默——缓存只服务离线兜底与省流量，绝不能拖垮在线路径。
 */
interface MediaCacheStore {

    /** 写入（幂等覆盖）；容量淘汰由仓库层连文件一起收口，这里只管行 */
    suspend fun putMedia(rows: List<CachedMediaEntity>)

    /** 读失败抛异常（不吞）：调用方据此放弃登记，避免把 ready 行覆盖成 downloading */
    suspend fun mediaById(fileId: String): CachedMediaEntity?

    /** 读失败抛异常（不吞）；入参超长时分段查询（SQLite 绑定变量上限） */
    suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity>

    /** 全表行；失败返回空（淘汰 / 统计 / 对账宁可少做，不可误删） */
    suspend fun allMedia(): List<CachedMediaEntity>

    /** 渲染观察流（只投影状态与路径）：下载完成时界面据此切到本地文件 */
    fun observeAll(): Flow<List<MediaRenderRow>>

    /** 占用观察流（ready 的文件数与字节数）：后台下载完成 / 淘汰 / 清空时随之刷新 */
    fun observeUsage(): Flow<MediaUsage>

    /** 渲染本地文件时回填最近访问时间（容量淘汰按它保住最近在用的） */
    suspend fun touch(fileId: String, accessAtMs: Long)

    suspend fun deleteByFileIds(fileIds: List<String>)

    /** 登出 / 注销 / 设备被下线：整表清空（文件本体由仓库层一并删除） */
    suspend fun clearAll()
}

/** 兜底空实现：不写不读。用于手工构造（既有单测默认参数）等无 Room 场景 */
object NoopMediaCacheStore : MediaCacheStore {
    override suspend fun putMedia(rows: List<CachedMediaEntity>) = Unit
    override suspend fun mediaById(fileId: String): CachedMediaEntity? = null
    override suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity> = emptyList()
    override suspend fun allMedia(): List<CachedMediaEntity> = emptyList()
    override fun observeAll(): Flow<List<MediaRenderRow>> = flowOf(emptyList())
    override fun observeUsage(): Flow<MediaUsage> = flowOf(MediaUsage(0, 0L))
    override suspend fun touch(fileId: String, accessAtMs: Long) = Unit
    override suspend fun deleteByFileIds(fileIds: List<String>) = Unit
    override suspend fun clearAll() = Unit
}

/** 投影行 → 占用统计的纯映射（只算 ready；JVM 单测固化口径） */
fun mediaUsageOf(rows: List<MediaUsageRow>): MediaUsage {
    val ready = rows.filter { it.status == CachedMediaStatus.READY }
    return MediaUsage(fileCount = ready.size, totalBytes = ready.sumOf { it.sizeBytes })
}

/** Room 实现：只依赖 DAO（JVM 单测可用内存 DAO 直接构造） */
@Singleton
class RoomMediaCacheStore @Inject constructor(
    private val dao: MediaCacheDao,
) : MediaCacheStore {

    override suspend fun putMedia(rows: List<CachedMediaEntity>) {
        if (rows.isEmpty()) return
        runCatching { dao.upsertMedia(rows) }
    }

    override suspend fun mediaById(fileId: String): CachedMediaEntity? = dao.mediaById(fileId)

    override suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity> {
        if (fileIds.isEmpty()) return emptyList()
        // SQLite 变量上限（老版本 999）：按固定大小分段，合并结果
        val result = mutableListOf<CachedMediaEntity>()
        for (chunk in fileIds.chunked(BIND_CHUNK)) {
            result += dao.mediaByFileIds(chunk)
        }
        return result
    }

    override suspend fun allMedia(): List<CachedMediaEntity> =
        runCatching { dao.allMedia() }.getOrDefault(emptyList())

    override fun observeAll(): Flow<List<MediaRenderRow>> = dao.observeRenderRows()

    override fun observeUsage(): Flow<MediaUsage> = dao.observeUsageRows().map { mediaUsageOf(it) }

    override suspend fun touch(fileId: String, accessAtMs: Long) {
        runCatching { dao.touchMedia(fileId, accessAtMs) }
    }

    override suspend fun deleteByFileIds(fileIds: List<String>) {
        if (fileIds.isEmpty()) return
        runCatching {
            for (chunk in fileIds.chunked(BIND_CHUNK)) {
                dao.deleteMediaIds(chunk)
            }
        }
    }

    override suspend fun clearAll() {
        runCatching { dao.clearMedia() }
    }

    private companion object {
        /** IN 查询的分段大小：远低于最老系统的 999 绑定变量上限 */
        const val BIND_CHUNK = 500
    }
}
