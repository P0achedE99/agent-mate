package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.network.MustChangePasswordSignal
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.ui.login.AuthFormValidator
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

/** 修改密码页状态 */
data class ChangePasswordUiState(
    val oldPassword: String = "",
    val newPassword: String = "",
    val confirmPassword: String = "",
    val oldPasswordError: AuthFormValidator.PasswordError? = null,
    val newPasswordError: AuthFormValidator.PasswordError? = null,
    val confirmError: AuthFormValidator.ConfirmError? = null,
    val isSubmitting: Boolean = false,
    /** 后端中文说明（如「旧密码不正确」） */
    val submitError: String? = null,
)

@HiltViewModel
class ChangePasswordViewModel @Inject constructor(
    private val userRepository: UserRepository,
    private val mustChangePasswordSignal: MustChangePasswordSignal,
) : ViewModel() {

    private val _uiState = MutableStateFlow(ChangePasswordUiState())
    val uiState: StateFlow<ChangePasswordUiState> = _uiState

    /** 一次性事件：修改成功 */
    private val _changed = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val changed: SharedFlow<Unit> = _changed.asSharedFlow()

    fun onOldPasswordChange(v: String) = _uiState.update { it.copy(oldPassword = v, oldPasswordError = null, submitError = null) }
    fun onNewPasswordChange(v: String) = _uiState.update { it.copy(newPassword = v, newPasswordError = null, submitError = null) }
    fun onConfirmPasswordChange(v: String) = _uiState.update { it.copy(confirmPassword = v, confirmError = null, submitError = null) }

    fun submit() {
        val state = _uiState.value
        if (state.isSubmitting) return

        val oldError = AuthFormValidator.validatePassword(state.oldPassword)
        val newError = AuthFormValidator.validatePassword(state.newPassword)
        val confirmError = AuthFormValidator.validateConfirmPassword(state.newPassword, state.confirmPassword)
        if (oldError != null || newError != null || confirmError != null) {
            _uiState.update {
                it.copy(oldPasswordError = oldError, newPasswordError = newError, confirmError = confirmError)
            }
            return
        }

        _uiState.update { it.copy(isSubmitting = true, submitError = null) }
        viewModelScope.launch {
            userRepository.changePassword(state.oldPassword, state.newPassword).fold(
                onSuccess = {
                    // 服务端已解除强制改密标记，全局信号同步复位
                    mustChangePasswordSignal.clear()
                    _uiState.update { it.copy(isSubmitting = false) }
                    _changed.tryEmit(Unit)
                },
                onFailure = { error ->
                    _uiState.update { it.copy(isSubmitting = false, submitError = error.message) }
                },
            )
        }
    }
}
