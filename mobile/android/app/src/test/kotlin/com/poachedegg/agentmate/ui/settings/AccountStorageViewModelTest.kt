package com.poachedegg.agentmate.ui.settings

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AccountRepository
import com.poachedegg.agentmate.data.repository.AccountStorageBucket
import com.poachedegg.agentmate.data.repository.AccountStorageClearOutcome
import com.poachedegg.agentmate.data.repository.AccountStorageSummary
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 存储卡片（设置「账号与数据」）单测：概览加载成功 / 失败重试、清除对话框
 * 的空密码拦截与提交中不可关闭、清除的分批推进（累计释放、清完即停、零进展
 * 即停、轮数封顶）、失败就地提示且对话框保留、结果事件文案参数。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AccountStorageViewModelTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    /** 与录音页 ViewModel 测试同款：TestScope 也用 Unconfined，launch 即时执行 */
    private fun storageTest(block: suspend TestScope.() -> Unit): TestResult {
        Dispatchers.setMain(mainDispatcher)
        try {
            return runTest(mainDispatcher) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 账号仓库桩：概览与一轮清除的结果按用例改写，清除调用记录密码 */
    private class FakeAccountRepository : AccountRepository {
        var summaryResult: Result<AccountStorageSummary> = Result.success(
            AccountStorageSummary(
                limitBytes = 500L * 1024 * 1024,
                usedBytes = 100L * 1024 * 1024,
                categories = mapOf(
                    "conversation" to AccountStorageBucket(60L * 1024 * 1024, 12),
                    "voice" to AccountStorageBucket(30L * 1024 * 1024, 3),
                    "knowledge_base" to AccountStorageBucket(10L * 1024 * 1024, 2),
                    "avatar" to AccountStorageBucket(1024L, 1),
                ),
            ),
        )
        /** 每轮清除的结果依次弹出；密码逐次记录；非空时挂住在途请求 */
        val clearResults = ArrayDeque<Result<AccountStorageClearOutcome>>()
        val clearPasswords = mutableListOf<String>()
        var clearGate: CompletableDeferred<Unit>? = null
        var clearCalls = 0
            private set
        var summaryCalls = 0
            private set

        override suspend fun exportData(password: String) = TODO()
        override suspend fun clearConversations(password: String) = TODO()
        override suspend fun deleteAccount(password: String) = TODO()

        override suspend fun storageSummary(): Result<AccountStorageSummary> {
            summaryCalls++
            return summaryResult
        }

        override suspend fun clearStorage(password: String): Result<AccountStorageClearOutcome> {
            clearCalls++
            clearPasswords += password
            clearGate?.await()
            return clearResults.removeFirstOrNull()
                ?: Result.failure(IllegalStateException("清除脚本用尽"))
        }
    }

    private fun outcome(bytes: Long, count: Long, remaining: Long) =
        AccountStorageClearOutcome(releasedBytes = bytes, releasedCount = count, remaining = remaining)

    // ---- clearStorageInRounds（分批推进的纯逻辑） ----

    @Test
    fun `分批推进累计释放直到清完`() = runTest {
        val calls = mutableListOf<String>()
        val progress = clearStorageInRounds("pw") { pw ->
            calls += pw
            when (calls.size) {
                1 -> Result.success(outcome(100, 5000, 3))
                2 -> Result.success(outcome(50, 3, 0))
                else -> Result.failure(IllegalStateException("不应再打接口"))
            }
        }
        assertNull(progress.failure)
        assertEquals(2, calls.size)
        assertEquals(listOf("pw", "pw"), calls)
        assertEquals(150L, progress.releasedBytes)
        assertEquals(5003L, progress.releasedCount)
        assertEquals(0L, progress.remaining)
    }

    @Test
    fun `整轮零进展立即停不空转`() = runTest {
        var calls = 0
        val progress = clearStorageInRounds("pw") {
            calls++
            Result.success(outcome(0, 0, 7))
        }
        assertEquals(1, calls)
        assertNull(progress.failure)
        assertEquals(7L, progress.remaining)
    }

    @Test
    fun `轮数封顶带剩余退出`() = runTest {
        var calls = 0
        val progress = clearStorageInRounds("pw") {
            calls++
            Result.success(outcome(1, 1, 100))
        }
        assertEquals(ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS, calls)
        assertEquals(ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS.toLong(), progress.releasedCount)
        assertEquals(100L, progress.remaining)
    }

    @Test
    fun `首轮失败带错误返回不清掉件数`() = runTest {
        val progress = clearStorageInRounds("pw") {
            Result.failure(ApiException(businessCode = 15200, message = "密码不正确"))
        }
        assertEquals("密码不正确", progress.failure?.message)
        assertEquals(0L, progress.releasedCount)
        assertEquals(0L, progress.releasedBytes)
    }

    @Test
    fun `中途失败保留已清件数且不再发请求`() = runTest {
        val calls = mutableListOf<String>()
        val progress = clearStorageInRounds("pw") { pw ->
            calls += pw
            when (calls.size) {
                // 第一轮清掉 4000 件还有剩余；第二轮 429 限频失败
                1 -> Result.success(outcome(400_000, 4000, 9))
                2 -> Result.failure(ApiException(businessCode = 15203, message = "操作太频繁，请一小时后再试"))
                else -> Result.failure(IllegalStateException("失败后不应再打接口"))
            }
        }
        // 已清的部分如实累计，错误带出，不再有第三轮
        assertEquals(2, calls.size)
        assertEquals(4000L, progress.releasedCount)
        assertEquals(400_000L, progress.releasedBytes)
        assertEquals(9L, progress.remaining)
        assertEquals("操作太频繁，请一小时后再试", progress.failure?.message)
    }

    // ---- ViewModel ----

    @Test
    fun `进入即拉概览成功后进状态`() = storageTest {
        val repo = FakeAccountRepository()
        val vm = AccountStorageViewModel(repo)
        assertNotNull(vm.uiState.value.summary)
        assertFalse(vm.uiState.value.loadFailed)
        assertFalse(vm.uiState.value.isLoading)
        assertEquals(12L, vm.uiState.value.summary?.categories?.get("conversation")?.count)
    }

    @Test
    fun `概览失败给重试入口重试成功恢复`() = storageTest {
        val repo = FakeAccountRepository()
        repo.summaryResult = Result.failure(ApiException(businessCode = 0, message = "加载失败"))
        val vm = AccountStorageViewModel(repo)
        assertTrue(vm.uiState.value.loadFailed)
        assertNull(vm.uiState.value.summary)

        repo.summaryResult = Result.success(
            AccountStorageSummary(1024L * 1024, 512L * 1024, emptyMap()),
        )
        vm.load()
        assertFalse(vm.uiState.value.loadFailed)
        assertNotNull(vm.uiState.value.summary)
    }

    @Test
    fun `已用进度百分比封顶`() {
        assertEquals(0, storageUsagePercent(null))
        assertEquals(
            50,
            storageUsagePercent(AccountStorageSummary(100, 50, emptyMap())),
        )
        assertEquals(
            100,
            storageUsagePercent(AccountStorageSummary(100, 250, emptyMap())),
        )
        // limit 非正（异常载荷）不出进度
        assertEquals(0, storageUsagePercent(AccountStorageSummary(0, 50, emptyMap())))
    }

    @Test
    fun `空密码拦截不清空对话框`() = storageTest {
        val repo = FakeAccountRepository()
        val vm = AccountStorageViewModel(repo)
        vm.openClearDialog()
        vm.submitClear()
        assertTrue(vm.uiState.value.passwordEmpty)
        assertTrue(vm.uiState.value.showClearDialog)
        assertEquals(0, repo.clearCalls)
    }

    @Test
    fun `清除成功分批推进发完成事件并刷新概览`() = storageTest {
        val repo = FakeAccountRepository()
        repo.clearResults += Result.success(outcome(100, 5000, 2))
        repo.clearResults += Result.success(outcome(50, 2, 0))
        val vm = AccountStorageViewModel(repo)
        val events = mutableListOf<AccountStorageEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.openClearDialog()
        vm.onPasswordChange("pw-123")
        vm.submitClear()

        assertEquals(2, repo.clearCalls)
        assertEquals(listOf("pw-123", "pw-123"), repo.clearPasswords)
        // 对话框已关、密码已清（提交即清空）
        assertFalse(vm.uiState.value.showClearDialog)
        assertEquals("", vm.uiState.value.password)
        assertNull(vm.uiState.value.error)
        assertEquals(AccountStorageEvent.Cleared(150, 5002), events.single())
        collector.cancel()
    }

    @Test
    fun `清除有剩余发部分完成事件`() = storageTest {
        val repo = FakeAccountRepository()
        repeat(ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS) {
            repo.clearResults += Result.success(outcome(1, 1, 99))
        }
        val vm = AccountStorageViewModel(repo)
        val events = mutableListOf<AccountStorageEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.openClearDialog()
        vm.onPasswordChange("pw")
        vm.submitClear()

        assertEquals(ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS, repo.clearCalls)
        assertEquals(
            AccountStorageEvent.PartiallyCleared(
                releasedCount = ACCOUNT_STORAGE_CLEAR_MAX_ROUNDS.toLong(),
                remaining = 99,
            ),
            events.single(),
        )
        assertFalse(vm.uiState.value.showClearDialog)
        collector.cancel()
    }

    @Test
    fun `清除失败留在对话框就地给出说明`() = storageTest {
        val repo = FakeAccountRepository()
        repo.clearResults += Result.failure(ApiException(businessCode = 15200, message = "密码不正确"))
        val vm = AccountStorageViewModel(repo)

        vm.openClearDialog()
        vm.onPasswordChange("wrong")
        vm.submitClear()

        // 失败留在对话框、按钮恢复可点、就地提示，可直接重试
        assertTrue(vm.uiState.value.showClearDialog)
        assertFalse(vm.uiState.value.isClearing)
        assertEquals("密码不正确", vm.uiState.value.error)
        assertEquals("", vm.uiState.value.password)
        assertEquals(1, repo.clearCalls)
    }

    @Test
    fun `提交中不可关闭对话框防连点`() = storageTest {
        val repo = FakeAccountRepository()
        repo.clearResults += Result.success(outcome(1, 1, 0))
        // 闸门真正挂住清除请求：验证 isClearing 期间的 dismiss 与 openDialog 都被拦
        val gate = CompletableDeferred<Unit>()
        repo.clearGate = gate
        val vm = AccountStorageViewModel(repo)
        vm.openClearDialog()
        vm.onPasswordChange("pw")
        vm.submitClear()

        // 在途：对话框开着但不可关闭（返回键 / 点外部走 dismissClearDialog）
        assertTrue(vm.uiState.value.isClearing)
        assertTrue(vm.uiState.value.showClearDialog)
        vm.dismissClearDialog()
        assertTrue(vm.uiState.value.showClearDialog)
        // 提交中再点「清除对话文件与语音」不开新对话框（防连点）
        vm.openClearDialog()
        assertTrue(vm.uiState.value.showClearDialog)
        assertEquals(1, repo.clearCalls)

        gate.complete(Unit)
        // 放行后清除完成：对话框关闭
        assertFalse(vm.uiState.value.isClearing)
        assertFalse(vm.uiState.value.showClearDialog)
    }

    @Test
    fun `清除中途失败已清件数如实反馈且留在对话框`() = storageTest {
        val repo = FakeAccountRepository()
        repo.clearResults += Result.success(outcome(400_000, 4000, 9))
        repo.clearResults += Result.failure(ApiException(businessCode = 15203, message = "操作太频繁，请一小时后再试"))
        val vm = AccountStorageViewModel(repo)
        val events = mutableListOf<AccountStorageEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.openClearDialog()
        vm.onPasswordChange("pw")
        vm.submitClear()

        // 中途失败：留在对话框就地给出错误，已清掉的 4000 件单独如实提示
        assertTrue(vm.uiState.value.showClearDialog)
        assertFalse(vm.uiState.value.isClearing)
        assertEquals("操作太频繁，请一小时后再试", vm.uiState.value.error)
        assertEquals(AccountStorageEvent.Interrupted(4000), events.single())
        collector.cancel()
    }

    @Test
    fun `密码超长按契约上限截断`() = storageTest {
        val repo = FakeAccountRepository()
        val vm = AccountStorageViewModel(repo)
        vm.openClearDialog()
        // 契约 AccountPasswordRequest.password maxLength=64：字面量钉住，
        // 不用常量比常量（常量改了断言就跟着失效，钉不住契约）
        vm.onPasswordChange("x".repeat(100))
        assertEquals(64, vm.uiState.value.password.length)
        assertEquals(64, ACCOUNT_PASSWORD_MAX)
    }
}
