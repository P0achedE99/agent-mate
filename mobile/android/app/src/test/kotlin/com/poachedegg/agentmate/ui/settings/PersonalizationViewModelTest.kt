package com.poachedegg.agentmate.ui.settings

import com.poachedegg.agentmate.data.repository.AppearanceRepository
import com.poachedegg.agentmate.data.repository.ChatBackgroundPrefs
import com.poachedegg.agentmate.data.repository.PersonalizationPrefs
import com.poachedegg.agentmate.ui.theme.ChatBackgroundMath
import com.poachedegg.agentmate.ui.theme.ColorMode
import com.poachedegg.agentmate.ui.theme.UiSize
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 个性化 ViewModel 单测（假仓库，不连真实服务）：配色方式/自定义主副色/
 * 界面大小的写穿透、背景图导入的成功与失败分支、参数写穿透与恢复默认。
 * ViewModel 与调度器装配照 AppDrawerViewModelTest 的既有约定：Main 换成
 * UnconfinedTestDispatcher、VM 在测试作用域内构造、每个动作后 advanceUntilIdle。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class PersonalizationViewModelTest {

    private lateinit var fakeRepo: FakeAppearanceRepository
    private lateinit var viewModel: PersonalizationViewModel

    /** 测试入口：设 Main、构造 VM（照仓库既有测试约定），动作后各自 advanceUntilIdle */
    private fun personalizationTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) {
                fakeRepo = FakeAppearanceRepository()
                viewModel = PersonalizationViewModel(fakeRepo)
                advanceUntilIdle()
                block()
            }
        } finally {
            Dispatchers.resetMain()
        }
    }

    @Test
    fun `配色方式与界面大小的修改写穿到仓库`() = personalizationTest {
        viewModel.onColorModeChange(ColorMode.BRAND)
        advanceUntilIdle()
        viewModel.onUiSizeChange(UiSize.LARGE)
        advanceUntilIdle()
        assertEquals(ColorMode.BRAND, fakeRepo.colorMode)
        assertEquals(UiSize.LARGE, fakeRepo.uiSize)
    }

    @Test
    fun `自定义主副色的修改写穿到仓库`() = personalizationTest {
        val primary = 0xFF3D5EF5.toInt()
        val secondary = 0xFFEC4899.toInt()
        viewModel.onCustomColorsChange(primary, secondary)
        advanceUntilIdle()
        assertEquals(primary, fakeRepo.customPrimary)
        assertEquals(secondary, fakeRepo.customSecondary)
    }

    @Test
    fun `背景图导入成功后仓库已导入且无错误标记`() = personalizationTest {
        viewModel.onBackgroundPicked("content://media/image/1")
        advanceUntilIdle()
        assertTrue(fakeRepo.imported)
        assertFalse(viewModel.importing.value)
        assertFalse(viewModel.importError.value)
    }

    @Test
    fun `背景图导入失败置错误标记且不写偏好`() = personalizationTest {
        fakeRepo.importResult = false
        viewModel.onBackgroundPicked("content://media/image/bad")
        advanceUntilIdle()
        assertFalse(fakeRepo.imported)
        assertTrue(viewModel.importError.value)
        assertFalse(viewModel.importing.value)
    }

    @Test
    fun `空 URI 被忽略不触发导入`() = personalizationTest {
        viewModel.onBackgroundPicked(null)
        advanceUntilIdle()
        assertFalse(fakeRepo.imported)
        assertEquals(0, fakeRepo.importCalls)
    }

    @Test
    fun `背景参数按仓库口径截断前原样传递`() = personalizationTest {
        viewModel.onBackgroundParamsChange(
            brightness = ChatBackgroundMath.BRIGHTNESS_MAX + 100,
            blurDp = ChatBackgroundMath.BLUR_MAX_DP + 10,
            dimPercent = -3,
        )
        advanceUntilIdle()
        // 截断由仓库Impl负责；假仓库直接记录入参，这里验证 ViewModel 原样传递
        assertEquals(ChatBackgroundMath.BRIGHTNESS_MAX + 100, fakeRepo.lastBrightness)
        assertEquals(ChatBackgroundMath.BLUR_MAX_DP + 10, fakeRepo.lastBlurDp)
        assertEquals(-3, fakeRepo.lastDimPercent)
    }

    @Test
    fun `恢复默认走仓库并清空错误标记`() = personalizationTest {
        fakeRepo.importResult = false
        viewModel.onBackgroundPicked("content://x")
        advanceUntilIdle()
        assertTrue(viewModel.importError.value)
        viewModel.consumeImportError()
        assertFalse(viewModel.importError.value)
        viewModel.onBackgroundReset()
        advanceUntilIdle()
        assertTrue(fakeRepo.resetCalled)
    }

    /** 假外观仓库：记录写入、偏好聚合从内部状态流推导 */
    private class FakeAppearanceRepository : AppearanceRepository {
        var colorMode: ColorMode = ColorMode.WALLPAPER
        var customPrimary: Int? = null
        var customSecondary: Int? = null
        var uiSize: UiSize = UiSize.MEDIUM
        var imported: Boolean = false
        var importResult: Boolean = true
        var importCalls: Int = 0
        var lastBrightness: Int = 0
        var lastBlurDp: Int = 0
        var lastDimPercent: Int = 0
        var resetCalled: Boolean = false

        override val personalization: Flow<PersonalizationPrefs> =
            MutableStateFlow(PersonalizationPrefs())

        override suspend fun setColorMode(mode: ColorMode) {
            colorMode = mode
        }

        override suspend fun setCustomColors(primary: Int, secondary: Int) {
            customPrimary = primary
            customSecondary = secondary
        }

        override suspend fun setUiSize(size: UiSize) {
            uiSize = size
        }

        override suspend fun importChatBackground(uriString: String): Boolean {
            importCalls += 1
            if (!importResult) return false
            imported = true
            return true
        }

        override suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int) {
            lastBrightness = brightness
            lastBlurDp = blurDp
            lastDimPercent = dimPercent
        }

        override suspend fun resetChatBackground() {
            resetCalled = true
            imported = false
        }
    }
}
