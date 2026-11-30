package com.poachedegg.agentmate.ui.settings

import com.poachedegg.agentmate.data.media.MediaRepository
import com.poachedegg.agentmate.data.media.MediaSettingsRepository
import com.poachedegg.agentmate.data.media.MediaUsage
import com.poachedegg.agentmate.data.media.NoopMediaRepository
import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Before
import org.junit.Test

/**
 * 「图片与视频」设置页 ViewModel 单测：偏好回显与写入、上限改动立即触发仓库
 * 淘汰（上调 / 取消时清除淘汰墓碑）、占用行走仓库观察流随数据刷新、清空成功
 * 与失败各自弹事件（防重复）、Wi-Fi 开关触发视频任务重排、占用格式化与上限
 * 档位的口径。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class MediaSettingsViewModelTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 偏好仓库桩：两个键都是 StateFlow（写入后已订阅的收集器能收到） */
    private class FakeSettings : MediaSettingsRepository {
        val videoFlow = MutableStateFlow(false)
        val capFlow = MutableStateFlow(0L)

        override val videoUnmeteredOnly: Flow<Boolean> get() = videoFlow
        override val mediaCapBytes: Flow<Long> get() = capFlow

        override suspend fun setVideoUnmeteredOnly(enabled: Boolean) {
            videoFlow.value = enabled
        }

        override suspend fun setMediaCapBytes(capBytes: Long) {
            capFlow.value = capBytes
        }
    }

    /** 媒体仓库桩：记录本页用到的动作；clearAll 可挂起在门上模拟耗时、可注入失败 */
    private class FakeMediaRepository : MediaRepository by NoopMediaRepository {
        val usageFlow = MutableStateFlow(MediaUsage(2, 300L))
        var enforceCapCalls = 0
        var restoreEvictedCalls = 0
        var clearAllCalls = 0
        val reenqueued = mutableListOf<Boolean>()
        var clearError: IOException? = null
        private var holdClear = false
        private var clearGate = CompletableDeferred<Unit>()

        /** 让在途的 clearAll 继续（与 holdNextClear 配对使用） */
        fun openClearGate() {
            holdClear = false
            clearGate.complete(Unit)
        }

        fun holdNextClear() {
            holdClear = true
            clearGate = CompletableDeferred()
        }

        override fun observeUsage(): Flow<MediaUsage> = usageFlow

        override suspend fun enforceCap() {
            enforceCapCalls += 1
        }

        override suspend fun restoreEvictedMedia() {
            restoreEvictedCalls += 1
        }

        override suspend fun onVideoNetworkPreferenceChanged(videoUnmeteredOnly: Boolean) {
            reenqueued += videoUnmeteredOnly
        }

        override suspend fun clearAll() {
            if (holdClear) clearGate.await()
            clearAllCalls += 1
            clearError?.let { throw it }
            usageFlow.value = MediaUsage(0, 0L)
        }
    }

    @Test
    fun `进入页面回显默认偏好与占用观察流初值`() = runTest {
        val vm = MediaSettingsViewModel(FakeSettings(), FakeMediaRepository())
        runCurrent()

        val state = vm.uiState.value
        assertFalse(state.videoUnmeteredOnly)
        assertEquals(0L, state.mediaCapBytes)
        assertEquals(300L, state.usage?.totalBytes)
        assertEquals(2, state.usage?.fileCount)
    }

    @Test
    fun `开关改动写入偏好并重排视频任务约束`() = runTest {
        val settings = FakeSettings()
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(settings, repo)
        runCurrent()

        vm.onVideoUnmeteredOnlyChange(true)
        runCurrent()

        assertEquals(true, settings.videoFlow.value)
        assertEquals(true, vm.uiState.value.videoUnmeteredOnly)
        // 开关变化通知仓库重排（排队中的视频任务换上新约束）
        assertEquals(listOf(true), repo.reenqueued)
    }

    @Test
    fun `上限调低触发仓库淘汰且占用随观察流刷新`() = runTest {
        val settings = FakeSettings()
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(settings, repo)
        runCurrent()

        vm.onMediaCapChange(512L * 1024 * 1024)
        runCurrent()

        assertEquals(512L * 1024 * 1024, settings.capFlow.value)
        assertEquals(1, repo.enforceCapCalls)
        // 调低不清墓碑
        assertEquals(0, repo.restoreEvictedCalls)
        // 占用行走观察流：淘汰完成（表变化）后推新值进来
        repo.usageFlow.value = MediaUsage(1, 100L)
        runCurrent()
        assertEquals(100L, vm.uiState.value.usage?.totalBytes)
    }

    @Test
    fun `上限回到不限制（0）触发淘汰并清除淘汰墓碑`() = runTest {
        val settings = FakeSettings().apply { capFlow.value = 1024L }
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(settings, repo)
        runCurrent()

        vm.onMediaCapChange(0L)
        runCurrent()

        assertEquals(0L, settings.capFlow.value)
        assertEquals(1, repo.enforceCapCalls)
        assertEquals(1, repo.restoreEvictedCalls)
    }

    @Test
    fun `连续两档调整按写入前的现值判定上调并清墓碑`() = runTest {
        val settings = FakeSettings()
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(settings, repo)
        runCurrent()

        // 不限（0）→ 512MB：设限不算上调，不清墓碑
        vm.onMediaCapChange(512L * 1024 * 1024)
        runCurrent()
        assertEquals(0, repo.restoreEvictedCalls)
        // 512MB → 1GB：真上调，清墓碑（旧值按写入前的偏好现读，不吃界面回填的旧账）
        vm.onMediaCapChange(1L * 1024 * 1024 * 1024)
        runCurrent()

        assertEquals(1, repo.restoreEvictedCalls)
    }

    @Test
    fun `上调上限同样清除淘汰墓碑恢复自动保存`() = runTest {
        val settings = FakeSettings().apply { capFlow.value = 512L * 1024 * 1024 }
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(settings, repo)
        runCurrent()

        vm.onMediaCapChange(2L * 1024 * 1024 * 1024)
        runCurrent()

        assertEquals(1, repo.restoreEvictedCalls)
    }

    @Test
    fun `清空调用仓库清空、占用归零并弹成功事件`() = runTest {
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(FakeSettings(), repo)
        runCurrent()
        val clearedEvents = mutableListOf<Unit>()
        val collector = launch { vm.cleared.collect { clearedEvents += it } }
        runCurrent()

        vm.clearMedia()
        runCurrent()

        assertEquals(1, repo.clearAllCalls)
        assertEquals(0L, vm.uiState.value.usage?.totalBytes)
        assertFalse(vm.uiState.value.isClearing)
        assertEquals(1, clearedEvents.size)
        collector.cancel()
    }

    @Test
    fun `清空失败弹失败事件且不报成功`() = runTest {
        val repo = FakeMediaRepository().apply { clearError = IOException("目录删不掉") }
        val vm = MediaSettingsViewModel(FakeSettings(), repo)
        runCurrent()
        val clearedEvents = mutableListOf<Unit>()
        val failedEvents = mutableListOf<Unit>()
        val collector1 = launch { vm.cleared.collect { clearedEvents += it } }
        val collector2 = launch { vm.clearFailed.collect { failedEvents += it } }
        runCurrent()

        vm.clearMedia()
        runCurrent()

        assertEquals(1, repo.clearAllCalls)
        assertEquals(0, clearedEvents.size)
        assertEquals(1, failedEvents.size)
        assertFalse(vm.uiState.value.isClearing)
        collector1.cancel()
        collector2.cancel()
    }

    @Test
    fun `清空进行中不重复触发`() = runTest {
        val repo = FakeMediaRepository()
        val vm = MediaSettingsViewModel(FakeSettings(), repo)
        runCurrent()

        repo.holdNextClear()
        vm.clearMedia()
        assertEquals(true, vm.uiState.value.isClearing)
        vm.clearMedia()
        repo.openClearGate()
        runCurrent()

        assertEquals(1, repo.clearAllCalls)
        assertFalse(vm.uiState.value.isClearing)
    }

    @Test
    fun `占用格式化口径：B 整数，KB 与 MB 一位小数去尾零，GB 单独一档`() {
        assertEquals("0B", formatMediaBytes(0L))
        assertEquals("512B", formatMediaBytes(512L))
        assertEquals("1KB", formatMediaBytes(1024L))
        assertEquals("1.5KB", formatMediaBytes(1536L))
        assertEquals("1MB", formatMediaBytes(1024L * 1024))
        assertEquals("12.3MB", formatMediaBytes(Math.round(12.3 * 1024 * 1024)))
        assertEquals("1GB", formatMediaBytes(1024L * 1024 * 1024))
        assertEquals("2.5GB", formatMediaBytes(2560L * 1024 * 1024))
    }

    @Test
    fun `上限可选项是升序且含不限制与全部档位`() {
        val mb = 1024L * 1024
        assertEquals(listOf(0L, 512 * mb, mb * 1024, 2 * mb * 1024, 5 * mb * 1024, 10 * mb * 1024), MEDIA_CAP_OPTIONS)
    }
}
