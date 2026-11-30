package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.UserPreferenceRepository
import com.poachedegg.agentmate.data.repository.UserPreferences
import com.poachedegg.agentmate.model.ReplyTone
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 对话偏好页状态 */
data class ChatPreferencesUiState(
    /** 读取中：骨架与重试按钮共用 */
    val isLoading: Boolean = false,
    /** 读取失败（后端中文说明），就地展示并给重试 */
    val loadError: String? = null,
    /** 表单选中的语气；进入页面时从服务端回填 */
    val tone: ReplyTone = ReplyTone.AUTO,
    /** 自定义语气描述输入（本地截到 100 字，与服务端同上限） */
    val toneCustom: String = "",
    /** 调试模式开关（打开后新生成的回复记录运行轨迹） */
    val debugMode: Boolean = false,
    val isSaving: Boolean = false,
    /** 保存失败就地展示（保留当前选择，可直接重试） */
    val saveError: String? = null,
    /** 选了自定义但描述去空白后为空：保存前本地拦截 */
    val toneCustomError: Boolean = false,
    /** 最近一次成功读写到的服务端偏好；null 表示尚未成功加载 */
    val server: UserPreferences? = null,
) {
    /** 选「自定义」时才出现描述输入框 */
    val customInputVisible: Boolean get() = tone == ReplyTone.CUSTOM
}

/**
 * 对话偏好 ViewModel：回复语气的读回、选择与保存。偏好在服务端（唯一事实
 * 来源），不落本地 DataStore；保存成功后用服务端归一结果回填表单。
 */
@HiltViewModel
class ChatPreferencesViewModel @Inject constructor(
    private val repository: UserPreferenceRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(ChatPreferencesUiState())
    val uiState: StateFlow<ChatPreferencesUiState> = _uiState.asStateFlow()

    /** 一次性事件：保存成功（界面弹提示） */
    private val _saved = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val saved: SharedFlow<Unit> = _saved.asSharedFlow()

    init {
        load()
    }

    /** 进入页面读回并回填；失败就地展示，可整页重试 */
    fun load() {
        if (_uiState.value.isLoading) return
        _uiState.update { it.copy(isLoading = true, loadError = null) }
        viewModelScope.launch {
            repository.getPreferences().fold(
                onSuccess = { prefs ->
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            loadError = null,
                            tone = prefs.tone,
                            toneCustom = prefs.toneCustom,
                            debugMode = prefs.debugMode,
                            toneCustomError = false,
                            server = prefs,
                        )
                    }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isLoading = false, loadError = error.message) }
                },
            )
        }
    }

    /** 切换语气选项；离开「自定义」时顺带清掉空描述错误 */
    fun onToneChange(tone: ReplyTone) {
        _uiState.update {
            it.copy(
                tone = tone,
                toneCustomError = if (tone == ReplyTone.CUSTOM) it.toneCustomError else false,
                saveError = null,
            )
        }
    }

    /** 自定义语气描述输入：超过 100 字直接截断（服务端同上限，本地先行） */
    fun onToneCustomChange(text: String) {
        _uiState.update {
            it.copy(
                toneCustom = text.take(TONE_CUSTOM_MAX),
                toneCustomError = false,
                saveError = null,
            )
        }
    }

    /** 调试模式开关切换；保存整体提交，不影响语气取值 */
    fun onDebugModeChange(enabled: Boolean) {
        _uiState.update { it.copy(debugMode = enabled, saveError = null) }
    }

    /** 保存；自定义语气必须填描述（去空白后非空），失败保留选择可重试 */
    fun save() {
        val state = _uiState.value
        if (state.isSaving) return
        if (state.tone == ReplyTone.CUSTOM && state.toneCustom.isBlank()) {
            _uiState.update { it.copy(toneCustomError = true) }
            return
        }
        _uiState.update { it.copy(isSaving = true, saveError = null, toneCustomError = false) }
        viewModelScope.launch {
            // PUT 整体提交：语气与调试开关一起回传，改谁都不要重置另一个
            repository.updatePreferences(state.tone, state.toneCustom, state.debugMode).fold(
                onSuccess = { prefs ->
                    // 用服务端归一结果回填（非 custom 语气描述被清成空串）
                    _uiState.update {
                        it.copy(
                            isSaving = false,
                            saveError = null,
                            tone = prefs.tone,
                            toneCustom = prefs.toneCustom,
                            debugMode = prefs.debugMode,
                            server = prefs,
                        )
                    }
                    _saved.tryEmit(Unit)
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isSaving = false, saveError = error.message) }
                },
            )
        }
    }

    private companion object {
        const val TONE_CUSTOM_MAX = 100
    }
}
