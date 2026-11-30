package com.poachedegg.agentmate.data.remote.dto

import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNoteMinutes
import com.poachedegg.agentmate.model.VoiceNoteMinutesActionItem
import com.poachedegg.agentmate.model.VoiceNoteMinutesSource
import com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult
import com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData
import com.poachedegg.agentmate.model.VoiceNotePage
import com.poachedegg.agentmate.model.VoiceNoteSource
import com.poachedegg.agentmate.model.VoiceNoteRefineStatus
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import com.poachedegg.agentmate.model.VoiceNoteStatus
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 口述速记的传输对象，字段与 server/api/openapi.yaml 的 voice-notes 组一一对应。
 * status / refine_status 按既有 DTO 的写法以字符串承载，换算到领域枚举集中在本文件。
 */

/** 一段录音（按录音先后顺序给出） */
@Serializable
data class VoiceNoteSegmentInputDto(
    @SerialName("file_id") val fileId: String,
    @SerialName("duration_ms") val durationMs: Long,
)

/** 创建速记的请求体：1–20 段；标题与标签可选 */
@Serializable
data class VoiceNoteCreateRequest(
    val segments: List<VoiceNoteSegmentInputDto>,
    val title: String? = null,
    val tags: List<String>? = null,
)

/**
 * 修改速记的请求体：全部字段可选但至少出现一项；null 序列化时省略（explicitNulls=false）。
 * tags 语义按「是否出现」区分：不出现 = 不改，出现（含空数组）= 整组替换，空数组即清空。
 */
@Serializable
data class VoiceNoteUpdateRequest(
    val title: String? = null,
    val text: String? = null,
    val tags: List<String>? = null,
)

/** 交给助手处理的请求体；instruction 为 null 时序列化省略，服务端用默认要求 */
@Serializable
data class VoiceNoteRefineRequest(
    val instruction: String? = null,
)

/** 以一段文字创建速记的请求体（无录音，创建即就绪；正文必填 1–4000 字） */
@Serializable
data class VoiceNoteTextCreateRequest(
    val title: String? = null,
    val text: String,
    val tags: List<String>? = null,
)

/** 一篇口述速记 */
@Serializable
data class VoiceNoteDto(
    val id: String,
    val title: String,
    val status: String,
    /** 文字来源（契约 VoiceNote.source）；老快照缺省按录音处理 */
    val source: String = "audio",
    @SerialName("error_message") val errorMessage: String? = null,
    @SerialName("segment_count") val segmentCount: Int,
    @SerialName("duration_ms") val durationMs: Long,
    val text: String = "",
    @SerialName("refined_text") val refinedText: String? = null,
    @SerialName("refine_status") val refineStatus: String,
    @SerialName("refine_instruction") val refineInstruction: String? = null,
    val tags: List<String> = emptyList(),
    @SerialName("audio_urls") val audioUrls: List<String?> = emptyList(),
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
    @SerialName("transcribed_at") val transcribedAt: String? = null,
    /** 是否已有会议纪要（S17）；详情页据此决定是否拉取纪要 */
    @SerialName("has_minutes") val hasMinutes: Boolean = false,
)

/** 速记分页数据 */
@Serializable
data class VoiceNoteListDto(
    val list: List<VoiceNoteDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

// ---- DTO → 领域模型换算 ----

fun VoiceNoteDto.toDomain() = VoiceNote(
    id = id,
    title = title,
    status = VoiceNoteStatus.fromWire(status),
    source = VoiceNoteSource.fromWire(source),
    errorMessage = errorMessage,
    segmentCount = segmentCount,
    durationMs = durationMs,
    text = text,
    refinedText = refinedText,
    refineStatus = VoiceNoteRefineStatus.fromWire(refineStatus),
    refineInstruction = refineInstruction,
    tags = tags,
    audioUrls = audioUrls,
    createdAt = createdAt,
    updatedAt = updatedAt,
    transcribedAt = transcribedAt,
    hasMinutes = hasMinutes,
)

fun VoiceNoteListDto.toDomain() = VoiceNotePage(
    notes = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun List<VoiceNoteSegmentPayload>.toDto() = map {
    VoiceNoteSegmentInputDto(fileId = it.fileId, durationMs = it.durationMs)
}

// ---- 会议纪要（契约 voice-notes 组的 minutes 一族，S17） ----

/** 纪要里的一条待办事项（契约 VoiceNoteMinutesActionItem） */
@Serializable
data class VoiceNoteMinutesActionItemDto(
    /** 事项 ID（服务端生成的 UUID）；手工新增的条目保存时不带，服务端补 */
    val id: String? = null,
    val title: String,
    val owner: String? = null,
    /** 截止日期或时间（ISO-8601）；识别不出为 null */
    @SerialName("due_date") val dueDate: String? = null,
    /** 已建成的待办任务 ID；还没有建成为 null */
    @SerialName("todo_id") val todoId: String? = null,
)

/** 一篇速记的会议纪要（契约 VoiceNoteMinutes，一篇速记一份） */
@Serializable
data class VoiceNoteMinutesDto(
    @SerialName("note_id") val noteId: String,
    val title: String,
    val summary: String = "",
    val topics: List<String> = emptyList(),
    val decisions: List<String> = emptyList(),
    @SerialName("action_items") val actionItems: List<VoiceNoteMinutesActionItemDto> = emptyList(),
    /** 来源：auto 模型生成、manual 用户修改保存过 */
    val source: String = "auto",
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 生成纪要的返回数据：保存后的纪要 + 重新生成时丢弃的旧待办关联数 */
@Serializable
data class VoiceNoteMinutesGenerateDto(
    val minutes: VoiceNoteMinutesDto,
    @SerialName("dropped_todo_links") val droppedTodoLinks: Int = 0,
)

/** 建待办请求体：item_ids 省略或空 = 全部还没有建成待办的事项 */
@Serializable
data class VoiceNoteMinutesTodosRequest(
    @SerialName("item_ids") val itemIds: List<String>? = null,
)

/** 建待办的单条结果（契约 VoiceNoteMinutesTodoItemResult） */
@Serializable
data class VoiceNoteMinutesTodoResultDto(
    @SerialName("item_id") val itemId: String,
    val ok: Boolean,
    @SerialName("todo_id") val todoId: String? = null,
    /** 失败或跳过的中文原因；成功新建为 null */
    val reason: String? = null,
)

/** 建待办的返回数据：逐条结果（部分失败仍是 200）+ 纪要最新状态 */
@Serializable
data class VoiceNoteMinutesTodosDataDto(
    val results: List<VoiceNoteMinutesTodoResultDto> = emptyList(),
    val minutes: VoiceNoteMinutesDto,
)

/** 修改纪要的请求体（整份提交，整体替换；id / todo_id 原样回传） */
@Serializable
data class VoiceNoteMinutesUpdateRequest(
    val title: String,
    val summary: String? = null,
    val topics: List<String>? = null,
    val decisions: List<String>? = null,
    @SerialName("action_items") val actionItems: List<VoiceNoteMinutesActionItemDto>? = null,
)

fun VoiceNoteMinutesDto.toDomain() = VoiceNoteMinutes(
    noteId = noteId,
    title = title,
    summary = summary,
    topics = topics,
    decisions = decisions,
    actionItems = actionItems.map { it.toDomain() },
    source = VoiceNoteMinutesSource.fromWire(source),
    createdAt = createdAt,
    updatedAt = updatedAt,
)

fun VoiceNoteMinutesActionItemDto.toDomain() = VoiceNoteMinutesActionItem(
    id = id.orEmpty(),
    title = title,
    owner = owner,
    dueDate = dueDate,
    todoId = todoId,
)

fun VoiceNoteMinutesTodoResultDto.toDomain() = VoiceNoteMinutesTodoItemResult(
    itemId = itemId,
    ok = ok,
    todoId = todoId,
    reason = reason,
)

fun VoiceNoteMinutesTodosDataDto.toDomain() = VoiceNoteMinutesTodosData(
    results = results.map { it.toDomain() },
    minutes = minutes.toDomain(),
)
