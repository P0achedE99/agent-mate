package com.poachedegg.agentmate.ui.chat

import javax.inject.Inject
import javax.inject.Singleton

/**
 * 会话草稿的进程内缓存（按会话 id，模式与 VisibleConversationHolder 一致）：
 * 对话页被顶级页切换 / 入口导航销毁重建（popUpTo 主对话引导）后，重建的页面
 * 在 init 里恢复草稿——「不覆盖用户正在输入的内容」在页面重建后依然成立。
 * 进程内即可：草稿不是需要跨进程死亡的数据（重启后丢失可接受，与分享暂存同口径）。
 */
@Singleton
class ChatDraftMemory @Inject constructor() {
    private val drafts = mutableMapOf<String, String>()

    /** 读会话草稿；没有缓存（新会话 / 已发送清空）时为空串 */
    fun read(sessionId: String): String = drafts[sessionId].orEmpty()

    /** 写会话草稿；空串即清除（发送后不留空条目） */
    fun write(sessionId: String, draft: String) {
        if (draft.isEmpty()) drafts.remove(sessionId) else drafts[sessionId] = draft
    }

    /** 登出换账号时清空，不跨账号复用 */
    fun clearAll() {
        drafts.clear()
    }
}
