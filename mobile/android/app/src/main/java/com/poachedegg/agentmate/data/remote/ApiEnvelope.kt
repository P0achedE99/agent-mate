package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import retrofit2.HttpException
import java.io.IOException

/**
 * 业务错误：code 为后端业务错误码，message 是可直接展示给用户的中文说明。
 * httpStatus 是 HTTP 层状态码（业务码错误时为 null）；调用方据此区分
 * 「服务端明确拒绝」（如刷新令牌 401）与「网络/服务端瞬时故障」（可重试）。
 */
class ApiException(
    val businessCode: Int,
    override val message: String,
    val httpStatus: Int? = null,
    /** 错误包里的 data 原始 JSON（如删除冲突时返回的计数对象），供调用方按需解析 */
    val data: kotlinx.serialization.json.JsonElement? = null,
) : RuntimeException(message) {
    companion object {
        /** 限流（服务端按 IP 限流时返回 429，文案「请求太频繁了」） */
        const val HTTP_TOO_MANY_REQUESTS = 429
    }

    /**
     * 是否「存储空间不足」（413/11310，契约 /api/v1/files）：确定性失败，
     * 调用方原样展示服务端 message 并引导去「存储空间」清理，不要自动重试。
     * 错误体解析失败时 businessCode 退化为 HTTP 状态码，所以 413 也算命中。
     */
    fun isStorageQuotaExceeded(): Boolean =
        businessCode == STORAGE_QUOTA_CODE || (httpStatus == 413 && businessCode != BODY_TOO_LARGE_CODE)
}

/** 上传超单用户存储总额的业务码（契约 413/11310） */
const val STORAGE_QUOTA_CODE = 11310

/** 请求体过大的另一种 413 业务码（契约 10008，只出现在 JSON 接口），与存储额度无关 */
const val BODY_TOO_LARGE_CODE = 10008

/**
 * 瞬时服务端故障：限流（429）与 5xx 都是「稍后重试可能成功」的失败，不是
 * 服务端对请求本身的拒绝。读取类调用对它们按网络不可达同口径退缓存，
 * 写操作照常把错误文案给到用户（不自动重发写请求，避免重复提交）。
 */
fun ApiException.isTransientServerError(): Boolean {
    val status = httpStatus ?: return false
    return status == ApiException.HTTP_TOO_MANY_REQUESTS || status in 500..599
}

/**
 * 网络不可达（连接失败 / 超时 / DNS 解析失败）：统一包成中文文案上抛，
 * 界面不会看到「Failed to connect to ...」这类英文异常原文。继承 IOException
 * 是有意的——仓库层与仓库包装靠 `catch (e: IOException)` 识别离线（Offline
 * 结果 / SSE 续传重试），换掉父类会破坏离线识别。
 */
class NetworkUnreachableException(cause: Throwable? = null) :
    IOException(FallbackText.networkUnreachable, cause)

/**
 * 统一响应包解包：HTTP 层错误时把错误体里的 `message` 原样带出，
 * 业务层 code 非 0 时同样抛 ApiException；成功时返回 `data`（可能为 null）。
 */
suspend fun <T> unwrap(json: Json, call: suspend () -> ApiEnvelope<T>): T =
    withContext(Dispatchers.IO) {
        val envelope = try {
            call()
        } catch (e: HttpException) {
            throw httpError(json, e)
        } catch (e: java.io.IOException) {
            // 全局 chokepoint：网络类失败先通知离线模式进入恢复态（服务器暂
            // 不可达时页面统一转离线并启动探针，恢复可达后自动解除），再换上
            // 中文文案上抛——调用方的 `catch (e: IOException)` 离线识别不受
            // 影响（子类原样命中）
            com.poachedegg.agentmate.data.network.ServerReachabilitySignal.onUnreachable?.invoke()
            throw NetworkUnreachableException(e)
        }
        if (envelope.code != 0) {
            throw ApiException(envelope.code, envelope.message)
        }
        envelope.data as T
    }

/**
 * 空响应解包（data 恒为 null 的接口）：只关心 code 与 message。
 * 单独成函数是为了固定泛型推断，避免 Result<Unit> 的期望类型反向影响 lambda。
 */
suspend fun unwrapUnit(json: Json, call: suspend () -> ApiEnvelope<Unit?>) {
    unwrap(json, call)
}

private fun httpError(json: Json, e: HttpException): ApiException {
    val body = runCatching { e.response()?.errorBody()?.string() }.getOrNull()
    val parsed = body?.let {
        runCatching { json.decodeFromString<ErrorEnvelope>(it) }.getOrNull()
    }
    return ApiException(
        businessCode = parsed?.code ?: e.code(),
        message = parsed?.message ?: FallbackText.requestFailed,
        httpStatus = e.code(),
        data = parsed?.data,
    )
}

