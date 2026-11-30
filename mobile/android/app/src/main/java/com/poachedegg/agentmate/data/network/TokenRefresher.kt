package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 续期单飞入口（P1-2）：恢复会话与 Authenticator 两条路径的刷新统一收敛到这里，
 * 全局互斥。临界区内依次做三件事：
 * 1. 拿到锁先比对存储里的刷新令牌——已轮换说明另一条路径刚完成续期，直接复用
 *    存储里的新令牌，不再发网络（同一枚旧刷新令牌被并发使用会触发服务端重放
 *    检测：轮换后 1 秒内同令牌再次出现按重放拒绝，整台设备被下线）；
 * 2. 新令牌的落盘也在锁内完成。历史缺陷：落盘在锁外，刷新成功释放锁之后、
 *    保存之前，等锁的下一个线程读到的仍是旧令牌，会拿同一枚旧令牌再刷一次，
 *    距上次轮换不足 1 秒被按重放拒绝 → 误判失效 → 清令牌登出；
 * 3. 瞬时失败（429/5xx/网络错误）后进入短冷却：冷却期内同令牌的刷新直接返回
 *    Transient 不打网络——N 个并发 401 只换来一次刷新尝试，而不是 N 次。
 */
@Singleton
class TokenRefresher @Inject constructor(
    private val tokenStore: TokenStore,
) {

    /** 时钟可注入：冷却窗口的单测用可拨动的时钟驱动，不真实等待 */
    internal var nowMillis: () -> Long = System::currentTimeMillis

    private val mutex = Mutex()

    /** 瞬时失败后的冷却截止时刻（epoch ms）；0 = 无冷却 */
    @Volatile
    private var transientCooldownUntilMs = 0L

    /**
     * [staleRefreshToken] 是调用方发起刷新前读到的刷新令牌；[doRefresh] 是真正的
     * 刷新调用（只应在持有锁时执行一次）。成功结果在返回前已由本类落盘，调用方
     * 不必再保存。
     */
    suspend fun refresh(
        staleRefreshToken: String,
        doRefresh: suspend (refreshToken: String) -> RefreshOutcome,
    ): RefreshOutcome = mutex.withLock {
        val stored = tokenStore.read()
        if (stored != null && stored.refreshToken != staleRefreshToken) {
            // 别的路径已完成续期并轮换令牌：复用即可。成功意味着瞬时故障已过，
            // 冷却作废（清零），后续真实过期的新一轮刷新不被旧窗口拖住
            transientCooldownUntilMs = 0L
            return RefreshOutcome.Success(stored)
        }
        // 存储仍是同一枚旧令牌且刚发生过瞬时失败：本次进来同样按瞬时处理，
        // 不打网络（否则并发 401 各发一次刷新，多数撞上限流）
        if (nowMillis() < transientCooldownUntilMs) return RefreshOutcome.Transient
        when (val outcome = doRefresh(staleRefreshToken)) {
            is RefreshOutcome.Success -> {
                // 落盘必须在释放锁之前完成：等锁的下一个线程进来时读到的已是
                // 新令牌，走上面的复用分支，不会再拿旧令牌发第二次刷新
                tokenStore.save(outcome.tokens)
                transientCooldownUntilMs = 0L
                outcome
            }
            RefreshOutcome.Invalid -> {
                // 服务端明确拒绝（无效/过期/吊销/重放）：无冷却可言，调用方会清令牌
                transientCooldownUntilMs = 0L
                outcome
            }
            RefreshOutcome.Transient -> {
                // 瞬时失败冷却：窗口内后续同令牌的刷新不打网络
                transientCooldownUntilMs = nowMillis() + TRANSIENT_COOLDOWN_MS
                outcome
            }
        }
    }

    companion object {
        /** 瞬时失败后的冷却时长：盖住一次并发 401 风暴，又不明显拖慢正常重试 */
        const val TRANSIENT_COOLDOWN_MS = 2_000L
    }
}
