package com.poachedegg.agentmate.data.local.cache

import javax.inject.Inject
import javax.inject.Singleton

/**
 * 缓存行归属用户的解析器：登录 / 启动恢复经 [announce] 权威回填，仓库写穿经
 * [noteFromWriteThrough] 谨慎回填，登出清库后由 store 调 [invalidate] 作废归属。
 */
interface CacheUserIdProvider {

    /**
     * 当前登录用户 ID；未登录（解析不到）时为 null，缓存写入整批跳过。
     * 只查进程内记忆与持久化 ID，**绝不发网络请求**：缓存读写是高频路径，
     * 若在归属未解析时反查网络，会与「仓库拉到资料 → 写穿缓存 → 写穿前又要
     * 解析归属」形成自反馈环（历史上曾在冷启动第一秒打出约 250 个 /users/me，
     * 直到被服务端限流才停）。归属由登录 / 启动恢复 / 资料写穿回填，这里只
     * 消费现成结果。清库进行中（登出间隙）一律返回 null。
     */
    suspend fun currentUserId(): String?

    /**
     * 在线拿到当前用户后的**权威**回填（登录、启动恢复两处调用）：清除登出
     * 失效标记并记忆落盘。入参来自已通过鉴权的响应本体。
     */
    suspend fun announce(userId: String)

    /**
     * 写穿回填（仓库拉到当前用户资料时顺手调用）：只在归属**未解析且未被
     * [invalidate] 标记**时采纳。与权威回填分开是有意的——/users/me 在途时
     * 用户登出（归属已作废）或换号（归属已是新账号），旧响应随后返回，若
     * 无条件回填会把旧账号 ID 重新落盘，新账号的缓存随之写进旧账号命名空间。
     */
    suspend fun noteFromWriteThrough(userId: String)

    /** 作废归属（登出/切账号清库后调用）：记忆与持久化一并清除，写穿不再回填 */
    suspend fun invalidate()
}

/**
 * 默认实现：进程内记忆 → 持久化 ID 兜底。解析动作只发生在 [announce] 与
 * [noteFromWriteThrough]（在线路径的副产品），本类自身没有任何网络依赖——
 * 这是切断「写缓存 → 解析归属 → 拉资料 → 再写缓存」反馈环的结构性保证。
 */
@Singleton
class UserCacheUserIdProvider @Inject constructor(
    private val persisted: CacheUserIdPersistedStore,
) : CacheUserIdProvider {

    @Volatile
    private var memo: String? = null

    @Volatile
    private var resolved = false

    /** 登出/换号后置位：在途旧响应的写穿回填据此拒绝，权威回填据此复位 */
    @Volatile
    private var invalidated = false

    /** 持久化清除进行中：窗口内的归属查询一律按未解析处理（见 [invalidate]） */
    @Volatile
    private var clearing = false

    override suspend fun currentUserId(): String? {
        // 清库进行中不解析：memo 已清而持久化尚未清完的间隙里，读到旧持久化
        // ID 会把登出间隙的在途写穿重新挂回旧账号名下
        if (clearing) return null
        if (resolved) return memo
        // 持久化 ID 兜底：断网冷启动（/users/me 不可达）也能读出自己的缓存
        persisted.read()?.let { cached ->
            memo = cached
            resolved = true
            return cached
        }
        return null
    }

    override suspend fun announce(userId: String) {
        invalidated = false
        // 已解析且归属一致：跳过重复落盘（资料页每次刷新都会走到这里）
        if (resolved && memo == userId) return
        memo = userId
        resolved = true
        persisted.write(userId)
    }

    override suspend fun noteFromWriteThrough(userId: String) {
        // 已作废（登出间隙的在途旧响应）或归属已解析（换号窗口，归属可能已
        // 属于新账号）：一概不采纳
        if (invalidated || resolved) return
        memo = userId
        resolved = true
        persisted.write(userId)
    }

    override suspend fun invalidate() {
        // 先挡住并发的归属查询再清持久化：清除挂起期间 currentUserId() 一律
        // 返回 null，登出间隙的在途写穿不会从残留的持久化 ID 解析出旧归属
        clearing = true
        memo = null
        resolved = false
        invalidated = true
        persisted.clear()
        clearing = false
    }
}
