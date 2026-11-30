package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.data.remote.ApiException
import retrofit2.HttpException

/**
 * 续期调用的三种结果。区分「服务端明确拒绝」与「瞬时故障」是硬需求：
 * 后端重启或弱网时绝不把用户打回登录页。
 */
sealed interface RefreshOutcome {
    /** 拿到新令牌（已由 [TokenRefresher] 在临界区内落盘） */
    data class Success(val tokens: TokenPair) : RefreshOutcome

    /**
     * 刷新接口明确返回 401：刷新令牌无效、过期、已被吊销或重放被检测到。
     * 只有这种情况才清令牌并回到登录页。
     */
    data object Invalid : RefreshOutcome

    /** IOException、超时、5xx、408、429、刷新冷却窗口内等：可重试，保留令牌 */
    data object Transient : RefreshOutcome
}

/**
 * 续期失败的统一归类：只有刷新接口明确返回 401（刷新令牌无效/过期/吊销/
 * 重放被检测）或 403/15201（账号已注销——账号在别处注销后，冷启动恢复会
 * 拿着旧刷新令牌来刷新）才判 [RefreshOutcome.Invalid] 并清令牌；
 * IOException、超时、5xx、408、429 一律按 [RefreshOutcome.Transient] 处理，
 * 保留令牌等待重试。裸 Retrofit 调用抛 [HttpException]，经 unwrap 包装的抛
 * [ApiException]，两条路都要覆盖。403 只有错误体里的业务码是 15201 才算
 * 失效：普通 403（如停用）仍按瞬时处理，避免误清令牌。
 */
fun refreshOutcomeOf(e: Throwable): RefreshOutcome = when {
    e is ApiException && (e.httpStatus == 401 || e.businessCode == CODE_ACCOUNT_DELETED) ->
        RefreshOutcome.Invalid
    e is HttpException && e.code() == 401 -> RefreshOutcome.Invalid
    e is HttpException && e.code() == 403 && isAccountDeletedBody(bodyOf(e)) ->
        RefreshOutcome.Invalid
    else -> RefreshOutcome.Transient
}

private const val CODE_ACCOUNT_DELETED = 15201

/** HttpException 的错误体只读一次（裸客户端路径没人消费过；读不到返回 null） */
private fun bodyOf(e: HttpException): String? = runCatching {
    e.response()?.errorBody()?.string()
}.getOrNull()

/**
 * 统一壳错误体里的业务码是否为 15201。手工扫描而不用 JSON 解析：
 * 这里拿不到共享的 Json 实例，且壳形状固定为 {"code":<数字>,...}。
 */
internal fun isAccountDeletedBody(body: String?): Boolean {
    if (body == null) return false
    val key = "\"code\""
    var at = body.indexOf(key)
    while (at >= 0) {
        var i = at + key.length
        while (i < body.length && (body[i] == ':' || body[i] == ' ')) i++
        var j = i
        if (j < body.length && body[j] == '-') j++
        var digits = 0
        while (j < body.length && body[j].isDigit()) {
            digits++
            j++
        }
        if (digits > 0 && body.substring(i, j).toIntOrNull() == CODE_ACCOUNT_DELETED) {
            return true
        }
        at = body.indexOf(key, at + key.length)
    }
    return false
}
