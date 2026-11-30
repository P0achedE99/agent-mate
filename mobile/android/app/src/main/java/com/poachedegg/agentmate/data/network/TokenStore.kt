package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.flow.StateFlow

/** 访问令牌 + 刷新令牌 */
data class TokenPair(
    val accessToken: String,
    val refreshToken: String,
)

/**
 * 令牌存取抽象。实现负责把刷新令牌放进加密存储（androidx security-crypto）。
 * Authenticator 与拦截器都从这里读，方便测试注入内存实现。
 *
 * [state] 是令牌的单一事实来源：登录写入、刷新轮换、登出/失效清空都会更新，
 * 界面层据它派生登录态（清空且不在恢复中 = 失效）。
 */
interface TokenStore {
    suspend fun read(): TokenPair?
    suspend fun save(pair: TokenPair)
    suspend fun clear()

    /** 当前令牌状态流：null 表示无令牌 */
    val state: StateFlow<TokenPair?>
}

/** 内存实现：仅用于单元测试；并发 401 场景下多个线程会同时读写，用 volatile 保证可见性 */
class InMemoryTokenStore(initial: TokenPair? = null) : TokenStore {
    @Volatile
    private var pair: TokenPair? = initial
    private val _state = kotlinx.coroutines.flow.MutableStateFlow(initial)
    override val state: StateFlow<TokenPair?> = _state

    override suspend fun read(): TokenPair? = pair

    override suspend fun save(pair: TokenPair) {
        this.pair = pair
        _state.value = pair
    }

    override suspend fun clear() {
        pair = null
        _state.value = null
    }
}
