package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore
import com.poachedegg.agentmate.data.local.cache.CachedAccountProfile
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.PresignedUrlRequest
import com.poachedegg.agentmate.data.remote.UserApi
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.FileAccessUrlDto
import com.poachedegg.agentmate.data.remote.dto.FileDto
import com.poachedegg.agentmate.data.remote.dto.UpdateUserRequest
import com.poachedegg.agentmate.data.remote.dto.UserDto
import kotlinx.coroutines.test.runTest
import okhttp3.MultipartBody
import okhttp3.RequestBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 用户仓库的资料缓存写穿单测（假接口 + 假缓存，不连真实服务）：getCurrentUser
 * 成功即整份入库、fetchAvatarUrl 成功即回填头像地址；两个失败路径都不写缓存。
 */
class UserRepositoryProfileCacheTest {

    /** 可脚本化的用户接口桩 */
    private class FakeUserApi(
        private val envelope: ApiEnvelope<UserDto>? = null,
        private val failure: Throwable? = null,
    ) : UserApi {
        override suspend fun getCurrentUser(): ApiEnvelope<UserDto> {
            failure?.let { throw it }
            return envelope ?: error("测试未注入 getCurrentUser 响应")
        }

        override suspend fun updateCurrentUser(body: UpdateUserRequest) =
            error("本测试不覆盖修改资料")

        override suspend fun changePassword(body: com.poachedegg.agentmate.data.remote.dto.ChangePasswordRequest) =
            error("本测试不覆盖改密")

        override suspend fun getPreferences() = error("本测试不覆盖偏好")
        override suspend fun updatePreferences(body: com.poachedegg.agentmate.data.remote.dto.UserPreferencesDto) =
            error("本测试不覆盖偏好")
    }

    private class FakeFileApi : FileApi {
        var presignedUrl: String? = null

        override suspend fun uploadFile(
            file: MultipartBody.Part,
            purpose: RequestBody,
        ): com.poachedegg.agentmate.data.remote.dto.ApiEnvelope<FileDto> =
            error("本测试不覆盖上传")

        override suspend fun createPresignedUrl(
            fileId: String,
            body: PresignedUrlRequest,
        ): ApiEnvelope<FileAccessUrlDto> {
            val url = presignedUrl ?: error("测试未注入预签名地址")
            return ApiEnvelope(code = 0, message = "ok", data = FileAccessUrlDto(url = url, expiresAt = "2026-01-01T01:00:00Z"))
        }

        override suspend fun downloadContent(
            fileId: String,
            disposition: String?,
        ): retrofit2.Response<okhttp3.ResponseBody> = error("本测试不覆盖文件内容下载")
    }

    /** 记录写入的假资料缓存 */
    private class RecordingProfileCache : AccountProfileCacheStore {
        val putUsers = mutableListOf<com.poachedegg.agentmate.model.User>()
        val avatarUrls = mutableListOf<Pair<String, String>>()
        var cached: CachedAccountProfile? = null

        override suspend fun putUser(user: com.poachedegg.agentmate.model.User) {
            putUsers += user
            cached = CachedAccountProfile(
                userId = user.id,
                email = user.email,
                nickname = user.nickname,
                avatarFileId = user.avatarFileId,
                avatarUrl = null,
            )
        }

        override suspend fun putAvatarUrl(fileId: String, url: String) {
            avatarUrls += fileId to url
        }

        override suspend fun read(): CachedAccountProfile? = cached
        override suspend fun clear() {
            cached = null
        }
    }

    private fun userDto(nickname: String = "测试用户", avatarFileId: String? = "file-1") = UserDto(
        id = "u-1",
        email = "u@example.com",
        nickname = nickname,
        avatarFileId = avatarFileId,
        role = "user",
        status = "active",
        createdAt = "2026-01-01T00:00:00Z",
    )

    private val json = kotlinx.serialization.json.Json

    @Test
    fun `getCurrentUser 成功即资料入库`() = runTest {
        val cache = RecordingProfileCache()
        val fileApi = FakeFileApi().apply { presignedUrl = "https://oss/file-1" }
        val repo = UserRepositoryImpl(
            userApi = FakeUserApi(envelope = ApiEnvelope(code = 0, message = "ok", data = userDto())),
            fileApi = fileApi,
            json = json,
            profileCache = cache,
        )

        val result = repo.getCurrentUser()

        assertTrue(result.isSuccess)
        assertEquals(listOf("u-1"), cache.putUsers.map { it.id })
        assertEquals("测试用户", cache.putUsers.single().nickname)
    }

    @Test
    fun `getCurrentUser 失败不写缓存`() = runTest {
        val cache = RecordingProfileCache()
        val repo = UserRepositoryImpl(
            userApi = FakeUserApi(failure = java.io.IOException("网络不可用")),
            fileApi = FakeFileApi(),
            json = json,
            profileCache = cache,
        )

        assertTrue(repo.getCurrentUser().isFailure)
        assertTrue(cache.putUsers.isEmpty())
    }

    @Test
    fun `fetchAvatarUrl 成功即回填头像地址`() = runTest {
        val cache = RecordingProfileCache()
        val fileApi = FakeFileApi().apply { presignedUrl = "https://oss/presigned" }
        val repo = UserRepositoryImpl(
            userApi = FakeUserApi(envelope = ApiEnvelope(code = 0, message = "ok", data = userDto())),
            fileApi = fileApi,
            json = json,
            profileCache = cache,
        )

        val url = repo.fetchAvatarUrl("file-1")

        assertEquals("https://oss/presigned", url.getOrNull())
        assertEquals(listOf("file-1" to "https://oss/presigned"), cache.avatarUrls)
    }

    @Test
    fun `fetchAvatarUrl 失败不写缓存`() = runTest {
        val cache = RecordingProfileCache()
        val repo = UserRepositoryImpl(
            userApi = FakeUserApi(envelope = ApiEnvelope(code = 0, message = "ok", data = userDto())),
            fileApi = FakeFileApi().apply { presignedUrl = null },
            json = json,
            profileCache = cache,
        )

        assertTrue(repo.fetchAvatarUrl("file-1").isFailure)
        assertTrue(cache.avatarUrls.isEmpty())
        assertNull(cache.read())
    }
}
