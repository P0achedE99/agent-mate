package com.poachedegg.agentmate.data.local.cache

import androidx.room.ColumnInfo
import androidx.room.Entity
import androidx.room.Index
import androidx.room.PrimaryKey

/**
 * 本地保存的媒体行（对话里的图片 / 视频）。服务端只保留 7 天，收到即落到
 * `filesDir/media/<fileId>`；本行是「哪个文件存到哪、什么状态」的登记。
 * status 用开放字符串（wire 值见 [CachedMediaStatus]），与既有缓存行同一口径。
 */
@Entity(
    tableName = "cached_media",
    indices = [Index("status"), Index("last_access_at_ms")],
)
data class CachedMediaEntity(
    /** 文件 ID（服务端 UUID，字符串形式）；本地文件名与 Worker 任务名都由它派生 */
    @PrimaryKey
    @ColumnInfo(name = "file_id")
    val fileId: String,
    /** 媒体类型（image / video），wire 值见 [com.poachedegg.agentmate.data.media.MediaKind] */
    @ColumnInfo(name = "kind")
    val kind: String,
    /** 本地文件绝对路径；downloading / expired / failed 时为 null */
    @ColumnInfo(name = "path")
    val path: String?,
    /** 服务端声明的 MIME；下载请求与下一步保存到相册用它 */
    @ColumnInfo(name = "mime")
    val mime: String?,
    /** 文件字节数；downloading 阶段为 0（淘汰不计、不删下载中的） */
    @ColumnInfo(name = "size_bytes")
    val sizeBytes: Long,
    /** 状态（downloading / ready / failed / expired / too_large / evicted） */
    @ColumnInfo(name = "status")
    val status: String,
    /** 最近一次失败的中文说明；成功后清空 */
    @ColumnInfo(name = "error_message")
    val errorMessage: String?,
    /** 已尝试次数（含重试）：达到上限标记 failed，不再无限退避 */
    @ColumnInfo(name = "attempt_count")
    val attemptCount: Int,
    /** 最近一次被渲染（访问）的时间（毫秒）：容量淘汰按它从早到晚删 */
    @ColumnInfo(name = "last_access_at_ms")
    val lastAccessAtMs: Long,
    /** 首次登记时间（毫秒） */
    @ColumnInfo(name = "created_at_ms")
    val createdAtMs: Long,
    /** 最近一次状态写入时间（毫秒） */
    @ColumnInfo(name = "updated_at_ms")
    val updatedAtMs: Long,
)

/** cached_media.status 的取值常量（开放字符串的权威口径，禁止散落字面量） */
object CachedMediaStatus {
    const val DOWNLOADING = "downloading"
    const val READY = "ready"
    const val FAILED = "failed"
    const val EXPIRED = "expired"

    /**
     * 单文件超过容量上限：本地不保存（界面走在线地址，与 evicted 同口径）。
     * 不是终态——上限放宽 / 取消后进入会话的登记会重评并重新下载
     */
    const val TOO_LARGE = "too_large"

    /**
     * 容量淘汰的墓碑：文件曾落盘、被上限淘汰删掉。保留行是为了区分「从未
     * 登记」——上限不变时不自动重新下载（否则两个大文件互相挤掉会反复重下）；
     * 上调 / 取消上限（restoreEvicted）与清空 / 登出时清除墓碑恢复自动保存。
     * 界面走在线地址，用户长按保存仍可按需下载
     */
    const val EVICTED = "evicted"
}

/** 渲染观察流的投影行：对话页只需要状态与路径，touch 频繁写表时不重读全表载荷 */
data class MediaRenderRow(
    @ColumnInfo(name = "file_id")
    val fileId: String,
    @ColumnInfo(name = "status")
    val status: String,
    @ColumnInfo(name = "path")
    val path: String?,
)

/** 占用观察流的投影行：设置页只需要状态与字节数（后台下载完成时随之刷新） */
data class MediaUsageRow(
    @ColumnInfo(name = "file_id")
    val fileId: String,
    @ColumnInfo(name = "status")
    val status: String,
    @ColumnInfo(name = "size_bytes")
    val sizeBytes: Long,
)
