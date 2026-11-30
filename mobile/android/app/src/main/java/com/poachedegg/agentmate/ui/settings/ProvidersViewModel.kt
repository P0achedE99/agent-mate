package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderTestResult
import com.poachedegg.agentmate.model.ProviderType
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 渠道列表页状态 */
data class ProvidersUiState(
    val isLoading: Boolean = true,
    val isRefreshing: Boolean = false,
    val providers: List<Provider> = emptyList(),
    val error: String? = null,
    /** 正在测试的渠道 ID → 测试结果 */
    val testResults: Map<String, ProviderTestResult> = emptyMap(),
    val testingProviderId: String? = null,
    /** 删除失败的提示（后端中文说明，如渠道仍被智能体引用） */
    val actionError: String? = null,
)

@HiltViewModel
class ProvidersViewModel @Inject constructor(
    private val providerRepository: ProviderRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(ProvidersUiState())
    val uiState: StateFlow<ProvidersUiState> = _uiState

    /** 一次性事件：删除成功 */
    private val _deleted = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val deleted: SharedFlow<Unit> = _deleted.asSharedFlow()

    init {
        refresh()
    }

    fun refresh() {
        if (_uiState.value.isRefreshing) return
        _uiState.update { it.copy(isRefreshing = true) }
        viewModelScope.launch {
            providerRepository.listProviders().fold(
                onSuccess = { providers ->
                    _uiState.update {
                        it.copy(isLoading = false, isRefreshing = false, providers = providers, error = null)
                    }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isLoading = false, isRefreshing = false, error = error.message) }
                },
            )
        }
    }

    /** 连通性测试：默认测渠道的第一个能力；结果直接更新到对应卡片 */
    fun testProvider(provider: Provider) {
        val capability = provider.capabilities.firstOrNull() ?: return
        if (_uiState.value.testingProviderId != null) return
        _uiState.update { it.copy(testingProviderId = provider.id) }
        viewModelScope.launch {
            providerRepository.testProvider(provider.id, capability, modelId = null).fold(
                onSuccess = { result ->
                    _uiState.update {
                        it.copy(
                            testingProviderId = null,
                            testResults = it.testResults + (provider.id to result),
                        )
                    }
                },
                onFailure = { error ->
                    // 测试接口本身失败（网络/权限）也作为一次失败结果展示
                    _uiState.update {
                        it.copy(
                            testingProviderId = null,
                            testResults = it.testResults + (
                                provider.id to ProviderTestResult(
                                    success = false,
                                    capability = capability,
                                    modelId = "",
                                    durationMs = 0,
                                    errorMessage = error.message,
                                    testedAt = "",
                                )
                                ),
                        )
                    }
                },
            )
        }
    }

    fun deleteProvider(providerId: String) {
        _uiState.update { it.copy(actionError = null) }
        viewModelScope.launch {
            providerRepository.deleteProvider(providerId).fold(
                onSuccess = {
                    _deleted.tryEmit(Unit)
                    refresh()
                },
                onFailure = { error ->
                    _uiState.update { it.copy(actionError = error.message) }
                },
            )
        }
    }
}

/** 渠道表单页状态（新建与编辑共用） */
data class ProviderFormUiState(
    val isLoading: Boolean = false,
    val error: String? = null,
    val fields: ProviderFields = ProviderFields(),
    val selectedCapabilities: Set<ProviderCapability> = emptySet(),
    val isSubmitting: Boolean = false,
    val isTesting: Boolean = false,
    val nameError: Boolean = false,
    val baseUrlError: Boolean = false,
    val apiKeyError: Boolean = false,
    val capabilityError: Boolean = false,
    /** 提交/测试失败的提示（后端中文说明） */
    val submitError: String? = null,
    /** 连通性测试结果 */
    val testResult: ProviderTestResult? = null,
    /** 编辑模式下的原渠道 */
    val original: Provider? = null,
) {
    val isEditMode: Boolean get() = original != null
}

/** 表单的字符串字段 */
data class ProviderFields(
    val name: String = "",
    /** 渠道类型，存领域枚举名 */
    val typeName: String = ProviderType.OPENAI_COMPATIBLE.name,
    val baseUrl: String = "",
    val apiKey: String = "",
    /** 每行一个「model_id|显示名」 */
    val modelsText: String = "",
    /** 语音合成的默认音色 ID（stella / tide）；null = 不设置（用内置默认星遥） */
    val speechVoice: String? = null,
)

@HiltViewModel
class ProviderFormViewModel @Inject constructor(
    savedStateHandle: SavedStateHandle,
    private val providerRepository: ProviderRepository,
) : ViewModel() {

    /** 新建时不带 providerId 参数 */
    private val providerId: String = savedStateHandle.get<String>("providerId").orEmpty()

    private val _uiState = MutableStateFlow(ProviderFormUiState())
    val uiState: StateFlow<ProviderFormUiState> = _uiState

    /** 一次性事件：保存成功 */
    private val _saved = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val saved: SharedFlow<Unit> = _saved.asSharedFlow()

    init {
        if (providerId.isNotEmpty()) {
            // 编辑模式：拉渠道详情回填（列表数据也可用，但详情更可靠）
            _uiState.update { it.copy(isLoading = true) }
            viewModelScope.launch {
                providerRepository.listProviders().fold(
                    onSuccess = { providers ->
                        val provider = providers.firstOrNull { it.id == providerId }
                        if (provider == null) {
                            _uiState.update { it.copy(isLoading = false, error = null) }
                        } else {
                            _uiState.update {
                                it.copy(
                                    isLoading = false,
                                    original = provider,
                                    fields = ProviderFields(
                                        name = provider.name,
                                        typeName = provider.type.name,
                                        baseUrl = provider.baseUrl,
                                        apiKey = "",
                                        modelsText = provider.models.joinToString(separator = "\n") { m ->
                                            if (m.displayName == m.modelId) {
                                                m.modelId
                                            } else {
                                                "${m.modelId}|${m.displayName}"
                                            }
                                        },
                                        // 编辑回填渠道已配置的默认音色
                                        speechVoice = provider.speechVoice,
                                    ),
                                    selectedCapabilities = provider.capabilities.toSet(),
                                )
                            }
                        }
                    },
                    onFailure = { error ->
                        _uiState.update { it.copy(isLoading = false, error = error.message) }
                    },
                )
            }
        }
    }

    fun onNameChange(v: String) = updateFields { copy(name = v) }
    fun onBaseUrlChange(v: String) = updateFields { copy(baseUrl = v) }
    fun onApiKeyChange(v: String) = updateFields { copy(apiKey = v) }
    fun onModelsTextChange(v: String) = updateFields { copy(modelsText = v) }

    fun onTypeChange(typeName: String) = updateFields { copy(typeName = typeName) }

    /** 渠道默认音色选择（null 表示不设置） */
    fun onSpeechVoiceChange(voice: String?) = updateFields { copy(speechVoice = voice) }

    fun onCapabilityToggle(capability: ProviderCapability, checked: Boolean) {
        _uiState.update {
            val nextCapabilities = if (checked) {
                it.selectedCapabilities + capability
            } else {
                it.selectedCapabilities - capability
            }
            // 取消勾选语音合成能力时自动清空默认音色（后端要求无 tts 能力时 speech_voice 必须为空）
            val nextFields = if (capability == ProviderCapability.TTS && !checked) {
                it.fields.copy(speechVoice = null)
            } else {
                it.fields
            }
            it.copy(
                fields = nextFields,
                selectedCapabilities = nextCapabilities,
                capabilityError = false,
                submitError = null,
            )
        }
    }

    /** 连通性测试（保存前也可用）：取渠道第一个能力 */
    fun testConnectivity() {
        val state = _uiState.value
        val original = state.original ?: return
        val capability = original.capabilities.firstOrNull() ?: return
        if (state.isTesting) return
        _uiState.update { it.copy(isTesting = true, submitError = null, testResult = null) }
        viewModelScope.launch {
            providerRepository.testProvider(original.id, capability, modelId = null).fold(
                onSuccess = { result ->
                    _uiState.update { it.copy(isTesting = false, testResult = result) }
                },
                onFailure = { error ->
                    _uiState.update {
                        it.copy(
                            isTesting = false,
                            testResult = ProviderTestResult(
                                success = false,
                                capability = capability,
                                modelId = "",
                                durationMs = 0,
                                errorMessage = error.message,
                                testedAt = "",
                            ),
                        )
                    }
                },
            )
        }
    }

    fun submit() {
        val state = _uiState.value
        if (state.isSubmitting) return

        var hasError = false
        val name = state.fields.name.trim()
        val baseUrl = state.fields.baseUrl.trim()
        if (name.isEmpty()) {
            _uiState.update { it.copy(nameError = true) }
            hasError = true
        }
        if (!baseUrl.startsWith("http://") && !baseUrl.startsWith("https://")) {
            _uiState.update { it.copy(baseUrlError = true) }
            hasError = true
        }
        // 新建必须给密钥；编辑留空表示保持原密钥
        if (state.fields.apiKey.isBlank() && !state.isEditMode) {
            _uiState.update { it.copy(apiKeyError = true) }
            hasError = true
        }
        if (state.selectedCapabilities.isEmpty()) {
            _uiState.update { it.copy(capabilityError = true) }
            hasError = true
        }
        if (hasError) return

        val speechVoice = if (ProviderCapability.TTS in state.selectedCapabilities) {
            state.fields.speechVoice?.takeIf { it.isNotBlank() }
        } else {
            null
        }
        val form = ProviderForm(
            name = name,
            type = ProviderType.valueOf(state.fields.typeName),
            baseUrl = baseUrl,
            apiKey = state.fields.apiKey.trim(),
            capabilities = state.selectedCapabilities.toList(),
            modelLines = state.fields.modelsText.lines(),
            speechVoice = speechVoice,
        )

        _uiState.update { it.copy(isSubmitting = true, submitError = null) }
        viewModelScope.launch {
            val result = if (state.isEditMode) {
                providerRepository.updateProvider(providerId, form)
            } else {
                providerRepository.createProvider(form)
            }
            result.fold(
                onSuccess = {
                    _uiState.update { it.copy(isSubmitting = false) }
                    _saved.tryEmit(Unit)
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isSubmitting = false, submitError = error.message) }
                },
            )
        }
    }

    private fun updateFields(reducer: ProviderFields.() -> ProviderFields) {
        _uiState.update {
            it.copy(
                fields = it.fields.reducer(),
                nameError = false,
                baseUrlError = false,
                apiKeyError = false,
                submitError = null,
            )
        }
    }
}
