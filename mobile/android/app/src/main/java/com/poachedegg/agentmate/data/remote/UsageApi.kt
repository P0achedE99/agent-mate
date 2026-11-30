package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.UsageProfileDto
import com.poachedegg.agentmate.data.remote.dto.UsageSummaryDto
import retrofit2.http.GET
import retrofit2.http.Query

/** 使用画像与用量汇总接口（契约 usage 组）：日期口径都是 UTC+8 日历日 */
interface UsageApi {

    /** 使用画像：days 只接受 7 / 30 / 90，缺省 30 */
    @GET("usage/profile")
    suspend fun getUsageProfile(@Query("days") days: Int): ApiEnvelope<UsageProfileDto>

    /** 用量汇总：日期区间（含两端），YYYY-MM-DD */
    @GET("usage/summary")
    suspend fun getUsageSummary(
        @Query("start_date") startDate: String,
        @Query("end_date") endDate: String,
    ): ApiEnvelope<UsageSummaryDto>
}
