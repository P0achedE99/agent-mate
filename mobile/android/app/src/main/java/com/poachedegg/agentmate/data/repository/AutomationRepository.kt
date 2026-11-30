package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.AutomationApi
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.Automation
import com.poachedegg.agentmate.data.remote.dto.AutomationCreateInput
import com.poachedegg.agentmate.data.remote.dto.AutomationCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationDraft
import com.poachedegg.agentmate.data.remote.dto.AutomationPage
import com.poachedegg.agentmate.data.remote.dto.AutomationParseRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationRun
import com.poachedegg.agentmate.data.remote.dto.AutomationRunPage
import com.poachedegg.agentmate.data.remote.dto.AutomationActionInputDto
import com.poachedegg.agentmate.data.remote.dto.AutomationToggleRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerInputDto
import com.poachedegg.agentmate.data.remote.dto.AutomationUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerType
import com.poachedegg.agentmate.data.remote.dto.AutomationActionType
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.toDomain
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import retrofit2.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 自动化仓库（规划书 N16）：分页列表、新建（schedule 触发器 + notify 动作）、
 * 删除、开关、手动运行、运行记录与自然语言起草。首版不做编辑与 Webhook
 * 触发器的令牌管理（界面口径见 AutomationScreen 的注释）。
 */
interface AutomationRepository {

    suspend fun list(page: Int, pageSize: Int): Result<AutomationPage>

    suspend fun create(input: AutomationCreateInput): Result<Automation>

    /** 修改自动化（安卓首版只改 deliver_to_conversation）；enabled 走 toggle 端点 */
    suspend fun update(
        automationId: String,
        deliverToConversation: Boolean,
    ): Result<Automation>

    suspend fun delete(automationId: String): Result<Unit>

    /** 启用 / 停用；重新启用定时自动化时过期的 next_run_at 由服务端重算 */
    suspend fun toggle(automationId: String, enabled: Boolean): Result<Automation>

    /** 手动运行：返回 queued 运行记录（202）；409/13805 在途、429/13803 限频 */
    suspend fun run(automationId: String): Result<AutomationRun>

    suspend fun listRuns(automationId: String, page: Int, pageSize: Int): Result<AutomationRunPage>

    /** 自然语言起草（不落库）；cron 解析不出时草稿的 cron 为 null */
    suspend fun parse(text: String): Result<AutomationDraft>
}

@Singleton
class AutomationRepositoryImpl @Inject constructor(
    private val automationApi: AutomationApi,
    private val json: Json,
) : AutomationRepository {

    override suspend fun list(page: Int, pageSize: Int): Result<AutomationPage> = runCatching {
        unwrap(json) { automationApi.listAutomations(page = page, pageSize = pageSize) }.toDomain()
    }

    override suspend fun create(input: AutomationCreateInput): Result<Automation> = runCatching {
        unwrap(json) {
            automationApi.createAutomation(
                AutomationCreateRequest(
                    name = input.name,
                    enabled = input.enabled,
                    agentId = input.agentId,
                    prompt = input.prompt,
                    // schedule 带 cron、once 带 run_at；webhook 首版不做
                    trigger = AutomationTriggerInputDto(
                        type = input.triggerType.wire,
                        cron = input.cron.takeIf { input.triggerType == AutomationTriggerType.SCHEDULE },
                        runAt = input.runAt.takeIf { input.triggerType == AutomationTriggerType.ONCE },
                    ),
                    // 动作固定为「运行后通知」
                    actions = listOf(
                        AutomationActionInputDto(type = AutomationActionType.NOTIFY.wire),
                    ),
                ),
            )
        }.toDomain()
    }

    override suspend fun update(
        automationId: String,
        deliverToConversation: Boolean,
    ): Result<Automation> = runCatching {
        unwrap(json) {
            automationApi.updateAutomation(
                automationId,
                AutomationUpdateRequest(deliverToConversation = deliverToConversation),
            )
        }.toDomain()
    }

    override suspend fun delete(automationId: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            // 删除返回 204 无响应体，不走统一响应包的解包
            val response = automationApi.deleteAutomation(automationId)
            if (!response.isSuccessful) {
                throw deleteError(response)
            }
            Unit
        }
    }

    override suspend fun toggle(automationId: String, enabled: Boolean): Result<Automation> = runCatching {
        unwrap(json) {
            automationApi.toggleAutomation(automationId, AutomationToggleRequest(enabled = enabled))
        }.toDomain()
    }

    override suspend fun run(automationId: String): Result<AutomationRun> = runCatching {
        unwrap(json) { automationApi.runAutomation(automationId) }.toDomain()
    }

    override suspend fun listRuns(automationId: String, page: Int, pageSize: Int): Result<AutomationRunPage> =
        runCatching {
            unwrap(json) {
                automationApi.listRuns(automationId = automationId, page = page, pageSize = pageSize)
            }.toDomain()
        }

    override suspend fun parse(text: String): Result<AutomationDraft> = runCatching {
        unwrap(json) { automationApi.parseAutomation(AutomationParseRequest(text = text)) }.toDomain()
    }

    /** 204/非 2xx 的删除错误：错误体仍是统一错误包的形状，解析出中文说明 */
    private fun deleteError(response: Response<Unit>): ApiException {
        val parsed = runCatching {
            val text = response.errorBody()?.string()
            if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
        }.getOrNull()
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }
}
