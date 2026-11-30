package com.poachedegg.agentmate.entrypoints

import android.annotation.SuppressLint
import android.app.PendingIntent
import android.content.Intent
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import com.poachedegg.agentmate.MainActivity

/**
 * 「问智能体」快捷设置磁贴：点一下进主对话。是否把磁贴加进下拉快捷面板由
 * 用户在系统里添加，应用内不引导、不强制。它是「点一下进入」的按钮而不是
 * 开关：监听期间置为 INACTIVE（灰色按钮态），不维护任何开关状态。
 *
 * TileService 需 API 24+，静态快捷方式需 API 25+，工程 minSdk 26 都已覆盖，
 * 低版本系统不会展示这些入口，无需额外守卫。
 */
class AskAgentTileService : TileService() {

    override fun onStartListening() {
        val tile = qsTile ?: return
        tile.state = Tile.STATE_INACTIVE
        tile.updateTile()
    }

    @SuppressLint("StartActivityAndCollapseDeprecated")
    override fun onClick() {
        // 复用快捷方式的入口协议（APP_ENTRY action + id）：
        // main_chat 落点即主对话，冷热启动都与快捷方式同一套换算
        val intent = Intent(this, MainActivity::class.java).apply {
            action = APP_ENTRY_ACTION
            putExtra(APP_ENTRY_EXTRA_ID, APP_ENTRY_ID_MAIN_CHAT)
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            // Android 14 起只收 PendingIntent 重载（Intent 重载已废弃）：
            // 磁贴是系统允许的后台启动豁免通道，无需额外权限
            val pendingIntent = PendingIntent.getActivity(
                this,
                0,
                intent,
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )
            startActivityAndCollapse(pendingIntent)
        } else {
            // API 33 及以下只有 Intent 重载（平台在 14+ 才会拒绝它，此处版本已挡住）
            @Suppress("DEPRECATION")
            startActivityAndCollapse(intent)
        }
    }
}
