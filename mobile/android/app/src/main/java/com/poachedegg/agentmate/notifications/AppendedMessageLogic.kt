package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.model.MessageOrigin
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 主动消息（`message.appended`）的展示分支与渠道映射（纯函数，T1 主对话）：
 * 正在看的会话只把消息追加进消息流（由对话页自己处理），在别的页面时弹应用内
 * 横幅；reminder 来源同时发一条系统通知（messages 渠道，与助手消息同级）。
 */
data class AppendedDisplayDecision(
    val showBanner: Boolean,
    val showSystemNotification: Boolean,
)

/** 分支判定（纯函数）：isViewing = 该消息所属会话是否正被用户浏览 */
fun decideAppendedDisplay(isViewing: Boolean, origin: MessageOrigin): AppendedDisplayDecision =
    if (isViewing) {
        AppendedDisplayDecision(showBanner = false, showSystemNotification = false)
    } else {
        AppendedDisplayDecision(
            showBanner = true,
            // 只有到期提醒在横幅之外再发系统通知；自动化结果等靠横幅即可
            showSystemNotification = origin == MessageOrigin.REMINDER,
        )
    }

/** 主动消息的系统通知渠道：提醒 / 自动化 / 任务汇报走 messages，系统插行走 general */
fun appendedChannelKind(origin: MessageOrigin): NotificationChannelKind = when (origin) {
    MessageOrigin.SYSTEM -> NotificationChannelKind.GENERAL
    else -> NotificationChannelKind.MESSAGES
}

/** 当前正在浏览的会话 ID（对话页进入时登记、离开时清除）；null 表示不在任何会话页 */
@Singleton
class VisibleConversationHolder @Inject constructor() {
    @Volatile
    var currentId: String? = null
}
