package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.di.IoDispatcher
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 会话代数：后台任务区分「同一个会话」与「换了会话」的判据（P1-1）。
 *
 * 刷新令牌每次续期都会轮换（网关续期、冷启动恢复、TokenAuthenticator 三处），
 * 不能拿刷新令牌当会话身份——轮换会被误判成换账号，导致在途结果被丢弃。
 * 这里的代数只在「从无令牌到有令牌」（登录）时递增：
 * - 轮换（有令牌 → 有令牌）：代数不变，同一会话；
 * - 登出（清令牌）：不递增，但记住「无令牌」；
 * - 之后再登录：代数 +1，新会话。
 *
 * 观察基于 [TokenStore.state]（save / clear / read 都会更新它）；
 * [current] 首次调用时用一次真实读兜底播种，避免「state 尚未被读填充」时
 * 把已登录会话当成 0 代。全部同步块内完成，无竞态。
 */
@Singleton
class SessionGeneration @Inject constructor(
    private val tokenStore: TokenStore,
    @IoDispatcher io: CoroutineDispatcher,
) {
    private val scope = CoroutineScope(
        SupervisorJob() + io + CoroutineExceptionHandler { _, _ -> /* 观察失败不影响会话判定 */ },
    )

    private val lock = Any()
    private var seeded = false
    private var hadTokens = false
    private var generation = 0L

    init {
        scope.launch {
            tokenStore.state.collect { pair -> synchronized(lock) { observe(pair) } }
        }
    }

    /** 当前会话代数；调用方（后台任务）在发起请求时捕获、落地结果时比对 */
    fun current(): Long = synchronized(lock) {
        if (!seeded) seedSync()
        generation
    }

    /** 播种用一次真实读（tokenStore.state 可能尚未被任何读填充） */
    private fun seedSync() {
        seeded = true
        val pair = try {
            runBlocking { tokenStore.read() }
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            null
        }
        if (pair != null) {
            hadTokens = true
            generation = 1L
        }
    }

    private fun observe(pair: TokenPair?) {
        if (!seeded) {
            // 首个发射可能是 state 的初始 null（磁盘上有令牌但还没人读过，M1）：
            // 不能据此播种成「无令牌」，留给 seedSync 的真实读或首个非空发射
            if (pair == null) return
            seeded = true
            hadTokens = true
            generation = 1L
            return
        }
        if (pair == null) {
            hadTokens = false
            return
        }
        if (!hadTokens) {
            hadTokens = true
            generation += 1
        }
    }
}
