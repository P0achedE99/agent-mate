package com.poachedegg.agentmate.data.network

import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.model.User
import com.poachedegg.agentmate.notifications.ForegroundTracker
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

/**
 * 离线模式（恢复态）单测：前台探针成功解除恢复态、解除后探针停止、探针失败
 * 不解除、断网恢复解除、networkLost 跟随网络状态。P1 的验收口径：服务器恢复
 * 可达后应用要能「自己走出来」，探针是兜底解除路径（另一条是拦截器任意响应）。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class ConversationOfflineModeTest {

    private class FakeNetworkStatus(initialOnline: Boolean) : NetworkStatus {
        val flow = MutableStateFlow(initialOnline)
        override val isOnline: StateFlow<Boolean> = flow
    }

    private class FakeCacheStore(private val usable: Boolean) : ConversationCacheStore {
        override suspend fun putConversations(conversations: List<Conversation>) = Unit
        override suspend fun putMessages(conversationId: String, messages: List<ChatMessage>) = Unit
        override suspend fun onSyncEvent(event: SyncEvent) = Unit
        override suspend fun clearAll() = Unit
        override suspend fun hasCachedContent(): Boolean = usable
        override suspend fun readConversations(pinned: Boolean?, archived: Boolean, folderId: String?, search: String?): ConversationPage? = null
        override suspend fun readConversation(conversationId: String): Conversation? = null
        override suspend fun readMainConversation(): Conversation? = null
        override suspend fun readEntryConversation(): Conversation? = null
        override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? = null
    }

    private class FakeUserRepository(private val result: Result<User>) : UserRepository {
        var calls = 0
        override suspend fun getCurrentUser(): Result<User> {
            calls++
            return result
        }
        override suspend fun updateProfile(nickname: String?, avatarFileId: String?): Result<User> =
            Result.failure(UnsupportedOperationException())
        override suspend fun changePassword(oldPassword: String, newPassword: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())
        override suspend fun uploadAvatar(file: File, mimeType: String): Result<String> =
            Result.failure(UnsupportedOperationException())
        override suspend fun fetchAvatarUrl(fileId: String): Result<String> =
            Result.failure(UnsupportedOperationException())
    }

    private fun testUser() = User(id = "u-1", email = "u@x", nickname = "n", avatarFileId = null, role = "user")

    private fun TestScope.newMode(
        online: Boolean,
        usable: Boolean,
        userResult: Result<User>,
    ): Triple<ConversationOfflineMode, FakeUserRepository, FakeNetworkStatus> {
        val user = FakeUserRepository(userResult)
        val net = FakeNetworkStatus(online)
        val tracker = ForegroundTracker().apply { isForeground = true }
        val mode = ConversationOfflineMode(
            networkStatus = net,
            cacheStore = FakeCacheStore(usable),
            userRepository = user,
            foregroundTracker = tracker,
            scope = backgroundScope,
        )
        return Triple(mode, user, net)
    }

    @Test
    fun `恢复态前台探针成功后解除恢复态`() = runTest {
        val (mode, user, _) = newMode(online = true, usable = true, userResult = Result.success(testUser()))
        runCurrent()
        assertTrue(mode.enterRecoveryIfCacheUsable())
        runCurrent()
        assertTrue(mode.active.value)

        // 15 秒探针：轻量请求成功 → 解除恢复态（应用自己回到在线）
        advanceTimeBy(15_000)
        runCurrent()
        assertEquals(1, user.calls)
        assertFalse(mode.active.value)
    }

    @Test
    fun `恢复态解除后探针停止`() = runTest {
        val (mode, user, _) = newMode(online = true, usable = true, userResult = Result.success(testUser()))
        runCurrent()
        assertTrue(mode.enterRecoveryIfCacheUsable())
        runCurrent()
        advanceTimeBy(15_000)
        runCurrent()
        assertFalse(mode.active.value)
        val callsWhenCleared = user.calls

        // 已解除：再过一分钟也不该有新探针
        advanceTimeBy(60_000)
        runCurrent()
        assertEquals(callsWhenCleared, user.calls)
    }

    @Test
    fun `探针失败不解除恢复态`() = runTest {
        val (mode, user, _) = newMode(online = true, usable = true, userResult = Result.failure(java.io.IOException("down")))
        runCurrent()
        assertTrue(mode.enterRecoveryIfCacheUsable())
        runCurrent()
        assertTrue(mode.active.value)

        advanceTimeBy(15_000)
        runCurrent()
        assertEquals(1, user.calls)
        assertTrue(mode.active.value)
    }

    @Test
    fun `断网期间置上的恢复态在网络恢复时解除`() = runTest {
        val (mode, _, net) = newMode(online = false, usable = true, userResult = Result.success(testUser()))
        runCurrent()
        assertTrue(mode.enterRecoveryIfCacheUsable())
        runCurrent()
        assertTrue(mode.active.value)

        // 断网 → 有网：isOnline 翻转本身解除恢复态
        net.flow.value = true
        runCurrent()
        assertFalse(mode.active.value)
    }

    @Test
    fun `networkLost 跟随网络状态翻转`() = runTest {
        val (mode, _, net) = newMode(online = true, usable = false, userResult = Result.success(testUser()))
        runCurrent()
        assertFalse(mode.networkLost.value)
        net.flow.value = false
        runCurrent()
        assertTrue(mode.networkLost.value)
        assertTrue(mode.active.value)
    }

    @Test
    fun `在线网络类失败重新进入恢复态并由探针解除`() = runTest {
        // P1 尾巴的回归用例：恢复位被 isOnline 翻转清掉后，页面刷新因服务器
        // 仍不可达而失败——此时必须重新进入恢复态，探针在服务器恢复可达后
        // 解除，页面自动回到在线
        val (mode, user, _) = newMode(online = true, usable = true, userResult = Result.success(testUser()))
        runCurrent()
        // 模拟：曾进入恢复态，又因 isOnline 翻转被清掉
        assertTrue(mode.enterRecoveryIfCacheUsable())
        runCurrent()
        assertTrue(mode.active.value)
        mode.exitRecovery()
        runCurrent()
        assertFalse(mode.active.value)

        // 页面刷新失败（网络类）→ 重新进入恢复态
        mode.markServerUnreachable()
        runCurrent()
        assertTrue(mode.active.value)

        // 探针成功（服务器恢复可达）→ 解除，页面自动回到在线
        advanceTimeBy(15_000)
        runCurrent()
        assertEquals(1, user.calls)
        assertFalse(mode.active.value)
    }

    @Test
    fun `缓存不可用时网络类失败不进入恢复态`() = runTest {
        val (mode, user, _) = newMode(online = true, usable = false, userResult = Result.success(testUser()))
        runCurrent()
        assertFalse(mode.active.value)

        mode.markServerUnreachable()
        runCurrent()
        // 无缓存可显示：保持失败重试态，不进离线态（与冷启动门槛一致）
        assertFalse(mode.active.value)
        advanceTimeBy(15_000)
        runCurrent()
        assertEquals(0, user.calls) // 探针未启动
    }

    @Test
    fun `信号对象驱动进入恢复态`() = runTest {
        // unwrap / 同步通道走的是静态信号点：注册后网络类失败经它进入恢复态
        val (mode, _, _) = newMode(online = true, usable = true, userResult = Result.success(testUser()))
        runCurrent()
        assertFalse(mode.active.value)

        ServerReachabilitySignal.onUnreachable?.invoke()
        runCurrent()
        assertTrue(mode.active.value)
        mode.exitRecovery()
        runCurrent()
        assertFalse(mode.active.value)
    }
}
