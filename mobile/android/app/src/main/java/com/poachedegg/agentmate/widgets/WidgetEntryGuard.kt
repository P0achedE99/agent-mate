package com.poachedegg.agentmate.widgets

import android.content.Context
import android.content.SharedPreferences
import androidx.core.content.edit
import java.security.MessageDigest
import java.util.UUID

/**
 * 小组件入口的防伪 nonce（P3）：APP_ENTRY action 是公开字符串，任何前台应用
 * 都能构造同样的 intent 触发「自动开录 / 打开新建表单」这类带动作的入口。
 * 小组件的 PendingIntent 一律携带每安装一份的随机数（首次使用时生成并存入
 * 本地私有目录），MainActivity 校验不匹配就只当普通启动处理。
 * 快捷方式与磁贴不带动作，不携带也不校验 nonce。
 */
object WidgetEntryGuard {

    private val PREFS = WIDGET_PREFS_NAME
    private const val KEY_NONCE = "entry_nonce"

    /** 读取（首次生成并落盘）本安装的入口 nonce；生成路径加锁防并发双写 */
    fun nonce(context: Context): String = synchronized(this) {
        val prefs: SharedPreferences = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        return prefs.getString(KEY_NONCE, null) ?: run {
            val created = UUID.randomUUID().toString()
            prefs.edit { putString(KEY_NONCE, created) }
            created
        }
    }

    /** 校验入口 intent 携带的 nonce；未携带返回 false（带动作的入口必须携带） */
    fun isValid(context: Context, candidate: String?): Boolean = synchronized(this) {
        candidate != null && MessageDigest.isEqual(
            candidate.toByteArray(Charsets.UTF_8),
            nonce(context).toByteArray(Charsets.UTF_8),
        )
    }
}
