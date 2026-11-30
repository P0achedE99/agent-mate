package com.poachedegg.agentmate.entrypoints

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 应用入口落点：长按图标的静态快捷方式与快捷设置磁贴共用一套
 * 「ID → 落点」映射（纯函数，无 Android 依赖，供 JVM 单测固化）。
 * 未知 ID 兜底为 null：调用方不产生导航，应用按普通启动进入主对话。
 */

/** 快捷方式 / 磁贴 intent 的 action 与 extras 键（与 res/xml/shortcuts.xml 保持一致） */
const val APP_ENTRY_ACTION = "com.poachedegg.agentmate.action.APP_ENTRY"
const val APP_ENTRY_EXTRA_ID = "com.poachedegg.agentmate.extra.APP_ENTRY_ID"

/** 静态快捷方式与磁贴用的 ID（shortcuts.xml 的 shortcutId / extra 值） */
const val APP_ENTRY_ID_MAIN_CHAT = "main_chat"
const val APP_ENTRY_ID_VOICE_NOTE = "voice_note"
const val APP_ENTRY_ID_TODO = "todo"

/** 小组件专用 ID：已授权录音时进录音页并自动开始；未授权小组件用 voice_note */
const val APP_ENTRY_ID_VOICE_NOTE_AUTO = "voice_note_auto"

/** 小组件专用 ID：进待办页并直接打开新建表单 */
const val APP_ENTRY_ID_TODO_CREATE = "todo_create"

/** 小组件专用 ID：直达指定速记详情页（2×2 口述速记小组件的「最近一条速记」） */
const val APP_ENTRY_ID_VOICE_NOTE_DETAIL = "voice_note_detail"

/** 小组件「提问」按钮的 extras：进入主对话后让输入框获得焦点并弹键盘 */
const val APP_ENTRY_EXTRA_FOCUS_INPUT = "com.poachedegg.agentmate.extra.APP_ENTRY_FOCUS_INPUT"

/** 小组件推荐问题的 extra：内容带进主对话输入框（不自动发送，与分享同口径） */
const val APP_ENTRY_EXTRA_PREFILL_TEXT = "com.poachedegg.agentmate.extra.APP_ENTRY_PREFILL_TEXT"

/** 小组件「最近一条速记」的 extra：要打开的速记 ID */
const val APP_ENTRY_EXTRA_VOICE_NOTE_ID = "com.poachedegg.agentmate.extra.APP_ENTRY_VOICE_NOTE_ID"

/**
 * 小组件入口的防伪 nonce（每安装一份的随机数，见 widgets.WidgetEntryGuard）。
 * 带动作的入口（聚焦 / 预填 / 待办新建 / 已授权速记）必须携带且匹配，
 * 否则 MainActivity 只当普通启动处理；快捷方式与磁贴不带动作，不携带不校验。
 */
const val APP_ENTRY_EXTRA_NONCE = "com.poachedegg.agentmate.extra.APP_ENTRY_NONCE"

/** 落点页面 */
enum class AppEntryTarget {
    /** 主对话：回到主对话页（快捷方式 / 磁贴的落点，即当前对话，可立刻开始输入） */
    MAIN_CHAT,

    /** 口述速记：直达录音页（无麦克风权限时录音页先引导授权） */
    VOICE_NOTE_RECORD,

    /**
     * 口述速记（小组件入口）：导航到与普通速记相同的录音页；自动录音的动作
     * 由 WidgetActionBus 的一次性信号承载，录音页按当前麦克风权限消费
     * （有权限自动开始，无权限停在授权引导）
     */
    VOICE_NOTE_RECORD_AUTO,

    /** 待办列表 */
    TODO,

    /** 待办列表 + 直接打开新建表单（小组件空态的「新建」入口） */
    TODO_CREATE,

    /** 指定速记的详情页（2×2 速记小组件的「最近一条速记」入口） */
    VOICE_NOTE_DETAIL,
}

/** 快捷方式 ID → 落点（纯函数）；未知 ID 返回 null，按普通启动兜底 */
fun appEntryTargetFor(id: String?): AppEntryTarget? = when (id) {
    APP_ENTRY_ID_MAIN_CHAT -> AppEntryTarget.MAIN_CHAT
    APP_ENTRY_ID_VOICE_NOTE -> AppEntryTarget.VOICE_NOTE_RECORD
    APP_ENTRY_ID_VOICE_NOTE_AUTO -> AppEntryTarget.VOICE_NOTE_RECORD_AUTO
    APP_ENTRY_ID_TODO -> AppEntryTarget.TODO
    APP_ENTRY_ID_TODO_CREATE -> AppEntryTarget.TODO_CREATE
    APP_ENTRY_ID_VOICE_NOTE_DETAIL -> AppEntryTarget.VOICE_NOTE_DETAIL
    else -> null
}

/**
 * 小组件入口 intent 的换算计划（纯函数，供 JVM 单测固化）：落点 + 可选的
 * 输入框聚焦 + 可选的预填草稿 + 可选的速记 ID。预填与聚焦互斥（小组件一次只用一种）；
 * 预填复用分享草稿的整备逻辑（去空白、折叠空行、截断），空草稿视为无效回退。
 */
data class AppEntryPlan(
    val target: AppEntryTarget,
    /** true = 进入主对话后输入框获得焦点并弹键盘（小组件「提问」按钮） */
    val focusInput: Boolean,
    /** 非 null = 带进主对话输入框的内容（小组件推荐问题，不自动发送） */
    val prefillDraft: String?,
    /** 非 null = 要打开的速记 ID（2×2 速记小组件的「最近一条速记」） */
    val voiceNoteId: String? = null,
)

/**
 * 小组件点击 extras → 入口计划（纯函数）。ID 未知返回 null（普通启动兜底）；
 * 预填文本整备后为空视为没有（回退聚焦 / 普通导航）。
 */
fun appEntryPlanFor(
    id: String?,
    focusInput: Boolean,
    prefillText: String?,
    voiceNoteId: String? = null,
): AppEntryPlan? {
    val target = appEntryTargetFor(id) ?: return null
    val draft = normalizeSharedText(prefillText.orEmpty()).takeIf { it.isNotEmpty() }
    val trimmedNoteId = voiceNoteId?.trim()?.takeIf { it.isNotEmpty() }
    return AppEntryPlan(
        target = target,
        focusInput = focusInput && target == AppEntryTarget.MAIN_CHAT && draft == null,
        prefillDraft = draft?.takeIf { target == AppEntryTarget.MAIN_CHAT },
        voiceNoteId = trimmedNoteId?.takeIf { target == AppEntryTarget.VOICE_NOTE_DETAIL },
    )
}

/** 待消费的应用入口落点：MainActivity 收到入口 intent 时入队，导航根消费 */
data class PendingAppEntry(
    val target: AppEntryTarget,
    /** 自增序号：同一落点连续触发两次也要触发两次导航 */
    val seq: Long,
    /**
     * true = 快捷方式 / 磁贴的显式跳转：用户明确要去某个页面；
     * false = 系统分享的随行落点（进主对话带内容）：已在主对话 / 对话页时
     * 只带入内容、不重复导航，不打断用户当前停留的位置。
     */
    val forceNavigate: Boolean,
    /** 速记详情落点携带的速记 ID（其它落点恒为 null） */
    val voiceNoteId: String? = null,
)

/**
 * 入口落点的单槽暂存（模式与 DeepLinkBus 一致）：MainActivity 入队，
 * 导航根（AgentMateAppRoot）等导航就绪后消费并清空。
 * 单槽语义：同一时刻只保留最新一个落点，后到的覆盖先到的未消费项
 * （入口触发频率低，覆盖即可，不积压成队列）。
 */
@Singleton
class AppEntryBus @Inject constructor() {
    private val _pending = MutableStateFlow<PendingAppEntry?>(null)
    val pending: StateFlow<PendingAppEntry?> = _pending.asStateFlow()

    private var seq = 0L

    fun post(target: AppEntryTarget, forceNavigate: Boolean, voiceNoteId: String? = null) {
        _pending.value = PendingAppEntry(target, ++seq, forceNavigate, voiceNoteId)
    }

    fun consume() {
        _pending.value = null
    }
}
