package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.TaskDraftDto
import com.poachedegg.agentmate.data.remote.dto.TaskDto
import com.poachedegg.agentmate.data.remote.dto.TaskListDto
import com.poachedegg.agentmate.data.remote.dto.TaskParseRequest
import com.poachedegg.agentmate.data.remote.dto.TaskSnoozeRequest
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/**
 * 新建 / 修改任务的请求体。契约允许「显式 null 表示清除（提醒 / 重复规则等）」，
 * 而项目 Json 配置 explicitNulls=false 会把可空字段的 null 值省略掉，所以这四个
 * 需要「明确 null」语义的字段用 JsonElement 承载：null = 省略（不出现），
 * JsonNull = 显式 null，JsonPrimitive / JsonObject = 具体值。
 */
@Serializable
data class TaskWriteRequest(
    val title: String? = null,
    val notes: JsonElement? = null,
    @SerialName("due_at") val dueAt: JsonElement? = null,
    @SerialName("remind_at") val remindAt: JsonElement? = null,
    @SerialName("repeat_rule") val repeatRule: JsonElement? = null,
)

/**
 * 待办接口（契约 todo 组）。删除返回 204 无响应体，用 Response<Unit> 接
 * （直接声明 ApiEnvelope 会在空响应体上抛空指针）。
 */
interface TodoApi {

    @GET("tasks")
    suspend fun listTasks(
        @Query("status") status: String? = null,
        @Query("q") q: String? = null,
        @Query("from") from: String? = null,
        @Query("to") to: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<TaskListDto>

    @POST("tasks")
    suspend fun createTask(@Body body: TaskWriteRequest): ApiEnvelope<TaskDto>

    @GET("tasks/{taskId}")
    suspend fun getTask(@Path("taskId") taskId: String): ApiEnvelope<TaskDto>

    @PATCH("tasks/{taskId}")
    suspend fun updateTask(
        @Path("taskId") taskId: String,
        @Body body: TaskWriteRequest,
    ): ApiEnvelope<TaskDto>

    @DELETE("tasks/{taskId}")
    suspend fun deleteTask(@Path("taskId") taskId: String): Response<Unit>

    @POST("tasks/{taskId}/complete")
    suspend fun completeTask(@Path("taskId") taskId: String): ApiEnvelope<TaskDto>

    @POST("tasks/{taskId}/reopen")
    suspend fun reopenTask(@Path("taskId") taskId: String): ApiEnvelope<TaskDto>

    @POST("tasks/{taskId}/snooze")
    suspend fun snoozeTask(
        @Path("taskId") taskId: String,
        @Body body: TaskSnoozeRequest,
    ): ApiEnvelope<TaskDto>

    @POST("tasks/parse")
    suspend fun parseTask(@Body body: TaskParseRequest): ApiEnvelope<TaskDraftDto>
}
