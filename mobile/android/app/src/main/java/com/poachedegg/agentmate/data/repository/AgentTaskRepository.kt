package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.AgentTaskApi
import com.poachedegg.agentmate.data.remote.SseEventDecoder
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.AgentTaskActionRequest
import com.poachedegg.agentmate.data.remote.dto.AgentTaskConstraintsDto
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskDetail
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPage
import com.poachedegg.agentmate.data.remote.dto.AgentTaskResumeInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStep
import com.poachedegg.agentmate.data.remote.dto.toDomain
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import javax.inject.Inject
import javax.inject.Singleton

/** 步骤补查的一页条数（契约上限 100；详情接口另内嵌全部步骤） */
private const val STEPS_PAGE_SIZE = 100

/**
 * 自主任务仓库（契约 agent-task 组）：下达目标、分页列表（按状态过滤）、
 * 详情（内嵌步骤）、暂停（排队直接暂停 / 运行中请求暂停）、恢复（可附指示
 * 并放宽轮数 / 费用上限）、取消与删除（仅终态）。
 */
interface AgentTaskRepository {

    /**
     * 任务列表；[status] 为 null 不过滤，传多个状态时由调用方按页签展开
     * （契约一次只收一个状态值，进行中页签要分两次拉取后合并）
     */
    suspend fun list(status: String?, page: Int, pageSize: Int): Result<AgentTaskPage>

    suspend fun create(form: AgentTaskCreateInput): Result<AgentTask>

    suspend fun detail(taskId: String): Result<AgentTaskDetail>

    /** 卡片步骤进度补查：列表接口不带步骤，一页拉全（上限 100 步） */
    suspend fun steps(taskId: String): Result<List<AgentTaskStep>>

    /** 暂停：排队直接 paused；运行中置「请求暂停」标记，执行侧轮间收口。[guidance] 可空 */
    suspend fun pause(taskId: String, guidance: String?): Result<AgentTask>

    /** 恢复（仅已暂停）：[input] 里留空的字段不发（服务端沿用任务原约束），0 也发送 */
    suspend fun resume(taskId: String, input: AgentTaskResumeInput): Result<AgentTask>

    suspend fun cancel(taskId: String): Result<AgentTask>

    /** 删除（仅终态任务；非终态 409/14104，错误信息透出后端中文说明） */
    suspend fun delete(taskId: String): Result<Unit>
}

@Singleton
class AgentTaskRepositoryImpl @Inject constructor(
    private val api: AgentTaskApi,
    private val json: Json,
) : AgentTaskRepository {

    override suspend fun list(status: String?, page: Int, pageSize: Int): Result<AgentTaskPage> =
        runCatching {
            unwrap(json) { api.listAgentTasks(status = status, page = page, pageSize = pageSize) }.toDomain()
        }

    override suspend fun create(form: AgentTaskCreateInput): Result<AgentTask> = runCatching {
        val created = unwrap(json) {
            api.createAgentTask(
                AgentTaskCreateRequest(
                    agentId = form.agentId,
                    goal = form.goal,
                    context = form.context?.takeIf { it.isNotBlank() },
                    constraints = AgentTaskConstraintsDto(
                        timeLimitMinutes = form.timeLimitMinutes,
                        costLimit = form.costLimitCents,
                    ).takeIf { it.timeLimitMinutes != null || it.costLimit != null },
                ),
            )
        }
        created.toDomain().task
    }

    override suspend fun detail(taskId: String): Result<AgentTaskDetail> = runCatching {
        unwrap(json) { api.getAgentTask(taskId) }.toDomain()
    }

    override suspend fun steps(taskId: String): Result<List<AgentTaskStep>> = runCatching {
        unwrap(json) {
            api.listAgentTaskSteps(agentTaskId = taskId, page = 1, pageSize = STEPS_PAGE_SIZE)
        }.list.map { it.toDomain() }
    }

    override suspend fun pause(taskId: String, guidance: String?): Result<AgentTask> = runCatching {
        unwrap(json) {
            api.pauseAgentTask(taskId, guidance?.let { AgentTaskActionRequest(guidance = it) }
                ?: AgentTaskActionRequest())
        }.toDomain().task
    }

    override suspend fun resume(taskId: String, input: AgentTaskResumeInput): Result<AgentTask> = runCatching {
        unwrap(json) {
            api.resumeAgentTask(
                taskId,
                AgentTaskActionRequest(
                    guidance = input.guidance,
                    maxRounds = input.maxRounds,
                    // 显式传 0 也要发送（服务端口径 = 不限制）；explicitNulls=false 下 null 自动省略
                    costLimit = input.costLimitCents,
                ),
            )
        }.toDomain().task
    }

    override suspend fun cancel(taskId: String): Result<AgentTask> = runCatching {
        unwrap(json) { api.cancelAgentTask(taskId) }.toDomain().task
    }

    override suspend fun delete(taskId: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            val response = api.deleteAgentTask(taskId)
            if (response.isSuccessful) return@runCatching
            // 409 等错误体仍是统一错误包的形状：解出业务码与中文说明
            val text = runCatching { response.errorBody()?.string() }.getOrNull()
            throw SseEventDecoder.httpError(json, response.code(), text)
        }
    }
}
