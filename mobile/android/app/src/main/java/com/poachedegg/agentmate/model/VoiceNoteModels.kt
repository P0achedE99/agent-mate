package com.poachedegg.agentmate.model

/**
 * 口述速记的领域模型（规划书 V1–V3）。取值与 server/api/openapi.yaml 的
 * voice-notes 组一致：录音分段上传、后台异步转写、可交给助手整理。
 */

/** 转写状态：受理后 pending → transcribing → ready | failed */
enum class VoiceNoteStatus(val wire: String) {
    PENDING("pending"),
    TRANSCRIBING("transcribing"),
    READY("ready"),
    FAILED("failed");

    /** 终态：不再轮询 */
    val isTerminal: Boolean
        get() = this == READY || this == FAILED

    companion object {
        /** 未知取值兜底为待转写，避免脏数据让界面崩溃 */
        fun fromWire(wire: String?): VoiceNoteStatus =
            entries.firstOrNull { it.wire == wire } ?: PENDING
    }
}

/** 润色（交给助手整理）状态：none → pending → processing → ready | failed */
enum class VoiceNoteRefineStatus(val wire: String) {
    NONE("none"),
    PENDING("pending"),
    PROCESSING("processing"),
    READY("ready"),
    FAILED("failed");

    companion object {
        /** 未知取值兜底为未请求 */
        fun fromWire(wire: String?): VoiceNoteRefineStatus =
            entries.firstOrNull { it.wire == wire } ?: NONE
    }
}

/** 速记的文字来源（契约 VoiceNoteSource）：录音转写或直接粘贴的文字 */
enum class VoiceNoteSource(val wire: String) {
    AUDIO("audio"),
    TEXT("text");

    companion object {
        /** 未知取值兜底为录音，不让脏数据破坏既有界面路径 */
        fun fromWire(wire: String?): VoiceNoteSource =
            entries.firstOrNull { it.wire == wire } ?: AUDIO
    }
}

/** 一篇口述速记 */
data class VoiceNote(
    val id: String,
    val title: String,
    val status: VoiceNoteStatus,
    /** 文字来源：录音转写（audio）或粘贴的文字（text，无录音段、创建即就绪） */
    val source: VoiceNoteSource,
    /** 转写失败的中文原因；非失败态为 null */
    val errorMessage: String?,
    /** 录音段数（1–20；文字速记恒为 0） */
    val segmentCount: Int,
    /** 各段时长相加（毫秒） */
    val durationMs: Long,
    /** 转写全文，段与段之间换行；未就绪时为空串 */
    val text: String,
    /** 助手整理结果；未请求或未完成时为 null */
    val refinedText: String?,
    val refineStatus: VoiceNoteRefineStatus,
    /** 用户给助手的整理要求；未设置时为 null */
    val refineInstruction: String?,
    val tags: List<String>,
    /**
     * 按段顺序的预签名回听地址（约 10 分钟有效期），生成失败的段为 null。
     * 回听前要判断是否可能已过期，过期就重新拉详情。
     */
    val audioUrls: List<String?>,
    val createdAt: String,
    val updatedAt: String,
    /** 全部段转写完成的时间；未完成为 null */
    val transcribedAt: String?,
    /** 是否已有会议纪要（S17）；详情页据此决定是否拉取纪要 */
    val hasMinutes: Boolean = false,
)

/** 速记分页数据 */
data class VoiceNotePage(
    val notes: List<VoiceNote>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 一段录音的上传载荷（创建速记时的 segments 输入） */
data class VoiceNoteSegmentPayload(
    val fileId: String,
    val durationMs: Long,
)

// ---- 会议纪要（S17）：模型按转写文字生成、用户可修改保存；一篇速记一份 ----

/** 纪要来源（契约 VoiceNoteMinutes.source）：模型生成或用户修改保存过 */
enum class VoiceNoteMinutesSource(val wire: String) {
    AUTO("auto"),
    MANUAL("manual");

    companion object {
        /** 未知取值兜底为 auto：只影响徽标，不影响功能 */
        fun fromWire(wire: String?): VoiceNoteMinutesSource =
            entries.firstOrNull { it.wire == wire } ?: AUTO
    }
}

/** 纪要里的一条待办事项 */
data class VoiceNoteMinutesActionItem(
    /** 事项 ID（服务端生成的 UUID）；保存时原样回传 */
    val id: String,
    val title: String,
    /** 负责人；转写文字里识别不出为 null */
    val owner: String?,
    /** 截止日期或时间（ISO-8601）；识别不出为 null */
    val dueDate: String?,
    /** 已建成的待办任务 ID；还没有建成为 null */
    val todoId: String?,
) {
    /** 是否已建成待办：勾选框禁用、显示「已建成待办」标记 */
    val isBuilt: Boolean get() = todoId != null
}

/** 一篇速记的会议纪要 */
data class VoiceNoteMinutes(
    val noteId: String,
    val title: String,
    val summary: String,
    /** 讨论要点（讨论了什么） */
    val topics: List<String>,
    /** 决议（定了什么） */
    val decisions: List<String>,
    /** 待办事项（要去做什么），最多 50 条 */
    val actionItems: List<VoiceNoteMinutesActionItem>,
    val source: VoiceNoteMinutesSource,
    val createdAt: String,
    val updatedAt: String,
)

/** 建待办的单条结果（部分失败仍是 200，明细逐条给出） */
data class VoiceNoteMinutesTodoItemResult(
    val itemId: String,
    /** 是否可用（本次新建成功，或本来就已建过） */
    val ok: Boolean,
    /** 待办任务 ID（本次新建或已有的）；失败为 null */
    val todoId: String?,
    /** 失败或跳过的中文原因；成功新建为 null */
    val reason: String?,
)

/** 建待办的返回数据：逐条结果 + 纪要最新状态（todo_id 已回写） */
data class VoiceNoteMinutesTodosData(
    val results: List<VoiceNoteMinutesTodoItemResult>,
    val minutes: VoiceNoteMinutes,
)
