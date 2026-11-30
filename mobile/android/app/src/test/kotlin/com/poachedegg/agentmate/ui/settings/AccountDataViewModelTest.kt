package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AccountExportDraft
import com.poachedegg.agentmate.data.repository.AccountLocalCleanup
import com.poachedegg.agentmate.data.repository.AccountRepository
import com.poachedegg.agentmate.data.repository.ExportCache
import com.poachedegg.agentmate.data.repository.ExportDelivery
import com.poachedegg.agentmate.notifications.ForegroundTracker
import com.poachedegg.agentmate.notifications.NoopSystemNotifier
import com.poachedegg.agentmate.notifications.NotificationCenter
import com.poachedegg.agentmate.ui.chat.ChatDraftMemory
import com.poachedegg.agentmate.ui.main.MainConversationCache
import java.io.File
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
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
 * 账号与数据页密码对话框状态机单测：空密码拦截、提交中禁用且不可关闭、
 * 密码错误就地提示可重试且提交后清空密码、15201/15203 分支、注销的勾选门控、
 * 清空后缓存作废、导出草稿的保存 / 取消 / 拷贝失败 / 草稿丢失各分支。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AccountDataViewModelTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 账号仓库桩：三种操作的结果按用例改写；export / clear 可挂闸门模拟在途请求 */
    private class FakeAccountRepository : AccountRepository {
        var exportResult: Result<AccountExportDraft> = Result.success(newTempDraft())
        var clearResult: Result<Int> = Result.success(3)
        var deleteResult: Result<Unit> = Result.success(Unit)
        var exportCalls = 0
        var clearCalls = 0
        var deleteCalls = 0
        var exportGate: CompletableDeferred<Unit>? = null
        var clearGate: CompletableDeferred<Unit>? = null

        override suspend fun exportData(password: String): Result<AccountExportDraft> {
            exportCalls++
            exportGate?.await()
            return exportResult
        }

        override suspend fun clearConversations(password: String): Result<Int> {
            clearCalls++
            clearGate?.await()
            return clearResult
        }

        override suspend fun deleteAccount(password: String): Result<Unit> {
            deleteCalls++
            return deleteResult
        }

        // 存储概览与一键清除是存储卡片（AccountStorageViewModel）的路径，本页用不到
        override suspend fun storageSummary(): Result<com.poachedegg.agentmate.data.repository.AccountStorageSummary> =
            Result.failure(IllegalStateException("not used"))

        override suspend fun clearStorage(password: String): Result<com.poachedegg.agentmate.data.repository.AccountStorageClearOutcome> =
            Result.failure(IllegalStateException("not used"))

        companion object {
            /** 仓库层把导出流式写入缓存草稿；这里用临时文件模拟 */
            fun newTempDraft(): AccountExportDraft {
                val file = File.createTempFile("export_test", ".json")
                file.writeText("{}")
                return AccountExportDraft(file, "agentmate-export-2026-01-01.json")
            }
        }
    }

    /** 导出缓存桩：记录删除的草稿 */
    private class FakeExportCache : ExportCache {
        val deleted = mutableListOf<File>()

        override fun newDraftFile(): File = File.createTempFile("export_cache", ".json")

        override fun delete(file: File?) {
            if (file == null) return
            file.delete()
            deleted += file
        }
    }

    /** 导出交付桩：记录拷贝 / 删除目标位置文档（只收字符串，不需要 Context） */
    private class FakeExportDelivery : ExportDelivery {
        val deletedTargets = mutableListOf<String>()
        var copyResult = true
        var copiedFrom: String? = null
        var copiedTo: String? = null

        override fun copyTo(draftPath: String, targetUri: String): Boolean {
            copiedFrom = draftPath
            copiedTo = targetUri
            return copyResult
        }

        override fun deleteTarget(targetUri: String) {
            deletedTargets += targetUri
        }
    }

    /** 本地清理桩：记录调用次数 */
    private class FakeLocalCleanup : AccountLocalCleanup {
        var calls = 0
        override suspend fun clearAll() {
            calls++
        }
    }

    /** 测试装配：真实的主对话缓存 / 草稿内存 / SavedStateHandle / 通知枢纽 + 各仓库桩 */
    private class Harness(
        val repo: FakeAccountRepository = FakeAccountRepository(),
        val cache: FakeExportCache = FakeExportCache(),
        val cleanup: FakeLocalCleanup = FakeLocalCleanup(),
        /** 草稿拷贝挂到测试调度器：runCurrent 即可驱动 */
        val ioDispatcher: kotlinx.coroutines.CoroutineDispatcher = Dispatchers.IO,
    ) {
        val mainCache = MainConversationCache()
        val drafts = ChatDraftMemory()
        val handle = SavedStateHandle(emptyMap())
        val delivery = FakeExportDelivery()
        val vm: AccountDataViewModel

        init {
            drafts.write("c-1", "未发送草稿")
            mainCache.conversationId = "c-main"
            vm = AccountDataViewModel(
                savedStateHandle = handle,
                accountRepository = repo,
                exportCache = cache,
                exportDelivery = delivery,
                localCleanup = cleanup,
                mainConversationCache = mainCache,
                chatDraftMemory = drafts,
                notificationCenter = NotificationCenter(
                    systemNotifier = NoopSystemNotifier(),
                    foregroundTracker = ForegroundTracker(),
                ),
                ioDispatcher = ioDispatcher,
            )
        }

        /** SavedStateHandle 里记录的草稿路径（与 VM 的 key 保持一致） */
        fun draftPathInHandle(): String? = handle.get<String>("account_export_draft_path")
    }

    @Test
    fun `打开对话框密码为空时提示且不提交`() = runTest {
        val h = Harness()
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)

        h.vm.submit()

        assertTrue(h.vm.uiState.value.passwordEmpty)
        assertEquals("空密码不应发起请求", 0, h.repo.clearCalls)
        assertFalse(h.vm.uiState.value.isSubmitting)
    }

    @Test
    fun `密码错误就地提示_密码清空且可直接重试`() = runTest {
        val h = Harness()
        h.repo.exportResult = Result.failure(ApiException(15200, "密码不正确", httpStatus = 400))
        h.vm.openDialog(AccountDataOp.EXPORT)
        h.vm.onPasswordChange("错的密码")

        h.vm.submit()
        runCurrent()

        assertEquals("密码不正确", h.vm.uiState.value.error)
        assertFalse("失败后按钮恢复可点", h.vm.uiState.value.isSubmitting)
        assertNotNull("失败留在对话框", h.vm.uiState.value.activeOp)
        assertEquals("提交后清空密码框（含失败）", "", h.vm.uiState.value.password)

        // 重试：重新输入密码直接再按
        h.repo.exportResult = Result.success(FakeAccountRepository.newTempDraft())
        h.vm.onPasswordChange("对的密码")
        h.vm.submit()
        runCurrent()

        assertNull(h.vm.uiState.value.error)
        assertNull("成功后对话框关闭", h.vm.uiState.value.activeOp)
        assertEquals("重试请求应已发出", 2, h.repo.exportCalls)
    }

    @Test
    fun `密码超长按契约截断到64`() = runTest {
        val h = Harness()
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)
        h.vm.onPasswordChange("x".repeat(70))
        assertEquals(64, h.vm.uiState.value.password.length)
    }

    @Test
    fun `提交成功后清空密码框并关闭对话框`() = runTest {
        val h = Harness()
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)
        h.vm.onPasswordChange("pw-123")

        h.vm.submit()
        runCurrent()

        assertEquals("", h.vm.uiState.value.password)
        assertNull(h.vm.uiState.value.activeOp)
        assertFalse(h.vm.uiState.value.isSubmitting)
    }

    @Test
    fun `提交中对话框不可关闭且新入口被忽略`() = runTest {
        val h = Harness()
        h.repo.clearGate = CompletableDeferred()
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)
        h.vm.onPasswordChange("pw")

        h.vm.submit()
        assertTrue("在途时按钮应禁用", h.vm.uiState.value.isSubmitting)

        // 提交中 dismiss（返回键 / 点外部）不关闭
        h.vm.dismissDialog()
        assertNotNull("提交中不应关闭对话框", h.vm.uiState.value.activeOp)
        // 提交中打开其它对话框被忽略
        h.vm.openDialog(AccountDataOp.DELETE_ACCOUNT)
        assertEquals(
            "提交中不开新对话框",
            AccountDataOp.CLEAR_CONVERSATIONS,
            h.vm.uiState.value.activeOp,
        )

        h.repo.clearGate?.complete(kotlin.Unit)
        runCurrent()
        assertNull(h.vm.uiState.value.activeOp)
    }

    @Test
    fun `提交期间重复点击被忽略`() = runTest {
        val h = Harness()
        h.repo.clearGate = CompletableDeferred()
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)
        h.vm.onPasswordChange("pw")

        h.vm.submit()
        h.vm.submit()
        h.vm.submit()
        assertEquals("在途重复提交不应叠加请求", 1, h.repo.clearCalls)

        h.repo.clearGate?.complete(kotlin.Unit)
        runCurrent()
        assertNull("只处理了第一次提交（对话框已随成功关闭）", h.vm.uiState.value.activeOp)
        assertFalse(h.vm.uiState.value.isSubmitting)
    }

    @Test
    fun `注销未勾选不可恢复时不能提交`() = runTest {
        val h = Harness()
        h.vm.openDialog(AccountDataOp.DELETE_ACCOUNT)
        h.vm.onPasswordChange("pw")

        h.vm.submit()
        runCurrent()

        assertEquals("未勾选不应发起注销请求", 0, h.repo.deleteCalls)

        h.vm.onConfirmNoRestoreChange(true)
        h.vm.submit()
        runCurrent()

        assertEquals(1, h.repo.deleteCalls)
    }

    @Test
    fun `注销成功触发本地清理并发事件`() = runTest {
        val h = Harness()
        val events = mutableListOf<AccountDataEvent>()
        val job = launch(start = CoroutineStart.UNDISPATCHED) { h.vm.events.collect { events += it } }
        h.vm.openDialog(AccountDataOp.DELETE_ACCOUNT)
        h.vm.onPasswordChange("pw")
        h.vm.onConfirmNoRestoreChange(true)

        h.vm.submit()
        runCurrent()

        assertEquals(1, h.cleanup.calls)
        assertTrue(events.any { it is AccountDataEvent.AccountDeleted })
        job.cancel()
    }

    @Test
    fun `注销返回15201时本地不清_等全局信号接管`() = runTest {
        val h = Harness()
        h.repo.deleteResult = Result.failure(ApiException(15201, "账号已注销", httpStatus = 403))
        h.vm.openDialog(AccountDataOp.DELETE_ACCOUNT)
        h.vm.onPasswordChange("pw")
        h.vm.onConfirmNoRestoreChange(true)

        h.vm.submit()
        runCurrent()

        assertEquals("15201 由全局信号接管，注销页不重复清本地", 0, h.cleanup.calls)
        assertEquals("账号已注销", h.vm.uiState.value.error)
        assertFalse(h.vm.uiState.value.isSubmitting)
    }

    @Test
    fun `注销与清空失败就地提示可重试`() = runTest {
        val h = Harness()
        h.repo.clearResult = Result.failure(ApiException(15203, "操作太频繁，请一小时后再试", httpStatus = 429))
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)
        h.vm.onPasswordChange("pw")

        h.vm.submit()
        runCurrent()

        assertEquals("操作太频繁，请一小时后再试", h.vm.uiState.value.error)
        assertNotNull(h.vm.uiState.value.activeOp)
        assertEquals("失败不应改动主对话缓存", "c-main", h.mainCache.conversationId)
    }

    @Test
    fun `清空成功发事件并作废主对话缓存与草稿`() = runTest {
        val h = Harness()
        val events = mutableListOf<AccountDataEvent>()
        val job = launch(start = CoroutineStart.UNDISPATCHED) { h.vm.events.collect { events += it } }
        h.vm.openDialog(AccountDataOp.CLEAR_CONVERSATIONS)
        h.vm.onPasswordChange("pw")

        h.vm.submit()
        runCurrent()

        val event = events.filterIsInstance<AccountDataEvent.ConversationsCleared>().single()
        assertEquals(3, event.deletedCount)
        assertNull("主对话缓存应作废（引导页自动重建）", h.mainCache.conversationId)
        assertEquals("会话草稿应一并清掉", "", h.drafts.read("c-1"))
        job.cancel()
    }

    @Test
    fun `导出成功记录缓存路径并发文件事件`() = runTest {
        val h = Harness()
        val events = mutableListOf<AccountDataEvent>()
        val job = launch(start = CoroutineStart.UNDISPATCHED) { h.vm.events.collect { events += it } }
        h.vm.openDialog(AccountDataOp.EXPORT)
        h.vm.onPasswordChange("pw")

        h.vm.submit()
        runCurrent()

        val event = events.filterIsInstance<AccountDataEvent.ExportReady>().single()
        assertEquals("agentmate-export-2026-01-01.json", event.suggestedName)
        assertTrue(event.draftFile.exists())
        // 草稿路径进了 SavedStateHandle：进程被杀恢复后仍能收尾
        assertEquals(event.draftFile.absolutePath, h.draftPathInHandle())
        job.cancel()
    }

    @Test
    fun `导出取消保存_删草稿并提示未保存`() = runTest {
        val h = Harness()
        h.vm.openDialog(AccountDataOp.EXPORT)
        h.vm.onPasswordChange("pw")
        h.vm.submit()
        runCurrent()
        val draft = File(h.draftPathInHandle()!!)

        h.vm.onExportSaved(null)

        assertEquals(HINT_EXPORT_NOT_SAVED, h.vm.uiState.value.hint)
        assertFalse("取消后草稿应删除", draft.exists())
        assertNull("取消后清掉恢复记录", h.draftPathInHandle())
        h.vm.consumeHint()
        assertNull(h.vm.uiState.value.hint)
    }

    @Test
    fun `导出保存成功_拷贝草稿删草稿给轻提示`() = runTest {
        val h = Harness(ioDispatcher = UnconfinedTestDispatcher(testScheduler))
        h.vm.openDialog(AccountDataOp.EXPORT)
        h.vm.onPasswordChange("pw")
        h.vm.submit()
        runCurrent()
        val draft = File(h.draftPathInHandle()!!)
        val target = "content://test/target.json"

        h.vm.onExportSaved(target)
        runCurrent()

        assertEquals(draft.absolutePath, h.delivery.copiedFrom)
        assertEquals(target, h.delivery.copiedTo)
        assertEquals(SUCCESS_EXPORT_SAVED, h.vm.uiState.value.successMessage)
        assertFalse("保存成功后草稿应删除", draft.exists())
    }

    @Test
    fun `导出拷贝失败_删草稿并给独立失败文案`() = runTest {
        val h = Harness(ioDispatcher = UnconfinedTestDispatcher(testScheduler))
        h.delivery.copyResult = false
        h.vm.openDialog(AccountDataOp.EXPORT)
        h.vm.onPasswordChange("pw")
        h.vm.submit()
        runCurrent()
        val draft = File(h.draftPathInHandle()!!)
        val target = "content://test/target.json"

        h.vm.onExportSaved(target)
        runCurrent()

        assertEquals(HINT_EXPORT_SAVE_FAILED, h.vm.uiState.value.hint)
        assertFalse("拷贝失败也应删掉草稿", draft.exists())
    }

    @Test
    fun `导出草稿丢失_尽力删空文档并提示重新导出`() = runTest {
        val h = Harness(ioDispatcher = UnconfinedTestDispatcher(testScheduler))
        // 直接把恢复记录写进 SavedStateHandle，但文件不存在（进程被杀且缓存被清）
        h.handle["account_export_draft_path"] = "/nonexistent/export.json"
        h.handle["account_export_draft_name"] = "agentmate-export-2026-01-01.json"
        val target = "content://test/target.json"

        h.vm.onExportSaved(target)
        runCurrent()

        assertEquals("应尽力删除目标位置的空文档", listOf(target), h.delivery.deletedTargets)
        assertEquals(HINT_EXPORT_DRAFT_MISSING, h.vm.uiState.value.hint)
        assertNull(h.draftPathInHandle())
    }
}
