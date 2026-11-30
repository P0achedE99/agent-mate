package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.SavedStateHandle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AccountExportDraft
import com.poachedegg.agentmate.data.repository.AccountLocalCleanup
import com.poachedegg.agentmate.data.repository.AccountRepository
import com.poachedegg.agentmate.data.repository.ExportCache
import com.poachedegg.agentmate.data.repository.ExportDelivery
import com.poachedegg.agentmate.notifications.NotificationCenter
import com.poachedegg.agentmate.ui.main.MainConversationCache
import com.poachedegg.agentmate.ui.chat.ChatDraftMemory
import dagger.hilt.android.lifecycle.HiltViewModel
import java.io.File
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import javax.inject.Inject

/** 高危操作种类：三张卡片各对应一个密码对话框形态 */
enum class AccountDataOp { EXPORT, CLEAR_CONVERSATIONS, DELETE_ACCOUNT }

/** 密码上限（契约 AccountPasswordRequest.password maxLength=64） */
const val ACCOUNT_PASSWORD_MAX = 64

/** 轻提示 / 提示位的文案 key（界面映射到资源后展示，展示一次即消费） */
const val SUCCESS_EXPORT_SAVED = "export_saved"
const val HINT_EXPORT_NOT_SAVED = "hint_export_not_saved"
const val HINT_EXPORT_SAVE_FAILED = "hint_export_save_failed"
const val HINT_EXPORT_DRAFT_MISSING = "hint_export_draft_missing"

/** 账号与数据页状态（密码对话框的状态机在 [AccountDataViewModel] 里收口） */
data class AccountDataUiState(
    /** 当前打开的对话框对应的操作；null = 没有对话框 */
    val activeOp: AccountDataOp? = null,
    val password: String = "",
    /** 请求在途：提交按钮禁用防连点；对话框不可关闭 */
    val isSubmitting: Boolean = false,
    /** 就地错误（密码不正确等后端中文说明，或本地校验），可直接改密码重试 */
    val error: String? = null,
    /** 本地校验：密码为空 */
    val passwordEmpty: Boolean = false,
    /** 注销的勾选门控：未勾选「不可恢复」不能提交 */
    val confirmNoRestore: Boolean = false,
    /** 成功轻提示文案 key（导出已保存），展示后由界面清掉 */
    val successMessage: String? = null,
    /** 提示位文案 key（未保存 / 保存失败 / 草稿丢失），展示后由界面清掉 */
    val hint: String? = null,
    /** 进程被杀恢复出未收尾的导出草稿：等界面就绪后由 [resumePendingExport] 拉起保存框 */
    val pendingExportResume: Boolean = false,
)

/** 一次性事件：导出草稿就绪（去选保存位置）、清空完成、注销完成 */
sealed interface AccountDataEvent {
    data class ExportReady(val draftFile: File, val suggestedName: String) : AccountDataEvent
    data class ConversationsCleared(val deletedCount: Int) : AccountDataEvent
    data object AccountDeleted : AccountDataEvent
}

/**
 * 账号与数据页：三个高危操作共用一个密码对话框状态机——
 * 提交中禁用按钮且对话框不可关闭（返回键 / 点外部都不关）；
 * 密码错误就地提示且可直接重试；提交后（无论成败）清空密码框；
 * 注销额外要求勾选「我已了解此操作不可恢复」；任何 15201 由全局信号接管。
 * 导出草稿的路径与建议名存进 [SavedStateHandle]：系统保存框打开期间进程被杀，
 * 恢复后仍能完成「保存 / 取消」的收尾（草稿文件无论哪个出口都会删掉）。
 */
@HiltViewModel
class AccountDataViewModel @Inject constructor(
    private val savedStateHandle: SavedStateHandle,
    private val accountRepository: AccountRepository,
    private val exportCache: ExportCache,
    /** 导出交付：草稿拷到用户选的目标位置（实现持 Context，这里只传字符串） */
    private val exportDelivery: ExportDelivery,
    private val localCleanup: AccountLocalCleanup,
    // 清空对话后主对话缓存与各会话草稿一并作废：引导页重新取或建主对话
    private val mainConversationCache: MainConversationCache,
    private val chatDraftMemory: ChatDraftMemory,
    // 注销成功后与 15201 全局路径同口径：角标清零
    private val notificationCenter: NotificationCenter,
    // 清空全部对话时本地媒体（对话图片/视频）一并清空（手工构造默认空实现，既有单测不感知）
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
    /** 草稿拷贝所在调度器：生产为 IO；单测注入虚拟时间调度器以便稳定驱动 */
    @com.poachedegg.agentmate.di.IoDispatcher private val ioDispatcher: kotlinx.coroutines.CoroutineDispatcher,
) : ViewModel() {

    private val _uiState = MutableStateFlow(AccountDataUiState())
    val uiState: StateFlow<AccountDataUiState> = _uiState

    private val _events = MutableSharedFlow<AccountDataEvent>(
        extraBufferCapacity = 1,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    val events: SharedFlow<AccountDataEvent> = _events.asSharedFlow()

    /** 导出草稿（等待用户选保存位置期间持有）；路径同步进 SavedStateHandle */
    private var pendingDraft: File? = null

    init {
        // 进程被杀后恢复：系统保存框已随进程消失，若草稿还在就重新拉起保存框，
        // 让用户把「已生成但未保存」的导出收尾
        val restoredPath = savedStateHandle.get<String>(KEY_DRAFT_PATH)
        val restoredName = savedStateHandle.get<String>(KEY_DRAFT_NAME)
        if (restoredPath != null && restoredName != null) {
            val file = File(restoredPath)
            if (file.exists()) {
                pendingDraft = file
                // 不在 init 里直接发事件：SharedFlow 无订阅者时会丢，等界面就绪后拉起
                _uiState.update { it.copy(pendingExportResume = true) }
            } else {
                clearDraftKeys()
            }
        }
    }

    /**
     * 界面事件收集器就绪后调用：恢复出的导出草稿重新拉起系统保存框，
     * 让用户把「已生成但未保存」的导出收尾。
     */
    fun resumePendingExport() {
        if (!_uiState.value.pendingExportResume) return
        _uiState.update { it.copy(pendingExportResume = false) }
        val file = pendingDraft ?: return
        val name = savedStateHandle.get<String>(KEY_DRAFT_NAME) ?: return
        _events.tryEmit(AccountDataEvent.ExportReady(file, name))
    }

    fun openDialog(op: AccountDataOp) {
        val state = _uiState.value
        // 提交中不开新对话框（防连点打开第二份）
        if (state.isSubmitting) return
        _uiState.update {
            AccountDataUiState(activeOp = op, successMessage = it.successMessage, hint = it.hint)
        }
    }

    fun dismissDialog() {
        // 提交中不可关闭（返回键 / 点外部都会走到这里）
        if (_uiState.value.isSubmitting) return
        _uiState.update { AccountDataUiState(successMessage = it.successMessage, hint = it.hint) }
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

    fun onConfirmNoRestoreChange(checked: Boolean) {
        _uiState.update { it.copy(confirmNoRestore = checked) }
    }

    fun consumeSuccessMessage() {
        _uiState.update { it.copy(successMessage = null) }
    }

    fun consumeHint() {
        _uiState.update { it.copy(hint = null) }
    }

    /** 提交当前对话框的操作。密码在提交后清空（成功与失败都清）：重试需重新输入 */
    fun submit() {
        val state = _uiState.value
        val op = state.activeOp ?: return
        if (state.isSubmitting) return
        if (op == AccountDataOp.DELETE_ACCOUNT && !state.confirmNoRestore) return
        if (state.password.isEmpty()) {
            _uiState.update { it.copy(passwordEmpty = true) }
            return
        }
        _uiState.update { it.copy(isSubmitting = true, error = null, passwordEmpty = false) }
        viewModelScope.launch {
            when (op) {
                AccountDataOp.EXPORT -> submitExport(state.password)
                AccountDataOp.CLEAR_CONVERSATIONS -> submitClear(state.password)
                AccountDataOp.DELETE_ACCOUNT -> submitDelete(state.password)
            }
        }
    }

    private suspend fun submitExport(password: String) {
        accountRepository.exportData(password).fold(
            onSuccess = { draft ->
                // 新导出前清掉上一份草稿（进程被杀后重来过的情况）
                cleanupDraft()
                pendingDraft = draft.draftFile
                savedStateHandle[KEY_DRAFT_PATH] = draft.draftFile.absolutePath
                savedStateHandle[KEY_DRAFT_NAME] = draft.fileName
                finishSubmit()
                _events.tryEmit(AccountDataEvent.ExportReady(draft.draftFile, draft.fileName))
            },
            onFailure = { error -> failSubmit(error.message) },
        )
    }

    private suspend fun submitClear(password: String) {
        accountRepository.clearConversations(password).fold(
            onSuccess = { deleted ->
                // 全部会话已删：本地媒体（这些会话的图片/视频副本）一并清空，
                // 然后主对话缓存与草稿作废，引导页下次进入自动重建
                runCatching { mediaRepository.clearAll() }
                mainConversationCache.conversationId = null
                chatDraftMemory.clearAll()
                finishSubmit()
                _events.tryEmit(AccountDataEvent.ConversationsCleared(deleted))
            },
            onFailure = { error -> failSubmit(error.message) },
        )
    }

    private suspend fun submitDelete(password: String) {
        accountRepository.deleteAccount(password).fold(
            onSuccess = {
                // 注销受理即吊销全部登录态：本地清理与登出同一套，
                // 回登录页由导航根的 isLoggedIn 变化统一处理
                localCleanup.clearAll()
                notificationCenter.reset()
                finishSubmit()
                _events.tryEmit(AccountDataEvent.AccountDeleted)
            },
            onFailure = { error -> failSubmit(error.message) },
        )
    }

    /**
     * 收尾：关闭对话框并清空密码框（含可见性回显）。密码只进内存、提交后不复用，
     * 成功与失败口径一致。
     */
    private fun finishSubmit() {
        _uiState.update { AccountDataUiState(successMessage = it.successMessage, hint = it.hint) }
    }

    /** 失败收尾：留在对话框、按钮恢复可点、就地给出后端中文说明；密码一并清空 */
    private fun failSubmit(message: String?) {
        _uiState.update {
            it.copy(
                isSubmitting = false,
                error = message,
                password = "",
            )
        }
    }

    /** 用户在系统保存框点了取消：文件已下载但未保存，提示后删掉草稿 */
    fun onExportSaveCancelled() {
        cleanupDraft()
        _uiState.update { it.copy(hint = HINT_EXPORT_NOT_SAVED) }
    }

    /**
     * 用户选好保存位置（[targetUri] 为 null 即取消）：把缓存草稿流式拷贝到目标
     * 位置，成功给轻提示；失败或拿不到草稿（进程在保存框打开期间被杀）给对应
     * 提示，拿不到草稿时尽力删掉系统已在目标位置创建的空文档。草稿在任何出口都删除。
     */
    fun onExportSaved(targetUri: String?) {
        if (targetUri == null) {
            onExportSaveCancelled()
            return
        }
        val draft = pendingDraft?.takeIf { it.exists() }
            ?: savedStateHandle.get<String>(KEY_DRAFT_PATH)?.let { path -> File(path) }
                ?.takeIf { it.exists() }
        viewModelScope.launch {
            if (draft == null) {
                // 草稿丢了（进程被杀且缓存被清）：系统已在目标位置建了空文档，尽力删掉
                withContext(ioDispatcher) { exportDelivery.deleteTarget(targetUri) }
                cleanupDraft()
                _uiState.update { it.copy(hint = HINT_EXPORT_DRAFT_MISSING) }
                return@launch
            }
            val copied = withContext(ioDispatcher) {
                runCatching { exportDelivery.copyTo(draft.absolutePath, targetUri) }.getOrDefault(false)
            }
            // 无论成败都删掉草稿（成功已拷走；失败提示用户删目标位置的残件）
            cleanupDraft()
            if (copied) {
                _uiState.update { it.copy(successMessage = SUCCESS_EXPORT_SAVED) }
            } else {
                _uiState.update { it.copy(hint = HINT_EXPORT_SAVE_FAILED) }
            }
        }
    }

    /** 删除草稿文件并清掉 SavedStateHandle 里的记录 */
    private fun cleanupDraft() {
        val draft = pendingDraft
            ?: savedStateHandle.get<String>(KEY_DRAFT_PATH)?.let { File(it) }
        exportCache.delete(draft)
        pendingDraft = null
        clearDraftKeys()
    }

    private fun clearDraftKeys() {
        savedStateHandle[KEY_DRAFT_PATH] = null
        savedStateHandle[KEY_DRAFT_NAME] = null
    }

    /** 页面销毁：草稿不留盘（里面是全部账号数据） */
    override fun onCleared() {
        exportCache.delete(pendingDraft)
        pendingDraft = null
        super.onCleared()
    }

    private companion object {
        const val KEY_DRAFT_PATH = "account_export_draft_path"
        const val KEY_DRAFT_NAME = "account_export_draft_name"
    }
}
