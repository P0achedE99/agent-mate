package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.ProviderCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ProviderDto
import com.poachedegg.agentmate.data.remote.dto.ProviderPage
import com.poachedegg.agentmate.data.remote.dto.ProviderTestRequest
import com.poachedegg.agentmate.data.remote.dto.ProviderTestResultDto
import com.poachedegg.agentmate.data.remote.dto.ProviderUpdateRequest
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/** 服务渠道接口：列表、新建、修改、删除、连通性测试 */
interface ProviderApi {

    @GET("providers")
    suspend fun listProviders(
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<ProviderPage>

    @POST("providers")
    suspend fun createProvider(@Body body: ProviderCreateRequest): ApiEnvelope<ProviderDto>

    @PATCH("providers/{providerId}")
    suspend fun updateProvider(
        @Path("providerId") providerId: String,
        @Body body: ProviderUpdateRequest,
    ): ApiEnvelope<ProviderDto>

    @DELETE("providers/{providerId}")
    suspend fun deleteProvider(@Path("providerId") providerId: String): ApiEnvelope<Unit?>

    @POST("providers/{providerId}/test")
    suspend fun testProvider(
        @Path("providerId") providerId: String,
        @Body body: ProviderTestRequest,
    ): ApiEnvelope<ProviderTestResultDto>
}
