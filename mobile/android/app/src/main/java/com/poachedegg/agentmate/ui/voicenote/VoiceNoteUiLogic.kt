package com.poachedegg.agentmate.ui.voicenote

import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNoteRefineStatus
import com.poachedegg.agentmate.model.VoiceNoteSource
import com.poachedegg.agentmate.model.VoiceNoteStatus
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import java.util.Locale

/**
 * 速记页共用的展示折算（纯函数，单测见 VoiceNoteUiLogicTest）：
 * 状态徽标、是否需要轮询、时长与回听地址过期判断。
 */

/** 列表/详情卡片上的状态徽标。转写优先于整理；就绪后再看整理进展 */
internal enum class VoiceNoteBadge {
    /** 转写排队或进行中 */
    TRANSCRIBING,

    /** 转写就绪且没有进行中的整理 */
    READY,

    /** 转写失败 */
    FAILED,

    /** 转写就绪、助手正在整理 */
    REFINE_ONGOING,

    /** 转写就绪、整理失败等用户手动重试 */
    REFINE_FAILED,
}

internal fun badgeOf(status: VoiceNoteStatus, refine: VoiceNoteRefineStatus): VoiceNoteBadge = when {
    status == VoiceNoteStatus.PENDING || status == VoiceNoteStatus.TRANSCRIBING -> VoiceNoteBadge.TRANSCRIBING
    status == VoiceNoteStatus.FAILED -> VoiceNoteBadge.FAILED
    refine == VoiceNoteRefineStatus.PENDING || refine == VoiceNoteRefineStatus.PROCESSING -> VoiceNoteBadge.REFINE_ONGOING
    refine == VoiceNoteRefineStatus.FAILED -> VoiceNoteBadge.REFINE_FAILED
    else -> VoiceNoteBadge.READY
}

internal fun badgeOf(note: VoiceNote): VoiceNoteBadge = badgeOf(note.status, note.refineStatus)

/** 文字速记（source=text）：显示「文字」徽标，不显示时长与逐段回听，只看全文 */
internal fun isTextNote(note: VoiceNote): Boolean = note.source == VoiceNoteSource.TEXT

/** 列表卡片是否显示时长行：文字速记没有录音，时长行整行隐藏（创建时间仍显示） */
internal fun showsDuration(note: VoiceNote): Boolean = !isTextNote(note)

/** 详情页是否显示逐段回听区：文字速记没有录音段，整节隐藏 */
internal fun showsAudioSection(note: VoiceNote): Boolean = !isTextNote(note)

/** 写文字速记表单的本地校验错误 */
enum class VoiceNoteTextFormError {
    /** 正文为空（契约 422/13307 的客户端前置拦截） */
    TEXT_REQUIRED,

    /** 正文超过 4000 字 */
    TEXT_TOO_LONG,
}

/** 文字速记正文长度上限（契约 VoiceNoteTextCreate.text） */
const val VOICE_NOTE_TEXT_MAX = 4000

/** 文字速记表单前置校验：null 表示通过 */
fun validateVoiceNoteTextForm(text: String): VoiceNoteTextFormError? = when {
    text.isBlank() -> VoiceNoteTextFormError.TEXT_REQUIRED
    text.length > VOICE_NOTE_TEXT_MAX -> VoiceNoteTextFormError.TEXT_TOO_LONG
    else -> null
}

/** 标签输入 → 提交列表：按中英文逗号拆分、去空白与空项（与既有编辑弹窗同一口径） */
fun splitTagInput(input: String): List<String> =
    input.split('，', ',').map { it.trim() }.filter { it.isNotEmpty() }

/** 非终态就要轮询详情：转写未到 ready/failed，或整理未到 ready/failed/none */
internal fun shouldPoll(status: VoiceNoteStatus, refine: VoiceNoteRefineStatus): Boolean =
    !status.isTerminal || refine == VoiceNoteRefineStatus.PENDING || refine == VoiceNoteRefineStatus.PROCESSING

internal fun shouldPoll(note: VoiceNote): Boolean = shouldPoll(note.status, note.refineStatus)

/** 时长展示：分:秒，超过一小时进位到时:分:秒（速记上限 20×120 秒，通常到不了） */
internal fun formatDuration(durationMs: Long): String {
    val totalSeconds = durationMs / 1000
    val hours = totalSeconds / 3600
    val minutes = (totalSeconds % 3600) / 60
    val seconds = totalSeconds % 60
    // 数字与冒号不随语言变化，显式指定 Locale 免得在阿拉伯语等环境下产出东方数字
    return if (hours > 0) {
        String.format(Locale.US, "%d:%02d:%02d", hours, minutes, seconds)
    } else {
        String.format(Locale.US, "%d:%02d", minutes, seconds)
    }
}

/**
 * 回听地址是否可能已过期：预签名有效期约 10 分钟，提前半分钟视为过期，
 * 回听前重新拉详情换新地址。[fetchedAtMs] 是拿到 audio_urls 的墙钟时间。
 */
internal fun needsAudioUrlRefresh(fetchedAtMs: Long, nowMs: Long, ttlMs: Long = AUDIO_URL_TTL_MS): Boolean =
    fetchedAtMs <= 0L || nowMs - fetchedAtMs >= ttlMs

internal const val AUDIO_URL_TTL_MS: Long = 9 * 60_000L + 30_000L

/** 语音保留期（契约：速记录音只保留 7 天，过期后服务端把回听地址置 null / 内容 410） */
internal const val VOICE_RETENTION_MS: Long = 7L * 24 * 60 * 60 * 1000

/**
 * 速记是否已超出语音 7 天保留期：按创建时间判定（时刻纯本地推算，与服务端
 * 清理任务不必同步——用途是「播放失败是否按过期占位」的兜底，不是访问控制）。
 * 解析不出创建时间时按未超期处理（宁可提示重试也不误标过期）。
 */
internal fun isVoiceNoteBeyondRetention(createdAt: String?, nowMs: Long): Boolean {
    val created = createdAt?.let { parseApiDateTime(it) } ?: return false
    return created.atZone(java.time.ZoneId.systemDefault()).toInstant().toEpochMilli() +
        VOICE_RETENTION_MS <= nowMs
}

/** 录音段文件名：服务端不依赖它，仅便于 MinIO 里辨认 */
internal fun segmentFileName(noteKey: String, segmentIndex: Int): String =
    "voice-note-$noteKey-seg$segmentIndex.wav"
