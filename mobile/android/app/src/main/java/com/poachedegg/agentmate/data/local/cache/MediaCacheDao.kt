package com.poachedegg.agentmate.data.local.cache

import androidx.room.Dao
import androidx.room.Query
import androidx.room.Upsert
import kotlinx.coroutines.flow.Flow

/**
 * 本地媒体登记表的 DAO。与 [AgentmateCacheDao] 同一口径：抽象方法都是单条
 * SQL。拆独立 DAO 而不是往会话 DAO 上加方法：两块缓存的生命周期不同
 * （媒体随渲染频繁 touch），互不拖累。
 * 「写入 + 容量淘汰」不在这里做事务——淘汰必须连文件一起删（文件路径只有
 * 仓库知道），收口在 MediaRepositoryImpl；这里的写都是纯 upsert / 删除。
 */
@Dao
abstract class MediaCacheDao {

    @Upsert
    abstract suspend fun upsertMedia(rows: List<CachedMediaEntity>)

    @Query("SELECT * FROM cached_media WHERE file_id = :fileId LIMIT 1")
    abstract suspend fun mediaById(fileId: String): CachedMediaEntity?

    @Query("SELECT * FROM cached_media WHERE file_id IN (:fileIds)")
    abstract suspend fun mediaByFileIds(fileIds: List<String>): List<CachedMediaEntity>

    @Query("SELECT * FROM cached_media")
    abstract suspend fun allMedia(): List<CachedMediaEntity>

    /** 渲染观察流：只投影状态与路径，touch 写表时不重读全表载荷 */
    @Query("SELECT file_id, status, path FROM cached_media")
    abstract fun observeRenderRows(): Flow<List<MediaRenderRow>>

    /** 占用观察流：只投影状态与字节数，后台下载完成 / 淘汰 / 清空时随之刷新 */
    @Query("SELECT file_id, status, size_bytes FROM cached_media")
    abstract fun observeUsageRows(): Flow<List<MediaUsageRow>>

    @Query(
        "UPDATE cached_media SET last_access_at_ms = :accessAtMs, updated_at_ms = :accessAtMs " +
            "WHERE file_id = :fileId",
    )
    abstract suspend fun touchMedia(fileId: String, accessAtMs: Long)

    @Query("DELETE FROM cached_media WHERE file_id IN (:fileIds)")
    abstract suspend fun deleteMediaIds(fileIds: List<String>)

    @Query("DELETE FROM cached_media")
    abstract suspend fun clearMedia()
}
