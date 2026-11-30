package com.poachedegg.agentmate.notifications

import javax.inject.Inject
import javax.inject.Singleton

/** 应用前台 / 后台判定：MainActivity 的 onResume / onPause 维护（单 Activity 应用等价） */
@Singleton
class ForegroundTracker @Inject constructor() {
    @Volatile
    var isForeground: Boolean = false
}
