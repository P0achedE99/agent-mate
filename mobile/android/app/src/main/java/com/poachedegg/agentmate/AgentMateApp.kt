package com.poachedegg.agentmate

import android.app.Application
import androidx.hilt.work.HiltWorkerFactory
import androidx.work.Configuration
import com.poachedegg.agentmate.notifications.NotificationChannels
import dagger.hilt.android.HiltAndroidApp
import javax.inject.Inject

/** 应用入口：Hilt 根 + WorkManager 装配（后台任务本阶段仅接依赖） */
@HiltAndroidApp
class AgentMateApp : Application(), Configuration.Provider {

    @Inject
    lateinit var workerFactory: HiltWorkerFactory

    /** 注入即启动同步事件写穿收集器：同步事件从登录起就流动，不等对话页创建仓库 */
    @Inject
    lateinit var syncEventCacheRecorder: com.poachedegg.agentmate.data.local.cache.SyncEventCacheRecorder

    /** 注入即启动媒体补登记扫描：服务端媒体只留 7 天，启动后尽快补存没赶上的 */
    @Inject
    lateinit var mediaStartupScanner: com.poachedegg.agentmate.data.media.MediaStartupScanner

    override val workManagerConfiguration: Configuration
        get() = Configuration.Builder()
            .setWorkerFactory(workerFactory)
            .build()

    override fun onCreate() {
        super.onCreate()
        // 数据层兜底文案随资源本地化（数据层没有 Context，启动时注入一次）
        com.poachedegg.agentmate.data.remote.FallbackText.requestFailed =
            getString(com.poachedegg.agentmate.R.string.error_request_failed)
        com.poachedegg.agentmate.data.remote.FallbackText.networkUnreachable =
            getString(com.poachedegg.agentmate.R.string.error_network_unreachable)
        // 通知渠道（N7）：启动时创建，幂等；接收器 / Worker 独立进程路径下也依赖渠道已存在
        NotificationChannels.ensureCreated(this)
        // 公式渲染的离屏 WebView 渲染器只需 app context，幂等注入一次（首次渲染
        // 公式时惰性建 WebView，不用公式就零开销）
        com.poachedegg.agentmate.ui.components.KaTeXMathRenderer.ensureInstalled(this)
    }
}
