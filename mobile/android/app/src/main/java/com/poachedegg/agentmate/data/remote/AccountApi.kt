package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AccountClearConversationsResult
import com.poachedegg.agentmate.data.remote.dto.AccountDeleteResult
import com.poachedegg.agentmate.data.remote.dto.AccountPasswordRequest
import com.poachedegg.agentmate.data.remote.dto.AccountStorageClearRequest
import com.poachedegg.agentmate.data.remote.dto.AccountStorageClearResult
import com.poachedegg.agentmate.data.remote.dto.AccountStorageSummaryDto
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import okhttp3.ResponseBody
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.GET
import retrofit2.http.POST

/**
 * 账号与数据（数据自主权）接口：存储概览与一键清除、导出全部数据、
 * 清空全部对话、注销账号。清除与后三个操作都需要当前登录密码二次确认；
 * 导出的 200 响应体是 JSON 文件本体（不是统一壳），错误才是统一壳，
 * 因此导出走 [Response] 由仓库自行分流（成功读响应体与附件头，失败按
 * 统一壳解析业务码）。
 */
interface AccountApi {

    /** 导出成功：200 + Content-Disposition 附件头，响应体即导出 JSON 文件 */
    @POST("account/export")
    suspend fun exportAccountData(@Body body: AccountPasswordRequest): Response<ResponseBody>

    @POST("account/clear-conversations")
    suspend fun clearConversations(@Body body: AccountPasswordRequest): ApiEnvelope<AccountClearConversationsResult>

    @POST("account/delete")
    suspend fun deleteAccount(@Body body: AccountPasswordRequest): ApiEnvelope<AccountDeleteResult>

    /** 存储概览：总额度（固定 500 MB）与四类别小计 */
    @GET("account/storage")
    suspend fun storageSummary(): ApiEnvelope<AccountStorageSummaryDto>

    /** 一键清除对话文件与语音（密码二次确认；幂等，可重复调用直到清完） */
    @POST("account/storage/clear")
    suspend fun clearStorage(@Body body: AccountStorageClearRequest): ApiEnvelope<AccountStorageClearResult>
}
