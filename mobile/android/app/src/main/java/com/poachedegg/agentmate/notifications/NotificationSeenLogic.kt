package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification

/**
 * 后台补拉的「新通知」判定（纯函数）：本地见过的（已记录 id）不再重复发系统通知。
 * 见过集合有界（最旧的先淘汰），避免无限增长。
 */

/** 补拉后要弹的系统通知 = 这次拉到但本地没记录过的（按创建时间倒序输入，倒序弹出让最新最后到达通知栏顶部） */
fun filterNewNotifications(
    fetched: List<AppNotification>,
    seenIds: Set<String>,
): List<AppNotification> = fetched.filterNot { it.id in seenIds }

/**
 * 见过集合的合并：加入这次处理过的 id，按记录顺序保住最新的 [maxSize] 条。
 * 输入与新增都按「最新在前」排列（服务端列表按 created_at 倒序）。
 */
fun mergeSeenIds(
    previous: List<String>,
    processedNewestFirst: List<String>,
    maxSize: Int = SEEN_IDS_MAX,
): List<String> {
    val merged = ArrayList<String>(maxSize)
    val seenInBatch = HashSet<String>()
    for (id in processedNewestFirst) {
        if (seenInBatch.add(id)) merged += id
    }
    for (id in previous) {
        if (merged.size >= maxSize) break
        if (seenInBatch.add(id)) merged += id
    }
    return merged
}

/** 记录的最大条数：足够覆盖 15 分钟一次、一次 50 条的补拉间隔 */
const val SEEN_IDS_MAX = 500
