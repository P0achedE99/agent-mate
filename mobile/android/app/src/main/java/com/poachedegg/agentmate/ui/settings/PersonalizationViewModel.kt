package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.PersonalizationPrefs
import com.poachedegg.agentmate.ui.theme.ColorMode
import com.poachedegg.agentmate.ui.theme.UiSize
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * 个性化 ViewModel：配色方式/自定义主副色/界面大小/聊天背景的读写，
 * 全部走 AppearanceRepository（只存本地，不连服务）。单独拆出来是为了让
 * 假仓库的单测不用拉起整个设置页依赖。
 * 背景图入口收 URI 字符串而不是 android.net.Uri：ViewModel 层不碰 Android
 * 类型，JVM 单测里 Uri.parse 不可用（mockable jar 返回 null）也不受影响。
 */
@HiltViewModel
class PersonalizationViewModel @Inject constructor(
    private val appearanceRepository: AppearanceRepository,
) : ViewModel() {

    /** 个性化偏好聚合；默认值与 PreferencesDataSource 的键默认值一致 */
    val personalization: StateFlow<PersonalizationPrefs> = appearanceRepository.personalization
        .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5000), PersonalizationPrefs())

    /** 背景图导入中：按钮转圈、防重复点击 */
    private val _importing = MutableStateFlow(false)
    val importing: StateFlow<Boolean> = _importing.asStateFlow()

    /** 导入失败提示（一次性事件，UI 消费后置空） */
    private val _importError = MutableStateFlow(false)
    val importError: StateFlow<Boolean> = _importError.asStateFlow()

    fun onColorModeChange(mode: ColorMode) {
        viewModelScope.launch { appearanceRepository.setColorMode(mode) }
    }

    fun onCustomColorsChange(primary: Int, secondary: Int) {
        viewModelScope.launch { appearanceRepository.setCustomColors(primary, secondary) }
    }

    fun onUiSizeChange(size: UiSize) {
        viewModelScope.launch { appearanceRepository.setUiSize(size) }
    }

    /** 导入相册选图（收选图器回传的 URI 字符串）；失败置 importError，不动现有背景 */
    fun onBackgroundPicked(uriString: String?) {
        if (uriString == null) return
        if (_importing.value) return
        _importing.value = true
        viewModelScope.launch {
            val ok = appearanceRepository.importChatBackground(uriString)
            _importing.value = false
            if (!ok) _importError.value = true
        }
    }

    fun onBackgroundParamsChange(brightness: Int, blurDp: Int, dimPercent: Int) {
        viewModelScope.launch {
            appearanceRepository.setChatBackgroundParams(brightness, blurDp, dimPercent)
        }
    }

    fun onBackgroundReset() {
        viewModelScope.launch { appearanceRepository.resetChatBackground() }
    }

    /** UI 消费完导入失败提示后调用 */
    fun consumeImportError() {
        _importError.value = false
    }
}
