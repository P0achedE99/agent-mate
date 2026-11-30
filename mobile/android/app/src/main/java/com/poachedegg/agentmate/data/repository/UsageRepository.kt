package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.UsageApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.model.UsageProfile
import com.poachedegg.agentmate.model.UsageSummary
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 使用画像与用量汇总仓库（契约 usage 组）：只读接口，参数口径由调用方
 * （StatsViewModel 经 StatsLogic）给出——days ∈ {7, 30, 90}，日期区间为
 * UTC+8 日历日。取消异常原样抛出，避免快速切换时间范围时旧请求的取消
 * 被吞成失败结果盖掉新结果。
 */
interface UsageRepository {

    /** 使用画像：days 只接受 7 / 30 / 90 */
    suspend fun usageProfile(days: Int): Result<UsageProfile>

    /** 用量汇总：日期区间（含两端，YYYY-MM-DD） */
    suspend fun usageSummary(startDate: String, endDate: String): Result<UsageSummary>
}

@Singleton
class UsageRepositoryImpl @Inject constructor(
    private val usageApi: UsageApi,
    private val json: kotlinx.serialization.json.Json,
) : UsageRepository {

    override suspend fun usageProfile(days: Int): Result<UsageProfile> = withContext(Dispatchers.IO) {
        runCatching {
            unwrap(json) { usageApi.getUsageProfile(days) }.toDomain()
        }.onFailure { e ->
            if (e is CancellationException) throw e
        }
    }

    override suspend fun usageSummary(startDate: String, endDate: String): Result<UsageSummary> =
        withContext(Dispatchers.IO) {
            runCatching {
                unwrap(json) { usageApi.getUsageSummary(startDate, endDate) }.toDomain()
            }.onFailure { e ->
                if (e is CancellationException) throw e
            }
        }
}
