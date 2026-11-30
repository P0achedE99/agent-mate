package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.AuthSessionDto
import com.poachedegg.agentmate.data.remote.dto.DevicePage
import com.poachedegg.agentmate.data.remote.dto.LoginRequest
import com.poachedegg.agentmate.data.remote.dto.LogoutRequest
import com.poachedegg.agentmate.data.remote.dto.RefreshTokenRequest
import com.poachedegg.agentmate.data.remote.dto.TokenPairDto
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.POST
import retrofit2.http.Path

/** 认证接口：登录、刷新令牌、登出、设备列表与下线（注册已随邀请码体系移除） */
interface AuthApi {

    @POST("auth/login")
    suspend fun login(@Body body: LoginRequest): ApiEnvelope<AuthSessionDto>

    @POST("auth/token/refresh")
    suspend fun refresh(@Body body: RefreshTokenRequest): ApiEnvelope<TokenPairDto>

    @POST("auth/logout")
    suspend fun logout(@Body body: LogoutRequest): ApiEnvelope<Unit?>

    @GET("auth/devices")
    suspend fun listDevices(
        @retrofit2.http.Query("page") page: Int,
        @retrofit2.http.Query("page_size") pageSize: Int,
    ): ApiEnvelope<DevicePage>

    @DELETE("auth/devices/{deviceId}")
    suspend fun revokeDevice(@Path("deviceId") deviceId: String): ApiEnvelope<Unit?>
}
