package com.poachedegg.agentmate.widgets

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 小组件组件在 AndroidManifest 里的装配守卫（真读文件比对，防止改一处漏一处）：
 * - 三个 AppWidgetProvider 都要注册 APPWIDGET_UPDATE 与 widget 元数据；
 * - 待办列表的 RemoteViewsService 必须注册且带 BIND_REMOTEVIEWS 权限——
 *   漏注册时 launcher 绑定失败，列表恒为空且三态文案全被隐藏（P0 级缺陷）；
 * - 小组件相关 receiver / service 均不申请新的应用权限。
 */
class WidgetManifestGuardTest {

    @Test
    fun `待办列表的RemoteViewsService已注册且带BIND_REMOTEVIEWS权限`() {
        val manifest = readManifest()
        val serviceBlock = extractBlock(manifest, "<service", "WidgetTodoListService")
        assertTrue("WidgetTodoListService 未在 Manifest 注册", serviceBlock != null)
        assertTrue(
            "RemoteViewsService 必须 exported=true 才能被 launcher 绑定",
            serviceBlock!!.contains("android:exported=\"true\""),
        )
        assertTrue(
            "RemoteViewsService 必须声明 BIND_REMOTEVIEWS 权限",
            serviceBlock.contains("android.permission.BIND_REMOTEVIEWS"),
        )
    }

    @Test
    fun `三个小组件Provider都注册且带widget元数据`() {
        val manifest = readManifest()
        listOf(
            "WidgetAskAgentProvider" to "widget_ask_agent_info",
            "WidgetVoiceNoteProvider" to "widget_voice_note_info",
            "WidgetTodoProvider" to "widget_todo_info",
        ).forEach { (provider, info) ->
            val block = extractBlock(manifest, "<receiver", provider)
            assertTrue("$provider 未在 Manifest 注册", block != null)
            assertTrue("$provider 缺 APPWIDGET_UPDATE intent-filter", block!!.contains("android.appwidget.action.APPWIDGET_UPDATE"))
            assertTrue("$provider 缺 widget 元数据", block.contains(info))
        }
    }

    @Test
    fun `小组件装配不申请新权限`() {
        // uses-permission 只允许既有五个 + ACCESS_NETWORK_STATE（离线缓存的
        // 网络通断监听，2026-11-29 加）+ WRITE_EXTERNAL_STORAGE（长按保存到相册，
        // 2026-11-29 加；maxSdkVersion=28 封顶且运行时申请），小组件不得新增
        // （BIND_REMOTEVIEWS 是 service 的限定权限，不是 uses-permission）
        val manifest = readManifest()
        val permissions = Regex("<uses-permission[^>]*android:name=\"([^\"]+)\"")
            .findAll(manifest)
            .map { it.groupValues[1] }
            .toList()
        assertEquals(
            listOf(
                "android.permission.INTERNET",
                "android.permission.ACCESS_NETWORK_STATE",
                "android.permission.RECORD_AUDIO",
                "android.permission.WRITE_EXTERNAL_STORAGE",
                "android.permission.POST_NOTIFICATIONS",
                "android.permission.SCHEDULE_EXACT_ALARM",
                "android.permission.RECEIVE_BOOT_COMPLETED",
            ),
            permissions,
        )
    }

    // ---- 实现 ----

    private fun readManifest(): String {
        val root = sequenceOf(File("src/main/AndroidManifest.xml"), File("app/src/main/AndroidManifest.xml"))
            .firstOrNull { it.isFile }
            ?: error("找不到 AndroidManifest.xml")
        return root.readText()
    }

    /** 提取 Manifest 中 name 含 [nameFragment] 的元素块（自开标签到对应闭合标签） */
    private fun extractBlock(manifest: String, tag: String, nameFragment: String): String? {
        val closing = "</${tag.removePrefix("<")}>"
        var from = 0
        while (true) {
            val start = manifest.indexOf(tag, from)
            if (start < 0) return null
            // 元素可能是自闭和（<service ... />）也可能带子节点（<receiver>…</receiver>）：
            // 闭合标签属于本元素的前提是它出现在下一个同标签开标签之前
            val nextOpen = manifest.indexOf(tag, start + tag.length)
            val close = manifest.indexOf(closing, start)
            val end = if (close >= 0 && (nextOpen < 0 || close < nextOpen)) {
                close + closing.length
            } else {
                val selfClose = manifest.indexOf("/>", start)
                if (selfClose < 0) return null
                selfClose + 2
            }
            val block = manifest.substring(start, end)
            if (block.contains(nameFragment)) return block
            from = start + tag.length
        }
    }
}
