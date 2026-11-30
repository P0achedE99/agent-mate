package com.poachedegg.agentmate.ui.voicenote

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 速记录音页的「离开需确认」标记（进程内单例，模式与 VisibleConversationHolder
 * 一致）：录音 / 上传进行中、以及上传失败（录音保留可重试）时为 true。
 * 入口导航（快捷方式 / 磁贴 / 分享落点）据此不把录音页弹走，
 * 避免直接 pop 丢掉正在录或还没传完的速记。
 */
@Singleton
class VoiceNoteRecordLeaveGuard @Inject constructor() {

    /** Compose 侧观察用（导航根按它启停抽屉手势，避免录音中滑动手势拉开抽屉绕过确认） */
    private val _guarded = MutableStateFlow(false)

    val guardedFlow: StateFlow<Boolean> = _guarded.asStateFlow()

    @Volatile
    var guarded: Boolean = false
        set(value) {
            field = value
            _guarded.value = value
        }
}
