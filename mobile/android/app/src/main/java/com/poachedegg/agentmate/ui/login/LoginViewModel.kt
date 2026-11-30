package com.poachedegg.agentmate.ui.login

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AuthRepository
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

/** 登录页状态：字段值、错误、提交进度；submitError 为后端返回的中文说明 */
data class LoginUiState(
    val email: String = "",
    val password: String = "",
    val emailError: AuthFormValidator.EmailError? = null,
    val passwordError: AuthFormValidator.PasswordError? = null,
    val isSubmitting: Boolean = false,
    /** 提交失败的整体错误文案（来自后端 message），null 表示无 */
    val submitError: String? = null,
)

/** 登录成功后的去向：普通账号进主界面；待改密码账号进强制改密页 */
sealed interface LoginDestination {
    data object Home : LoginDestination

    data object ForceChangePassword : LoginDestination
}

@HiltViewModel
class LoginViewModel @Inject constructor(
    private val authRepository: AuthRepository,
    savedStateHandle: SavedStateHandle,
) : ViewModel() {

    private val _uiState = MutableStateFlow(
        LoginUiState(email = savedStateHandle.get<String>(KEY_PREFILLED_EMAIL).orEmpty()),
    )
    val uiState: StateFlow<LoginUiState> = _uiState

    init {
        // 注册成功回登录页时经 SavedStateHandle 预填邮箱；ViewModel 在此之前已创建，
        // 所以要监听该值的变化，而不是只在构造时读一次
        viewModelScope.launch {
            savedStateHandle.getStateFlow(KEY_PREFILLED_EMAIL, "")
                .collect { email ->
                    if (email.isNotEmpty()) {
                        _uiState.update { it.copy(email = email) }
                    }
                }
        }
    }

    /** 一次性事件：登录成功及去向 */
    private val _destination = MutableSharedFlow<LoginDestination>(
        extraBufferCapacity = 1,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    val destination: SharedFlow<LoginDestination> = _destination.asSharedFlow()

    fun onEmailChange(value: String) {
        _uiState.update { it.copy(email = value, emailError = null, submitError = null) }
    }

    fun onPasswordChange(value: String) {
        _uiState.update { it.copy(password = value, passwordError = null, submitError = null) }
    }

    /** 输入法「前往」与按钮共用 */
    fun submit() {
        val state = _uiState.value
        if (state.isSubmitting) return

        val emailError = AuthFormValidator.validateEmail(state.email)
        val passwordError = AuthFormValidator.validatePassword(state.password)
        if (emailError != null || passwordError != null) {
            _uiState.update { it.copy(emailError = emailError, passwordError = passwordError) }
            return
        }

        _uiState.update { it.copy(isSubmitting = true, submitError = null) }
        viewModelScope.launch {
            authRepository.login(state.email.trim(), state.password)
                .onSuccess { user ->
                    _uiState.update { it.copy(isSubmitting = false) }
                    _destination.tryEmit(
                        if (user.mustChangePassword) LoginDestination.ForceChangePassword else LoginDestination.Home,
                    )
                }
                .onFailure { error ->
                    _uiState.update { it.copy(isSubmitting = false, submitError = error.message) }
                }
        }
    }

    companion object {
        /** 注册成功回登录页时经 SavedStateHandle 预填邮箱 */
        const val KEY_PREFILLED_EMAIL = "prefilled_email"
    }
}
