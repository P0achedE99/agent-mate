package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import kotlinx.serialization.json.Json
import okhttp3.Interceptor
import okhttp3.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 403/11109（强制改密未完成）哨兵：挂在业务客户端上，命中时置全局信号，
 * 应用层据此把用户引到强制改密页。响应体对调用方照常透传，这里只旁路窥探；
 * 窥探失败不影响原响应。普通 403（如 11110 停用、11111 非管理员）不触发。
 */
@Singleton
class MustChangePasswordInterceptor @Inject constructor(
    private val signal: MustChangePasswordSignal,
    private val json: Json,
) : Interceptor {

    override fun intercept(chain: Interceptor.Chain): Response {
        val response = chain.proceed(chain.request())
        if (response.code == HTTP_FORBIDDEN) {
            runCatching {
                val body = response.peekBody(MAX_PEEK_BYTES).string()
                val parsed = json.decodeFromString<ErrorEnvelope>(body)
                if (parsed.code == CODE_MUST_CHANGE_PASSWORD) signal.trigger()
            }
        }
        return response
    }

    private companion object {
        const val HTTP_FORBIDDEN = 403
        const val CODE_MUST_CHANGE_PASSWORD = 11109

        /** 错误包很小，窥探前 4KB 足够解析出 code */
        const val MAX_PEEK_BYTES = 4 * 1024L
    }
}
