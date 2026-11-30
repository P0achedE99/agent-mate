package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.data.repository.UserRepositoryImpl
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.PresignedUrlRequest
import com.poachedegg.agentmate.data.remote.UserApi
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.FileAccessUrlDto
import com.poachedegg.agentmate.data.remote.dto.FileDto
import com.poachedegg.agentmate.data.remote.dto.UpdateUserRequest
import com.poachedegg.agentmate.data.remote.dto.UserDto
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.User
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import okhttp3.MultipartBody
import okhttp3.RequestBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.atomic.AtomicInteger

/** 文件级测试数据：嵌套类（无外部实例引用）也要用 */
private fun testUserDto() = UserDto(
    id = "u-1",
    email = "u@example.com",
    nickname = "测试用户",
    avatarFileId = "file-1",
    role = "user",
    status = "active",
    createdAt = "2026-01-01T00:00:00Z",
)

/**
 * 缓存归属与「资料写穿反馈环」的回归测试（假接口 + 内存 DAO + 内存持久化，
 * 不连真实服务）。历史缺陷：仓库拉到 /users/me 成功后写穿资料缓存，缓存门面
 * 为了解析归属又反查 /users/me（旧版解析器在线解析走的正是写穿路径），冷启动
 * 一秒内自我递归打出约 250 个请求，直到被服务端限流才停。本测试把启动链路的
 * 真实装配接在一起（仓库 → 资料缓存 / 会话缓存 → 归属解析器），断言：
 * 归属解析绝不发起用户接口请求；写穿按响应自带 id 回填归属；多处订阅共享
 * 同一份解析结果。
 */
class CacheUserIdProviderTest {

    /** 统计 getCurrentUser 调用次数的用户接口桩（模拟 /users/me） */
    private class CountingUserApi : UserApi {
        val getCurrentUserCalls = AtomicInteger()

        override suspend fun getCurrentUser(): ApiEnvelope<UserDto> {
            getCurrentUserCalls.incrementAndGet()
            return ApiEnvelope(code = 0, message = "ok", data = testUserDto())
        }

        override suspend fun updateCurrentUser(body: UpdateUserRequest) =
            error("本测试不覆盖修改资料")

        override suspend fun changePassword(body: com.poachedegg.agentmate.data.remote.dto.ChangePasswordRequest) =
            error("本测试不覆盖改密")

        override suspend fun getPreferences() = error("本测试不覆盖偏好")
        override suspend fun updatePreferences(body: com.poachedegg.agentmate.data.remote.dto.UserPreferencesDto) =
            error("本测试不覆盖偏好")
    }

    private class FakeFileApi : FileApi {
        override suspend fun uploadFile(
            file: MultipartBody.Part,
            purpose: RequestBody,
        ): ApiEnvelope<FileDto> = error("本测试不覆盖上传")

        override suspend fun createPresignedUrl(
            fileId: String,
            body: PresignedUrlRequest,
        ): ApiEnvelope<FileAccessUrlDto> =
            ApiEnvelope(
                code = 0,
                message = "ok",
                data = FileAccessUrlDto(url = "https://oss/$fileId", expiresAt = "2026-01-01T01:00:00Z"),
            )

        override suspend fun downloadContent(
            fileId: String,
            disposition: String?,
        ): retrofit2.Response<okhttp3.ResponseBody> = error("本测试不覆盖文件内容下载")
    }

    /** 内存版缓存 DAO：资料行 + 会话/消息行都落在内存里 */
    private open class InMemoryCacheDao : AgentmateCacheDao() {
        val profiles = linkedMapOf<String, CachedProfileEntity>()
        val conversations = linkedMapOf<String, CachedConversationEntity>()
        val messages = linkedMapOf<String, CachedMessageEntity>()

        override suspend fun upsertProfile(row: CachedProfileEntity) {
            profiles[row.userId] = row
        }

        override suspend fun profileByUserId(userId: String): CachedProfileEntity? = profiles[userId]

        override suspend fun clearProfiles() = profiles.clear()

        override suspend fun upsertConversations(rows: List<CachedConversationEntity>) {
            rows.forEach { conversations[it.id] = it }
        }

        override suspend fun upsertMessages(rows: List<CachedMessageEntity>) {
            rows.forEach { messages[it.id] = it }
        }

        override suspend fun conversationsByRecency(userId: String): List<CachedConversationEntity> =
            conversations.values.filter { it.userId == userId }.sortedByDescending { it.lastAccessAtMs }

        override suspend fun conversationById(userId: String, id: String): CachedConversationEntity? =
            conversations[id]?.takeIf { it.userId == userId }

        override suspend fun hasMessages(userId: String, conversationId: String): Boolean =
            messages.values.any { it.userId == userId && it.conversationId == conversationId }

        override suspend fun messagesNewestFirst(userId: String, conversationId: String): List<CachedMessageEntity> =
            messages.values
                .filter { it.userId == userId && it.conversationId == conversationId }
                .sortedByDescending { it.createdAtMs }

        override suspend fun deleteConversationIdsNotIn(userId: String, keepIds: List<String>) {
            conversations.entries.removeIf { it.value.userId == userId && it.key !in keepIds }
        }

        override suspend fun deleteMessageIdsNotIn(userId: String, conversationId: String, keepIds: List<String>) {
            messages.entries.removeIf {
                it.value.userId == userId && it.value.conversationId == conversationId && it.key !in keepIds
            }
        }

        override suspend fun deleteMessagesWithoutConversation(userId: String) {
            messages.entries.removeIf {
                it.value.userId == userId && conversations[it.value.conversationId]?.userId != userId
            }
        }

        override suspend fun touchConversation(
            userId: String,
            id: String,
            accessAtMs: Long,
            lastMessageSummary: String?,
        ) {
            conversations[id]?.let { row ->
                if (row.userId == userId) {
                    conversations[id] = row.copy(lastAccessAtMs = accessAtMs, lastMessageSummary = lastMessageSummary)
                }
            }
        }

        override suspend fun clearConversations() = conversations.clear()
        override suspend fun clearMessages() = messages.clear()
    }

    private fun user() = User(
        id = "u-1",
        email = "u@example.com",
        nickname = "测试用户",
        avatarFileId = "file-1",
        role = "user",
    )

    private fun conversation(id: String = "c-1", isMain: Boolean = false) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief(id = "a-1", name = "通用助手", avatarFileId = null),
        title = "会话 $id",
        pinned = false,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = isMain,
    )

    /** 按启动链路的真实装配接线（生产由 Hilt 注入；单测直接手工构造同一套） */
    private class Wiring(
        val userApi: CountingUserApi,
        val repository: UserRepositoryImpl,
        val profileStore: RoomAccountProfileCacheStore,
        val conversationStore: RoomConversationCacheStore,
        val provider: UserCacheUserIdProvider,
        val dao: InMemoryCacheDao,
    )

    private fun wired(): Wiring {
        val userApi = CountingUserApi()
        val provider = UserCacheUserIdProvider(persisted = InMemoryCacheUserIdPersistedStore())
        val dao = InMemoryCacheDao()
        val profileStore = RoomAccountProfileCacheStore(
            dao = dao,
            userIdProvider = provider,
        )
        val conversationStore = RoomConversationCacheStore(dao = dao, userIdProvider = provider)
        val repository = UserRepositoryImpl(
            userApi = userApi,
            fileApi = FakeFileApi(),
            json = kotlinx.serialization.json.Json,
            profileCache = profileStore,
        )
        return Wiring(userApi, repository, profileStore, conversationStore, provider, dao)
    }

    @Test
    fun `拉取资料写穿缓存后_各类缓存读写不再发起用户请求`() = runTest {
        val w = wired()
        val userApi = w.userApi
        val repository = w.repository
        val profileStore = w.profileStore
        val conversationStore = w.conversationStore

        // 模拟抽屉启动刷新：拉资料（写穿）+ 换头像地址
        repository.getCurrentUser()
        repository.fetchAvatarUrl("file-1")
        assertEquals(1, userApi.getCurrentUserCalls.get())

        // 模拟其余订阅者：资料读、会话写穿、离线读——归属只查记忆与持久化
        profileStore.read()
        conversationStore.putConversations(listOf(conversation(isMain = true)))
        conversationStore.readConversations(pinned = null, archived = false, folderId = null, search = null)
        conversationStore.readEntryConversation()
        conversationStore.readMessages("c-1", null)

        // 历史缺陷在此处会自我递归打出成百上千个 /users/me
        assertEquals(1, userApi.getCurrentUserCalls.get())
    }

    @Test
    fun `归属未解析时并发缓存读写也不发起用户请求`() = runTest {
        val w = wired()
        val userApi = w.userApi
        val profileStore = w.profileStore
        val conversationStore = w.conversationStore

        // 新装首启归属未解析：多个订阅者并发读写缓存（历史缺陷下每一路都会
        // 触发一次在线解析，这里断言一次网络都不发）
        coroutineScope {
            repeat(32) { i ->
                launch {
                    profileStore.read()
                    profileStore.putAvatarUrl("file-$i", "https://oss/$i")
                    conversationStore.putConversations(listOf(conversation(id = "c-$i")))
                    conversationStore.readEntryConversation()
                }
            }
        }

        assertEquals(0, userApi.getCurrentUserCalls.get())
    }

    @Test
    fun `写穿回填归属落盘后_重启的新解析器凭持久化读归属`() = runTest {
        // 同一份持久化（模拟 DataStore 跨进程存活）：announce 落盘后，
        // 新进程的新解析器实例不开网络就能读出归属
        val shared = InMemoryCacheUserIdPersistedStore()
        val inProcess = UserCacheUserIdProvider(shared)
        inProcess.announce("u-1")

        val afterRestart = UserCacheUserIdProvider(shared)

        assertEquals("u-1", afterRestart.currentUserId())
    }

    @Test
    fun `登出失效后归属解析为空_缓存读写整批跳过`() = runTest {
        val w = wired()
        val userApi = w.userApi
        val repository = w.repository
        val profileStore = w.profileStore
        val conversationStore = w.conversationStore

        repository.getCurrentUser()
        assertEquals(1, userApi.getCurrentUserCalls.get())

        // 模拟登出清库：会话门面 clearAll（内含 invalidate，持久化归属同步清除），
        // 资料门面 clear（与生产登出 AccountLocalCleanupImpl.clearAll 同一套）
        conversationStore.clearAll()
        profileStore.clear()

        assertNull(profileStore.read())
        assertNull(conversationStore.readEntryConversation())
        // 登出后的在途写穿不落库（宁可少缓存，不挂错归属）
        conversationStore.putConversations(listOf(conversation()))
        assertNull(conversationStore.readConversations(pinned = null, archived = false, folderId = null, search = null))
        assertEquals(1, userApi.getCurrentUserCalls.get())
    }

    @Test
    fun `登出后在途的资料响应不回填归属也不落库`() = runTest {
        val w = wired()

        // 正常在线刷新：归属回填 + 资料入库
        assertTrue(w.repository.getCurrentUser().isSuccess)
        assertNotNull(w.provider.currentUserId())

        // 登出：会话清库（内含 invalidate 作废归属）+ 资料清空（生产登出同套）
        w.conversationStore.clearAll()
        w.profileStore.clear()

        // 在途的 /users/me 旧响应此刻才返回（getCurrentUser 再次完成）
        assertTrue(w.repository.getCurrentUser().isSuccess)

        // 旧响应不得把已作废的归属重新落盘，也不得把资料行写回已清空的库
        assertNull(w.provider.currentUserId())
        assertNull(w.profileStore.read())
        assertEquals(0, w.dao.profiles.size)
    }

    @Test
    fun `换号窗口的旧响应不串写新账号命名空间`() = runTest {
        val w = wired()

        // 上一账号在线刷新（u-1 归属 + 资料行）
        assertTrue(w.repository.getCurrentUser().isSuccess)
        // 新账号登录（权威回填覆盖归属）
        w.provider.announce("u-2")
        // 旧账号的 /users/me 响应此刻才返回
        assertTrue(w.repository.getCurrentUser().isSuccess)

        // 归属保持新账号；新账号读不到任何资料行；旧账号的旧行留给登出清库
        assertEquals("u-2", w.provider.currentUserId())
        assertNull(w.profileStore.read())
        assertFalse(w.dao.profiles.containsKey("u-2"))
        assertTrue(w.dao.profiles.containsKey("u-1"))
    }

    @Test
    fun `并发订阅共享同一份归属解析结果`() = runTest {
        val shared = InMemoryCacheUserIdPersistedStore()
        val provider = UserCacheUserIdProvider(shared)

        provider.announce("u-1")
        val seen = mutableListOf<String>()
        coroutineScope {
            repeat(64) {
                launch {
                    val id = provider.currentUserId().orEmpty()
                    synchronized(seen) { seen += id }
                }
            }
        }

        assertEquals(64, seen.size)
        seen.forEach { assertEquals("u-1", it) }
    }
}
