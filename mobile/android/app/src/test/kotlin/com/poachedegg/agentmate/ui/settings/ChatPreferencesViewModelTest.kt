package com.poachedegg.agentmate.ui.settings

import com.poachedegg.agentmate.data.repository.UserPreferenceRepository
import com.poachedegg.agentmate.data.repository.UserPreferences
import com.poachedegg.agentmate.model.ReplyTone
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
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 对话偏好 ViewModel 单测：读回回填、切换选项、自定义输入显隐与空值校验、
 * 保存成功回填与失败就地重试。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class ChatPreferencesViewModelTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 偏好仓库桩：读 / 写结果按用例改写，记录保存调用 */
    private class FakeRepository : UserPreferenceRepository {
        var getResult: Result<UserPreferences> = Result.success(UserPreferences(ReplyTone.AUTO, ""))
        var updateResult: Result<UserPreferences> = Result.success(UserPreferences(ReplyTone.AUTO, ""))
        var savedCalls = mutableListOf<Triple<ReplyTone, String, Boolean>>()

        override val preferences =
            kotlinx.coroutines.flow.MutableStateFlow<UserPreferences?>(null)

        override suspend fun getPreferences(): Result<UserPreferences> = getResult.also {
            if (it.isSuccess) preferences.value = it.getOrNull()
        }

        override suspend fun updatePreferences(
            tone: ReplyTone,
            toneCustom: String,
            debugMode: Boolean,
        ): Result<UserPreferences> {
            savedCalls += Triple(tone, toneCustom, debugMode)
            return updateResult.also {
                if (it.isSuccess) preferences.value = it.getOrNull()
            }
        }
    }

    @Test
    fun `进入页面读回并回填`() = runTest {
        val repo = FakeRepository().apply {
            getResult = Result.success(UserPreferences(ReplyTone.WARM, ""))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        val state = vm.uiState.value
        assertFalse(state.isLoading)
        assertEquals(ReplyTone.WARM, state.tone)
        assertEquals("", state.toneCustom)
    }

    @Test
    fun `读回自定义语气连描述一起回填`() = runTest {
        val repo = FakeRepository().apply {
            getResult = Result.success(UserPreferences(ReplyTone.CUSTOM, "像一位耐心的登山向导"))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        val state = vm.uiState.value
        assertEquals(ReplyTone.CUSTOM, state.tone)
        assertEquals("像一位耐心的登山向导", state.toneCustom)
        assertTrue(state.customInputVisible)
    }

    @Test
    fun `读取失败就地可见且可重试`() = runTest {
        val repo = FakeRepository().apply {
            getResult = Result.failure(RuntimeException("网络开小差了"))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()
        assertEquals("网络开小差了", vm.uiState.value.loadError)

        // 重试成功后回填
        repo.getResult = Result.success(UserPreferences(ReplyTone.GENTLE, ""))
        vm.load()
        runCurrent()
        assertEquals(ReplyTone.GENTLE, vm.uiState.value.tone)
        assertEquals(null, vm.uiState.value.loadError)
    }

    @Test
    fun `切换选项_自定义输入只在选中自定义时出现`() = runTest {
        val vm = ChatPreferencesViewModel(FakeRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CONCISE)
        assertFalse(vm.uiState.value.customInputVisible)

        vm.onToneChange(ReplyTone.CUSTOM)
        assertTrue(vm.uiState.value.customInputVisible)

        vm.onToneChange(ReplyTone.AUTO)
        assertFalse(vm.uiState.value.customInputVisible)
    }

    @Test
    fun `自定义描述空值拦截保存`() = runTest {
        val repo = FakeRepository()
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.onToneCustomChange("   ")
        vm.save()
        runCurrent()

        assertTrue(vm.uiState.value.toneCustomError)
        assertEquals(0, repo.savedCalls.size)
        assertFalse(vm.uiState.value.isSaving)
    }

    @Test
    fun `保存成功用服务端归一结果回填并发出事件`() = runTest {
        val repo = FakeRepository().apply {
            // 服务端把非 custom 语气的描述归一为空串
            updateResult = Result.success(UserPreferences(ReplyTone.AUTO, ""))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        val savedEvents = mutableListOf<Unit>()
        val collectJob = launch { vm.saved.collect { savedEvents += it } }
        // 先让订阅就位（SharedFlow replay=0，晚订阅收不到已发事件）
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.onToneCustomChange("像朋友")
        vm.save()
        runCurrent()

        // 请求按选中值发出（调试开关未动，按默认 false 带上）
        assertEquals(listOf(Triple(ReplyTone.CUSTOM, "像朋友", false)), repo.savedCalls)
        // 表单回填服务端归一结果
        val state = vm.uiState.value
        assertEquals(ReplyTone.AUTO, state.tone)
        assertEquals("", state.toneCustom)
        assertFalse(state.isSaving)
        assertEquals(1, savedEvents.size)
        collectJob.cancel()
    }

    @Test
    fun `保存失败就地展示保留选择可重试`() = runTest {
        val repo = FakeRepository().apply {
            updateResult = Result.failure(RuntimeException("保存失败，请稍后再试"))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        vm.onToneChange(ReplyTone.WARM)
        vm.save()
        runCurrent()
        assertEquals("保存失败，请稍后再试", vm.uiState.value.saveError)
        // 失败不回填：用户选择保留，可直接重试
        assertEquals(ReplyTone.WARM, vm.uiState.value.tone)

        repo.updateResult = Result.success(UserPreferences(ReplyTone.WARM, ""))
        vm.save()
        runCurrent()
        assertEquals(null, vm.uiState.value.saveError)
        assertEquals(2, repo.savedCalls.size)
    }

    @Test
    fun `输入超长截断到100字`() = runTest {
        val vm = ChatPreferencesViewModel(FakeRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.onToneCustomChange("字".repeat(120))
        assertEquals(100, vm.uiState.value.toneCustom.length)
    }

    @Test
    fun `切走自定义语气后清掉空描述错误`() = runTest {
        val vm = ChatPreferencesViewModel(FakeRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.save()
        assertTrue(vm.uiState.value.toneCustomError)
        vm.onToneChange(ReplyTone.PROFESSIONAL)
        assertFalse(vm.uiState.value.toneCustomError)
    }

    @Test
    fun `读回调试开关并回填`() = runTest {
        val repo = FakeRepository().apply {
            getResult = Result.success(UserPreferences(ReplyTone.AUTO, "", debugMode = true))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        assertTrue(vm.uiState.value.debugMode)
    }

    @Test
    fun `切换调试开关后保存带上新值`() = runTest {
        val repo = FakeRepository()
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        vm.onDebugModeChange(true)
        assertTrue(vm.uiState.value.debugMode)
        vm.save()
        runCurrent()

        // 保存请求带上切换后的新值
        assertEquals(true, repo.savedCalls.single().third)
    }

    @Test
    fun `只改语气保存时调试开关保持不变`() = runTest {
        val repo = FakeRepository().apply {
            getResult = Result.success(UserPreferences(ReplyTone.AUTO, "", debugMode = true))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        // 只改语气不动开关：保存请求原样带上已打开的调试模式（PUT 整体提交）
        vm.onToneChange(ReplyTone.WARM)
        vm.save()
        runCurrent()

        val saved = repo.savedCalls.single()
        assertEquals(ReplyTone.WARM, saved.first)
        assertEquals(true, saved.third)
    }

    @Test
    fun `保存失败时调试开关的选择保留`() = runTest {
        val repo = FakeRepository().apply {
            updateResult = Result.failure(RuntimeException("保存失败，请稍后再试"))
        }
        val vm = ChatPreferencesViewModel(repo)
        runCurrent()

        vm.onDebugModeChange(true)
        vm.save()
        runCurrent()

        // 失败不回填：开关选择保留，可直接重试
        assertEquals("保存失败，请稍后再试", vm.uiState.value.saveError)
        assertTrue(vm.uiState.value.debugMode)

        repo.updateResult = Result.success(UserPreferences(ReplyTone.AUTO, "", debugMode = true))
        vm.save()
        runCurrent()
        assertNull(vm.uiState.value.saveError)
        assertTrue(vm.uiState.value.debugMode)
        assertEquals(2, repo.savedCalls.size)
    }
}
