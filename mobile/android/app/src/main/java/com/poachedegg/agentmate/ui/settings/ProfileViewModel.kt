package com.poachedegg.agentmate.ui.settings

import android.content.Context
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.repository.AuthRepository
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.entrypoints.AppEntryBus
import com.poachedegg.agentmate.entrypoints.ShareInboundBus
import com.poachedegg.agentmate.model.User
import dagger.hilt.android.lifecycle.HiltViewModel
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import javax.inject.Inject

/** 账号页状态 */
data class ProfileUiState(
    val isLoading: Boolean = true,
    val user: User? = null,
    val avatarUrl: String? = null,
    val nickname: String = "",
    val nicknameError: Boolean = false,
    val isUploadingAvatar: Boolean = false,
    val isSavingNickname: Boolean = false,
    val isLoggingOut: Boolean = false,
    /** 头像上传或保存昵称失败的提示（后端中文说明） */
    val actionError: String? = null,
    /**
     * 失败是否「存储空间不足」（413/11310）：确定性失败，界面在错误说明旁给
     * 「去清理」引导（进「账号与数据」的存储卡片），不走重试语义
     */
    val storageQuotaError: Boolean = false,
    /** 本地读取所选头像文件失败（无网络语义，文案在 UI 层） */
    val avatarReadFailed: Boolean = false,
    /** 操作成功的轻提示文案 key，展示后由界面清掉 */
    val successMessage: String? = null,
)

@HiltViewModel
class ProfileViewModel @Inject constructor(
    @ApplicationContext private val appContext: Context,
    private val userRepository: UserRepository,
    private val authRepository: AuthRepository,
    private val backgroundSyncController: com.poachedegg.agentmate.notifications.BackgroundSyncController,
    private val reminderAlarmCoordinator: com.poachedegg.agentmate.notifications.ReminderAlarmCoordinator,
    // 登出换账号时清空的进程内暂存：分享草稿不跨账号带入，入口落点不跨账号导航
    private val shareInboundBus: ShareInboundBus,
    private val appEntryBus: AppEntryBus,
    // 主对话会话 id 缓存（范围外缺陷）：不清空会让同一进程里下一个账号直接
    // 命中上一账号的主对话，入口导航的「是否在主对话」判定也会失真
    private val mainConversationCache: com.poachedegg.agentmate.ui.main.MainConversationCache,
    // 各会话未发送草稿同样不跨账号复用
    private val chatDraftMemory: com.poachedegg.agentmate.ui.chat.ChatDraftMemory,
    // 桌面小组件的本地缓存同样不跨账号复用（推荐问题与待办快照含上一账号内容）
    private val widgetSuggestionCache: com.poachedegg.agentmate.widgets.WidgetSuggestionCache,
    private val widgetTodoSnapshotStore: com.poachedegg.agentmate.widgets.WidgetTodoSnapshotStore,
    // 登出即取消待办小组件的周期后台刷新（重新登录后由 MainActivity 再登记）
    private val widgetTodoScheduler: com.poachedegg.agentmate.widgets.WidgetTodoScheduler,
    // 入口附带的动作与聚焦请求同样不跨账号 / 不跨登出残留
    private val chatInputFocusBus: com.poachedegg.agentmate.entrypoints.ChatInputFocusBus,
    private val widgetActionBus: com.poachedegg.agentmate.entrypoints.WidgetActionBus,
    // 离线缓存库同样不跨账号：登出（或换账号）整库清空，不把上一个账号的对话留给下一个
    private val conversationCacheStore: com.poachedegg.agentmate.data.local.cache.ConversationCacheStore,
    // 缓存的账号资料：拉取失败（断网）时头部回退渲染，登出时随缓存库一并清空
    private val profileCacheStore: com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore,
    // 本地保存的媒体（对话图片/视频）：登出换账号一并清空，不残留上一个账号的内容
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(ProfileUiState())
    val uiState: StateFlow<ProfileUiState> = _uiState

    /** 一次性事件：登出完成 */
    private val _loggedOut = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val loggedOut: SharedFlow<Unit> = _loggedOut.asSharedFlow()

    init {
        refresh()
    }

    fun refresh() {
        viewModelScope.launch {
            userRepository.getCurrentUser().fold(
                onSuccess = { user ->
                    val avatarUrl = user.avatarFileId?.let {
                        userRepository.fetchAvatarUrl(it).getOrNull()
                    }
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            user = user,
                            avatarUrl = avatarUrl,
                            nickname = user.nickname,
                        )
                    }
                },
                onFailure = { error ->
                    // 拉取失败（断网 / 服务器不可达）：头部回退缓存的资料（昵称 + 头像）；
                    // 没有缓存才保持失败表现（占位 + 错误提示）
                    val cached = profileCacheStore.read()
                    if (cached != null) {
                        _uiState.update {
                            it.copy(
                                isLoading = false,
                                user = cached.toUser(),
                                avatarUrl = cached.avatarUrl,
                                nickname = cached.nickname,
                            )
                        }
                    } else {
                        _uiState.update {
                            it.copy(
                                isLoading = false,
                                actionError = error.message,
                                // 新错误与「存储超限」的引导互斥：换了原因就撤掉旧指引
                                storageQuotaError = false,
                            )
                        }
                    }
                },
            )
        }
    }

    fun onNicknameChange(value: String) {
        _uiState.update {
            it.copy(
                nickname = value,
                nicknameError = false,
                actionError = null,
                avatarReadFailed = false,
                storageQuotaError = false,
            )
        }
    }

    /** 保存昵称：非空且不超过 32 字符 */
    fun saveNickname() {
        val state = _uiState.value
        val nickname = state.nickname.trim()
        if (state.isSavingNickname) return
        if (nickname.isEmpty() || nickname.length > NICKNAME_MAX) {
            _uiState.update { it.copy(nicknameError = true) }
            return
        }
        _uiState.update { it.copy(isSavingNickname = true, actionError = null, storageQuotaError = false) }
        viewModelScope.launch {
            userRepository.updateProfile(nickname = nickname, avatarFileId = null).fold(
                onSuccess = { user ->
                    _uiState.update {
                        it.copy(
                            isSavingNickname = false,
                            user = user,
                            nickname = user.nickname,
                            successMessage = SUCCESS_NICKNAME_SAVED,
                        )
                    }
                },
                onFailure = { error ->
                    _uiState.update {
                        it.copy(
                            isSavingNickname = false,
                            actionError = error.message,
                            storageQuotaError = false,
                        )
                    }
                },
            )
        }
    }

    /** 上传头像：先压缩（裁方、≤2MB）再写缓存文件上传，绑定到当前用户；临时文件始终清理 */
    fun uploadAvatar(uri: android.net.Uri) {
        if (_uiState.value.isUploadingAvatar) return
        _uiState.update { it.copy(isUploadingAvatar = true, actionError = null, storageQuotaError = false) }
        viewModelScope.launch {
            val prepared = withContext(Dispatchers.IO) {
                runCatching {
                    val bytes = com.poachedegg.agentmate.ui.chat.ImageUtils.compressAvatar(appContext, uri)
                        ?: error("cannot decode $uri")
                    val tempFile = File.createTempFile("avatar_upload", ".jpg", appContext.cacheDir)
                    tempFile.outputStream().use { output -> output.write(bytes) }
                    tempFile to "image/jpeg"
                }.getOrNull()
            }
            if (prepared == null) {
                _uiState.update { it.copy(isUploadingAvatar = false, avatarReadFailed = true) }
                return@launch
            }
            val (file, mimeType) = prepared
            try {
                userRepository.uploadAvatar(file, mimeType).fold(
                    onSuccess = { fileId ->
                        userRepository.updateProfile(nickname = null, avatarFileId = fileId).fold(
                            onSuccess = { user ->
                                val avatarUrl = user.avatarFileId?.let {
                                    userRepository.fetchAvatarUrl(it).getOrNull()
                                }
                                _uiState.update {
                                    it.copy(
                                        isUploadingAvatar = false,
                                        user = user,
                                        avatarUrl = avatarUrl,
                                        successMessage = SUCCESS_AVATAR_UPDATED,
                                    )
                                }
                            },
                            onFailure = { error ->
                                _uiState.update {
                                    it.copy(
                                        isUploadingAvatar = false,
                                        actionError = error.message,
                                        // 存储超限是确定性失败：界面在错误下方给「去清理」引导
                                        storageQuotaError =
                                            (error as? com.poachedegg.agentmate.data.remote.ApiException)
                                                ?.isStorageQuotaExceeded() == true,
                                    )
                                }
                            },
                        )
                    },
                    onFailure = { error ->
                        _uiState.update {
                            it.copy(
                                isUploadingAvatar = false,
                                actionError = error.message,
                                storageQuotaError =
                                    (error as? com.poachedegg.agentmate.data.remote.ApiException)
                                        ?.isStorageQuotaExceeded() == true,
                            )
                        }
                    },
                )
            } finally {
                // 临时文件无论成败都清理
                file.delete()
            }
        }
    }

    /** 登出：调用登出接口（尽力吊销）后清理本地令牌，回到登录页 */
    fun logout() {
        if (_uiState.value.isLoggingOut) return
        _uiState.update { it.copy(isLoggingOut = true) }
        viewModelScope.launch {
            authRepository.logout()
            // 登录态没了：后台补拉周期任务取消，本地提醒闹钟与快照一并清掉（不跨账号复用）
            backgroundSyncController.cancel()
            reminderAlarmCoordinator.clearAll()
            // 待办小组件的周期后台刷新一并取消（最后一个组件被移除时也会取消，
            // 双保险避免登出后还每 30 分钟拿旧会话去请求）
            widgetTodoScheduler.cancel()
            // 分享暂存与入口落点同样不跨账号复用（进入登录页时不清，只在登出动作里清）
            shareInboundBus.clear()
            chatInputFocusBus.take()
            widgetActionBus.clearAll()
            appEntryBus.consume()
            // 主对话缓存一并清：换账号登录后引导页重新取或建，不命中上一账号的会话
            mainConversationCache.conversationId = null
            // 各会话的未发送草稿是上一账号的输入，一并丢弃
            chatDraftMemory.clearAll()
            // 桌面小组件的缓存同样不跨账号复用（待办快照会在下一次刷新被
            // 「未登录态」整块覆盖，这里先清避免登出瞬间残留上一账号内容）
            widgetSuggestionCache.clear()
            widgetTodoSnapshotStore.write(com.poachedegg.agentmate.widgets.WidgetTodoSnapshot())
            widgetTodoSnapshotStore.clearLoggedOutHint()
            // 离线缓存库整库清空（离线缓存）：对话内容是账号隐私，绝不跨账号残留；
            // 缓存的账号资料同库同时机清空，换账号后不残留上一个人的昵称头像
            conversationCacheStore.clearAll()
            profileCacheStore.clear()
            // 本地保存的媒体（对话图片/视频的私有目录副本）一并清空
            mediaRepository.clearAll()
            _loggedOut.tryEmit(Unit)
        }
    }

    fun consumeSuccessMessage() {
        _uiState.update { it.copy(successMessage = null) }
    }

    fun consumeAvatarReadFailure() {
        _uiState.update { it.copy(avatarReadFailed = false) }
    }

    companion object {
        const val NICKNAME_MAX = 32
        const val SUCCESS_NICKNAME_SAVED = "nickname_saved"
        const val SUCCESS_AVATAR_UPDATED = "avatar_updated"
    }
}
