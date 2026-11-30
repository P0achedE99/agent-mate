package com.poachedegg.agentmate.data.network

import okhttp3.Authenticator
import okhttp3.Request
import okhttp3.Response
import okhttp3.Route

/**
 * 401 处理器：用刷新令牌换新令牌后重放请求。
 *
 * 并发约定：多个请求同时 401 时，先进入 [TokenRefresher] 互斥区的线程执行刷新，
 * 新令牌的落盘在该临界区内完成；其余线程拿到锁时读到的已是新令牌，直接复用
 * 重放，保证刷新接口只被调用一次。恢复会话路径共用同一互斥区，两条路不会
 * 并发使用同一枚刷新令牌触发重放检测。
 *
 * 失败语义：[RefreshOutcome.Invalid] 才触发 [onRefreshFailed]（清令牌）；
 * [RefreshOutcome.Transient]（含刷新冷却窗口内的直接返回）只让当前请求失败
 * （返回 null），不清令牌，客户端稍后重试即可恢复——401 在这里绝不等于「未登录」。
 */
class TokenAuthenticator(
    private val tokenStore: TokenStore,
    private val refresher: TokenRefresher,
    /** 刷新调用：由 DI 注入 Retrofit 实现，测试注入桩 */
    private val refresh: suspend (refreshToken: String) -> RefreshOutcome,
    /** 刷新令牌明确失效时清理（回到登录态） */
    private val onRefreshFailed: suspend () -> Unit = { tokenStore.clear() },
) : Authenticator {

    private val lock = Any()

    override fun authenticate(route: Route?, response: Response): Request? {
        // 刷新过仍 401 会形成循环，最多跟随一次新令牌
        if (responseCount(response) >= 2) return null

        synchronized(lock) {
            val current = runBlockingIO { tokenStore.read() } ?: return null
            val failedToken = response.request.header(AUTHORIZATION)
                ?.removePrefix(BEARER_PREFIX)

            if (failedToken != null && failedToken != current.accessToken) {
                // 别的线程已完成刷新（落盘发生在 refresher 临界区内，必然先于
                // 本线程拿到锁）：直接用新令牌重放，不再刷新
                return replay(response, current.accessToken)
            }

            return when (val outcome = runBlockingIO { refresher.refresh(current.refreshToken, refresh) }) {
                is RefreshOutcome.Success -> {
                    // 新令牌已由 refresher 在临界区内落盘，这里直接重放
                    replay(response, outcome.tokens.accessToken)
                }
                RefreshOutcome.Invalid -> {
                    runBlockingIO { onRefreshFailed() }
                    null
                }
                // 网络类失败 / 冷却窗口内：不清令牌，放弃本次请求（可重试）
                RefreshOutcome.Transient -> null
            }
        }
    }

    private fun replay(response: Response, accessToken: String): Request =
        response.request.newBuilder()
            .header(AUTHORIZATION, BEARER_PREFIX + accessToken)
            .build()

    private fun responseCount(response: Response): Int {
        var count = 1
        var prior = response.priorResponse
        while (prior != null) {
            count++
            prior = prior.priorResponse
        }
        return count
    }

    /** OkHttp 回调在自己的 IO 线程，可安全阻塞 */
    private fun <T> runBlockingIO(block: suspend () -> T): T =
        kotlinx.coroutines.runBlocking { block() }

    companion object {
        const val AUTHORIZATION = "Authorization"
        const val BEARER_PREFIX = "Bearer "
    }
}
