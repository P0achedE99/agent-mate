package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderTestResult
import com.poachedegg.agentmate.model.ProviderType
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 渠道表单 ViewModel 的默认音色状态测试（假仓库，不连服务）：
 * 勾选语音合成能力才可配置音色、取消勾选自动清空、编辑回填与提交值。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class ProviderFormViewModelSpeechVoiceTest {

    /** 可脚本化的渠道仓库：记录提交的表单与返回的列表 */
    private class FakeProviderRepository : ProviderRepository {
        val submittedForms = mutableListOf<ProviderForm>()
        var listResult: Result<List<Provider>> = Result.success(emptyList())
        var writeResult: Result<Provider> = Result.success(sampleProvider())

        override suspend fun listProviders(): Result<List<Provider>> = listResult

        override suspend fun createProvider(form: ProviderForm): Result<Provider> {
            submittedForms += form
            return writeResult
        }

        override suspend fun updateProvider(providerId: String, form: ProviderForm): Result<Provider> {
            submittedForms += form
            return writeResult
        }

        override suspend fun deleteProvider(providerId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun testProvider(
            providerId: String,
            capability: ProviderCapability,
            modelId: String?,
        ): Result<ProviderTestResult> = Result.failure(UnsupportedOperationException())
    }

    private companion object {
        fun sampleProvider(speechVoice: String? = null) = Provider(
            id = "p-1",
            name = "语音渠道",
            type = ProviderType.OPENAI_COMPATIBLE,
            baseUrl = "https://api.example.com/v1",
            apiKeyMasked = "aB****xZ",
            capabilities = listOf(ProviderCapability.TTS, ProviderCapability.CHAT),
            models = emptyList(),
            speechVoice = speechVoice,
            createdAt = "2026-01-01T00:00:00Z",
            updatedAt = "2026-01-01T00:00:00Z",
        )
    }

    private fun TestScope.newViewModel(
        repo: FakeProviderRepository,
        providerId: String? = null,
    ): ProviderFormViewModel {
        val handle = if (providerId == null) {
            SavedStateHandle()
        } else {
            SavedStateHandle(mapOf("providerId" to providerId))
        }
        return ProviderFormViewModel(savedStateHandle = handle, providerRepository = repo)
    }

    /** 走真实校验路径把表单提交出去 */
    private fun fillAndSubmit(vm: ProviderFormViewModel) {
        vm.onNameChange("语音渠道")
        vm.onBaseUrlChange("https://api.example.com/v1")
        vm.onApiKeyChange("sk-secret")
        vm.submit()
    }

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
    fun `取消勾选语音合成时自动清空默认音色`() = voiceTest {
        val vm = newViewModel(FakeProviderRepository())

        vm.onCapabilityToggle(ProviderCapability.TTS, true)
        vm.onSpeechVoiceChange("tide")
        assertEquals("tide", vm.uiState.value.fields.speechVoice)

        vm.onCapabilityToggle(ProviderCapability.TTS, false)
        assertNull("取消语音合成后音色应回到不设置", vm.uiState.value.fields.speechVoice)
    }

    @Test
    fun `编辑模式回填渠道已配置的默认音色`() = voiceTest {
        val repo = FakeProviderRepository().apply {
            listResult = Result.success(listOf(sampleProvider(speechVoice = "tide")))
        }

        val vm = newViewModel(repo, providerId = "p-1")

        assertEquals("tide", vm.uiState.value.fields.speechVoice)
        assertTrue(vm.uiState.value.selectedCapabilities.contains(ProviderCapability.TTS))
    }

    @Test
    fun `编辑模式渠道未配置音色时回填为不设置`() = voiceTest {
        val repo = FakeProviderRepository().apply {
            listResult = Result.success(listOf(sampleProvider(speechVoice = null)))
        }

        val vm = newViewModel(repo, providerId = "p-1")

        assertNull(vm.uiState.value.fields.speechVoice)
    }

    @Test
    fun `提交创建语音合成渠道时表单带上所选音色`() = voiceTest {
        val repo = FakeProviderRepository()
        val vm = newViewModel(repo)

        vm.onCapabilityToggle(ProviderCapability.TTS, true)
        vm.onSpeechVoiceChange("tide")
        fillAndSubmit(vm)

        val form = repo.submittedForms.single()
        assertEquals("tide", form.speechVoice)
        assertTrue(form.capabilities.contains(ProviderCapability.TTS))
    }

    @Test
    fun `提交未设置音色的渠道时表单音色为 null`() = voiceTest {
        val repo = FakeProviderRepository()
        val vm = newViewModel(repo)

        vm.onCapabilityToggle(ProviderCapability.TTS, true)
        fillAndSubmit(vm)

        assertNull(repo.submittedForms.single().speechVoice)
    }

    @Test
    fun `提交时音色不随语音合成能力一起勾选则不带音色`() = voiceTest {
        val repo = FakeProviderRepository()
        val vm = newViewModel(repo)

        // 先选了音色又取消语音合成（状态已被清空），只保留对话能力提交
        vm.onCapabilityToggle(ProviderCapability.TTS, true)
        vm.onSpeechVoiceChange("stella")
        vm.onCapabilityToggle(ProviderCapability.TTS, false)
        vm.onCapabilityToggle(ProviderCapability.CHAT, true)
        fillAndSubmit(vm)

        val form = repo.submittedForms.single()
        assertFalse(form.capabilities.contains(ProviderCapability.TTS))
        assertNull("无语音合成能力的渠道不应携带音色", form.speechVoice)
    }

    @Test
    fun `编辑提交保留渠道既有默认音色`() = voiceTest {
        val repo = FakeProviderRepository().apply {
            listResult = Result.success(listOf(sampleProvider(speechVoice = "stella")))
        }
        val vm = newViewModel(repo, providerId = "p-1")

        fillAndSubmit(vm)

        assertEquals("stella", repo.submittedForms.single().speechVoice)
    }

    @Test
    fun `编辑模式选择不设置或取消语音合成时提交 null 清除默认音色`() = voiceTest {
        val repo = FakeProviderRepository().apply {
            listResult = Result.success(listOf(sampleProvider(speechVoice = "tide")))
        }
        val vm = newViewModel(repo, providerId = "p-1")

        vm.onSpeechVoiceChange(null)
        vm.submit()

        assertNull("改回不设置时提交表单应为 null 以便仓库显式清除", repo.submittedForms.single().speechVoice)
    }

    @Test
    fun `服务端返回 422 speech_voice 说明时透传到表单错误提示`() = voiceTest {
        val repo = FakeProviderRepository().apply {
            writeResult = Result.failure(
                ApiException(
                    businessCode = 11211,
                    message = "speech_voice 仅适用于具备语音合成能力的渠道",
                    httpStatus = 422,
                ),
            )
        }
        val vm = newViewModel(repo)

        vm.onCapabilityToggle(ProviderCapability.TTS, true)
        vm.onSpeechVoiceChange("tide")
        fillAndSubmit(vm)

        assertEquals(
            "speech_voice 仅适用于具备语音合成能力的渠道",
            vm.uiState.value.submitError,
        )
    }
}
