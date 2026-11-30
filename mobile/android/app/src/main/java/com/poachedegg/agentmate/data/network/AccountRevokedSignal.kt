package com.poachedegg.agentmate.data.network

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 全局「账号已注销」信号（15201）：任意受保护接口返回 403/15201 时由拦截器
 * 置位，应用层据此清空本地登录态并回到登录页，不再重试。放在拦截器而不是各
 * 调用点，与强制改密信号同理：注销可能发生在任意接口上，逐点判断既漏也重复。
 * 必须在登录成功时复位（[clear]）：信号持有者是 Activity 级的应用壳，同一
 * 进程里换账号登录后不复位会把新账号立刻登出。
 */
@Singleton
class AccountRevokedSignal @Inject constructor() {

    private val _triggered = MutableStateFlow(false)

    /** true 表示当前账号已被注销，界面应清空本地登录态并回登录页 */
    val triggered: StateFlow<Boolean> = _triggered.asStateFlow()

    fun trigger() {
        _triggered.value = true
    }

    /** 登录成功（含换账号重新登录）后复位，新账号不受旧信号的牵连 */
    fun clear() {
        _triggered.value = false
    }
}
