package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.model.User

/**
 * Room 实现的账号资料缓存门面。与 [RoomConversationCacheStore] 同一口径：
 * 所有读写在调用方协程上挂起执行；读写失败一律吞掉（缓存只服务离线兜底，
 * 绝不影响在线路径）。写入归属以 [User.id] 为准（在线成功的响应自带，仅在
 * 归属未解析且未被登出作废时顺手回填解析器）；头像地址写入与离线读取按归属
 * 用户解析器对齐——多账号场景下拿不到归属或归属与响应不符（登出间隙、换号
 * 窗口、离线冷启动从未解析过）就不写不读，宁缺勿串。
 */
@javax.inject.Singleton
class RoomAccountProfileCacheStore @javax.inject.Inject constructor(
    // 只依赖 DAO：JVM 单测可用内存版 DAO 直接构造（仓库无 Robolectric）
    private val dao: AgentmateCacheDao,
    private val userIdProvider: CacheUserIdProvider,
) : AccountProfileCacheStore {

    override suspend fun putUser(user: User) {
        // 写穿回填与权威回填（登录/启动恢复的 announce）分开：仅在归属未解析
        // 且未被 invalidate 标记时采纳响应自带的 user.id——/users/me 在途时
        // 用户登出（归属已作废）或换号（归属已是新账号），旧响应随后返回，
        // 无条件回填会把旧账号 ID 重新落盘，新账号的缓存随之写进旧账号命名空间
        userIdProvider.noteFromWriteThrough(user.id)
        // 入库守卫：归属与本响应一致才写。登出间隙（归属已作废、解析不到）与
        // 换号窗口（归属已属于新账号）的旧响应在这里整批跳过——宁可少缓存，
        // 也不把资料挂到错误的用户名下
        if (userIdProvider.currentUserId() != user.id) return
        runCatching {
            // avatarFileId 未变时沿用已缓存的预签名地址：离线换不了新地址，
            // 旧地址仍指向 Coil 磁盘缓存里的同一张图；换头像则不沿用
            val previous = dao.profileByUserId(user.id)
            val avatarUrl = previous?.takeIf { it.avatarFileId == user.avatarFileId }?.avatarUrl
            dao.upsertProfile(
                CachedProfileEntity(
                    userId = user.id,
                    email = user.email,
                    nickname = user.nickname,
                    avatarFileId = user.avatarFileId,
                    avatarUrl = avatarUrl,
                ),
            )
        }
    }

    override suspend fun putAvatarUrl(fileId: String, url: String) {
        val userId = userIdProvider.currentUserId() ?: return
        runCatching {
            val row = dao.profileByUserId(userId) ?: return
            if (row.avatarFileId == fileId) {
                dao.upsertProfile(row.copy(avatarUrl = url))
            }
        }
    }

    override suspend fun read(): CachedAccountProfile? {
        val userId = userIdProvider.currentUserId() ?: return null
        return runCatching { dao.profileByUserId(userId) }.getOrNull()?.let { row ->
            CachedAccountProfile(
                userId = row.userId,
                email = row.email,
                nickname = row.nickname,
                avatarFileId = row.avatarFileId,
                avatarUrl = row.avatarUrl,
            )
        }
    }

    override suspend fun clear() {
        runCatching { dao.clearProfiles() }
    }
}
