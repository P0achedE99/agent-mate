package com.poachedegg.agentmate.ui.navigation

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.MustChangePasswordSignal
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.AuthRepository
import com.poachedegg.agentmate.data.repository.SessionRestore
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 应用级 ViewModel 单测：恢复重试循环（重连态→成功）、运行期失效回登录页、
 * 403/11109 强制改密信号外露。登录态的单一事实来源是令牌存储状态流。
 *
 * 虚拟时间验证的关键有两点：
 * 1. Main 调度器必须与 runTest 的调度器同源（UnconfinedTestDispatcher），
 *    否则恢复循环里的 delay 不受 advanceTimeBy 驱动——这是历史上 3 个用例被
 *    @Ignore 的根因；
 * 2. Main 的装卸必须包住整个 runTest（setMain 先于 runTest、resetMain 后于
 *    runTest），放在 runTest 体内 finally 里 reset 会让收尾 drain 撞上
 *    「Main 已卸载」异常。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AppViewModelTest {

    /** 统一入口：Main 与 runTest 同源且装卸包住整个 runTest */
    private fun runAppTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 按预设顺序返回恢复结果；返回 Invalid 时按真实仓库约定先清空令牌 */
    private class FakeAuthRepository(
        private val outcomes: MutableList<SessionRestore>,
        private val store: TokenStore? = null,
    ) : AuthRepository {
        var restoreCalls = 0
        var logoutCalls = 0

        override suspend fun login(email: String, password: String): Result<com.poachedegg.agentmate.model.User> =
            Result.failure(UnsupportedOperationException())

        override suspend fun restoreSession(): SessionRestore {
            restoreCalls++
            val outcome = if (outcomes.isNotEmpty()) outcomes.removeAt(0) else SessionRestore.Unreachable(null)
            if (outcome is SessionRestore.Invalid) store?.clear()
            return outcome
        }

        override suspend fun logout() {
            logoutCalls++
        }

        override suspend fun listDevices(): Result<List<com.poachedegg.agentmate.model.Device>> =
            Result.failure(UnsupportedOperationException())

        override suspend fun revokeDevice(deviceId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())
    }

    private class FakeAppearanceRepository : AppearanceRepository {
        override val personalization: Flow<com.poachedegg.agentmate.data.repository.PersonalizationPrefs> =
            MutableStateFlow(com.poachedegg.agentmate.data.repository.PersonalizationPrefs())

        override suspend fun setColorMode(mode: com.poachedegg.agentmate.ui.theme.ColorMode) {}
        override suspend fun setCustomColors(primary: Int, secondary: Int) {}
        override suspend fun setUiSize(size: com.poachedegg.agentmate.ui.theme.UiSize) {}
        override suspend fun importChatBackground(uriString: String): Boolean = false
        override suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int) {}
        override suspend fun resetChatBackground() {}
    }

    private class FakeSyncEventSource : SyncEventSource {
        val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 4)
        override val events: SharedFlow<SyncEvent> = flow
    }

    /** 通知枢纽的桩：系统通知器与前台判定都不真的走 Android 服务 */
    private class FakeBackgroundSyncController : com.poachedegg.agentmate.notifications.BackgroundSyncController {
        var ensured = 0
        var cancelled = 0
        override fun ensurePeriodic() { ensured++ }
        override fun kickOnce() {}
        override fun cancel() { cancelled++ }
    }

    /** 冷启动离线门槛的假实现：cacheUsable 决定恢复失败能否进离线模式 */
    private class FakeOfflineMode(private val cacheUsable: Boolean) :
        com.poachedegg.agentmate.data.network.OfflineMode {
        var entered = false
        private val flow = MutableStateFlow(false)
        private val networkLostFlow = MutableStateFlow(false)
        override val active: StateFlow<Boolean> = flow
        override val networkLost: StateFlow<Boolean> = networkLostFlow
        override suspend fun enterRecoveryIfCacheUsable(): Boolean {
            if (cacheUsable) {
                entered = true
                flow.value = true
            }
            return cacheUsable
        }
        override fun exitRecovery() {
            entered = false
            flow.value = false
        }
        override fun markServerUnreachable() = Unit
    }

    private fun newViewModel(
        store: TokenStore,
        auth: AuthRepository,
        signal: MustChangePasswordSignal = MustChangePasswordSignal(),
        sync: SyncEventSource = FakeSyncEventSource(),
        backgroundSync: FakeBackgroundSyncController = FakeBackgroundSyncController(),
        appendedNotifier: com.poachedegg.agentmate.notifications.AppendedMessages = FakeAppendedMessages(),
        revokedSignal: com.poachedegg.agentmate.data.network.AccountRevokedSignal =
            com.poachedegg.agentmate.data.network.AccountRevokedSignal(),
        localCleanup: com.poachedegg.agentmate.data.repository.AccountLocalCleanup =
            FakeLocalCleanup(),
        offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
            FakeOfflineMode(cacheUsable = false),
        cacheStore: com.poachedegg.agentmate.data.local.cache.ConversationCacheStore =
            com.poachedegg.agentmate.data.local.cache.NoopConversationCacheStore,
    ): AppViewModel = AppViewModel(
        authRepository = auth,
        appearanceRepository = FakeAppearanceRepository(),
        tokenStore = store,
        syncEventSource = sync,
        sessionGate = com.poachedegg.agentmate.data.sync.SessionGate().apply { open() },
        mustChangePasswordSignal = signal,
        accountRevokedSignal = revokedSignal,
        accountLocalCleanup = localCleanup,
        offlineMode = offlineMode,
        conversationCacheStore = cacheStore,
        notificationCenter = com.poachedegg.agentmate.notifications.NotificationCenter(
            systemNotifier = FakeSystemNotifier(),
            foregroundTracker = com.poachedegg.agentmate.notifications.ForegroundTracker(),
        ),
        backgroundSyncController = backgroundSync,
        appendedMessageNotifier = appendedNotifier,
    )

    /** 本地清理桩：记录 15201 / 注销路径的调用；onClear 模拟真实清理里清令牌的动作 */
    private class FakeLocalCleanup(
        private val onClear: suspend () -> Unit = {},
    ) : com.poachedegg.agentmate.data.repository.AccountLocalCleanup {
        var calls = 0
        override suspend fun clearAll() {
            calls++
            onClear()
        }
    }

    /** 主动消息提示器的桩：记录 onAppended 调用（分支判定另有纯函数单测） */
    private class FakeAppendedMessages : com.poachedegg.agentmate.notifications.AppendedMessages {
        val appended = mutableListOf<Pair<String, String>>()
        override val banners =
            kotlinx.coroutines.flow.MutableSharedFlow<com.poachedegg.agentmate.data.remote.dto.AppNotification>()
        override fun onAppended(conversationId: String, message: com.poachedegg.agentmate.model.ChatMessage) {
            appended += conversationId to message.id
        }
    }

    private class FakeSystemNotifier : com.poachedegg.agentmate.notifications.SystemNotifier {
        val shown = mutableListOf<com.poachedegg.agentmate.notifications.SystemNotificationRequest>()
        override fun show(request: com.poachedegg.agentmate.notifications.SystemNotificationRequest) { shown += request }
        override fun showReminder(request: com.poachedegg.agentmate.notifications.SystemNotificationRequest) { shown += request }
    }

    @Test
    fun `恢复成功后已登录且不加载`() = runAppTest {
        // 登录态 = 令牌非空且未被吊销；恢复成功的前提是手里有令牌
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Restored))
        val vm = newViewModel(store, auth)
        runCurrent()

        assertTrue(vm.uiState.value.isLoggedIn)
        assertFalse(vm.uiState.value.isLoading)
    }

    @Test
    fun `恢复失败明确 401 后回登录态`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Invalid), store)
        val vm = newViewModel(store, auth)
        runCurrent()

        assertFalse(vm.uiState.value.isLoggedIn)
        assertFalse(vm.uiState.value.isLoading)
        assertFalse(vm.uiState.value.reconnecting)
    }

    @Test
    fun `冷启动恢复不可达且有缓存时进离线模式主界面`() = runAppTest {
        // 本地有令牌 + 网络类失败 + 缓存里有会话：不卡启动页、不回登录，
        // 直接进离线模式的主界面（缓存只读），联网后由 OfflineMode 翻转恢复
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Unreachable(null)))
        val offline = FakeOfflineMode(cacheUsable = true)
        val vm = newViewModel(store, auth, offlineMode = offline)
        runCurrent()

        assertTrue(offline.entered)
        assertTrue(vm.uiState.value.isLoggedIn)
        assertFalse(vm.uiState.value.isLoading)
        assertFalse(vm.uiState.value.reconnecting)
    }

    @Test
    fun `冷启动恢复不可达且无缓存时保持重连态`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        // 第二次重试给 Invalid：让自动重试循环收敛，runTest 的静默等待不会自旋
        val auth = FakeAuthRepository(
            mutableListOf(SessionRestore.Unreachable(null), SessionRestore.Invalid),
            store,
        )
        val offline = FakeOfflineMode(cacheUsable = false)
        val vm = newViewModel(store, auth, offlineMode = offline)
        runCurrent()

        // 断言取第一次恢复落定的样子（此时重试还没到 2s 的虚拟时刻）
        assertFalse(offline.entered)
        assertTrue(vm.uiState.value.reconnecting)
    }

    @Test
    fun `不可达进入重连态并自动重试到成功`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(
            mutableListOf(
                SessionRestore.Unreachable(null),
                SessionRestore.Unreachable(null),
                SessionRestore.Restored,
            ),
        )
        val vm = newViewModel(store, auth)
        runCurrent()

        assertTrue(vm.uiState.value.reconnecting)
        assertTrue(vm.uiState.value.isLoading)

        // 自动重试退避 2s、4s：虚拟时间推过去后应恰好完成两次重试。
        // advanceTimeBy 不执行恰好落在边界的任务，末尾用 advanceUntilIdle 补齐
        // （成功后循环自然终止，不会空转）
        advanceTimeBy(2_000 + 4_000)
        advanceUntilIdle()
        assertTrue("自动重试应已发生两次", auth.restoreCalls >= 3)
        assertTrue("最终应恢复登录", vm.uiState.value.isLoggedIn)
        assertFalse(vm.uiState.value.reconnecting)
    }

    @Test
    fun `运行期令牌被清即回登录态`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Restored))
        val vm = newViewModel(store, auth)
        runCurrent()
        assertTrue(vm.uiState.value.isLoggedIn)

        // 运行期续期明确 401 / 登出 / 设备吊销：令牌清空 → 登录态失效
        store.clear()
        runCurrent()

        assertFalse("令牌清空后应回登录态", vm.uiState.value.isLoggedIn)
    }

    @Test
    fun `设备吊销事件清除令牌并失效`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Restored))
        val sync = FakeSyncEventSource()
        val vm = newViewModel(store, auth, sync = sync)
        runCurrent()
        assertTrue(vm.uiState.value.isLoggedIn)

        sync.flow.tryEmit(SyncEvent.DeviceRevoked("d-1", "2026-01-01T00:00:00Z"))
        runCurrent()

        assertNull("令牌应已清除", store.read())
        assertFalse(vm.uiState.value.isLoggedIn)
    }

    @Test
    fun `账号注销信号清登录态并走本地清理`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Restored))
        val cleanup = FakeLocalCleanup(onClear = { store.clear() })
        val revoked = com.poachedegg.agentmate.data.network.AccountRevokedSignal()
        val vm = newViewModel(store, auth, revokedSignal = revoked, localCleanup = cleanup)
        runCurrent()
        assertTrue(vm.uiState.value.isLoggedIn)

        // 任意接口返回 403/15201 时拦截器置位：清本地登录态回登录页，不再重试
        revoked.trigger()
        runCurrent()

        assertEquals("本地清理应执行", 1, cleanup.calls)
        assertNull("令牌应已清除", store.read())
        assertFalse(vm.uiState.value.isLoggedIn)
    }

    @Test
    fun `注销信号复位后新建应用壳保持登录`() = runAppTest {
        // 同一进程换账号：旧信号置位 → 登录成功复位 → 新的应用壳不应再把 B 账号登出
        val revoked = com.poachedegg.agentmate.data.network.AccountRevokedSignal()
        revoked.trigger()
        revoked.clear()
        val store = InMemoryTokenStore(TokenPair("b", "rb"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Restored))
        val cleanup = FakeLocalCleanup()

        val vm = newViewModel(store, auth, revokedSignal = revoked, localCleanup = cleanup)
        runCurrent()

        assertTrue("信号已复位，令牌有效应保持登录", vm.uiState.value.isLoggedIn)
        assertEquals("不应误触本地清理", 0, cleanup.calls)
    }

    @Test
    fun `强制改密信号触发后应用状态外露`() = runAppTest {
        val store = InMemoryTokenStore(TokenPair("a", "r"))
        val auth = FakeAuthRepository(mutableListOf(SessionRestore.Restored))
        val signal = MustChangePasswordSignal()
        val vm = newViewModel(store, auth, signal = signal)
        runCurrent()
        assertFalse(vm.uiState.value.mustChangePassword)

        // 会话中途收到 403/11109：拦截器置位信号 → 应用级状态放行给导航层
        signal.trigger()
        runCurrent()
        assertTrue(vm.uiState.value.mustChangePassword)
        assertTrue(vm.uiState.value.isLoggedIn)

        // 改密成功复位后回到正常主界面态
        signal.clear()
        runCurrent()
        assertFalse(vm.uiState.value.mustChangePassword)
    }
}
