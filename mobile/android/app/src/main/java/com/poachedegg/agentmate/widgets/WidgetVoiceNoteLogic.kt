package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.ui.components.parseApiDateTime
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.time.Duration
import java.time.LocalDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.temporal.ChronoUnit

/**
 * 「口述速记」小组件的纯逻辑（无 Android 依赖，供 JVM 单测固化）：
 * 按小组件实际尺寸选择排版档位（1×1 / 2×1 / 2×2）、「最近一条速记」缓存的
 * 线格式编解码，以及创建时间到相对时间分类的换算。
 */

/**
 * 横排条形档的最小宽度（dp）：widget_voice_note.xml 的文字区宽 = 组件宽 −
 * 90dp（左右内边距 26 + 按钮 52 + 间距 12），中文标题「口述速记」约 56dp、
 * 加内边距至少 146dp 才放得下；低于此宽度一律走 1×1 圆钮（文字被截成
 * 「口…」不如只给按钮）
 */
internal const val VOICE_NOTE_MIN_BAR_WIDTH_DP = 146

/**
 * 副标题「点一下开始录音」的显示阈值（dp）：标题+副标题同排约需 176dp
 * （12+52+12+副标题 84+14）；更窄的条形档只显示标题
 */
internal const val VOICE_NOTE_MIN_SUBTITLE_WIDTH_DP = 176

/**
 * 卡片档（2×2）的最小高度（dp）：widget_voice_note_large.xml 至少要约 163dp
 * （上下内边距 24 + 标签行 16 + 按钮区最小 64 + 间距与「最近一条」块 52），
 * 低于此值 64dp 圆钮会被裁切
 */
internal const val VOICE_NOTE_MIN_CARD_HEIGHT_DP = 163

/** 口述速记小组件的排版档位 */
enum class VoiceNoteTier {
    /** 1×1（或 1 列窄条）：居中 52dp 圆形麦克风按钮 */
    ICON,

    /** 2×1（默认）：左 52dp 按钮 + 右标题/副标题 */
    BAR,

    /** 2×2：64dp 大按钮 + 标题 + 最近一条速记 */
    CARD,
}

/**
 * 小组件尺寸 → 排版档位（纯函数，供 JVM 单测固化）：拿不到尺寸（0 或更小）
 * 按默认档（2×1）处理；宽度不足 [VOICE_NOTE_MIN_BAR_WIDTH_DP] 时恒为单按钮
 * （文字挤压不如只给按钮）。
 */
fun voiceNoteTier(widthDp: Int, heightDp: Int): VoiceNoteTier = when {
    widthDp in 1 until VOICE_NOTE_MIN_BAR_WIDTH_DP -> VoiceNoteTier.ICON
    heightDp >= VOICE_NOTE_MIN_CARD_HEIGHT_DP -> VoiceNoteTier.CARD
    else -> VoiceNoteTier.BAR
}

/**
 * 条形档是否显示副标题（纯函数）：拿不到宽度（0）按默认 2×1 处理（显示）；
 * 拿到宽度但不足 [VOICE_NOTE_MIN_SUBTITLE_WIDTH_DP] 时隐藏，保标题完整。
 */
fun voiceNoteShowsSubtitle(widthDp: Int): Boolean = widthDp <= 0 || widthDp >= VOICE_NOTE_MIN_SUBTITLE_WIDTH_DP

/** 小组件本地缓存的「最近一条速记」摘要（不含正文，只存跳转 ID、标题与创建时间） */
@Serializable
data class WidgetLastVoiceNote(
    val id: String,
    val title: String,
    val createdAt: String,
)

/** 「最近一条速记」线格式编解码；损坏或空白输入返回 null */
object WidgetLastVoiceNoteCodec {

    private val json = Json { ignoreUnknownKeys = true }

    fun encode(note: WidgetLastVoiceNote): String =
        json.encodeToString(WidgetLastVoiceNote.serializer(), note)

    fun decode(text: String?): WidgetLastVoiceNote? = runCatching {
        if (text.isNullOrBlank()) return null
        val decoded = json.decodeFromString(WidgetLastVoiceNote.serializer(), text)
        decoded.takeIf { it.id.isNotBlank() }
    }.getOrNull()
}

/** 相对时间分档：纯函数计算分档，Android 壳按当前语言映射 strings.xml */
sealed interface WidgetRelativeTime {
    data object JustNow : WidgetRelativeTime
    data class MinutesAgo(val minutes: Long) : WidgetRelativeTime
    data class HoursAgo(val hours: Long) : WidgetRelativeTime
    data object Yesterday : WidgetRelativeTime
    data class DaysAgo(val days: Long) : WidgetRelativeTime
    data class DateText(val formatted: String) : WidgetRelativeTime
}

private val SAME_YEAR_DATE = DateTimeFormatter.ofPattern("M/d")
private val OTHER_YEAR_DATE = DateTimeFormatter.ofPattern("yyyy/M/d")

/**
 * ISO-8601 时间 → 相对时间分档（纯函数，[now] 与 [zone] 由调用方注入便于单测）：
 * 1 分钟内「刚刚」、1 小时内「N 分钟前」、当天「N 小时前」、昨天「昨天」、
 * 7 天内「N 天前」、同年更早「M/d」、跨年「yyyy/M/d」。未来时间按「刚刚」兜底，
 * 解析失败返回 null。
 */
fun relativeTimeOf(
    iso: String?,
    now: LocalDateTime,
    zone: ZoneId,
): WidgetRelativeTime? {
    if (iso.isNullOrBlank()) return null
    val time = parseApiDateTime(iso, zone) ?: return null
    val minutes = Duration.between(time, now).toMinutes()
    if (minutes < 1) return WidgetRelativeTime.JustNow
    if (minutes < 60) return WidgetRelativeTime.MinutesAgo(minutes)
    val date = time.toLocalDate()
    val today = now.toLocalDate()
    val days = ChronoUnit.DAYS.between(date, today)
    return when {
        days <= 0L -> WidgetRelativeTime.HoursAgo((minutes / 60).coerceAtLeast(1))
        days == 1L -> WidgetRelativeTime.Yesterday
        days < 7L -> WidgetRelativeTime.DaysAgo(days)
        date.year == today.year -> WidgetRelativeTime.DateText(date.format(SAME_YEAR_DATE))
        else -> WidgetRelativeTime.DateText(date.format(OTHER_YEAR_DATE))
    }
}
