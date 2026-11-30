package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AutomationCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationDto
import com.poachedegg.agentmate.data.remote.dto.AutomationDraftDto
import com.poachedegg.agentmate.data.remote.dto.AutomationListDto
import com.poachedegg.agentmate.data.remote.dto.AutomationParseRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationRunDto
import com.poachedegg.agentmate.data.remote.dto.AutomationRunListDto
import com.poachedegg.agentmate.data.remote.dto.AutomationToggleRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/**
 * 自动化接口（契约 automation 组，规划书 N16）。首版接入列表 / 新建 / 删除 /
 * 开关 / 手动运行 / 运行记录 / 自然语言起草；修改走 PATCH /automations/{id}、
 * Webhook 触发器的令牌轮换与入站触发不在手机首版范围。
 */
interface AutomationApi {

    @GET("automations")
    suspend fun listAutomations(
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<AutomationListDto>

    @POST("automations")
    suspend fun createAutomation(@Body body: AutomationCreateRequest): ApiEnvelope<AutomationDto>

    /** 修改自动化（安卓首版只改 deliver_to_conversation；trigger 等整体替换字段不在手机端开放） */
    @PATCH("automations/{automationId}")
    suspend fun updateAutomation(
        @Path("automationId") automationId: String,
        @Body body: AutomationUpdateRequest,
    ): ApiEnvelope<AutomationDto>

    @DELETE("automations/{automationId}")
    suspend fun deleteAutomation(@Path("automationId") automationId: String): Response<Unit>

    /** 启用 / 停用：契约上 enabled 不在修改接口里，开关走这个专用端点 */
    @POST("automations/{automationId}/toggle")
    suspend fun toggleAutomation(
        @Path("automationId") automationId: String,
        @Body body: AutomationToggleRequest,
    ): ApiEnvelope<AutomationDto>

    /** 手动运行：202 返回 queued 运行记录；已有在途运行 409/13805 */
    @POST("automations/{automationId}/run")
    suspend fun runAutomation(@Path("automationId") automationId: String): ApiEnvelope<AutomationRunDto>

    @GET("automations/{automationId}/runs")
    suspend fun listRuns(
        @Path("automationId") automationId: String,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<AutomationRunListDto>

    /** 自然语言起草（不落库）；失败 503/13808 说明「暂时无法解析」 */
    @POST("automations/parse")
    suspend fun parseAutomation(@Body body: AutomationParseRequest): ApiEnvelope<AutomationDraftDto>
}
