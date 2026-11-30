package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.PresignedUrlRequest
import com.poachedegg.agentmate.data.remote.UserApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.unwrapUnit
import com.poachedegg.agentmate.data.remote.dto.ChangePasswordRequest
import com.poachedegg.agentmate.data.remote.dto.UpdateUserRequest
import com.poachedegg.agentmate.data.remote.dto.UserDto
import com.poachedegg.agentmate.model.User
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.asRequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.File
import javax.inject.Inject
import javax.inject.Singleton

/** 用户仓库：当前用户、修改资料、修改密码、头像上传与临时地址 */
interface UserRepository {

    suspend fun getCurrentUser(): Result<User>

    /** 只更新非 null 的字段 */
    suspend fun updateProfile(nickname: String?, avatarFileId: String?): Result<User>

    suspend fun changePassword(oldPassword: String, newPassword: String): Result<Unit>

    /** 以 avatar 用途上传头像文件，返回文件 ID */
    suspend fun uploadAvatar(file: File, mimeType: String): Result<String>

    /** 用文件 ID 换取预签名临时地址，供图片加载使用 */
    suspend fun fetchAvatarUrl(fileId: String): Result<String>
}

@Singleton
class UserRepositoryImpl @Inject constructor(
    private val userApi: UserApi,
    private val fileApi: FileApi,
    private val json: Json,
    /**
     * 账号资料的离线缓存写穿：getCurrentUser / fetchAvatarUrl 成功即覆盖写
     * （失败静默，不影响在线路径）。手工构造（既有单测）默认空实现；生产由
     * Hilt 注入 Room 实现。
     */
    private val profileCache: com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore =
        com.poachedegg.agentmate.data.local.cache.NoopAccountProfileCacheStore,
) : UserRepository {

    override suspend fun getCurrentUser(): Result<User> = runCatching {
        unwrap(json) { userApi.getCurrentUser() }.toDomain()
    }.onSuccess { user ->
        // 写穿：离线兜底展示（抽屉底部 / 设置页 / 资料页头部）据此有据可读
        profileCache.putUser(user)
    }

    override suspend fun updateProfile(nickname: String?, avatarFileId: String?): Result<User> =
        runCatching {
            unwrap(json) {
                userApi.updateCurrentUser(UpdateUserRequest(nickname = nickname, avatarFileId = avatarFileId))
            }.toDomain()
        }

    override suspend fun changePassword(oldPassword: String, newPassword: String): Result<Unit> =
        runCatching {
            unwrapUnit(json) {
                userApi.changePassword(ChangePasswordRequest(currentPassword = oldPassword, newPassword = newPassword))
            }
        }

    override suspend fun uploadAvatar(file: File, mimeType: String): Result<String> =
        withContext(Dispatchers.IO) {
            runCatching {
                val mediaType = mimeType.toMediaType()
                val part = MultipartBody.Part.createFormData(
                    name = "file",
                    filename = file.name,
                    body = file.asRequestBody(mediaType),
                )
                val purpose = "avatar".toRequestBody("text/plain".toMediaType())
                unwrap(json) { fileApi.uploadFile(part, purpose) }.id
            }
        }

    override suspend fun fetchAvatarUrl(fileId: String): Result<String> = runCatching {
        unwrap(json) {
            fileApi.createPresignedUrl(fileId, PresignedUrlRequest(expiresIn = AVATAR_URL_TTL_SECONDS))
        }.url
    }.onSuccess { url ->
        // 写穿：离线时 Coil 按这条地址命中磁盘缓存出图（fileId 不符时缓存侧自会拒写）
        profileCache.putAvatarUrl(fileId, url)
    }

    private fun UserDto.toDomain() = User(
        id = id,
        email = email,
        nickname = nickname,
        avatarFileId = avatarFileId,
        role = role,
        mustChangePassword = mustChangePassword,
    )

    private companion object {
        const val AVATAR_URL_TTL_SECONDS = 3600
    }
}
