package com.poachedegg.agentmate.entrypoints

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 快捷方式 / 磁贴的 ID → 落点映射、未知 ID 的兜底，
 * 与入口落点队列的入队消费流转；shortcuts.xml 与常量的一致性真的读文件比对。
 */
class AppEntryTargetsTest {

    @Test
    fun `三个快捷方式ID映射到对应落点`() {
        assertEquals(AppEntryTarget.MAIN_CHAT, appEntryTargetFor(APP_ENTRY_ID_MAIN_CHAT))
        assertEquals(AppEntryTarget.VOICE_NOTE_RECORD, appEntryTargetFor(APP_ENTRY_ID_VOICE_NOTE))
        assertEquals(AppEntryTarget.TODO, appEntryTargetFor(APP_ENTRY_ID_TODO))
    }

    @Test
    fun `未知ID兜底为null按普通启动处理`() {
        assertNull(appEntryTargetFor("bogus"))
        assertNull(appEntryTargetFor(""))
        assertNull(appEntryTargetFor(null))
    }

    @Test
    fun `常量与shortcuts_xml的约定一致`() {
        // shortcuts.xml 里写的字面量必须与这里一致，避免改一处漏一处
        assertEquals("com.poachedegg.agentmate.action.APP_ENTRY", APP_ENTRY_ACTION)
        assertEquals("com.poachedegg.agentmate.extra.APP_ENTRY_ID", APP_ENTRY_EXTRA_ID)
        assertEquals("main_chat", APP_ENTRY_ID_MAIN_CHAT)
        assertEquals("voice_note", APP_ENTRY_ID_VOICE_NOTE)
        assertEquals("todo", APP_ENTRY_ID_TODO)
    }

    @Test
    fun `shortcuts_xml真实文件与常量一致`() {
        // 单测工作目录是模块目录；万一不是，退一步按仓库根的相对路径找
        val root = sequenceOf(File("src/main/res/xml"), File("app/src/main/res/xml"))
            .firstOrNull { it.isDirectory } ?: File("src/main/res/xml")
        val file = File(root, "shortcuts.xml")
        assertTrue("找不到 shortcuts.xml：${file.absolutePath}", file.isFile)
        val xml = file.readText()

        // 三个快捷方式，id 集合与常量一致（集合比对，不锁文件里的书写顺序）
        val ids = Regex("android:shortcutId=\"([^\"]+)\"").findAll(xml).map { it.groupValues[1] }.toList()
        assertEquals(
            listOf(APP_ENTRY_ID_MAIN_CHAT, APP_ENTRY_ID_VOICE_NOTE, APP_ENTRY_ID_TODO).sorted(),
            ids.sorted(),
        )

        // 每个 intent 都走同一个 APP_ENTRY action
        val actions = Regex("android:action=\"([^\"]+)\"").findAll(xml).map { it.groupValues[1] }.toList()
        assertEquals(listOf(APP_ENTRY_ACTION, APP_ENTRY_ACTION, APP_ENTRY_ACTION), actions)

        // 每个 intent 都带 APP_ENTRY_ID extra，取值逐一对应三个 id
        assertEquals(3, occurrences(xml, "android:name=\"$APP_ENTRY_EXTRA_ID\""))
        listOf(APP_ENTRY_ID_MAIN_CHAT, APP_ENTRY_ID_VOICE_NOTE, APP_ENTRY_ID_TODO).forEach { id ->
            assertTrue("缺少 extra 取值 $id：$xml", xml.contains("android:value=\"$id\""))
        }

        // 图标复用应用图标（不新增位图），标签走资源而非写死文案
        assertEquals(3, occurrences(xml, "android:icon=\"@mipmap/ic_launcher\""))
        assertEquals(3, occurrences(xml, "android:shortcutShortLabel=\"@string/"))
        assertEquals(3, occurrences(xml, "android:shortcutLongLabel=\"@string/"))
    }

    /** 子串出现次数 */
    private fun occurrences(haystack: String, needle: String): Int =
        Regex(Regex.escape(needle)).findAll(haystack).count()

    @Test
    fun `落点入队后消费`() {
        val bus = AppEntryBus()
        assertNull(bus.pending.value)
        bus.post(AppEntryTarget.VOICE_NOTE_RECORD, forceNavigate = true)
        assertEquals(AppEntryTarget.VOICE_NOTE_RECORD, bus.pending.value?.target)
        assertEquals(true, bus.pending.value?.forceNavigate)
        bus.consume()
        assertNull(bus.pending.value)
    }

    @Test
    fun `同一落点连续触发两次靠序号区分`() {
        val bus = AppEntryBus()
        bus.post(AppEntryTarget.TODO, forceNavigate = true)
        bus.post(AppEntryTarget.TODO, forceNavigate = true)
        assertEquals(2L, bus.pending.value?.seq)
    }

    @Test
    fun `分享的随行落点不带强制导航标记`() {
        val bus = AppEntryBus()
        bus.post(AppEntryTarget.MAIN_CHAT, forceNavigate = false)
        assertEquals(false, bus.pending.value?.forceNavigate)
    }
}
