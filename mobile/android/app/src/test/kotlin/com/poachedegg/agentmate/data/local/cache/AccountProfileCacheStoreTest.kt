package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.model.User
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 账号资料离线缓存门面的单测（内存 DAO，不连真实 Room；SQL 与建表迁移未被
 * 自动化覆盖，见任务报告）。覆盖：在线写入后离线可读、覆盖写、换头像后旧
 * 预签名地址不沿用、头像地址按 fileId 匹配写入、登出清空、归属回填、
 * 归属缺失时不读也不写头像地址。
 */
class AccountProfileCacheStoreTest {

    /** 内存版 DAO：只实现与本门面相关的资料行方法；会话 / 消息方法与本测试无关，给空实现 */
    private class InMemoryProfileDao : AgentmateCacheDao() {
        val profiles = linkedMapOf<String, CachedProfileEntity>()

        override suspend fun upsertProfile(row: CachedProfileEntity) {
            profiles[row.userId] = row
        }

        override suspend fun profileByUserId(userId: String): CachedProfileEntity? = profiles[userId]

        override suspend fun clearProfiles() = profiles.clear()

        // ---- 会话 / 消息方法：本测试不覆盖，空实现满足抽象契约 ----

        override suspend fun upsertConversations(rows: List<CachedConversationEntity>) = Unit
        override suspend fun upsertMessages(rows: List<CachedMessageEntity>) = Unit
        override suspend fun conversationsByRecency(userId: String): List<CachedConversationEntity> = emptyList()
        override suspend fun conversationById(userId: String, id: String): CachedConversationEntity? = null
        override suspend fun hasMessages(userId: String, conversationId: String): Boolean = false
        override suspend fun messagesNewestFirst(userId: String, conversationId: String): List<CachedMessageEntity> =
            emptyList()

        override suspend fun deleteConversationIdsNotIn(userId: String, keepIds: List<String>) = Unit
        override suspend fun deleteMessageIdsNotIn(userId: String, conversationId: String, keepIds: List<String>) = Unit
        override suspend fun deleteMessagesWithoutConversation(userId: String) = Unit
        override suspend fun touchConversation(
            userId: String,
            id: String,
            accessAtMs: Long,
            lastMessageSummary: String?,
        ) = Unit

        override suspend fun clearConversations() = Unit
        override suspend fun clearMessages() = Unit
    }

    /** 内存版用户解析器：可脚本化（语义与生产 UserCacheUserIdProvider 对齐） */
    private class FakeUserIdProvider : CacheUserIdProvider {
        private var memo: String? = "u-1"
        private var resolved = true
        private var invalidated = false
        val announced = mutableListOf<String>()
        val writeThroughNotes = mutableListOf<String>()

        /** 强制未解析（模拟新装首启/清库后的状态） */
        fun forceUnresolved() {
            memo = null
            resolved = false
        }

        override suspend fun currentUserId(): String? = memo

        override suspend fun announce(userId: String) {
            invalidated = false
            announced += userId
            memo = userId
            resolved = true
        }

        override suspend fun noteFromWriteThrough(userId: String) {
            writeThroughNotes += userId
            // 已作废（登出间隙）或已解析（换号窗口）：不采纳在途旧响应
            if (invalidated || resolved) return
            memo = userId
            resolved = true
        }

        override suspend fun invalidate() {
            memo = null
            resolved = false
            invalidated = true
        }
    }

    private val dao = InMemoryProfileDao()
    private val provider = FakeUserIdProvider()
    private val store = RoomAccountProfileCacheStore(
        dao = dao,
        userIdProvider = provider,
    )

    private fun user(
        id: String = "u-1",
        nickname: String = "测试用户",
        avatarFileId: String? = null,
    ) = User(
        id = id,
        email = "u@example.com",
        nickname = nickname,
        avatarFileId = avatarFileId,
        role = "user",
    )

    @Test
    fun `在线成功后写入_离线可读昵称与头像地址`() = runTest {
        store.putUser(user(nickname = "小明", avatarFileId = "file-1"))
        store.putAvatarUrl("file-1", "https://oss/file-1?sig=abc")

        val cached = store.read()!!
        assertEquals("u-1", cached.userId)
        assertEquals("小明", cached.nickname)
        assertEquals("u@example.com", cached.email)
        assertEquals("file-1", cached.avatarFileId)
        assertEquals("https://oss/file-1?sig=abc", cached.avatarUrl)
    }

    @Test
    fun `资料覆盖写_新昵称生效`() = runTest {
        store.putUser(user(nickname = "旧昵称"))
        store.putUser(user(nickname = "新昵称"))

        assertEquals("新昵称", store.read()!!.nickname)
        assertEquals(1, dao.profiles.size)
    }

    @Test
    fun `换头像后旧预签名地址不沿用`() = runTest {
        store.putUser(user(avatarFileId = "file-1"))
        store.putAvatarUrl("file-1", "https://oss/old")

        // 服务端换绑了新头像文件：旧地址不能再用（指向的也不是新头像）
        store.putUser(user(avatarFileId = "file-2"))

        val cached = store.read()!!
        assertEquals("file-2", cached.avatarFileId)
        assertNull(cached.avatarUrl)
    }

    @Test
    fun `avatarFileId 未变时写资料保留已缓存的头像地址`() = runTest {
        store.putUser(user(avatarFileId = "file-1"))
        store.putAvatarUrl("file-1", "https://oss/keep")
        // 资料例行刷新（改昵称等），头像没换：地址保留，离线 Coil 才有键可命中
        store.putUser(user(nickname = "改名了", avatarFileId = "file-1"))

        val cached = store.read()!!
        assertEquals("改名了", cached.nickname)
        assertEquals("https://oss/keep", cached.avatarUrl)
    }

    @Test
    fun `头像地址只在fileId匹配时写入`() = runTest {
        store.putUser(user(avatarFileId = "file-1"))

        // 别的文件（如智能体头像）的预签名地址不串进资料行
        store.putAvatarUrl("other-file", "https://oss/wrong")
        assertNull(store.read()!!.avatarUrl)

        store.putAvatarUrl("file-1", "https://oss/right")
        assertEquals("https://oss/right", store.read()!!.avatarUrl)
    }

    @Test
    fun `无头像用户的资料照常缓存`() = runTest {
        store.putUser(user(nickname = "无头像", avatarFileId = null))

        val cached = store.read()!!
        assertEquals("无头像", cached.nickname)
        assertNull(cached.avatarFileId)
        assertNull(cached.avatarUrl)
    }

    @Test
    fun `登出清空后读不到`() = runTest {
        store.putUser(user(nickname = "小明"))
        store.clear()

        assertEquals(0, dao.profiles.size)
        assertNull(store.read())
    }

    @Test
    fun `资料写穿按响应自带的id回填归属并入库`() = runTest {
        // 写穿来自已通过鉴权的响应本体，user.id 就是权威归属：即使此前归属
        // 未解析（新装首启），也回填归属并入库，且不再反查网络
        provider.forceUnresolved()
        store.putUser(user(id = "u-9", nickname = "小明"))

        assertEquals(listOf("u-9"), provider.writeThroughNotes)
        assertEquals("u-9", provider.currentUserId())
        assertEquals("小明", store.read()!!.nickname)
    }

    @Test
    fun `登出作废后写穿回填被拒绝`() = runTest {
        // /users/me 在途时登出（invalidate 作废归属 + clear 清资料行，与生产登出
        // 同一套），旧响应随后返回：写穿回填必须被拒，不得把旧账号 ID 重新落盘
        store.putUser(user(id = "u-1", nickname = "甲"))
        provider.invalidate()
        store.clear()
        store.putUser(user(id = "u-1", nickname = "甲"))

        assertNull(provider.currentUserId())
        assertEquals(0, dao.profiles.size)
    }

    @Test
    fun `换号窗口的旧响应不串写新账号的归属`() = runTest {
        // 新账号已登录（权威回填 u-2），旧账号的在途响应随后返回：
        // 回填被拒、入库被守卫拦下，新账号读不到旧账号的资料
        provider.announce("u-2")
        store.putUser(user(id = "u-1", nickname = "旧账号"))

        assertEquals("u-2", provider.currentUserId())
        assertNull(store.read())
        assertFalse(dao.profiles.containsKey("u-2"))
    }

    @Test
    fun `归属未解析时头像地址与离线读取整批跳过`() = runTest {
        provider.forceUnresolved()
        store.putAvatarUrl("file-1", "https://oss/x")

        assertEquals(0, dao.profiles.size)
        assertNull(store.read())
    }

    @Test
    fun `换账号后读不到上一个账号的资料`() = runTest {
        store.putUser(user(id = "u-1", nickname = "甲"))
        // 换账号：清空 + 权威回填新账号归属
        store.clear()
        provider.announce("u-2")

        assertNull(store.read())
    }

    @Test
    fun `重建的领域模型用于展示`() = runTest {
        store.putUser(user(nickname = "小明", avatarFileId = "file-1"))
        val rebuilt = store.read()!!.toUser()

        assertEquals("u-1", rebuilt.id)
        assertEquals("小明", rebuilt.nickname)
        assertEquals("file-1", rebuilt.avatarFileId)
    }
}
