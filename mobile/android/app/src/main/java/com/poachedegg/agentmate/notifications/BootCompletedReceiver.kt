package com.poachedegg.agentmate.notifications

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import javax.inject.Inject

/**
 * 开机自启：AlarmManager 的闹钟不跨重启，开机后按本地快照重排提醒闹钟。
 * 快照只含任务 id / 标题 / 备注 / 提醒时间，不含其它用户数据。
 * goAsync 把接收器的存活时间撑到协程结束（系统给 10 秒窗口），防排程半途被杀。
 */
@AndroidEntryPoint
class BootCompletedReceiver : BroadcastReceiver() {

    @Inject
    lateinit var coordinator: ReminderAlarmCoordinator

    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action
        if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_LOCKED_BOOT_COMPLETED) return
        val pendingResult = goAsync()
        CoroutineScope(SupervisorJob() + Dispatchers.Default).launch {
            try {
                coordinator.rescheduleAfterBoot(System.currentTimeMillis())
            } finally {
                pendingResult.finish()
            }
        }
    }
}
