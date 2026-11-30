package com.poachedegg.agentmate.widgets

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 待办小组件行点击分发的结构性守卫（第四轮 B1/B2 的最终形态）：
 * - 集合（ListView）条目视图上不支持 setOnClickPendingIntent（框架硬规则，
 *   应用时被丢弃并打 RemoteViews 警告）——「勾选完成」与「打开待办页」两个
 *   动作都必须走行模板（setPendingIntentTemplate）+ 条目 fillIn；
 * - 模板落点是不显示界面的中转 Activity（透明、不进栈、不留历史），由它
 *   分发动词：open 转 MainActivity，complete 交刷新器自己的作用域；
 * - @AndroidEntryPoint 的 Provider 不得重写 onReceive（Hilt 生成的基类在
 *   onReceive 里完成 inject() 并分发系统动作，子类重写且不先调 super 会
 *   绕过注入，勾选/刷新被静默吞掉——B1 的教训）。
 * JVM 单测到不了 BroadcastReceiver / RemoteViews 的运行时分发，也不引入
 * Robolectric——这里用「反射查类层次与成员 + 读源码/清单查关键调用」固化。
 */
class WidgetBroadcastDispatchGuardTest {

    // ---- B1（最终形态）：Provider 不重写 onReceive ----

    @Test
    fun `Provider不重写onReceive_注入包装层不被绕过`() {
        val declared = WidgetTodoProvider::class.java.declaredMethods.any { it.name == "onReceive" }
        assertTrue(
            "Provider 不应重写 onReceive：Hilt 生成的基类在 onReceive 里完成 inject() 并分发" +
                "系统动作；子类重写（且不先调 super）会绕过注入，广播被静默吞掉（B1）",
            !declared,
        )
        val sup = WidgetTodoProvider::class.java.superclass
        assertTrue(
            "WidgetTodoProvider 的父类应为 Hilt 生成的基类，实际 ${sup?.name}",
            sup?.simpleName?.startsWith("Hilt_") == true,
        )
    }

    // ---- 集合条目点击的硬规则 ----

    @Test
    fun `集合条目上没有setOnClickPendingIntent`() {
        val source = listServiceSource()
        assertFalse(
            "集合（ListView）条目视图上不支持 setOnClickPendingIntent：框架应用时会丢弃" +
                "并打 RemoteViews 警告，点击没有任何效果（第四轮 MuMu 实测）",
            source.contains("setOnClickPendingIntent("),
        )
    }

    @Test
    fun `勾选与打开都走行fillIn`() {
        val source = listServiceSource()
        assertEquals(
            "两个点击目标（勾选框 / 条目文字）都应各有一条 setOnClickFillInIntent",
            2,
            source.split("setOnClickFillInIntent(").size - 1,
        )
        assertTrue("勾选框 fillIn 缺目标视图", source.contains("R.id.widget_todo_item_check_target"))
        assertTrue("勾选 fillIn 缺动词", source.contains("WidgetTodoRefresher.VERB_COMPLETE"))
        assertTrue("打开 fillIn 缺目标视图", source.contains("R.id.widget_todo_item_open_target"))
        assertTrue("打开 fillIn 缺动词", source.contains("WidgetTodoRefresher.VERB_OPEN"))
        assertTrue("fillIn 应带任务 id", source.contains("WidgetTodoRefresher.EXTRA_TASK_ID"))
    }

    @Test
    fun `行模板指向中转Activity且可填充fillIn`() {
        val source = refresherSource()
        assertTrue("行模板应指向中转 Activity", source.contains("Intent(context, WidgetTodoActionActivity::class.java)"))
        assertTrue(
            "模板要合并条目的 fillIn extras，必须 FLAG_MUTABLE",
            source.contains("PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_MUTABLE"),
        )
        assertTrue("模板 base intent 应携带防伪 nonce", source.contains("APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context)"))
        assertTrue("应声明勾选动词常量", source.contains("const val VERB_COMPLETE"))
    }

    // ---- 中转 Activity 的落地 ----

    @Test
    fun `中转Activity已按清单要求注册`() {
        val manifest = readManifest()
        val block = extractActivityBlock(manifest, "WidgetTodoActionActivity")
        assertTrue("中转 Activity 未在 Manifest 注册", block != null)
        block?.let {
            assertTrue("中转 Activity 不应导出", it.contains("android:exported=\"false\""))
            assertTrue("应为透明无标题主题", it.contains("Theme.Translucent.NoTitleBar"))
            assertTrue("应不进最近任务", it.contains("android:excludeFromRecents=\"true\""))
            assertTrue("应不留历史（不保存状态）", it.contains("android:noHistory=\"true\""))
            assertTrue("应独立于主任务栈", it.contains("android:taskAffinity=\"\""))
        }
    }

    @Test
    fun `中转Activity按安全与生命周期要求实现`() {
        val source = actionActivitySource()
        assertTrue("应校验防伪 nonce", source.contains("WidgetEntryGuard.isValid"))
        assertTrue("勾选动作应交给刷新器自己的作用域（finish() 不取消它）", source.contains("refresher.completeInBackground"))
        assertTrue("打开动作应启动 MainActivity（APP_ENTRY 统一口径）", source.contains("startActivity"))
        assertTrue("无论哪个分支都应立即 finish", source.contains("finish()"))
    }

    // ---- 带动作入口的 nonce 携带（防伪） ----

    @Test
    fun `所有带动作的入口PendingIntent都携带nonce`() {
        // 问智能体（提问 / 推荐问题）、速记（自动录音）、待办（占位 / 新建 / 行模板）
        assertTrue(askAgentSource().contains("APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context)"))
        assertTrue(voiceNoteSource().contains("APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context)"))
        assertTrue(
            "刷新器里应至少有两处 nonce 携带（占位/新建 + 行模板）",
            refresherSource().windowTokenCount() >= 2,
        )
    }

    // ---- 实现 ----

    private fun readMainSource(relativePath: String): String {
        val root = sequenceOf(File("src/main/java"), File("app/src/main/java"))
            .firstOrNull { it.isDirectory } ?: File("src/main/java")
        val file = File(root, relativePath)
        assertTrue("找不到源文件：${file.absolutePath}", file.isFile)
        return file.readText()
    }

    private fun readManifest(): String {
        val root = sequenceOf(File("src/main/AndroidManifest.xml"), File("app/src/main/AndroidManifest.xml"))
            .firstOrNull { it.isFile } ?: File("src/main/AndroidManifest.xml")
        assertTrue("找不到 AndroidManifest.xml", root.isFile)
        return root.readText()
    }

    private fun listServiceSource() =
        readMainSource("com/poachedegg/agentmate/widgets/WidgetTodoListService.kt")

    private fun refresherSource() =
        readMainSource("com/poachedegg/agentmate/widgets/WidgetTodoRefresher.kt")

    private fun askAgentSource() =
        readMainSource("com/poachedegg/agentmate/widgets/WidgetAskAgentProvider.kt")

    private fun voiceNoteSource() =
        readMainSource("com/poachedegg/agentmate/widgets/WidgetVoiceNoteProvider.kt")

    private fun actionActivitySource() =
        readMainSource("com/poachedegg/agentmate/widgets/WidgetTodoActionActivity.kt")

    private fun String.windowTokenCount(): Int = split("APP_ENTRY_EXTRA_NONCE, WidgetEntryGuard.nonce(context)")
        .size - 1

    /** 提取 Manifest 中 name 含 [nameFragment] 的元素块（自开标签到对应闭合标签） */
    private fun extractActivityBlock(manifest: String, nameFragment: String): String? {
        val tag = "<activity"
        val closing = "</activity>"
        var from = 0
        while (true) {
            val start = manifest.indexOf(tag, from)
            if (start < 0) return null
            // 元素可能是自闭和（<activity ... />）也可能带子节点；闭合标签属于
            // 本元素的前提是它出现在下一个同标签开标签之前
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
