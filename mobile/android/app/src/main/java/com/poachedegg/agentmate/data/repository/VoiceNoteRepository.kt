package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.VoiceNoteApi
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteCreateRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesTodosRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteRefineRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteTextCreateRequest
import com.poachedegg.agentmate.data.remote.dto.VoiceNoteUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.data.remote.dto.toDto
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNoteMinutes
import com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData
import com.poachedegg.agentmate.model.VoiceNotePage
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import com.poachedegg.agentmate.model.VoiceNoteStatus
import com.poachedegg.agentmate.widgets.WidgetLastVoiceNote
import com.poachedegg.agentmate.widgets.WidgetVoiceNoteCache
import dagger.Binds
import dagger.Module
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 口述速记仓库（规划书 V1–V3）：列表（搜索/标签/状态分页）、详情、
 * 录音段上传（复用文件接口 purpose=audio 的 multipart 组装）、创建、
 * 修改、失败重试与交给助手整理。
 */
interface VoiceNoteRepository {

    suspend fun listNotes(
        q: String? = null,
        tag: String? = null,
        status: VoiceNoteStatus? = null,
        page: Int,
        pageSize: Int,
    ): Result<VoiceNotePage>

    suspend fun getNote(noteId: String): Result<VoiceNote>

    /** 上传一段录音（16 kHz 单声道 16 位 WAV），返回文件 ID */
    suspend fun uploadAudioSegment(bytes: ByteArray, fileName: String): Result<String>

    /** 提交录音段创建速记（受理后异步转写），按录音先后顺序给出 */
    suspend fun createNote(
        segments: List<VoiceNoteSegmentPayload>,
        title: String? = null,
        tags: List<String>? = null,
    ): Result<VoiceNote>

    /** 以一段文字创建速记（无录音、创建即就绪）；正文空白或超 4000 字服务端 422/13307 */
    suspend fun createTextNote(
        text: String,
        title: String? = null,
        tags: List<String>? = null,
    ): Result<VoiceNote>

    /**
     * 修改标题/转写全文/标签，至少提供一项。tags 用「是否提供」区分改标签
     * 与清空：null = 不改，空数组 = 整组清空。
     */
    suspend fun updateNote(
        noteId: String,
        title: String? = null,
        text: String? = null,
        tags: List<String>? = null,
    ): Result<VoiceNote>

    suspend fun deleteNote(noteId: String): Result<Unit>

    /** 转写或润色失败后的重试（服务端按当前失败类型续传） */
    suspend fun retryNote(noteId: String): Result<VoiceNote>

    /** 交给助手整理；[instruction] 为空时服务端用默认要求 */
    suspend fun refineNote(noteId: String, instruction: String? = null): Result<VoiceNote>

    // ---- 会议纪要（S17） ----

    /** 同步生成（可能几十秒）；503/13309 可重试、429/13310 太频繁 */
    suspend fun generateMinutes(noteId: String): Result<VoiceNoteMinutes>

    /** 查询纪要；还没有生成过返回 null（契约 404/13311） */
    suspend fun getMinutes(noteId: String): Result<VoiceNoteMinutes?>

    /** 整份提交保存（整体替换） */
    suspend fun updateMinutes(noteId: String, body: VoiceNoteMinutesUpdateRequest): Result<VoiceNoteMinutes>

    /** 删除纪要；已建成的待办不受影响 */
    suspend fun deleteMinutes(noteId: String): Result<Unit>

    /** 把纪要的待办事项建成待办；[itemIds] 为 null 或空 = 全部还没有建成的事项 */
    suspend fun createMinutesTodos(noteId: String, itemIds: List<String>?): Result<VoiceNoteMinutesTodosData>
}

@Singleton
class VoiceNoteRepositoryImpl @Inject constructor(
    private val voiceNoteApi: VoiceNoteApi,
    private val fileApi: FileApi,
    private val json: Json,
    private val widgetVoiceNoteCache: WidgetVoiceNoteCache,
) : VoiceNoteRepository {

    /** 供不关心桌面小组件缓存的 JVM 单测直接构造（DI 路径恒走上方 @Inject 主构造） */
    internal constructor(
        voiceNoteApi: VoiceNoteApi,
        fileApi: FileApi,
        json: Json,
    ) : this(voiceNoteApi, fileApi, json, WidgetVoiceNoteCache.NONE)

    override suspend fun listNotes(
        q: String?,
        tag: String?,
        status: VoiceNoteStatus?,
        page: Int,
        pageSize: Int,
    ): Result<VoiceNotePage> = runCatching {
        unwrap(json) {
            voiceNoteApi.listVoiceNotes(
                q = q?.takeIf { it.isNotBlank() },
                tag = tag?.takeIf { it.isNotBlank() },
                status = status?.wire,
                page = page,
                pageSize = pageSize,
            )
        }.toDomain()
    }.onSuccess { resultPage ->
        // 仅无筛选的第一页代表全局最新一条速记，写入/清空桌面小组件缓存
        if (page == 1 && q.isNullOrBlank() && tag.isNullOrBlank() && status == null) {
            val latest = resultPage.notes.firstOrNull()
            if (latest == null) {
                widgetVoiceNoteCache.clear()
            } else {
                widgetVoiceNoteCache.write(latest.toWidgetLastVoiceNote())
            }
        }
    }

    override suspend fun getNote(noteId: String): Result<VoiceNote> = runCatching {
        unwrap(json) { voiceNoteApi.getVoiceNote(noteId) }.toDomain()
    }.onSuccess { note ->
        // 详情页会对任何速记拉取：只有打开的恰好是缓存那条时才刷新其标题/时间，
        // 打开旧速记不得把 2×2 卡片顶成旧条目（权威的「最近一条」以首页刷新为准）
        widgetVoiceNoteCache.updateIfMatches(note.toWidgetLastVoiceNote())
    }

    override suspend fun uploadAudioSegment(bytes: ByteArray, fileName: String): Result<String> =
        withContext(Dispatchers.IO) {
            runCatching {
                // 与会话附件/头像同一套 multipart 组装，仅 purpose 换成 audio
                unwrap(json) {
                    fileApi.uploadFile(
                        file = multipartOf(bytes, fileName, WAV_MIME),
                        purpose = textPart("audio"),
                    )
                }.id
            }
        }

    override suspend fun createNote(
        segments: List<VoiceNoteSegmentPayload>,
        title: String?,
        tags: List<String>?,
    ): Result<VoiceNote> = runCatching {
        // 契约要求 1–20 段；空列表是上游 bug，在客户端先拦住
        check(segments.isNotEmpty()) { "至少要有一段录音" }
        unwrap(json) {
            voiceNoteApi.createVoiceNote(
                VoiceNoteCreateRequest(
                    segments = segments.toDto(),
                    title = title?.takeIf { it.isNotBlank() },
                    // 客户端先去掉标签两端空白与空项，服务端再做去重
                    tags = tags?.map { it.trim() }?.filter { it.isNotEmpty() }?.takeIf { it.isNotEmpty() },
                ),
            )
        }.toDomain()
    }.onSuccess { note ->
        widgetVoiceNoteCache.write(note.toWidgetLastVoiceNote())
    }

    override suspend fun createTextNote(
        text: String,
        title: String?,
        tags: List<String>?,
    ): Result<VoiceNote> = runCatching {
        // 契约要求正文 1–4000 字；空白是上游 bug，在客户端先拦住不发请求
        require(text.isNotBlank()) { "文字速记的正文不能为空" }
        unwrap(json) {
            voiceNoteApi.createVoiceNoteFromText(
                VoiceNoteTextCreateRequest(
                    title = title?.takeIf { it.isNotBlank() },
                    text = text,
                    tags = tags?.map { it.trim() }?.filter { it.isNotEmpty() }?.takeIf { it.isNotEmpty() },
                ),
            )
        }.toDomain()
    }.onSuccess { note ->
        widgetVoiceNoteCache.write(note.toWidgetLastVoiceNote())
    }

    override suspend fun updateNote(
        noteId: String,
        title: String?,
        text: String?,
        tags: List<String>?,
    ): Result<VoiceNote> = runCatching {
        val body = VoiceNoteUpdateRequest(
            title = title?.takeIf { it.isNotBlank() },
            text = text,
            // 「未提供」用 null（序列化省略）、「清空」用空数组：takeIf 会把清空误变
            // 成未提供，导致标签永远删不掉
            tags = tags?.map { it.trim() }?.filter { it.isNotEmpty() },
        )
        // 契约要求至少一项；全空的调用是上游 bug，在客户端先拦住
        check(body != VoiceNoteUpdateRequest()) { "更新速记至少要提供一项字段" }
        unwrap(json) { voiceNoteApi.updateVoiceNote(noteId, body) }.toDomain()
    }.onSuccess { note ->
        widgetVoiceNoteCache.updateIfMatches(note.toWidgetLastVoiceNote())
    }

    override suspend fun deleteNote(noteId: String): Result<Unit> = runCatching {
        // 删除返回 204 无响应体，不走统一响应包的解包
        val response = voiceNoteApi.deleteVoiceNote(noteId)
        if (!response.isSuccessful) {
            throw deleteError(response)
        }
        Unit
    }.onSuccess {
        widgetVoiceNoteCache.clearIfMatches(noteId)
    }

    override suspend fun retryNote(noteId: String): Result<VoiceNote> = runCatching {
        unwrap(json) { voiceNoteApi.retryVoiceNote(noteId) }.toDomain()
    }

    override suspend fun refineNote(noteId: String, instruction: String?): Result<VoiceNote> =
        runCatching {
            unwrap(json) {
                voiceNoteApi.refineVoiceNote(
                    noteId,
                    VoiceNoteRefineRequest(instruction = instruction?.trim()?.takeIf { it.isNotEmpty() }),
                )
            }.toDomain()
        }

    override suspend fun generateMinutes(noteId: String): Result<VoiceNoteMinutes> = runCatching {
        // 生成同步返回保存后的纪要；重新生成时丢弃的旧关联数（dropped_todo_links）界面不展示，不透出
        unwrap(json) { voiceNoteApi.generateVoiceNoteMinutes(noteId) }.minutes.toDomain()
    }

    override suspend fun getMinutes(noteId: String): Result<VoiceNoteMinutes?> = runCatching {
        // 还没有纪要时服务端回 404/13311：这是「没有」的常规路径，按 null 返回而不是失败
        try {
            unwrap(json) { voiceNoteApi.getVoiceNoteMinutes(noteId) }.toDomain()
        } catch (e: ApiException) {
            if (e.businessCode == MINUTES_NOT_FOUND_CODE && e.httpStatus == 404) null else throw e
        }
    }

    override suspend fun updateMinutes(
        noteId: String,
        body: VoiceNoteMinutesUpdateRequest,
    ): Result<VoiceNoteMinutes> = runCatching {
        unwrap(json) { voiceNoteApi.updateVoiceNoteMinutes(noteId, body) }.toDomain()
    }

    override suspend fun deleteMinutes(noteId: String): Result<Unit> = runCatching {
        // 删除返回 204 无响应体，不走统一响应包的解包
        val response = voiceNoteApi.deleteVoiceNoteMinutes(noteId)
        if (!response.isSuccessful) {
            throw deleteError(response)
        }
        Unit
    }

    override suspend fun createMinutesTodos(
        noteId: String,
        itemIds: List<String>?,
    ): Result<VoiceNoteMinutesTodosData> = runCatching {
        // item_ids 省略或空数组 = 全部还没有建成待办的事项（契约口径）
        unwrap(json) {
            voiceNoteApi.createVoiceNoteMinutesTodos(
                noteId,
                VoiceNoteMinutesTodosRequest(itemIds = itemIds?.takeIf { it.isNotEmpty() }),
            )
        }.toDomain()
    }

    /** multipart 组装与会话附件同构：file 部件 + purpose 文本部件 */
    private fun multipartOf(bytes: ByteArray, fileName: String, mimeType: String): okhttp3.MultipartBody.Part =
        okhttp3.MultipartBody.Part.createFormData(
            "file",
            fileName,
            bytes.toRequestBody(mimeType.toMediaType()),
        )

    private fun textPart(value: String) = value.toRequestBody("text/plain".toMediaType())

    /** 204/非 2xx 的删除错误：错误体仍是统一错误包的形状，解析出中文说明 */
    private fun deleteError(response: retrofit2.Response<Unit>): ApiException {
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

    private companion object {
        const val WAV_MIME = "audio/wav"

        /** 还没有会议纪要（契约 404/13311）：查询按「没有」处理，不算失败 */
        const val MINUTES_NOT_FOUND_CODE = 13311
    }
}

private fun VoiceNote.toWidgetLastVoiceNote() = WidgetLastVoiceNote(
    id = id,
    title = title,
    createdAt = createdAt,
)

/**
 * 速记仓库的 Hilt 绑定。简报固定了本切片的改动文件清单（不含 di/ 下的既有
 * 装配文件），所以绑定随本文件自带注册。
 */
@Module
@InstallIn(SingletonComponent::class)
abstract class VoiceNoteDataModule {

    @Binds
    abstract fun bindVoiceNoteRepository(impl: VoiceNoteRepositoryImpl): VoiceNoteRepository
}
