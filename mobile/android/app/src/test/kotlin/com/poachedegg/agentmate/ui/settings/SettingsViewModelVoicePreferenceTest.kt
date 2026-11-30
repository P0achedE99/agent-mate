package com.poachedegg.agentmate.ui.settings

import com.poachedegg.agentmate.data.local.cache.NoopAccountProfileCacheStore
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
import org.junit.Assert.assertNull
import org.junit.Test
import java.io.File

/**
 * 设置页朗读音色偏好测试（假仓库，不连服务）：
 * 「跟随渠道」用 null 表达（未设置过的用户默认即跟随渠道），
 * 选择具体音色与切回跟随渠道都会立即持久化。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SettingsViewModelVoicePreferenceTest {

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

    /** 音色偏好存在内存里，初始值可脚本化（null = 从未设置过） */
    private class FakeVoiceSettingsRepository(
        initialVoice: String? = null,
    ) : VoiceSettingsRepository {
        val voiceState = MutableStateFlow(initialVoice)
        val savedVoices = mutableListOf<String?>()

        override val ttsVoice: Flow<String?> = voiceState
        override val autoReadEnabled = MutableStateFlow(false)

        override suspend fun setTtsVoice(id: String?) {
            savedVoices += id
            voiceState.value = id
        }

        override suspend fun setAutoReadEnabled(enabled: Boolean) {}
    }

    private class FakeUserRepository : UserRepository {
        override suspend fun getCurrentUser(): Result<User> =
            Result.failure(java.io.IOException("网络不可用"))

        override suspend fun updateProfile(nickname: String?, avatarFileId: String?) =
            Result.failure<User>(UnsupportedOperationException())

        override suspend fun changePassword(oldPassword: String, newPassword: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun uploadAvatar(file: File, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun fetchAvatarUrl(fileId: String) =
            Result.failure<String>(UnsupportedOperationException())
    }

    private fun TestScope.newViewModel(
        voiceSettings: FakeVoiceSettingsRepository,
    ): SettingsViewModel = SettingsViewModel(
        userRepository = FakeUserRepository(),
        appearanceRepository = FakeAppearanceRepository(),
        voiceRepository = FakeVoiceRepository(),
        voiceSettings = voiceSettings,
        profileCache = NoopAccountProfileCacheStore,
    )

    private fun voiceTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    @Test
    fun `从未设置过音色的用户初始为跟随渠道`() = voiceTest {
        val settings = FakeVoiceSettingsRepository(initialVoice = null)

        val vm = newViewModel(settings)

        assertNull("偏好为空时应处于跟随渠道", vm.ttsVoice.value)
    }

    @Test
    fun `已存音色的用户初始为该音色`() = voiceTest {
        val settings = FakeVoiceSettingsRepository(initialVoice = "tide")

        val vm = newViewModel(settings)

        assertEquals("tide", vm.ttsVoice.value)
    }

    @Test
    fun `选择具体音色立即持久化`() = voiceTest {
        val settings = FakeVoiceSettingsRepository(initialVoice = null)
        val vm = newViewModel(settings)

        vm.onVoiceChange("tide")

        assertEquals(listOf<String?>("tide"), settings.savedVoices)
        assertEquals("tide", vm.ttsVoice.value)
    }

    @Test
    fun `选择跟随渠道会清除已存音色`() = voiceTest {
        val settings = FakeVoiceSettingsRepository(initialVoice = "stella")
        val vm = newViewModel(settings)

        vm.onVoiceChange(null)

        assertEquals(listOf<String?>(null), settings.savedVoices)
        assertNull(vm.ttsVoice.value)
    }
}
