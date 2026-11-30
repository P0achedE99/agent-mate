package com.poachedegg.agentmate.ui.stats

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.repository.UsageRepository
import com.poachedegg.agentmate.model.UsageProfile
import com.poachedegg.agentmate.model.UsageSummary
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * 统计页 ViewModel：使用画像（活跃维度）与用量汇总（费用维度）两块数据
 * 共用同一个时间范围（最近 7 / 30 / 90 天，含今天，UTC+8）。两块并行拉取，
 * 任一失败整页进失败态（重试重拉两块）；快速切换范围时旧请求的结果按
 * 序号守卫丢弃，不覆盖新范围的展示。
 */
@HiltViewModel
class StatsViewModel @Inject constructor(
    private val usageRepository: UsageRepository,
) : ViewModel() {

    data class StatsUiState(
        /** 当前时间范围（天）：7 / 30 / 90 */
        val days: Int = DEFAULT_DAYS,
        val loading: Boolean = true,
        /** 加载失败文案（后端中文说明），null 表示没有错误 */
        val loadError: String? = null,
        val profile: UsageProfile? = null,
        val summary: UsageSummary? = null,
    )

    private val _uiState = MutableStateFlow(StatsUiState())
    val uiState: StateFlow<StatsUiState> = _uiState.asStateFlow()

    /** 请求序号：慢的旧响应（旧范围）不得覆盖新范围的结果 */
    private var loadSeq = 0

    private var loadJob: kotlinx.coroutines.Job? = null

    init {
        load()
    }

    /** 切换时间范围：两块数据共用，切换即重拉 */
    fun selectDays(days: Int) {
        if (days !in SUPPORTED_DAYS) return
        if (_uiState.value.days == days) return
        _uiState.update { it.copy(days = days) }
        load()
    }

    /** 失败态的重试入口：按当前范围重拉两块 */
    fun retry() {
        load()
    }

    private fun load() {
        // 取消旧范围仍在飞的请求：即便不取消，结果也会被序号守卫丢弃，早取消省流量
        loadJob?.cancel()
        val seq = ++loadSeq
        _uiState.update { it.copy(loading = true, loadError = null) }
        loadJob = viewModelScope.launch {
            try {
                val days = _uiState.value.days
                val window = StatsLogic.windowFor(days, StatsLogic.today(java.time.Instant.now()))
                coroutineScope {
                    val profileDeferred = async { usageRepository.usageProfile(days) }
                    val summaryDeferred = async { usageRepository.usageSummary(window.first, window.second) }
                    val profileResult = profileDeferred.await()
                    val summaryResult = summaryDeferred.await()
                    if (seq != loadSeq) return@coroutineScope
                    val profileError = profileResult.exceptionOrNull()
                    val summaryError = summaryResult.exceptionOrNull()
                    when {
                        profileError != null -> fail(seq, profileError)
                        summaryError != null -> fail(seq, summaryError)
                        else -> _uiState.update {
                            it.copy(
                                loading = false,
                                loadError = null,
                                profile = profileResult.getOrThrow(),
                                summary = summaryResult.getOrThrow(),
                            )
                        }
                    }
                }
            } catch (e: CancellationException) {
                // 切换范围取消旧加载：原样抛出让协程正常结束，不算失败
                throw e
            }
        }
    }

    private fun fail(seq: Int, error: Throwable) {
        if (seq != loadSeq) return
        _uiState.update {
            it.copy(
                loading = false,
                loadError = error.message?.takeIf { m -> m.isNotBlank() } ?: FallbackText.requestFailed,
            )
        }
    }

    private companion object {
        const val DEFAULT_DAYS = 30
        val SUPPORTED_DAYS = setOf(7, 30, 90)
    }
}
