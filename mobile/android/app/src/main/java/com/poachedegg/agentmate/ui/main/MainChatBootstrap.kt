package com.poachedegg.agentmate.ui.main

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.ViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 主对话会话 id 的进程级缓存：引导页常驻返回栈底，从通知目的地按返回键回到栈底时
 * 直接复用上次取或建的结果进主对话，不再闪一次网络请求。
 */
@Singleton
class MainConversationCache @Inject constructor() {
    @Volatile
    var conversationId: String? = null
}

/**
 * 主对话引导 ViewModel：调 GET /conversations/main 取或建，状态机见 MainChatBootLogic。
 * 有缓存时直接落 Ready（无网络）；失败停在 Retry 由用户手动重试。
 */
@HiltViewModel
class MainChatViewModel @Inject constructor(
    private val conversationRepository: ConversationRepository,
    private val cache: MainConversationCache,
    // 离线感知读取（生产注入仓库自身；手工构造默认直通适配器，既有单测不感知缓存）
    private val offlineConversations: com.poachedegg.agentmate.data.repository.OfflineConversationRepository =
        com.poachedegg.agentmate.data.repository.PassthroughOfflineConversationRepository(conversationRepository),
    // 离线模式的单一事实来源（手工构造默认恒在线）：冷启动离线时直接用缓存引导
    private val offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
        com.poachedegg.agentmate.data.network.AlwaysOnlineOfflineMode,
) : ViewModel() {

    private val _phase = MutableStateFlow<MainBootPhase>(MainBootPhase.Loading)
    val phase: StateFlow<MainBootPhase> = _phase.asStateFlow()

    init {
        boot()
    }

    /** 点重试：重新取或建 */
    fun retry() {
        boot()
    }

    private fun boot() {
        // 状态机统一收口：Ready 是终点，重复 boot 不回退
        if (_phase.value is MainBootPhase.Ready) return
        emit(MainBootEvent.Start)
        viewModelScope.launch {
            cache.conversationId?.let { cached ->
                emit(MainBootEvent.Succeed(cached))
                return@launch
            }
            // 真断网：直接用缓存的会话引导进主界面，不发注定失败的请求
            // （有缓存消息的会话优先——「断网时只读最近的对话」是冷启动最常见的诉求）。
            // 恢复态（有网但服务器暂不可达）不快速路径：先试网络（仓库层短超时），
            // 服务器恢复可达时引导本身就能成功并解除恢复态
            if (offlineMode.networkLost.value) {
                val cachedEntry = offlineConversations.readCachedEntryConversation()
                if (cachedEntry != null) {
                    emit(MainBootEvent.Succeed(cachedEntry.id))
                } else {
                    emit(MainBootEvent.Fail(null))
                }
                return@launch
            }
            when (val data = offlineConversations.getMainConversationData()) {
                is com.poachedegg.agentmate.data.repository.ConversationData.Online -> {
                    cache.conversationId = data.value.id
                    emit(MainBootEvent.Succeed(data.value.id))
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Offline -> {
                    // 服务器不可达：退有缓存消息的会话引导进对话页（对话页会显示
                    // 缓存消息与离线提示）。不写进程缓存：重新联网后引导走网络重新取或建
                    val cached = offlineConversations.readCachedEntryConversation() ?: data.cached
                    if (cached != null) {
                        emit(MainBootEvent.Succeed(cached.id))
                    } else {
                        emit(MainBootEvent.Fail(null))
                    }
                }
                is com.poachedegg.agentmate.data.repository.ConversationData.Failure ->
                    emit(MainBootEvent.Fail(data.error.message))
            }
        }
    }

    private fun emit(event: MainBootEvent) {
        _phase.update { reduceMainBoot(it, event) }
    }
}

/**
 * 主对话引导页（打开应用直接进主对话）：取或建期间显示启动态，失败给重试界面；
 * 拿到会话 id 后立即进入顶级对话页。本页常驻返回栈底，从通知目的地按返回键
 * 退到这里时用缓存直接再进主对话。
 */
@Composable
fun MainChatBootstrap(
    /** 拿到主对话 id 后进入对话页（由导航根注入） */
    onReady: (String) -> Unit,
    viewModel: MainChatViewModel = hiltViewModel(),
) {
    val phase by viewModel.phase.collectAsStateWithLifecycle()

    // 栈底页从上层页面按返回键重新可见时，生命周期会再走一次 ON_RESUME；
    // 借此重新触发导航（Ready 状态保留在 ViewModel 里，不用重新请求）
    var resumeTick by remember { mutableIntStateOf(0) }
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) resumeTick += 1
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    LaunchedEffect(phase, resumeTick) {
        (phase as? MainBootPhase.Ready)?.let { onReady(it.conversationId) }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding(),
    ) {
        when (val current = phase) {
            MainBootPhase.Loading -> LoadingView(Modifier.weight(1f))
            is MainBootPhase.Retry -> ErrorView(
                message = current.message
                    ?: stringResource(R.string.main_boot_failed),
                modifier = Modifier.weight(1f),
                onRetry = viewModel::retry,
            )
            // 就绪即走：短暂空屏只在返回栈底重新可见的一帧出现
            is MainBootPhase.Ready -> Unit
        }
    }
}
