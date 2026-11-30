package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.data.repository.VoiceOption
import com.poachedegg.agentmate.data.repository.VoiceRepository
import com.poachedegg.agentmate.data.repository.VoiceSettingsRepository
import com.poachedegg.agentmate.model.User
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 设置页账号卡片状态 */
data class AccountUiState(
    val isLoading: Boolean = true,
    val user: User? = null,
    /** 头像的预签名临时地址；无头像或换取失败时为 null */
    val avatarUrl: String? = null,
)

@HiltViewModel
class SettingsViewModel @Inject constructor(
    private val userRepository: UserRepository,
    private val appearanceRepository: AppearanceRepository,
    private val voiceRepository: VoiceRepository,
    private val voiceSettings: VoiceSettingsRepository,
    // 账号资料的离线缓存：拉取失败（断网）时回退渲染缓存的昵称与头像
    private val profileCache: com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore =
        com.poachedegg.agentmate.data.local.cache.NoopAccountProfileCacheStore,
) : ViewModel() {

    private val _account = MutableStateFlow(AccountUiState())
    val account: StateFlow<AccountUiState> = _account

    /** 当前朗读音色；null = 未设置（跟随渠道默认），等待偏好读取后更新 */
    val ttsVoice: StateFlow<String?> = voiceSettings.ttsVoice
        .stateIn(viewModelScope, SharingStarted.Eagerly, null)

    /** 音色候选：进设置页拉一次，失败时用契约固定的两种兜底 */
    private val _voices = MutableStateFlow(defaultVoices())
    val voices: StateFlow<List<VoiceOption>> = _voices

    init {
        loadAccount()
        loadVoices()
    }

    /** 设置页每次进入都拉一次当前用户，保证昵称/头像与资料页的修改同步 */
    fun loadAccount() {
        viewModelScope.launch {
            userRepository.getCurrentUser().fold(
                onSuccess = { user ->
                    val avatarUrl = user.avatarFileId?.let { fileId ->
                        userRepository.fetchAvatarUrl(fileId).getOrNull()
                    }
                    _account.value = AccountUiState(isLoading = false, user = user, avatarUrl = avatarUrl)
                },
                onFailure = {
                    // 拉取失败（断网 / 服务器不可达）：回退缓存的资料渲染头部；没有缓存才显示占位。
                    // 具体错误在子页面处理，这里不再另报
                    val cached = profileCache.read()
                    _account.value = if (cached != null) {
                        AccountUiState(isLoading = false, user = cached.toUser(), avatarUrl = cached.avatarUrl)
                    } else {
                        AccountUiState(isLoading = false, user = null)
                    }
                },
            )
        }
    }

    /** 音色选择立即生效并持久化；[id] 传 null 表示「跟随渠道」（清除已存音色） */
    fun onVoiceChange(id: String?) {
        viewModelScope.launch { voiceSettings.setTtsVoice(id) }
    }

    private fun loadVoices() {
        viewModelScope.launch {
            voiceRepository.listVoices().onSuccess { _voices.value = it }
        }
    }

    /** 契约固定两种音色；接口拉不到时的兜底清单（名称取自契约说明） */
    private fun defaultVoices(): List<VoiceOption> = listOf(
        VoiceOption(id = "stella", name = "星遥"),
        VoiceOption(id = "tide", name = "潮汐"),
    )
}
