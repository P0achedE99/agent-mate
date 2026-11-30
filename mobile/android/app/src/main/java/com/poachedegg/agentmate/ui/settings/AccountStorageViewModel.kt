package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AccountRepository
import com.poachedegg.agentmate.data.repository.AccountStorageClearOutcome
import com.poachedegg.agentmate.data.repository.AccountStorageSummary
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.CancellationException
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

/** 清除对话文件与语音的分批上限：单轮服务端最多处理 5000 个文件，10 轮 =
 * 5 万件，超出真实库存的量级——对象删除持续失败时 remaining 不会归零，
 * 不能无限打接口（接口限速 20 次/小时，空转还会烧掉配额） */
const val ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS = 10

/**
 * 已用进度（0–100 封顶防溢出）：进度条驱动，临近额度（≥ 90%）由界面转警示色。
 * limit 非正（异常载荷）按 0 处理，不出进度。
 */
internal fun storageUsagePercent(summary: AccountStorageSummary?): Int {
    val s = summary ?: return 0
    if (s.limitBytes <= 0L) return 0
    return Math.round(s.usedBytes * 100.0 / s.limitBytes).toInt().coerceIn(0, 100)
}

/** 存储卡片状态（概览 + 清除对话框的状态机收口在 [AccountStorageViewModel]） */
data class AccountStorageUiState(
    /** 存储概览；null = 还没拉到 */
    val summary: AccountStorageSummary? = null,
    /** 概览加载中 */
    val isLoading: Boolean = false,
    /** 概览加载失败：卡片内给重试入口，不刷整页错误（概览是辅助信息） */
    val loadFailed: Boolean = false,
    /** 清除对话框是否打开 */
    val showClearDialog: Boolean = false,
    val password: String = "",
    /** 本地校验：密码为空 */
    val passwordEmpty: Boolean = false,
    /** 清除进行中：提交按钮禁用防连点，对话框不可关闭 */
    val isClearing: Boolean = false,
    /** 就地错误（密码不正确等后端中文说明，或本地校验），可直接改密码重试 */
    val error: String? = null,
)

/** 一次性事件：清除完成 / 部分完成 / 中途失败已清掉若干件（结果提示由界面 Toast 展示） */
sealed interface AccountStorageEvent {
    /** 全部清完 */
    data class Cleared(val releasedBytes: Long, val releasedCount: Long) : AccountStorageEvent

    /** 仍有剩余（对象删除失败等），如实告知不能谎报清完 */
    data class PartiallyCleared(val releasedCount: Long, val remaining: Long) : AccountStorageEvent

    /** 清除循环中途失败（第二轮 429 / 网络失败等）：已清掉的件数如实带出 */
    data class Interrupted(val releasedCount: Long) : AccountStorageEvent
}

/**
 * 设置「存储空间」卡片：拉取 /api/v1/account/storage 概览（已用 / 上限与
 * 四类别小计，失败给重试入口）；「清除对话文件与语音」经密码二次确认后
 * 调 /api/v1/account/storage/clear，按 remaining 分批推进直到清完或零进展，
 * 结果给一次性事件，完成后刷新概览。
 */
@HiltViewModel
class AccountStorageViewModel @Inject constructor(
    private val accountRepository: AccountRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(AccountStorageUiState())
    val uiState: StateFlow<AccountStorageUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<AccountStorageEvent>(
        extraBufferCapacity = 1,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    val events: SharedFlow<AccountStorageEvent> = _events.asSharedFlow()

    init {
        load()
    }

    /** 拉取存储概览；失败留在卡片内给重试入口 */
    fun load() {
        if (_uiState.value.isLoading) return
        _uiState.update { it.copy(isLoading = true, loadFailed = false) }
        viewModelScope.launch {
            accountRepository.storageSummary().fold(
                onSuccess = { summary ->
                    _uiState.update { it.copy(isLoading = false, loadFailed = false, summary = summary) }
                },
                onFailure = {
                    _uiState.update { it.copy(isLoading = false, loadFailed = true) }
                },
            )
        }
    }

    // ---- 清除对话框 ----

    fun openClearDialog() {
        val state = _uiState.value
        // 清除进行中不开新对话框（防连点）
        if (state.isClearing) return
        _uiState.update {
            it.copy(showClearDialog = true, password = "", passwordEmpty = false, error = null)
        }
    }

    /** 提交中不可关闭（返回键 / 点外部都会走到这里） */
    fun dismissClearDialog() {
        if (_uiState.value.isClearing) return
        _uiState.update { it.copy(showClearDialog = false, password = "", passwordEmpty = false, error = null) }
    }

    fun onPasswordChange(value: String) {
        _uiState.update {
            it.copy(
                // 契约上限 64：超长输入截断（密码框复用 PasswordTextField）
                password = value.take(ACCOUNT_PASSWORD_MAX),
                passwordEmpty = false,
                error = null,
            )
        }
    }

    /**
     * 提交清除：密码为空就地提示；提交开始即清空输入框里的密码（不在内存
     * 多留一秒），请求用局部副本。成功关对话框发结果事件并刷新概览；中途
     * 失败（第二轮 429 / 网络失败等）留在对话框就地给出后端中文说明（可
     * 直接重试），已清掉的件数如实提示；概览一律刷新——部分批次可能已经
     * 清掉，概览要跟上实际存量。
     */
    fun submitClear() {
        val state = _uiState.value
        if (state.isClearing || !state.showClearDialog) return
        if (state.password.isEmpty()) {
            _uiState.update { it.copy(passwordEmpty = true) }
            return
        }
        val password = state.password
        _uiState.update { it.copy(isClearing = true, error = null, passwordEmpty = false, password = "") }
        viewModelScope.launch {
            val progress = clearStorageInRounds(password) { accountRepository.clearStorage(password) }
            val failure = progress.failure
            if (failure is CancellationException) throw failure
            if (failure == null) {
                _uiState.update { it.copy(isClearing = false, showClearDialog = false) }
                if (progress.remaining > 0) {
                    _events.tryEmit(
                        AccountStorageEvent.PartiallyCleared(progress.releasedCount, progress.remaining),
                    )
                } else {
                    _events.tryEmit(AccountStorageEvent.Cleared(progress.releasedBytes, progress.releasedCount))
                }
            } else {
                // 中途失败：留在对话框就地展示（可直接改密码重试）；已清掉的
                // 件数如实带出，不能让用户以为白跑了
                _uiState.update { it.copy(isClearing = false, error = failure.message) }
                if (progress.releasedCount > 0) {
                    _events.tryEmit(AccountStorageEvent.Interrupted(progress.releasedCount))
                }
            }
            // 无论成败都刷新概览：失败路径可能已清掉部分批次
            load()
        }
    }
}

/** 清除循环的累计结果：[failure] 非空表示中途失败（已清部分仍如实累计） */
internal data class ClearStorageProgress(
    val releasedBytes: Long,
    val releasedCount: Long,
    val remaining: Long,
    val failure: Throwable? = null,
)

/**
 * 分批推进的清除循环（纯逻辑，单测直接覆盖）：同一份密码循环调用清除接口，
 * 直到 remaining 归零或整轮零进展（对象存储故障时继续打只会空转）；轮数
 * 封顶 [ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS]。任何一轮失败不再继续：已清掉的
 * 部分如实累计进返回值，错误带在 [ClearStorageProgress.failure] 由调用方
 * 就地展示——中途断掉时「已清了 N 件」这个事实不能丢。
 */
internal suspend fun clearStorageInRounds(
    password: String,
    call: suspend (String) -> Result<AccountStorageClearOutcome>,
): ClearStorageProgress {
    var totalBytes = 0L
    var totalCount = 0L
    var remaining = 0L
    for (round in 0 until ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS) {
        // 结果只取一次：失败时不能再补一发请求（那会重复调用接口）
        val result = call(password)
        val outcome = result.getOrNull()
        if (outcome == null) {
            return ClearStorageProgress(
                releasedBytes = totalBytes,
                releasedCount = totalCount,
                remaining = remaining,
                failure = result.exceptionOrNull(),
            )
        }
        totalBytes += outcome.releasedBytes
        totalCount += outcome.releasedCount
        remaining = outcome.remaining
        // 已清完或整轮零进展：停止推进；轮数打满则带着剩余件数退出，不无限打
        if (remaining <= 0L || outcome.releasedCount <= 0L) break
    }
    return ClearStorageProgress(
        releasedBytes = totalBytes,
        releasedCount = totalCount,
        remaining = remaining,
    )
}
