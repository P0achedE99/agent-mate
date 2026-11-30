package com.poachedegg.agentmate.ui.knowledge

import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateInput
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatus
import com.poachedegg.agentmate.ui.chat.DOCUMENT_EXTENSIONS
import com.poachedegg.agentmate.ui.chat.MAX_DOCUMENT_BYTES
import com.poachedegg.agentmate.ui.chat.fileExtension

/**
 * 知识库页（N14）的纯逻辑（无 Android 依赖，JVM 单测覆盖）：新建表单的
 * 状态与前置校验、文档处理状态的展示形状、轮询控制（有处理中的文档才轮询）、
 * 分页合并与加载更多页码、选文件的本地预判。文案全部由界面层按形状 /
 * 枚举映射到 strings.xml，这里不出现用户可见句子。
 */

const val KNOWLEDGE_NAME_MAX = 128

const val KNOWLEDGE_DESCRIPTION_MAX = 2000

/** 处理中的文档轮询间隔：页面在前台时每 3 秒拉一次文档列表 */
const val KNOWLEDGE_POLL_INTERVAL_MS = 3_000L

// ---- 新建表单 ----

data class KnowledgeFormState(
    val name: String = "",
    val description: String = "",
    /** 可见范围选「共享」；缺省私有，与契约 KnowledgeBaseVisibility 缺省一致 */
    val shared: Boolean = false,
)

/** 前置校验的错误类型（逐项短路，第一条错误即返回） */
enum class KnowledgeFormError {
    NAME_REQUIRED,
    NAME_TOO_LONG,
    DESCRIPTION_TOO_LONG,
}

/** 表单前置校验：null 表示通过 */
fun validateKnowledgeForm(form: KnowledgeFormState): KnowledgeFormError? {
    val name = form.name.trim()
    if (name.isEmpty()) return KnowledgeFormError.NAME_REQUIRED
    if (name.length > KNOWLEDGE_NAME_MAX) return KnowledgeFormError.NAME_TOO_LONG
    if (form.description.trim().length > KNOWLEDGE_DESCRIPTION_MAX) {
        return KnowledgeFormError.DESCRIPTION_TOO_LONG
    }
    return null
}

/** 校验通过后组装提交入参（描述空白归一成空串，提交时省略字段） */
fun toKnowledgeCreateInput(form: KnowledgeFormState): KnowledgeBaseCreateInput =
    KnowledgeBaseCreateInput(
        name = form.name.trim(),
        description = form.description.trim(),
        shared = form.shared,
    )

// ---- 处理状态 ----

/**
 * 文档处理状态的展示形状：pending 排队、processing 带阶段与 0–100 进度、
 * ready 完成、failed 带失败原因。界面层据此选文案与颜色。
 */
sealed interface KnowledgeStatusShape {
    data object Pending : KnowledgeStatusShape
    data class Processing(val stage: KnowledgeDocumentStage?, val progress: Int) : KnowledgeStatusShape
    data object Ready : KnowledgeStatusShape
    data class Failed(val errorMessage: String?) : KnowledgeStatusShape
}

fun statusShapeOf(document: KnowledgeDocument): KnowledgeStatusShape = when (document.status) {
    KnowledgeDocumentStatus.PENDING -> KnowledgeStatusShape.Pending
    KnowledgeDocumentStatus.PROCESSING ->
        KnowledgeStatusShape.Processing(stage = document.stage, progress = document.progress)
    KnowledgeDocumentStatus.READY -> KnowledgeStatusShape.Ready
    KnowledgeDocumentStatus.FAILED -> KnowledgeStatusShape.Failed(errorMessage = document.errorMessage)
}

/** 是否有还在排队或处理中的文档：轮询只在为 true 时继续 */
fun hasDocumentInFlight(documents: List<KnowledgeDocument>): Boolean =
    documents.any { it.status == KnowledgeDocumentStatus.PENDING || it.status == KnowledgeDocumentStatus.PROCESSING }

/** 列表页可重试的失败文档（契约：只有 failed 能重试；本版不做重试入口，仅统计展示） */
fun failedCount(documents: List<KnowledgeDocument>): Int =
    documents.count { it.status == KnowledgeDocumentStatus.FAILED }

/** 知识库卡片上「处理中」的文档数（排队 + 处理中），界面据此显示进行中的徽标 */
fun processingCountOf(kb: KnowledgeBase): Int = kb.statusCounts.processingTotal

// ---- 分页 ----

/** 分页合并：按 id 去重后追加（翻页期间条目漂移会让同一项出现在相邻两页） */
fun <T> appendUnique(existing: List<T>, fresh: List<T>, idOf: (T) -> String): List<T> {
    val known = existing.mapTo(HashSet()) { idOf(it) }
    return existing + fresh.filter { idOf(it) !in known }
}

/**
 * 「加载更多」要取的下一页页码：已加载条数向上取整到页数再 +1（翻页期间有
 * 新条目插队时，按条数折算比记住页码更稳，与自动化页 loadMoreRuns 同口径）。
 */
fun nextPageAfter(loadedCount: Int, pageSize: Int): Int = (loadedCount + pageSize - 1) / pageSize + 1

// ---- 文件预判 ----

/** 选文件本地预判的错误类型：类型不在白名单、超过大小上限 */
enum class PickedFileError { UNSUPPORTED_TYPE, TOO_LARGE }

/**
 * 上传前的本地预判（与服务端文件模块 11517/11518 同口径）：类型看扩展名，
 * 大小超 20 MB 直接拒绝，不发请求。
 */
fun validatePickedFile(fileName: String, sizeBytes: Long): PickedFileError? {
    if (fileExtension(fileName) !in DOCUMENT_EXTENSIONS) return PickedFileError.UNSUPPORTED_TYPE
    if (sizeBytes > MAX_DOCUMENT_BYTES) return PickedFileError.TOO_LARGE
    return null
}

/** 分块正文预览行数：正文过长时界面截断交给 Text 的 maxLines，这里只裁超长单行 */
fun chunkPreviewText(content: String, maxChars: Int = 600): String {
    val trimmed = content.trim()
    return if (trimmed.length <= maxChars) trimmed else trimmed.take(maxChars)
}
