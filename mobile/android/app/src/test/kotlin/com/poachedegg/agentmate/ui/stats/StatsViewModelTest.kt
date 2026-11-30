package com.poachedegg.agentmate.ui.stats

import com.poachedegg.agentmate.data.repository.UsageRepository
import com.poachedegg.agentmate.model.UsageProfile
import com.poachedegg.agentmate.model.UsageSummary
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.time.Instant

/**
 * 统计页 ViewModel 单测：加载成功 / 空数据、失败与重试、切换时间范围时
 * 旧请求被取消且其结果不会覆盖新范围（序号守卫）、仓库收到的参数口径
 * （days 直传；summary 的日期区间是「最近 N 天、含今天」）。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class StatsViewModelTest {

    /** 与 MemoryViewModelTest 同一套装卸约定：Main 与 runTest 同源 */
    private fun statsTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private class FakeUsageRepository : UsageRepository {
        val profileCalls = mutableListOf<Int>()
        val summaryCalls = mutableListOf<Pair<String, String>>()

        val profileResults = ArrayDeque<Result<UsageProfile>>()
        val summaryResults = ArrayDeque<Result<UsageSummary>>()
        var defaultProfile: Result<UsageProfile> = Result.success(emptyProfile())
        var defaultSummary: Result<UsageSummary> = Result.success(emptySummary())

        /** 第一笔画像请求的挂起点：模拟「旧范围还在飞」，测切换范围时的取消与守卫 */
        var gate: CompletableDeferred<Unit>? = null
        private var gateUsed = false

        override suspend fun usageProfile(days: Int): Result<UsageProfile> {
            profileCalls += days
            // gate 只拦第一笔调用：后续（新范围的）请求不等它，模拟新请求先回包
            if (!gateUsed) {
                gateUsed = true
                gate?.await()
            }
            profileResults.removeFirstOrNull()?.let { return it }
            return defaultProfile
        }

        override suspend fun usageSummary(startDate: String, endDate: String): Result<UsageSummary> {
            summaryCalls += startDate to endDate
            summaryResults.removeFirstOrNull()?.let { return it }
            return defaultSummary
        }

        companion object {
            /** 空画像：区间内没有任何消息（界面的空态由这几个合计为 0 推出） */
            fun emptyProfile(days: Int = 30, endDate: String = "2026-03-15"): UsageProfile {
                val start = StatsLogic.addDaysIso(endDate, -(days - 1).toLong())
                val heatmap = (0 until days).map {
                    com.poachedegg.agentmate.model.UsageDayCount(
                        StatsLogic.addDaysIso(start, it.toLong()),
                        0,
                    )
                }
                val hours = (0 until 24).map { com.poachedegg.agentmate.model.UsageHourCount(it, 0) }
                val weekdays = (1..7).map { com.poachedegg.agentmate.model.UsageWeekdayCount(it, 0) }
                return UsageProfile(
                    startDate = start,
                    endDate = endDate,
                    userMessages = 0,
                    assistantMessages = 0,
                    conversations = 0,
                    proactiveMessages = 0,
                    toolCalls = 0,
                    heatmap = heatmap,
                    byHour = hours,
                    byWeekday = weekdays,
                    topAgents = emptyList(),
                )
            }

            fun emptySummary(): UsageSummary = UsageSummary(
                startDate = "2026-02-14",
                endDate = "2026-03-15",
                totalInputTokens = 0,
                totalOutputTokens = 0,
                totalCost = "0",
                billedCalls = 0,
                unbilledCalls = 0,
                byBusinessType = emptyList(),
                byProvider = emptyList(),
                byDay = emptyList(),
                byModel = emptyList(),
            )
        }
    }

    private lateinit var repo: FakeUsageRepository

    @Before
    fun setUp() {
        repo = FakeUsageRepository()
    }

    @Test
    fun `加载成功 - 两块数据就位且 loading 结束`() = statsTest {
        val viewModel = StatsViewModel(repo)
        advanceUntilIdle()
        val state = viewModel.uiState.value
        assertFalse(state.loading)
        assertNull(state.loadError)
        assertEquals(emptyProfile(), state.profile)
        assertEquals(emptySummary(), state.summary)
        // 缺省范围 30 天
        assertEquals(30, state.days)
        assertEquals(listOf(30), repo.profileCalls)
        assertEquals(1, repo.summaryCalls.size)
    }

    @Test
    fun `summary 参数 - 最近 N 天含今天的 UTC+8 区间`() = statsTest {
        val viewModel = StatsViewModel(repo)
        advanceUntilIdle()
        val (start, end) = repo.summaryCalls.single()
        // 端点格式正确、长度与范围天数一致（不钉具体日期，避免测试撞上日界）
        assertTrue(Regex("\\d{4}-\\d{2}-\\d{2}").matches(start))
        assertTrue(Regex("\\d{4}-\\d{2}-\\d{2}").matches(end))
        assertEquals(30L, StatsLogic.daysBetweenInclusive(start, end))
        // end 是「今天」的 UTC+8 日历日
        assertEquals(StatsLogic.utc8DateIso(Instant.now()), end)
    }

    @Test
    fun `空数据 - 合计为零时照常落位由界面推空态`() = statsTest {
        val viewModel = StatsViewModel(repo)
        advanceUntilIdle()
        val profile = viewModel.uiState.value.profile
        assertEquals(0, profile?.userMessages)
        assertEquals(0, profile?.assistantMessages)
        assertTrue(profile?.topAgents.isNullOrEmpty())
    }

    @Test
    fun `加载失败 - 记录错误文案并可重试`() = statsTest {
        repo.profileResults += Result.failure(RuntimeException("统计加载失败"))
        val viewModel = StatsViewModel(repo)
        advanceUntilIdle()
        assertEquals("统计加载失败", viewModel.uiState.value.loadError)
        assertFalse(viewModel.uiState.value.loading)
        assertNull(viewModel.uiState.value.profile)

        // 重试：回到成功
        viewModel.retry()
        advanceUntilIdle()
        assertNull(viewModel.uiState.value.loadError)
        assertFalse(viewModel.uiState.value.loading)
        assertEquals(emptyProfile(), viewModel.uiState.value.profile)
    }

    @Test
    fun `切换时间范围 - 旧请求被取消，旧结果不覆盖新范围`() = statsTest {
        // 第一笔（缺省 30 天）挂起在 gate 上模拟「还在飞」
        val gate = CompletableDeferred<Unit>()
        repo.gate = gate
        val viewModel = StatsViewModel(repo)
        advanceUntilIdle()
        // 还在等 gate：旧加载未完成
        assertEquals(1, repo.profileCalls.size)
        assertTrue(viewModel.uiState.value.loading)

        // 新范围的回包排在结果队列里（gate 只拦第一笔调用）
        repo.profileResults += Result.success(emptyProfile(days = 90))
        // 切到 90 天：旧 job 被取消（挂起中的旧请求以取消收场），新请求直接回包
        viewModel.selectDays(90)
        advanceUntilIdle()
        assertEquals(90, viewModel.uiState.value.days)
        assertEquals(listOf(30, 90), repo.profileCalls)
        assertEquals(2, repo.summaryCalls.size)
        assertFalse(viewModel.uiState.value.loading)
        assertNull(viewModel.uiState.value.loadError)
        assertEquals(emptyProfile(days = 90), viewModel.uiState.value.profile)

        // 放行旧请求的挂起点：旧协程已随取消结束，不会把 30 天的结果盖回来
        gate.complete(Unit)
        advanceUntilIdle()
        assertEquals(90, viewModel.uiState.value.days)
        assertNull(viewModel.uiState.value.loadError)
        assertEquals(emptyProfile(days = 90), viewModel.uiState.value.profile)
    }

    @Test
    fun `切换时间范围 - 请求参数按新天数重算`() = statsTest {
        val viewModel = StatsViewModel(repo)
        advanceUntilIdle()
        viewModel.selectDays(7)
        advanceUntilIdle()
        assertEquals(7, viewModel.uiState.value.days)
        val (start7, end7) = repo.summaryCalls.last()
        assertEquals(7L, StatsLogic.daysBetweenInclusive(start7, end7))

        viewModel.selectDays(7) // 重复选择不触发重拉
        advanceUntilIdle()
        assertEquals(2, repo.profileCalls.size)
    }

    private companion object {
        fun emptyProfile(days: Int = 30, endDate: String = "2026-03-15") =
            FakeUsageRepository.emptyProfile(days, endDate)

        fun emptySummary() = FakeUsageRepository.emptySummary()
    }
}
