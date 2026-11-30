package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.ChangePasswordRequest
import com.poachedegg.agentmate.data.remote.dto.UpdateUserRequest
import com.poachedegg.agentmate.data.remote.dto.UserDto
import com.poachedegg.agentmate.data.remote.dto.UserPreferencesDto
import retrofit2.http.Body
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.PUT

/** 用户接口：当前用户、修改资料、修改密码、个人偏好 */
interface UserApi {

    @GET("users/me")
    suspend fun getCurrentUser(): ApiEnvelope<UserDto>

    @PATCH("users/me")
    suspend fun updateCurrentUser(@Body body: UpdateUserRequest): ApiEnvelope<UserDto>

    @PUT("users/me/password")
    suspend fun changePassword(@Body body: ChangePasswordRequest): ApiEnvelope<Unit?>

    /** 读个人偏好：tone 未设置过按 auto 返回，未知键忽略 */
    @GET("auth/preferences")
    suspend fun getPreferences(): ApiEnvelope<UserPreferencesDto>

    /** 写个人偏好：整体重写本接口定义的键；custom 而描述为空 422 */
    @PUT("auth/preferences")
    suspend fun updatePreferences(@Body body: UserPreferencesDto): ApiEnvelope<UserPreferencesDto>
}
