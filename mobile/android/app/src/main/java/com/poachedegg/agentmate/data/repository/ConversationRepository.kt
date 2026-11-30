package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.local.cache.NoopConversationCacheStore
import com.poachedegg.agentmate.data.remote.ChatApi
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.SseEventDecoder
import com.poachedegg.agentmate.data.remote.SseHttpException
import com.poachedegg.agentmate.data.remote.isTransientServerError
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.unwrapUnit
import com.poachedegg.agentmate.data.remote.dto.BatchDeleteConversationsRequest
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.ConversationCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ConversationUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.FolderCreateRequest
import com.poachedegg.agentmate.data.remote.dto.FolderUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.MessageFeedbackRequest
import com.poachedegg.agentmate.data.remote.PresignedUrlRequest
import com.poachedegg.agentmate.data.remote.dto.SendMessageRequest
import com.poachedegg.agentmate.data.remote.dto.StopGenerationRequest
import com.poachedegg.agentmate.data.remote.dto.ToolCallConfirmRequest
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.ConversationUsageSummary
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.MessagePage
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.File
import java.io.IOException
import javax.inject.Inject
import javax.inject.Singleton

/** 对话流式请求：发送消息或重新生成 */
sealed interface ChatStreamRequest {
    /**
     * 发送消息。[parentMessageId] 为当前展示路径最后一条消息的 ID（空会话不带）；
     * [editOf] 为编辑后重发（契约扩展 E5），与 parentMessageId 互斥。
     */
    data class Send(
        val conversationId: String,
        val content: String,
        val attachmentIds: List<String>? = null,
        val parentMessageId: String? = null,
        val editOf: String? = null,
    ) : ChatStreamRequest

    data class Regenerate(
        val conversationId: String,
        val messageId: String,
    ) : ChatStreamRequest

    /**
     * 接入进行中的回答（契约 E7）：只读订阅一条助手消息的事件流，
     * 服务端从头补发（message.start 开始）再尾随到终止事件；
     * 生成已结束且事件流过期时只回一个终止事件就关流。
     */
    data class Attach(
        val conversationId: String,
        val messageId: String,
    ) : ChatStreamRequest
}

/** 一次对话流的消费结果：reachedEnd 表示收到了 message.done 或 error 终止事件 */
data class ChatStreamOutcome(
    val reachedEnd: Boolean,
    val lastEventId: String?,
)

/**
 * 会话与消息仓库：会话增删改查、消息分页、停止、反馈、流式对话。
 * 流式接口按契约带 `Accept: text/event-stream`，断线续传带 `Last-Event-ID`。
 */
interface ConversationRepository {

    /** 会话列表分页（服务端置顶在前、按最近消息时间倒序；folderId 为契约扩展 E3） */
    suspend fun listConversations(
        page: Int,
        pageSize: Int,
        search: String? = null,
        pinned: Boolean? = null,
        archived: Boolean = false,
        folderId: String? = null,
    ): Result<ConversationPage>

    suspend fun getConversation(conversationId: String): Result<Conversation>

    /** 取或建主对话（T1）：尚不存在时服务端创建并返回，始终 200 */
    suspend fun getMainConversation(): Result<Conversation>

    /** 会话费用汇总（usage-billing）：实时聚合本地用量；cost 为十进制字符串或 null */
    suspend fun usageSummary(conversationId: String): Result<ConversationUsageSummary>

    /**
     * 导出会话为 Word（S15）：下载 .docx 字节流流式写到 [exportDir]
     * （先清理目录里超过 24 小时的旧文件），返回落盘的文件。
     * 文件名从 Content-Disposition 解析（filename* 优先），解析不到时用
     * [fallbackTitle] 清洗后兜底；404（会话不存在 / 非本人）原样以
     * ApiException 带出，由界面映射文案。
     */
    suspend fun exportConversationWord(
        conversationId: String,
        exportDir: File,
        fallbackTitle: String? = null,
    ): Result<File>

    /** 新建会话；[variables] 为提示词变量初值（可选，键须是智能体声明的变量名） */
    suspend fun createConversation(
        agentId: String,
        title: String? = null,
        variables: Map<String, String>? = null,
    ): Result<Conversation>

    /**
     * 修改标题、置顶、归档、切换智能体（E4）或会话级记忆开关；至少提供一项。
     * 会话正在生成时 409；成功后同步通道广播 conversation.updated。
     */
    suspend fun updateConversation(
        conversationId: String,
        title: String? = null,
        pinned: Boolean? = null,
        archived: Boolean? = null,
        agentId: String? = null,
        /** 整体替换提示词变量：null 不修改，对象（含空对象）整体替换 */
        variables: Map<String, String>? = null,
        /** 本对话是否使用记忆：null 不修改 */
        memoryEnabled: Boolean? = null,
    ): Result<Conversation>

    suspend fun deleteConversation(conversationId: String): Result<Unit>

    /** 消息游标分页；首屏不传 beforeId，取更早一页时传本页最旧一条的消息 ID */
    suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int): Result<MessagePage>

    suspend fun stopGeneration(conversationId: String): Result<Unit>

    /**
     * F6：回答敏感操作确认（approve 为 true 允许执行，false 拒绝）。
     * 204 成功无响应体；409（已回答过）/404（已超时或已结束）按失效上抛
     * ApiException（中文说明原样），其余错误也可重试。
     */
    suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean): Result<Unit>

    suspend fun rateMessage(messageId: String, rating: FeedbackRating): Result<Unit>

    /** E1：删除消息及其全部后代；会话正在生成时 409 */
    suspend fun deleteMessage(messageId: String): Result<Unit>

    /**
     * 读取一条助手消息的运行轨迹（调试模式）。调试模式当前关闭、生成当时
     * 未记录、消息不存在 / 非本人一律 404（ApiException.httpStatus == 404，
     * 业务码 10004），由界面统一按「这条消息没有运行轨迹」呈现，不区分原因。
     * 接口带默认桩：运行轨迹是按需拉取的调试数据，既有桩实现（测试里大量
     * 手工构造的仓库假件）不感知此方法，只有仓库实现与轨迹用例覆写。
     */
    suspend fun messageTrace(conversationId: String, messageId: String): Result<com.poachedegg.agentmate.data.remote.dto.MessageTraceDto> =
        Result.failure(UnsupportedOperationException())

    /** E2：批量删除会话（1 到 50 个），返回实际删除数 */
    suspend fun batchDeleteConversations(ids: List<String>): Result<BatchDeleteResult>

    /** E3：文件夹列表（不分页，创建时间正序） */
    suspend fun listFolders(): Result<List<Folder>>

    suspend fun createFolder(name: String): Result<Folder>

    suspend fun renameFolder(folderId: String, name: String): Result<Folder>

    /** 删除文件夹；里面的会话回到未归类 */
    suspend fun deleteFolder(folderId: String): Result<Unit>

    /** E3：把会话移入/移出文件夹（folderId 为 null 表示移出） */
    suspend fun moveConversationToFolder(conversationId: String, folderId: String?): Result<Conversation>

    /** 上传图片附件（purpose=image），返回文件 ID */
    suspend fun uploadImage(bytes: ByteArray, fileName: String, mimeType: String): Result<String>

    /** 上传文档附件（purpose=document），返回文件 ID；类型与大小上限由服务端校验 */
    suspend fun uploadDocument(bytes: ByteArray, fileName: String, mimeType: String): Result<String>

    /** 取附件的预签名临时访问地址 */
    suspend fun presignedUrl(fileId: String): Result<String>

    /**
     * 打开对话流并逐事件回调，挂起至流结束。
     * [lastEventId] 非空时作为 `Last-Event-ID` 请求头补发其后的事件。
     * 返回是否正常终止（收到 message.done/error）与最后一个事件 ID；
     * 连接失败抛 [IOException]，业务失败抛 [ApiException]（含中文说明）。
     */
    suspend fun openChatStream(
        request: ChatStreamRequest,
        lastEventId: String?,
        onEvent: (ChatEvent) -> Unit,
    ): ChatStreamOutcome
}

@Singleton
class ConversationRepositoryImpl @Inject constructor(
    private val chatApi: ChatApi,
    private val fileApi: FileApi,
    private val sseClient: SseClient,
    private val json: Json,
    /** 接口根地址（BuildConfig.API_BASE_URL），测试注入 MockWebServer 地址 */
    private val baseUrl: String,
    /**
     * 离线缓存门面：成功数据写穿入库（在线失败静默，不影响在线路径）。
     * 手工构造（既有单测）默认给空实现；生产由 Hilt 注入 Room 实现。
     */
    private val cacheStore: ConversationCacheStore = NoopConversationCacheStore,
    /** 网络通断（手工构造默认恒在线）：真断网时离线读取直接走缓存不发请求 */
    private val networkStatus: com.poachedegg.agentmate.data.network.NetworkStatus =
        com.poachedegg.agentmate.data.network.AlwaysOnlineNetworkStatus,
    /** 离线模式（手工构造默认恒在线）：恢复态（有网但服务器暂不可达）先短超时试网络 */
    private val offlineMode: com.poachedegg.agentmate.data.network.OfflineMode =
        com.poachedegg.agentmate.data.network.AlwaysOnlineOfflineMode,
) : ConversationRepository, OfflineConversationRepository {

    /** 缓存写穿的统一出口：写失败静默，缓存只服务离线兜底，不拖垮在线路径 */
    private suspend fun writeThrough(block: suspend () -> Unit) {
        runCatching { block() }
    }

    override suspend fun listConversations(
        page: Int,
        pageSize: Int,
        search: String?,
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
    ): Result<ConversationPage> = runCatching {
        val data = unwrap(json) {
            chatApi.listConversations(
                page = page,
                pageSize = pageSize,
                search = search?.takeIf { it.isNotBlank() },
                pinned = pinned,
                archived = archived,
                folderId = folderId,
            )
        }
        // 写穿：抽屉 / 全部会话页成功拿到的会话都进缓存
        val conversations = data.list.map { it.toDomain() }
        writeThrough { cacheStore.putConversations(conversations) }
        ConversationPage(
            conversations = conversations,
            total = data.total,
            hasMore = page * pageSize < data.total,
        )
    }.onFailure { e ->
        // 取消异常必须原样抛出：被静默刷新取消的非静默刷新若被吞成失败结果，
        // 会走到界面失败分支把列表盖成「Job was cancelled」错误页（与 ChatViewModel 的
        // catch (e: CancellationException) { throw e } 同一惯用法）
        if (e is CancellationException) throw e
    }

    override suspend fun getConversation(conversationId: String): Result<Conversation> = runCatching {
        val conversation = unwrap(json) { chatApi.getConversation(conversationId) }.toDomain()
        writeThrough { cacheStore.putConversations(listOf(conversation)) }
        conversation
    }

    override suspend fun getMainConversation(): Result<Conversation> = runCatching {
        val conversation = unwrap(json) { chatApi.getMainConversation() }.toDomain()
        writeThrough { cacheStore.putConversations(listOf(conversation)) }
        conversation
    }

    override suspend fun usageSummary(conversationId: String): Result<ConversationUsageSummary> = runCatching {
        val data = unwrap(json) { chatApi.getUsageSummary(conversationId) }
        ConversationUsageSummary(
            inputTokens = data.inputTokens,
            outputTokens = data.outputTokens,
            cost = data.cost,
            billedCalls = data.billedCalls,
            unbilledCalls = data.unbilledCalls,
        )
    }

    override suspend fun exportConversationWord(
        conversationId: String,
        exportDir: File,
        fallbackTitle: String?,
    ): Result<File> = withContext(Dispatchers.IO) {
        // 写盘中断（超限 / IO 故障 / 取消）时要清掉半成品：分享面板永远不会拿到残缺文件。
        // target 在 lambda 外声明是为了 onFailure 里能精确删本次的目标文件
        var partialFile: File? = null
        runCatching {
            // 先清掉一天以前的旧导出（记忆导出与对话导出共用 cacheDir/exports），
            // 再落盘本次的文件，目录不会随导出次数无限膨胀
            ConversationExportLogic.purgeExpiredExports(exportDir, System.currentTimeMillis())
            exportDir.mkdirs()
            val response = chatApi.exportConversation(conversationId)
            if (!response.isSuccessful) {
                // 导出接口不走统一响应包的解包：404（会话不存在 / 非本人）、
                // 422 / 500 在这里按错误包解析出业务码与中文说明
                throw exportError(response)
            }
            val body = response.body() ?: throw IOException("导出响应为空")
            val disposition = response.headers()["Content-Disposition"]
            // 响应头理论上是后端清洗过的标题，这里再过一遍清洗是纵深防御：
            // 异常头（路径分隔符、超长）不能把文件写进子目录或造出超长名
            val filename = ConversationExportLogic.safeFilename(
                ConversationExportLogic.parseDownloadFilename(
                    disposition,
                    ConversationExportLogic.fallbackFilename(fallbackTitle),
                ),
            )
            val target = File(exportDir, filename)
            partialFile = target
            body.byteStream().use { input ->
                target.outputStream().use { out ->
                    val buffer = ByteArray(DEFAULT_COPY_BUFFER_BYTES)
                    var total = 0L
                    while (true) {
                        val read = input.read(buffer)
                        if (read < 0) break
                        total += read
                        // 客户端同样守住 64 MB 上限：异常响应不把它整体写进缓存
                        if (total > ConversationExportLogic.MAX_EXPORT_BYTES) {
                            throw IOException("导出文件超过大小上限")
                        }
                        out.write(buffer, 0, read)
                    }
                }
            }
            target
        }.onFailure { e ->
            partialFile?.delete()
            if (e is CancellationException) throw e
        }
    }

    /** 导出失败：错误体仍是统一错误包的形状，解析出业务码与中文说明（同 MemoryRepository） */
    private fun exportError(response: retrofit2.Response<okhttp3.ResponseBody>): ApiException {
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

    override suspend fun createConversation(
        agentId: String,
        title: String?,
        variables: Map<String, String>?,
    ): Result<Conversation> = runCatching {
        val conversation = unwrap(json) {
            chatApi.createConversation(
                ConversationCreateRequest(agentId = agentId, title = title, variables = variables),
            )
        }.toDomain()
        writeThrough { cacheStore.putConversations(listOf(conversation)) }
        conversation
    }

    override suspend fun updateConversation(
        conversationId: String,
        title: String?,
        pinned: Boolean?,
        archived: Boolean?,
        agentId: String?,
        variables: Map<String, String>?,
        memoryEnabled: Boolean?,
    ): Result<Conversation> = runCatching {
        val conversation = unwrap(json) {
            chatApi.updateConversation(
                conversationId,
                ConversationUpdateRequest(
                    title = title,
                    pinned = pinned,
                    archived = archived,
                    agentId = agentId,
                    variables = variables,
                    memoryEnabled = memoryEnabled,
                ),
            )
        }.toDomain()
        writeThrough { cacheStore.putConversations(listOf(conversation)) }
        conversation
    }

    override suspend fun deleteConversation(conversationId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { chatApi.deleteConversation(conversationId) }
    }

    override suspend fun listMessages(
        conversationId: String,
        beforeId: String?,
        limit: Int,
    ): Result<MessagePage> = runCatching {
        val data = unwrap(json) { chatApi.listMessages(conversationId, beforeId = beforeId, limit = limit) }
        // 写穿：进入会话的首屏分页、流结束后的对账都从这里过——服务端的
        // 完整用户消息与助手消息（含成片挂回后的整条替换）随之进缓存
        val messages = data.list.map { it.toDomain() }
        writeThrough { cacheStore.putMessages(conversationId, messages) }
        MessagePage(
            messages = messages,
            hasMore = data.hasMore,
        )
    }

    override suspend fun stopGeneration(conversationId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { chatApi.stopGeneration(conversationId, StopGenerationRequest()) }
    }

    override suspend fun confirmToolCall(
        conversationId: String,
        callId: String,
        approve: Boolean,
    ): Result<Unit> = runCatching {
        // 204 无响应体，不走 unwrap 的响应包解析；非 2xx 按统一错误包解析出
        // 业务码与中文说明（409 已回答过 / 404 已失效）
        val response = chatApi.confirmToolCall(conversationId, callId, ToolCallConfirmRequest(approve))
        if (!response.isSuccessful) {
            val body = runCatching { response.errorBody()?.string() }.getOrNull()
            throw SseEventDecoder.httpError(json, response.code(), body)
        }
        Unit
    }

    override suspend fun rateMessage(messageId: String, rating: FeedbackRating): Result<Unit> = runCatching {
        unwrapUnit(json) { chatApi.rateMessage(messageId, MessageFeedbackRequest(rating = rating.wire)) }
    }

    override suspend fun deleteMessage(messageId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { chatApi.deleteMessage(messageId) }
    }

    override suspend fun messageTrace(
        conversationId: String,
        messageId: String,
    ): Result<com.poachedegg.agentmate.data.remote.dto.MessageTraceDto> = runCatching {
        unwrap(json) { chatApi.getMessageTrace(conversationId, messageId) }
    }.onFailure { e ->
        // 取消异常必须原样抛出（与 listConversations 同一惯用法），不吞成失败结果
        if (e is CancellationException) throw e
    }

    override suspend fun batchDeleteConversations(ids: List<String>): Result<BatchDeleteResult> = runCatching {
        unwrap(json) {
            chatApi.batchDeleteConversations(BatchDeleteConversationsRequest(ids = ids))
        }.toDomain()
    }

    override suspend fun listFolders(): Result<List<Folder>> = runCatching {
        unwrap(json) { chatApi.listFolders() }.list.map { it.toDomain() }
    }

    override suspend fun createFolder(name: String): Result<Folder> = runCatching {
        unwrap(json) { chatApi.createFolder(FolderCreateRequest(name = name)) }.toDomain()
    }

    override suspend fun renameFolder(folderId: String, name: String): Result<Folder> = runCatching {
        unwrap(json) { chatApi.updateFolder(folderId, FolderUpdateRequest(name = name)) }.toDomain()
    }

    override suspend fun deleteFolder(folderId: String): Result<Unit> = runCatching {
        unwrapUnit(json) { chatApi.deleteFolder(folderId) }
    }

    override suspend fun moveConversationToFolder(
        conversationId: String,
        folderId: String?,
    ): Result<Conversation> = runCatching {
        val dto = if (folderId != null) {
            unwrap(json) {
                chatApi.updateConversation(conversationId, ConversationUpdateRequest(folderId = folderId))
            }
        } else {
            // 移出需要显式传 folder_id=null；explicitNulls=false 会省略 null 字段，故手工组体
            val body = kotlinx.serialization.json.buildJsonObject {
                put("folder_id", kotlinx.serialization.json.JsonNull)
            }
            unwrap(json) { chatApi.updateConversationRaw(conversationId, body) }
        }
        writeThrough { cacheStore.putConversations(listOf(dto.toDomain())) }
        dto.toDomain()
    }

    override suspend fun uploadImage(
        bytes: ByteArray,
        fileName: String,
        mimeType: String,
    ): Result<String> = runCatching {
        unwrap(json) { fileApi.uploadFile(multipartOf(bytes, fileName, mimeType), textPart("image")) }.id
    }

    override suspend fun uploadDocument(
        bytes: ByteArray,
        fileName: String,
        mimeType: String,
    ): Result<String> = runCatching {
        unwrap(json) { fileApi.uploadFile(multipartOf(bytes, fileName, mimeType), textPart("document")) }.id
    }

    private fun multipartOf(bytes: ByteArray, fileName: String, mimeType: String): okhttp3.MultipartBody.Part =
        okhttp3.MultipartBody.Part.createFormData(
            "file",
            fileName,
            bytes.toRequestBody(mimeType.toMediaType()),
        )

    private fun textPart(value: String): RequestBody = value.toRequestBody("text/plain".toMediaType())

    override suspend fun presignedUrl(fileId: String): Result<String> = runCatching {
        unwrap(json) { fileApi.createPresignedUrl(fileId, PresignedUrlRequest()) }.url
    }

    // ---- 离线感知读取（OfflineConversationRepository）：界面层只认 ConversationData ----

    override suspend fun getConversationData(conversationId: String): ConversationData<Conversation> =
        offlineAware(
            net = { getConversation(conversationId) },
            readCache = { cacheStore.readConversation(conversationId) },
        )

    override suspend fun getMainConversationData(): ConversationData<Conversation> =
        offlineAware(
            net = { getMainConversation() },
            readCache = { cacheStore.readMainConversation() },
        )

    override suspend fun listConversationsData(
        page: Int,
        pageSize: Int,
        search: String?,
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
    ): ConversationData<ConversationPage> = offlineAware(
        net = { listConversations(page, pageSize, search, pinned, archived, folderId) },
        readCache = { cacheStore.readConversations(pinned, archived, folderId, search) },
    )

    override suspend fun listMessagesData(
        conversationId: String,
        beforeId: String?,
        limit: Int,
    ): ConversationData<MessagePage> = offlineAware(
        net = { listMessages(conversationId, beforeId, limit) },
        readCache = { cacheStore.readMessages(conversationId, beforeId) },
    )

    /**
     * 统一的「在线优先、离线回落」包装：IOException（网络不可用）与瞬时服务端
     * 故障（限流 429 / 5xx 包装的 ApiException）→ Offline 附最近缓存（serverBusy
     * 区分两者，界面据此给「服务器繁忙」口径并自动退避重试）；确定性业务错误
     * （401/403/404 等服务端明确拒绝）→ Failure 不读缓存；其余异常原样进
     * Failure；取消异常保持结构化语义原样上抛。在线路径永远先走网络，缓存只在
     * 网络类/瞬时失败时出场（首屏不闪旧数据）。
     */
    private suspend fun <T> offlineAware(
        net: suspend () -> Result<T>,
        readCache: suspend () -> T?,
    ): ConversationData<T> {
        // 真断网（网络不可用）：直接读缓存，不发注定失败的请求——这条快速路径
        // 保证「进入任何页面」都拿到统一的离线结果
        if (!networkStatus.isOnline.value) {
            return ConversationData.Offline(runCatching { readCache() }.getOrNull())
        }
        return try {
            if (offlineMode.active.value) {
                // 恢复态（有网但服务器此前不可达）：短超时先试网络，超时退缓存。
                // 不能直接走缓存快速路径——否则永远等不到解除恢复态的成功响应
                val value = withTimeoutOrNull(RECOVERY_PROBE_TIMEOUT_MS) { net().getOrThrow() }
                    ?: return ConversationData.Offline(runCatching { readCache() }.getOrNull())
                ConversationData.Online(value)
            } else {
                ConversationData.Online(net().getOrThrow())
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: IOException) {
            ConversationData.Offline(runCatching { readCache() }.getOrNull())
        } catch (e: ApiException) {
            // 限流 / 5xx：服务器可达但暂时拒绝——退缓存展示最近内容，界面自动
            // 退避重试（否则冷启动撞上限流时整页报错，把限流窗口拖到用户手点为止）
            if (e.isTransientServerError()) {
                ConversationData.Offline(runCatching { readCache() }.getOrNull(), serverBusy = true)
            } else {
                ConversationData.Failure(e)
            }
        } catch (e: Exception) {
            ConversationData.Failure(e)
        }
    }

    override suspend fun openChatStream(
        request: ChatStreamRequest,
        lastEventId: String?,
        onEvent: (ChatEvent) -> Unit,
    ): ChatStreamOutcome = withContext(Dispatchers.IO) {
        val http = buildHttpRequest(request, lastEventId)
        var reachedEnd = false
        var lastFrameId: String? = null
        try {
            // 按契约在终止事件（message.done / error）处结束，不依赖服务端关连接。
            sseClient.open(http, shouldStop = { reachedEnd }) { frame ->
                if (frame.id != null) lastFrameId = frame.id
                val event = SseEventDecoder.decodeChat(json, frame) ?: return@open
                // ping 是保活心跳，不是业务事件，不上抛
                if (event is ChatEvent.Ping) return@open
                if (event is ChatEvent.MessageDone || event is ChatEvent.ErrorEvent) reachedEnd = true
                onEvent(event)
            }
        } catch (e: SseHttpException) {
            // 开流前的校验/冲突错误：按统一响应包解析，中文说明原样抛给界面层
            throw SseEventDecoder.httpError(json, e.statusCode, e.bodyText)
        }
        ChatStreamOutcome(reachedEnd = reachedEnd, lastEventId = lastFrameId)
    }

    override suspend fun readCachedConversation(conversationId: String): Conversation? =
        cacheStore.readConversation(conversationId)

    override suspend fun readCachedEntryConversation(): Conversation? =
        cacheStore.readEntryConversation()

    override suspend fun readCachedConversations(
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
        search: String?,
    ): ConversationPage? =
        cacheStore.readConversations(pinned, archived, folderId, search)

    override suspend fun readCachedMessages(conversationId: String): MessagePage? =
        cacheStore.readMessages(conversationId, beforeId = null)

    /** 组装流式请求：Accept 必须为 text/event-stream；续传时带 Last-Event-ID */
    private fun buildHttpRequest(request: ChatStreamRequest, lastEventId: String?): Request {
        val builder = Request.Builder()
            .header("Accept", "text/event-stream")
            .apply { lastEventId?.let { header("Last-Event-ID", it) } }
        when (request) {
            is ChatStreamRequest.Send -> {
                // editOf 与 parentMessageId 互斥（契约扩展 E5 编辑后重发）
                val body = json.encodeToString(
                    SendMessageRequest.serializer(),
                    SendMessageRequest(
                        content = request.content,
                        attachmentIds = request.attachmentIds,
                        parentMessageId = request.parentMessageId,
                        editOf = request.editOf,
                    ),
                )
                builder.url(baseUrl + "conversations/${request.conversationId}/messages")
                    .post(body.toJsonBody())
            }
            is ChatStreamRequest.Regenerate -> {
                builder.url(baseUrl + "conversations/${request.conversationId}/messages/${request.messageId}/regenerate")
                    .post(emptyBody())
            }

            is ChatStreamRequest.Attach -> {
                builder.url(baseUrl + "conversations/${request.conversationId}/messages/${request.messageId}/stream")
                    .get()
            }
        }
        return builder.build()
    }

    private fun String.toJsonBody() = toRequestBody("application/json".toMediaType())

    private fun emptyBody() = "{}".toRequestBody("application/json".toMediaType())

    private companion object {
        /** 流式落盘的缓冲大小：64 KB，避免大文件逐字节读写 */
        const val DEFAULT_COPY_BUFFER_BYTES = 64 * 1024

        /** 恢复态下先试网络的短超时：超时即退缓存，不让弱网把离线兜底拖太久 */
        const val RECOVERY_PROBE_TIMEOUT_MS = 5_000L
    }
}
