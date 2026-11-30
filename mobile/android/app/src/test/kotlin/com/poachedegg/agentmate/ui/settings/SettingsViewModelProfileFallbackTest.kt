package com.poachedegg.agentmate.ui.settings

import com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore
import com.poachedegg.agentmate.data.local.cache.CachedAccountProfile
import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.PersonalizationPrefs
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.data.repository.VoiceOption
import com.poachedegg.agentmate.data.repository.VoiceRepository
import com.poachedegg.agentmate.data.repository.VoiceSettingsRepository
import com.poachedegg.agentmate.model.User
import com.poachedegg.agentmate.ui.theme.ColorMode
import com.poachedegg.agentmate.ui.theme.UiSize
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test
import java.io.File

/**
 * 设置页账号卡的资料回退单测（假仓库 + 假缓存，不连真实服务）：断网拉取失败
 * 回退缓存的昵称与头像；缓存为空保持占位；在线成功用网络结果。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SettingsViewModelProfileFallbackTest {

    private class FakeAppearanceRepository : AppearanceRepository {
        override val personalization = MutableStateFlow(PersonalizationPrefs())
        override suspend fun setColorMode(mode: ColorMode) {}
        override suspend fun setCustomColors(primary: Int, secondary: Int) {}
        override suspend fun setUiSize(size: UiSize) {}
        override suspend fun importChatBackground(uriString: String): Boolean = false
        override suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int) {}
        override suspend fun resetChatBackground() {}
    }

    private class FakeVoiceRepository : VoiceRepository {
        override suspend fun transcribe(wav: ByteArray, fileName: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun synthesizeSpeech(text: String, voice: String?) =
            Result.failure<com.poachedegg.agentmate.media.SpeechAudioStream>(UnsupportedOperationException())

        override suspend fun listVoices(): Result<List<VoiceOption>> =
            Result.success(emptyList())
    }

    private class FakeVoiceSettingsRepository : VoiceSettingsRepository {
        override val ttsVoice = MutableStateFlow<String?>("stella")
        override val autoReadEnabled = MutableStateFlow(false)
        override suspend fun setTtsVoice(id: String?) {}
        override suspend fun setAutoReadEnabled(enabled: Boolean) {}
    }

    private class FakeProfileCache : AccountProfileCacheStore {
        var cached: CachedAccountProfile? = null
        override suspend fun putUser(user: User) {}
        override suspend fun putAvatarUrl(fileId: String, url: String) {}
        override suspend fun read() = cached
        override suspend fun clear() {
            cached = null
        }
    }

    /** 可脚本化的用户仓库 */
    private class FakeUserRepository : UserRepository {
        var currentUserResult: Result<User> = Result.failure(UnsupportedOperationException())
        override suspend fun getCurrentUser(): Result<User> = currentUserResult
        override suspend fun updateProfile(nickname: String?, avatarFileId: String?) =
            Result.failure<User>(UnsupportedOperationException())

        override suspend fun changePassword(oldPassword: String, newPassword: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun uploadAvatar(file: File, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun fetchAvatarUrl(fileId: String) =
            Result.failure<String>(UnsupportedOperationException())
    }

    private fun cachedProfile(nickname: String = "缓存昵称", avatarUrl: String? = "https://oss/file-1") =
        CachedAccountProfile(
            userId = "u-1",
            email = "u@example.com",
            nickname = nickname,
            avatarFileId = "file-1",
            avatarUrl = avatarUrl,
        )

    private fun user(nickname: String = "测试用户") = User(
        id = "u-1",
        email = "u@example.com",
        nickname = nickname,
        avatarFileId = "file-1",
        role = "user",
    )

    private fun TestScope.newViewModel(
        userRepo: FakeUserRepository,
        profileCache: FakeProfileCache,
    ): SettingsViewModel = SettingsViewModel(
        userRepository = userRepo,
        appearanceRepository = FakeAppearanceRepository(),
        voiceRepository = FakeVoiceRepository(),
        voiceSettings = FakeVoiceSettingsRepository(),
        profileCache = profileCache,
    )

    private fun fallbackTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    @Test
    fun `拉取失败时回退缓存的昵称与头像`() = fallbackTest {
        val profileCache = FakeProfileCache().apply { cached = cachedProfile() }
        val userRepo = FakeUserRepository().apply {
            currentUserResult = Result.failure(java.io.IOException("网络不可用"))
        }

        val vm = newViewModel(userRepo, profileCache)

        val account = vm.account.value
        assertFalse(account.isLoading)
        assertEquals("缓存昵称", account.user?.nickname)
        assertEquals("https://oss/file-1", account.avatarUrl)
    }

    @Test
    fun `拉取成功用在线结果`() = fallbackTest {
        val userRepo = FakeUserRepository().apply {
            currentUserResult = Result.success(user(nickname = "在线昵称"))
        }

        val vm = newViewModel(userRepo, FakeProfileCache())

        assertEquals("在线昵称", vm.account.value.user?.nickname)
    }

    @Test
    fun `拉取失败且无缓存时保持占位`() = fallbackTest {
        val userRepo = FakeUserRepository().apply {
            currentUserResult = Result.failure(java.io.IOException("网络不可用"))
        }

        val vm = newViewModel(userRepo, FakeProfileCache())

        val account = vm.account.value
        assertFalse(account.isLoading)
        assertNull(account.user)
        assertNull(account.avatarUrl)
    }

    @Test
    fun `缓存没有头像时只回退昵称`() = fallbackTest {
        val profileCache = FakeProfileCache().apply {
            cached = cachedProfile(avatarUrl = null)
        }
        val userRepo = FakeUserRepository().apply {
            currentUserResult = Result.failure(java.io.IOException("网络不可用"))
        }

        val vm = newViewModel(userRepo, profileCache)

        val account = vm.account.value
        assertEquals("缓存昵称", account.user?.nickname)
        assertNull(account.avatarUrl)
    }
}
