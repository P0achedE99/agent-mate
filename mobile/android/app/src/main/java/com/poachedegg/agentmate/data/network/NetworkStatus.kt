package com.poachedegg.agentmate.data.network

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 网络通断的单一事实来源：离线缓存的提示条、输入禁用与重连刷新都以它为准。
 * 接口化的原因：界面与 ViewModel 只认布尔状态；系统回调实现留在单例实现类，
 * JVM 单测注入固定取值的假实现（仓库无 Robolectric，不碰真实系统服务）。
 */
interface NetworkStatus {

    /** 当前是否在线；启动时先按系统活动网络给初值，之后随回调翻转 */
    val isOnline: StateFlow<Boolean>
}

/** 恒在线的固定实现：既有单测的手工构造默认值（离线路径另有专属测试） */
object AlwaysOnlineNetworkStatus : NetworkStatus {
    private val _isOnline = MutableStateFlow(true)
    override val isOnline: StateFlow<Boolean> = _isOnline
}

/**
 * ConnectivityManager.NetworkCallback 实现。用「可用网络集合」而不是单布尔
 * 跟踪：Wi-Fi 与蜂窝同时可用时，切换瞬间的 onAvailable（新网络）可能先于
 * onLost（旧网络）到达，集合口径下状态不会抖成假离线。
 */
@Singleton
class ConnectivityNetworkStatus @Inject constructor(
    @ApplicationContext private val context: Context,
) : NetworkStatus {

    private val manager = context.getSystemService(ConnectivityManager::class.java)

    private val _isOnline = MutableStateFlow(initialOnline())
    override val isOnline: StateFlow<Boolean> = _isOnline.asStateFlow()

    /** 当前回调命中的可用网络；只在 ConnectivityThread 上回调，访问用它自己的锁 */
    private val availableNetworks = mutableSetOf<Network>()

    private val callback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            synchronized(availableNetworks) {
                availableNetworks.add(network)
                publish()
            }
        }

        override fun onLost(network: Network) {
            synchronized(availableNetworks) {
                availableNetworks.remove(network)
                publish()
            }
        }
    }

    init {
        // 应用进程单例常驻：注册一次，随进程存活，无需反注册
        runCatching {
            manager?.registerNetworkCallback(
                NetworkRequest.Builder()
                    .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    .build(),
                callback,
            )
        }
    }

    /** 集合口径发布：只在翻转时 set，避免订阅端收到重复值 */
    private fun publish() {
        val online = synchronized(availableNetworks) { availableNetworks.isNotEmpty() }
        _isOnline.value = online
    }

    /** 初值按系统活动网络判断（有活动网络且带 INTERNET 能力即视为在线） */
    private fun initialOnline(): Boolean = runCatching {
        val network = manager?.activeNetwork ?: return@runCatching false
        val capabilities = manager.getNetworkCapabilities(network) ?: return@runCatching false
        capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
    }.getOrDefault(false)
}
