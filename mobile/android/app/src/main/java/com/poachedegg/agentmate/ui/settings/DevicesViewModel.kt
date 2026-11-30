package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AuthRepository
import com.poachedegg.agentmate.model.Device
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

/** 设备管理页状态 */
data class DevicesUiState(
    val isLoading: Boolean = true,
    val devices: List<Device> = emptyList(),
    val error: String? = null,
    /** 正在下线的设备 ID，用于行内转圈 */
    val revokingDeviceId: String? = null,
    /** 下线失败的提示（后端中文说明） */
    val actionError: String? = null,
)

@HiltViewModel
class DevicesViewModel @Inject constructor(
    private val authRepository: AuthRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(DevicesUiState())
    val uiState: StateFlow<DevicesUiState> = _uiState

    /** 一次性事件：下线成功（刷新列表即可体现） */
    private val _revoked = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val revoked: SharedFlow<Unit> = _revoked.asSharedFlow()

    init {
        load()
    }

    fun load() {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, error = null) }
            authRepository.listDevices().fold(
                onSuccess = { devices ->
                    _uiState.update { it.copy(isLoading = false, devices = devices, error = null) }
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isLoading = false, error = error.message) }
                },
            )
        }
    }

    /** 把某个非当前设备下线 */
    fun revoke(deviceId: String) {
        if (_uiState.value.revokingDeviceId != null) return
        _uiState.update { it.copy(revokingDeviceId = deviceId, actionError = null) }
        viewModelScope.launch {
            authRepository.revokeDevice(deviceId).fold(
                onSuccess = {
                    _uiState.update { it.copy(revokingDeviceId = null) }
                    _revoked.tryEmit(Unit)
                    // 重新拉列表体现最新状态
                    load()
                },
                onFailure = { error ->
                    _uiState.update { it.copy(revokingDeviceId = null, actionError = error.message) }
                },
            )
        }
    }
}
