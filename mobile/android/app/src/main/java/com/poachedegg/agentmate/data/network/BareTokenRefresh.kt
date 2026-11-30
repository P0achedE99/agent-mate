package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.data.remote.AuthApi
import com.poachedegg.agentmate.data.remote.dto.RefreshTokenRequest
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import javax.inject.Inject
import javax.inject.Named
import javax.inject.Singleton

/**
 * 令牌续期调用抽象：Authenticator 与小组件后台刷新共用同一个裸客户端实现。
 * 抽出接口是为了小组件网关的编排逻辑（续期一次再重试、失效不清令牌、
 * 新令牌落盘后重试）可以在 JVM 上用假实现单测。
 */
interface RefreshTokenCall {
    suspend fun refresh(refreshToken: String): RefreshOutcome
}

/**
 * 裸客户端的令牌续期调用（唯一实现，两条路共用）：
 * - Authenticator（业务请求 401 时）；
 * - 小组件后台刷新（小组件路径不能挂 Authenticator——那会在刷新令牌失效时
 *   清空令牌触发登出，小组件的刷新必须静默）。
 * 失败归类与 [refreshOutcomeOf] 一致：只有刷新接口明确 401 / 403-15201 才判失效。
 */
@Singleton
class BareTokenRefresh @Inject constructor(
    @Named("bare") private val authApi: AuthApi,
) : RefreshTokenCall {

    override suspend fun refresh(refreshToken: String): RefreshOutcome = withContext(Dispatchers.IO) {
        try {
            val envelope = authApi.refresh(RefreshTokenRequest(refreshToken))
            if (envelope.code == 0 && envelope.data != null) {
                RefreshOutcome.Success(TokenPair(envelope.data.accessToken, envelope.data.refreshToken))
            } else {
                // HTTP 200 但业务码非 0：按瞬时失败处理，不清令牌
                RefreshOutcome.Transient
            }
        } catch (e: CancellationException) {
            // 协程取消不是「刷新失败」，不能吞成 Transient 误导调用方继续重试
            throw e
        } catch (e: Throwable) {
            refreshOutcomeOf(e)
        }
    }
}
