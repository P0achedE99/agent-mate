package com.poachedegg.agentmate.data.sync

import javax.inject.Qualifier

/** 标记同步通道管理器专用协程作用域，与界面作用域隔离 */
@Qualifier
@Retention(AnnotationRetention.BINARY)
annotation class SyncScope
