package com.poachedegg.agentmate.data.local.cache

/**
 * 媒体容量淘汰的纯函数：只挑要删的文件 ID，删除由 DAO 与仓库层落地。
 * 口径固定：不设上限（capBytes <= 0）不删；只统计 ready 的文件（下载中的
 * 不计入总量也不删，半成品不参与淘汰）；超限从 last_access_at 最早的开删，
 * 删到不超为止。
 */
object MediaEviction {

    /** 给我当前全部媒体行与容量上限（字节），返回要删除的文件 ID（按最久未访问在前） */
    fun fileIdsToDelete(rows: List<CachedMediaEntity>, capBytes: Long): List<String> {
        if (capBytes <= 0L) return emptyList()
        val ready = rows.filter { it.status == CachedMediaStatus.READY }
        var total = ready.sumOf { it.sizeBytes }
        if (total <= capBytes) return emptyList()
        val toDelete = mutableListOf<String>()
        for (row in ready.sortedBy { it.lastAccessAtMs }) {
            if (total <= capBytes) break
            toDelete += row.fileId
            total -= row.sizeBytes
        }
        return toDelete
    }
}
