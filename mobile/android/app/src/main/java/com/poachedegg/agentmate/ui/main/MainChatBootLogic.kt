package com.poachedegg.agentmate.ui.main

/**
 * 主对话启动引导的状态机（纯逻辑，无 Android 依赖，JVM 单测固化）。
 * 打开应用直接进主对话：取或建期间显示启动态，失败给重试界面，不卡白屏。
 */

/** 引导阶段 */
sealed interface MainBootPhase {
    /** 取或建进行中（启动态） */
    data object Loading : MainBootPhase

    /** 拿到主对话，携带会话 id（由界面导航进对话页） */
    data class Ready(val conversationId: String) : MainBootPhase

    /** 取或建失败：显示重试界面 */
    data class Retry(val message: String?) : MainBootPhase
}

/** 引导事件 */
sealed interface MainBootEvent {
    /** 开始一次取或建（首次进入或点重试） */
    data object Start : MainBootEvent

    /** 取或建成功 */
    data class Succeed(val conversationId: String) : MainBootEvent

    /** 取或建失败 */
    data class Fail(val message: String?) : MainBootEvent
}

/**
 * 状态转移（纯函数）：Loading 里成功落 Ready、失败落 Retry；
 * Retry 只有再 Start 才回到 Loading；Ready 是终点，重复事件不回退
 * （返回栈回到引导页时直接复用结果，不重新请求）。
 */
fun reduceMainBoot(current: MainBootPhase, event: MainBootEvent): MainBootPhase {
    if (current is MainBootPhase.Ready) return current
    return when (event) {
        MainBootEvent.Start -> MainBootPhase.Loading
        is MainBootEvent.Succeed -> MainBootPhase.Ready(event.conversationId)
        is MainBootEvent.Fail -> MainBootPhase.Retry(event.message)
    }
}
