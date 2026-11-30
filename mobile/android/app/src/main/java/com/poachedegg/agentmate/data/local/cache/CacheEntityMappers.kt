package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.data.remote.dto.AttachmentDto
import com.poachedegg.agentmate.data.remote.dto.CitationDto
import com.poachedegg.agentmate.data.remote.dto.ConversationDto
import com.poachedegg.agentmate.data.remote.dto.MessageCardDto
import com.poachedegg.agentmate.data.remote.dto.MessageDto
import com.poachedegg.agentmate.data.remote.dto.MessageUsageDto
import com.poachedegg.agentmate.data.remote.dto.ToolCallRecordDto
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessageCard
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.MessageUsage
import com.poachedegg.agentmate.model.ToolCallRecord
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import java.time.Instant
import java.time.OffsetDateTime

/**
 * DTO ↔ 缓存实体 ↔ 领域模型的换算。口径：完整形状以 payloadJson 为准
 * （服务端 DTO 序列化原文，读取时反序列化回现有领域模型，不另建一套模型）；
 * 结构化列只做查询 / 排序 / 淘汰投影，payload 解析失败时才用列做降级重建。
 * 写入侧统一收领域模型（同步事件携带的就是领域对象），经 [toDto] 还原成
 * 服务端的线格式 JSON 落库。
 */
object CacheEntityMappers {

    /** 模块内共享的编解码器：只服务缓存行的 JSON 往返，ignoreUnknownKeys 容忍字段演进 */
    private val CACHE_JSON = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    /** 附件数组原文的截断上限：异常超长载荷不进缓存列（完整数据仍在 payloadJson 里） */
    private const val MAX_ATTACHMENTS_JSON_CHARS = 200_000

    /** 会话行的摘要截断长度：只为行不无限膨胀 */
    private const val MAX_SUMMARY_CHARS = 200

    /** ISO-8601 时间字符串转毫秒；解析失败回 0（只影响排序权重，不炸流程） */
    fun isoToEpochMs(iso: String?): Long {
        if (iso.isNullOrBlank()) return 0L
        return runCatching { Instant.parse(iso).toEpochMilli() }
            .recoverCatching { OffsetDateTime.parse(iso).toInstant().toEpochMilli() }
            .getOrDefault(0L)
    }

    /** 最后一条消息的摘要：截断正文，空白给 null */
    fun summarize(content: String?): String? =
        content?.take(MAX_SUMMARY_CHARS)?.takeIf { it.isNotBlank() }

    // ---- 写入：领域模型 → 缓存行（payload 为线格式 JSON）----

    fun Conversation.toEntity(userId: String, lastAccessAtMs: Long): CachedConversationEntity =
        CachedConversationEntity(
            id = id,
            userId = userId,
            title = title,
            agentId = agentId,
            agentName = agent.name,
            isMain = isMain,
            pinned = pinned,
            archived = archived,
            folderId = folderId,
            lastMessageAt = lastMessageAt,
            lastMessageSummary = null,
            updatedAt = updatedAt,
            lastAccessAtMs = lastAccessAtMs,
            payloadJson = runCatching { CACHE_JSON.encodeToString(ConversationDto.serializer(), toDto()) }
                .getOrDefault(""),
        )

    fun ChatMessage.toEntity(userId: String, cachedAtMs: Long): CachedMessageEntity {
        val dto = toDto()
        return CachedMessageEntity(
            id = id,
            conversationId = conversationId,
            userId = userId,
            role = dto.role,
            content = content,
            status = dto.status,
            createdAt = dto.createdAt,
            createdAtMs = isoToEpochMs(dto.createdAt),
            parentMessageId = parentMessageId,
            attachmentsJson = runCatching {
                CACHE_JSON.encodeToString(ListSerializer(AttachmentDto.serializer()), dto.attachments)
            }.getOrNull()?.takeIf { it.length <= MAX_ATTACHMENTS_JSON_CHARS },
            payloadJson = runCatching { CACHE_JSON.encodeToString(MessageDto.serializer(), dto) }
                .getOrDefault(""),
            cachedAtMs = cachedAtMs,
        )
    }

    // ---- 读取：缓存行 → 领域模型（优先 payload 反序列化，损坏时列降级）----

    /** 缓存行 → 领域模型；payload 缺失 / 损坏且 id 为空时返回 null */
    fun CachedConversationEntity.toDomain(): Conversation? {
        payloadJson.takeIf { it.isNotEmpty() }?.let { raw ->
            return runCatching { CACHE_JSON.decodeFromString<ConversationDto>(raw).toDomain() }.getOrNull()
        }
        // 降级重建：payload 缺失 / 损坏时列表仍可展示基本形状（列上没有的字段走缺省值）
        if (id.isBlank()) return null
        return Conversation(
            id = id,
            agentId = agentId,
            agent = AgentBrief(id = agentId, name = agentName, avatarFileId = null),
            title = title,
            pinned = pinned,
            archived = archived,
            lastMessageAt = lastMessageAt,
            createdAt = "",
            updatedAt = updatedAt,
            folderId = folderId,
            isMain = isMain,
        )
    }

    /** 重建结果：faithful=false 表示来自列降级（payload 缺失 / 损坏），调用方可据此取舍 */
    data class MessageRebuild(val message: ChatMessage?, val faithful: Boolean)

    fun CachedMessageEntity.toDomain(): MessageRebuild {
        payloadJson.takeIf { it.isNotEmpty() }?.let { raw ->
            runCatching { CACHE_JSON.decodeFromString<MessageDto>(raw).toDomain() }.getOrNull()?.let {
                return MessageRebuild(it, faithful = true)
            }
        }
        if (id.isBlank()) return MessageRebuild(null, faithful = false)
        val fallback = ChatMessage(
            id = id,
            conversationId = conversationId,
            role = MessageRole.fromWire(role),
            content = content,
            reasoningContent = null,
            toolCalls = emptyList(),
            citations = emptyList(),
            attachments = attachmentsJson?.let { raw ->
                runCatching {
                    CACHE_JSON.decodeFromString(ListSerializer(AttachmentDto.serializer()), raw).map { it.toDomain() }
                }.getOrNull()
            } ?: emptyList(),
            status = MessageStatus.fromWire(status),
            usage = null,
            model = null,
            errorMessage = null,
            parentMessageId = parentMessageId,
            createdAt = createdAt,
        )
        return MessageRebuild(fallback, faithful = false)
    }

    // ---- 领域模型 → 线格式 DTO（写入 payload 用；字段与服务端契约一一对应）----

    fun Conversation.toDto() = ConversationDto(
        id = id,
        agentId = agentId,
        agent = com.poachedegg.agentmate.data.remote.dto.AgentBriefDto(
            id = agent.id,
            name = agent.name,
            avatarFileId = agent.avatarFileId,
            avatarUrl = agent.avatarUrl,
            themeColor = agent.themeColor,
        ),
        title = title,
        pinned = pinned,
        archived = archived,
        lastMessageAt = lastMessageAt,
        createdAt = createdAt,
        updatedAt = updatedAt,
        folderId = folderId,
        variables = variables,
        memoryEnabled = memoryEnabled,
        isMain = isMain,
    )

    fun ChatMessage.toDto() = MessageDto(
        id = id,
        conversationId = conversationId,
        parentMessageId = parentMessageId,
        role = role.wire,
        content = content,
        reasoningContent = reasoningContent,
        toolCalls = toolCalls.map { call ->
            ToolCallRecordDto(
                callId = call.callId,
                toolName = call.toolName,
                arguments = runCatching { CACHE_JSON.parseToJsonElement(call.argumentsJson) }
                    .getOrDefault(kotlinx.serialization.json.JsonObject(emptyMap())),
                success = call.success,
                resultSummary = call.resultSummary,
            )
        },
        citations = citations.map { it.toDto() },
        attachments = attachments.map { it.toDto() },
        status = status.wire,
        usage = usage?.toDto(),
        model = model,
        errorMessage = errorMessage,
        createdAt = createdAt ?: "",
        // rating/origin 缺省值（none/chat）序列化时省略：线格式与服务端响应保持同形
        rating = rating.wire.takeIf { it != com.poachedegg.agentmate.model.FeedbackRating.NONE.wire }
            ?: "none",
        origin = origin.wire.takeIf { it != com.poachedegg.agentmate.model.MessageOrigin.CHAT.wire }
            ?: "chat",
        card = card?.toDto(),
    )

    private fun Citation.toDto() = CitationDto(
        title = title,
        url = url,
        snippet = snippet,
        pageNumber = pageNumber,
        documentId = documentId,
        chunkId = chunkId,
        knowledgeBaseId = knowledgeBaseId,
        fileId = fileId,
    )

    private fun MessageAttachment.toDto() = AttachmentDto(
        fileId = fileId,
        fileName = fileName,
        mimeType = mimeType,
        sizeBytes = sizeBytes,
        textStatus = textStatus?.wire,
        pageCount = pageCount,
        charCount = charCount,
    )

    private fun MessageUsage.toDto() = MessageUsageDto(
        inputTokens = inputTokens,
        outputTokens = outputTokens,
        cost = cost,
    )

    private fun MessageCard.toDto() = MessageCardDto(
        type = type,
        taskId = taskId,
        title = title,
        dueAt = dueAt,
        repeat = repeat,
        missed = missed,
        actions = actions,
        automationId = automationId,
        runId = runId,
        status = status,
        automationName = automationName,
        conversationId = conversationId,
        callId = callId,
        toolName = toolName,
        summary = summary,
        resolution = resolution,
    )
}
