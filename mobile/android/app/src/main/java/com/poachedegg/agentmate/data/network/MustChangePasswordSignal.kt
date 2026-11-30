package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 全局「待改密码」信号：任意受保护接口（含 SSE 流）返回 403/11109 时由
 * 拦截器置位，应用层据此进入强制改密流程；改密成功后复位。
 * 放在拦截器而不是各调用点，是因为强制改密期间所有接口都会被拦，
 * 逐点判断既漏也重复。
 */
@Singleton
class MustChangePasswordSignal @Inject constructor() {

    private val _triggered = MutableStateFlow(false)

    /** true 表示当前账号处于强制改密状态，界面应跳到强制改密页 */
    val triggered: StateFlow<Boolean> = _triggered.asStateFlow()

    fun trigger() {
        _triggered.value = true
    }

    /** 改密成功（或重新登录的账号不再受限）后复位 */
    fun clear() {
        _triggered.value = false
    }
}
