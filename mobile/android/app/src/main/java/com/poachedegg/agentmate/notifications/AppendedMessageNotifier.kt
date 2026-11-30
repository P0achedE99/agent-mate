package com.poachedegg.agentmate.notifications

import android.content.Context
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.AppNotification
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageOrigin
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.asSharedFlow
import javax.inject.Inject
import javax.inject.Singleton

/** 横幅 / 系统通知的类型标记与正文截断长度 */
private const val APPENDED_NOTIFICATION_TYPE = "message_appended"
private const val BODY_MAX = 80

/** 横幅 / 系统通知共用的数据装配（纯函数）：title 由调用方按来源解析好传入 */
internal fun appendedNotification(
    conversationId: String,
    message: ChatMessage,
    title: String,
): AppNotification = AppNotification(
    id = "appended-" + message.id,
    type = APPENDED_NOTIFICATION_TYPE,
    title = title,
    body = message.content.lineSequence().firstOrNull().orEmpty().take(BODY_MAX),
    data = mapOf(NotificationDataKeys.CONVERSATION_ID to conversationId),
    readAt = null,
    createdAt = message.createdAt.orEmpty(),
)

/**
 * 主动消息的标题文案资源按来源取（未知来源按系统兜底）；origin=task 与
 * 来源小标共用一套判定——task_confirm 卡显示「任务确认」，其余显示「任务汇报」。
 */
internal fun appendedTitleRes(origin: MessageOrigin, card: com.poachedegg.agentmate.model.MessageCard?): Int =
    com.poachedegg.agentmate.ui.chat.originBadgeRes(origin, card) ?: R.string.chat_origin_system

/**
 * 主动消息提示的抽象：AppViewModel 依赖它（便于 JVM 单测用桩替换），生产实现
 * 是 [AppendedMessageNotifier]（带 Context 取文案）。
 */
interface AppendedMessages {
    /** 待展示的横幅数据（NavGraph 收集后复用 InAppNotificationBanner 渲染） */
    val banners: SharedFlow<AppNotification>

    fun onAppended(conversationId: String, message: ChatMessage)
}

/**
 * 主动消息（`message.appended`）在「别的页面」时的提示壳：应用内横幅 +
 * reminder 来源的系统通知。分支判定与数据装配是纯函数
 * （decideAppendedDisplay / appendedNotification），本类只负责取文案与触发。
 */
@Singleton
class AppendedMessageNotifier @Inject constructor(
    @ApplicationContext private val context: Context,
    private val systemNotifier: SystemNotifier,
    private val visibleConversation: VisibleConversationHolder,
) : AppendedMessages {
    /** 待展示的横幅数据（NavGraph 收集后复用 InAppNotificationBanner 渲染） */
    private val _banners = MutableSharedFlow<AppNotification>(
        extraBufferCapacity = 8,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    override val banners: SharedFlow<AppNotification> = _banners.asSharedFlow()

    override fun onAppended(conversationId: String, message: ChatMessage) {
        val isViewing = visibleConversation.currentId == conversationId
        val decision = decideAppendedDisplay(isViewing, message.origin)
        if (decision.showBanner) {
            _banners.tryEmit(bannerNotification(conversationId, message))
        }
        if (decision.showSystemNotification) {
            systemNotifier.show(systemRequestFor(conversationId, message))
        }
    }

    /** 横幅 / 通知共用的数据装配：title 取来源名，body 用消息正文首行（截到 80 字） */
    internal fun bannerNotification(conversationId: String, message: ChatMessage): AppNotification =
        appendedNotification(conversationId, message, context.getString(appendedTitleRes(message.origin, message.card)))

    private fun systemRequestFor(conversationId: String, message: ChatMessage) =
        systemRequestOf(bannerNotification(conversationId, message))
            .copy(channelKind = appendedChannelKind(message.origin))
}
