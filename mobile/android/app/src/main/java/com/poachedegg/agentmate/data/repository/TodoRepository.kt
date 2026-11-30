package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.TodoApi
import com.poachedegg.agentmate.data.remote.TaskWriteRequest
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.TaskFormInput
import com.poachedegg.agentmate.data.remote.dto.TaskParseRequest
import com.poachedegg.agentmate.data.remote.dto.TaskSnoozeRequest
import com.poachedegg.agentmate.data.remote.dto.RepeatRuleDto
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.TaskDraft
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskPage
import com.poachedegg.agentmate.data.remote.dto.RepeatRule
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.encodeToJsonElement
import retrofit2.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 待办仓库（规划书 H5）：列表（状态过滤分页）、创建、修改、删除、
 * 完成 / 重开、推迟提醒与一句话解析。
 */
interface TodoRepository {

    /** [status] 取 TaskStatus 的 wire 值（pending / done / cancelled / all） */
    suspend fun list(status: String, page: Int, pageSize: Int): Result<TaskPage>

    suspend fun create(form: TaskFormInput): Result<Task>

    /** 全量替换式修改：表单是完整编辑器，未填的字段按「明确清空」提交显式 null */
    suspend fun update(taskId: String, form: TaskFormInput): Result<Task>

    suspend fun delete(taskId: String): Result<Unit>

    suspend fun complete(taskId: String): Result<Task>

    suspend fun reopen(taskId: String): Result<Task>

    suspend fun snooze(taskId: String, minutes: Int): Result<Task>

    /** 一句话解析成任务草稿（不落库） */
    suspend fun parse(text: String): Result<TaskDraft>
}

@Singleton
class TodoRepositoryImpl @Inject constructor(
    private val todoApi: TodoApi,
    private val json: Json,
) : TodoRepository {

    override suspend fun list(status: String, page: Int, pageSize: Int): Result<TaskPage> =
        runCatching {
            unwrap(json) { todoApi.listTasks(status = status, page = page, pageSize = pageSize) }.toDomain()
        }

    override suspend fun create(form: TaskFormInput): Result<Task> = runCatching {
        unwrap(json) { todoApi.createTask(form.toWriteRequest()) }.toDomain()
    }

    override suspend fun update(taskId: String, form: TaskFormInput): Result<Task> = runCatching {
        unwrap(json) { todoApi.updateTask(taskId, form.toWriteRequest()) }.toDomain()
    }

    override suspend fun delete(taskId: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            // 删除返回 204 无响应体，不走统一响应包的解包
            val response = todoApi.deleteTask(taskId)
            if (!response.isSuccessful) {
                throw deleteError(response)
            }
            Unit
        }
    }

    override suspend fun complete(taskId: String): Result<Task> = runCatching {
        unwrap(json) { todoApi.completeTask(taskId) }.toDomain()
    }

    override suspend fun reopen(taskId: String): Result<Task> = runCatching {
        unwrap(json) { todoApi.reopenTask(taskId) }.toDomain()
    }

    override suspend fun snooze(taskId: String, minutes: Int): Result<Task> = runCatching {
        unwrap(json) { todoApi.snoozeTask(taskId, TaskSnoozeRequest(minutes = minutes)) }.toDomain()
    }

    override suspend fun parse(text: String): Result<TaskDraft> = runCatching {
        unwrap(json) { todoApi.parseTask(TaskParseRequest(text = text)) }.toDomain()
    }

    /**
     * 表单入参 → 请求体。时间字段为 null 一律发显式 JSON null（契约语义是
     * 「清除」而不是「不改」，省略反而会让 remind_at 落成 due_at）；
     * 提醒为空时重复规则必须一并清掉（契约：提醒时间为空不能带重复规则）。
     */
    private fun TaskFormInput.toWriteRequest(): TaskWriteRequest {
        val rule = repeatRule?.takeIf { remindAt != null }
        return TaskWriteRequest(
            title = title,
            notes = notes?.let(::JsonPrimitive) ?: JsonNull,
            dueAt = dueAt?.let(::JsonPrimitive) ?: JsonNull,
            remindAt = remindAt?.let(::JsonPrimitive) ?: JsonNull,
            repeatRule = rule?.let { json.encodeToJsonElement(RepeatRuleDto.serializer(), it.toDto()) } ?: JsonNull,
        )
    }

    private fun RepeatRule.toDto() = RepeatRuleDto(
        freq = freq.wire,
        interval = interval,
        until = until,
        count = count,
    )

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
