package com.poachedegg.agentmate.data.media

/**
 * 本地媒体保存的领域口径：媒体类型、从消息里提取出的媒体引用、界面渲染
 * 状态与网络约束的决策纯函数。放 data 层是为了同步通道、仓库与下载 Worker
 * 共用；界面只消费 [LocalMediaState]。
 */

/** 本地保存的媒体类型（wire 值与 cached_media.kind 一致） */
enum class MediaKind(val wire: String) {
    IMAGE("image"),
    VIDEO("video");

    companion object {
        fun fromWire(wire: String?): MediaKind? = entries.firstOrNull { it.wire == wire }
    }
}

/**
 * 从消息里提取出的一个待保存媒体引用。[expired] 为 true 表示服务端已过期
 * 清理：只登记 expired 状态行，不再发起下载。[sizeBytes] 是附件声明的字节
 * 数（可空）：登记时用它预判「单个文件超容量上限」，超限直接标终态不下载。
 */
data class MediaReference(
    val fileId: String,
    val kind: MediaKind,
    val mime: String?,
    val sizeBytes: Long?,
    val expired: Boolean,
)

/**
 * 网络约束的决策结果（纯函数产出，Worker 装配处映射成 WorkManager 的
 * NetworkType）：图片任何网络都下载；视频默认任何网络，开关打开后只在
 * 不计费网络（Wi-Fi）下下载。
 */
enum class NetworkRequirement {
    /** 任何可用网络 */
    CONNECTED,

    /** 只在不计费网络（Wi-Fi 等） */
    UNMETERED,
}

/** 视频只在 Wi-Fi 下载的开关打开时，视频用 UNMETERED；图片始终 CONNECTED */
fun networkRequirementFor(kind: MediaKind, videoUnmeteredOnly: Boolean): NetworkRequirement =
    when (kind) {
        MediaKind.IMAGE -> NetworkRequirement.CONNECTED
        MediaKind.VIDEO -> if (videoUnmeteredOnly) NetworkRequirement.UNMETERED else NetworkRequirement.CONNECTED
    }

/**
 * 一次下载收口的结果（Worker 据此映射 WorkManager 的 Result）：
 * SAVED 落盘成功；EXPIRED 服务端已清理或拿不到（410/11309/404/403，终态
 * 不重试）；RETRY 可重试（网络类失败，未达次数上限）；FAILED 已达上限或
 * 入参缺失；DISCARDED 中途作废（登记行没了 / 登出清空中途 / 单文件超上限），
 * 不重试也不改状态。
 */
enum class MediaSaveOutcome {
    SAVED,
    EXPIRED,
    RETRY,
    FAILED,
    DISCARDED,
}

/** 界面渲染本地媒体的判定状态（对话页从 uiState 里按 fileId 取用） */
data class LocalMediaState(
    val ready: Boolean,
    val downloading: Boolean,
    val expired: Boolean,
    /** 自动保存已达重试上限标记 failed：界面给失败说明（刷新会话会重开一轮） */
    val failed: Boolean,
    /** 本地文件绝对路径；只有 ready 时非空 */
    val path: String?,
) {
    companion object {
        /** 登记行 → 渲染状态；没有登记行（null）时返回 null（界面照旧走网络地址）。
         *  too_large（超上限不保存）与 evicted（被上限淘汰的墓碑）标志全 false：
         *  界面照旧走网络地址，长按保存可按需下载 */
        fun of(row: com.poachedegg.agentmate.data.local.cache.MediaRenderRow?): LocalMediaState? =
            row?.let { entity ->
                val isReady = entity.status == com.poachedegg.agentmate.data.local.cache.CachedMediaStatus.READY
                LocalMediaState(
                    ready = isReady,
                    downloading = entity.status == com.poachedegg.agentmate.data.local.cache.CachedMediaStatus.DOWNLOADING,
                    expired = entity.status == com.poachedegg.agentmate.data.local.cache.CachedMediaStatus.EXPIRED,
                    failed = entity.status == com.poachedegg.agentmate.data.local.cache.CachedMediaStatus.FAILED,
                    path = entity.path?.takeIf { isReady && it.isNotBlank() },
                )
            }
    }
}

/** 媒体占用统计（下一步设置界面的空间上限行用） */
data class MediaUsage(
    val fileCount: Int,
    val totalBytes: Long,
)
