package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.data.repository.VoiceNoteRepositoryImpl
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.LocalDateTime
import java.time.ZoneId

/**
 * 「口述速记」小组件纯逻辑与缓存写入测试：
 * - 尺寸 → 排版档位（1×1 / 2×1 / 2×2）与条形档副标题显隐
 * - 「最近一条速记」线格式往返与损坏容错
 * - 创建时间 → 相对时间分档（含跨时区与跨年）
 * - 真实 [WidgetVoiceNoteCacheCore]：命中才更新/清除、删非缓存条目不清空、
 *   内容未变不落盘不重绘（串行化路径）
 * - VoiceNoteRepositoryImpl 在无筛选首页列表、新建、更新、删除时同步更新缓存
 */
class WidgetVoiceNoteLogicTest {

    private val zone = ZoneId.of("Asia/Shanghai")
    private val now = LocalDateTime.of(2026, 11, 30, 14, 30)

    @Test
    fun `按小组件宽高选择速记排版档位`() {
        // 拿不到尺寸按默认 2×1 处理
        assertEquals(VoiceNoteTier.BAR, voiceNoteTier(0, 0))
        // 图标档 < 146dp：1×1、MuMu 1 列（约 125–135dp）都走单圆形按钮——
        // 文字区宽 = 组件宽 − 90dp，低于 146dp 中文标题放不下，截成「口…」不如只给按钮
        assertEquals(VoiceNoteTier.ICON, voiceNoteTier(73, 73))
        assertEquals(VoiceNoteTier.ICON, voiceNoteTier(80, 160))
        assertEquals(VoiceNoteTier.ICON, voiceNoteTier(110, 40))
        assertEquals(VoiceNoteTier.ICON, voiceNoteTier(125, 111))
        assertEquals(VoiceNoteTier.ICON, voiceNoteTier(145, 75))
        // 条形档 ≥ 146dp 宽且 < 163dp 高
        assertEquals(VoiceNoteTier.BAR, voiceNoteTier(146, 75))
        assertEquals(VoiceNoteTier.BAR, voiceNoteTier(150, 162))
        // 卡片档 ≥ 163dp 高（否则 64dp 圆钮被裁）
        assertEquals(VoiceNoteTier.CARD, voiceNoteTier(150, 163))
        assertEquals(VoiceNoteTier.CARD, voiceNoteTier(270, 222))
    }

    @Test
    fun `条形档副标题按宽度显隐`() {
        // 拿不到宽度按默认 2×1 处理（显示）
        assertTrue(voiceNoteShowsSubtitle(0))
        assertTrue(voiceNoteShowsSubtitle(-1))
        // 176dp 以下只保标题，避免副标题「点一下开始录音」被截成「点一…」
        assertFalse(voiceNoteShowsSubtitle(175))
        assertTrue(voiceNoteShowsSubtitle(176))
        assertTrue(voiceNoteShowsSubtitle(270))
    }

    @Test
    fun `真实缓存核心_命中才更新清除且未变不重绘`() {
        val mc = MemoryCore(null)
        val note = WidgetLastVoiceNote("vn-1", "晨会要点", "2026-11-30T01:00:00Z")
        // 空缓存写入：落盘 + 重绘一次
        mc.core.write(note)
        assertEquals(note, mc.core.readSync())
        assertEquals(1, mc.changes)

        // 内容未变的写入（首页每次刷新都会写最近一条）：不落盘、不重绘
        mc.core.write(note)
        assertEquals(1, mc.changes)

        // 命中同 id 的更新：落盘 + 重绘；内容也未变时跳过
        mc.core.updateIfMatches(WidgetLastVoiceNote("vn-1", "晨会要点（改）", note.createdAt))
        assertEquals("晨会要点（改）", mc.core.readSync()?.title)
        assertEquals(2, mc.changes)
        mc.core.updateIfMatches(WidgetLastVoiceNote("vn-1", "晨会要点（改）", note.createdAt))
        assertEquals(2, mc.changes)

        // 非缓存条目的更新与删除都不动缓存、不重绘
        mc.core.updateIfMatches(WidgetLastVoiceNote("vn-old", "旧条改名", note.createdAt))
        mc.core.clearIfMatches("vn-old")
        assertEquals("晨会要点（改）", mc.core.readSync()?.title)
        assertEquals(2, mc.changes)

        // 删除缓存那条：清空（不回落上一条，等下次首页刷新写回新的最近一条）+ 重绘；
        // 重复清空跳过；整清（登出）有内容才落盘重绘
        mc.core.clearIfMatches("vn-1")
        assertNull(mc.core.readSync())
        assertEquals(3, mc.changes)
        mc.core.clearIfMatches("vn-1")
        assertEquals(3, mc.changes)
        mc.core.write(note)
        assertEquals(4, mc.changes)
        mc.core.clear()
        assertNull(mc.core.readSync())
        assertEquals(5, mc.changes)
        mc.core.clear()
        assertEquals(5, mc.changes)
    }

    @Test
    fun `真实缓存核心_损坏落盘内容按空处理且可被覆盖`() {
        val mc = MemoryCore("broken-json")
        assertNull(mc.core.readSync())
        val note = WidgetLastVoiceNote("vn-2", "新", "2026-11-30T02:00:00Z")
        mc.core.write(note)
        assertEquals(note, mc.core.readSync())
        assertEquals(1, mc.changes)
    }

    /**
     * 内存落盘的真实 [WidgetVoiceNoteCacheCore]：backing 充当偏好文件，
     * changes 充当重绘（onChanged）计数桩——覆盖匹配 / 跳过重绘的真实路径。
     */
    private class MemoryCore(initial: String?) {
        val backing = arrayOf(initial)
        var changes = 0
        val core = WidgetVoiceNoteCacheCore(
            readFromPrefs = { backing[0] },
            writeToPrefs = { value -> backing[0] = value },
            onChanged = { changes++ },
        )
    }

    @Test
    fun `最近一条速记线格式往返与损坏容错`() {
        val note = WidgetLastVoiceNote(
            id = "vn-1",
            title = "周一晨会要点",
            createdAt = "2026-11-30T09:00:00+08:00",
        )
        assertEquals(note, WidgetLastVoiceNoteCodec.decode(WidgetLastVoiceNoteCodec.encode(note)))
        assertNull(WidgetLastVoiceNoteCodec.decode(null))
        assertNull(WidgetLastVoiceNoteCodec.decode(""))
        assertNull(WidgetLastVoiceNoteCodec.decode("not-json"))
        // 空 id 视为无效，避免跳详情页传空参
        assertNull(
            WidgetLastVoiceNoteCodec.decode("""{"id":"","title":"x","createdAt":"2026-11-30T09:00:00Z"}"""),
        )
    }

    @Test
    fun `相对时间分档覆盖刚刚分钟小时昨天多天与日期`() {
        assertEquals(WidgetRelativeTime.JustNow, relativeTimeOf("2026-11-30T14:29:40+08:00", now, zone))
        assertEquals(WidgetRelativeTime.JustNow, relativeTimeOf("2026-11-30T15:00:00+08:00", now, zone))
        assertEquals(WidgetRelativeTime.MinutesAgo(15), relativeTimeOf("2026-11-30T14:15:00+08:00", now, zone))
        assertEquals(WidgetRelativeTime.HoursAgo(3), relativeTimeOf("2026-11-30T11:20:00+08:00", now, zone))
        assertEquals(WidgetRelativeTime.Yesterday, relativeTimeOf("2026-11-29T20:00:00+08:00", now, zone))
        assertEquals(WidgetRelativeTime.DaysAgo(4), relativeTimeOf("2026-11-26T10:00:00+08:00", now, zone))
        assertEquals(WidgetRelativeTime.DateText("11/10"), relativeTimeOf("2026-11-10T10:00:00+08:00", now, zone))
        assertEquals(WidgetRelativeTime.DateText("2025/12/31"), relativeTimeOf("2025-12-31T10:00:00+08:00", now, zone))
        // UTC 06:00 = 上海 14:00 → 30 分钟前
        assertEquals(WidgetRelativeTime.MinutesAgo(30), relativeTimeOf("2026-11-30T06:00:00Z", now, zone))
        assertNull(relativeTimeOf(null, now, zone))
        assertNull(relativeTimeOf("bad-time", now, zone))
    }

    @Test
    fun `速记仓库刷新与新建保存时写入最近一条速记缓存`() = runBlocking {
        val server = MockWebServer()
        server.start()
        try {
            val mc = MemoryCore(null)
            val repo = VoiceNoteRepositoryImpl(
                voiceNoteApi = TestRetrofit.voiceNoteApi(server.url("/api/v1/").toString()),
                fileApi = TestRetrofit.fileApi(server.url("/api/v1/").toString()),
                json = TestRetrofit.json,
                widgetVoiceNoteCache = mc.core,
            )

            // 无筛选第 1 页成功 → 写入第一条；同内容再次刷新不重复重绘
            server.enqueue(ok("""{"list":[${noteJson("n-1", "第一条")}],"total":1,"page":1,"page_size":20}"""))
            repo.listNotes(page = 1, pageSize = 20).getOrThrow()
            assertEquals("n-1", mc.core.readSync()?.id)
            assertEquals("第一条", mc.core.readSync()?.title)
            assertEquals(1, mc.changes)

            server.enqueue(ok("""{"list":[${noteJson("n-1", "第一条")}],"total":1,"page":1,"page_size":20}"""))
            repo.listNotes(page = 1, pageSize = 20).getOrThrow()
            assertEquals(1, mc.changes)

            // 带搜索词或第 2 页不覆盖缓存
            server.enqueue(ok("""{"list":[${noteJson("n-old", "搜索结果")}],"total":1,"page":1,"page_size":20}"""))
            repo.listNotes(q = "旧", page = 1, pageSize = 20).getOrThrow()
            assertEquals("n-1", mc.core.readSync()?.id)

            server.enqueue(ok("""{"list":[${noteJson("n-p2", "第二页")}],"total":2,"page":2,"page_size":20}"""))
            repo.listNotes(page = 2, pageSize = 20).getOrThrow()
            assertEquals("n-1", mc.core.readSync()?.id)

            // 新建录音速记成功 → 覆盖缓存
            server.enqueue(ok(noteJson("n-2", "新录音")))
            repo.createNote(listOf(VoiceNoteSegmentPayload("f-1", 3000))).getOrThrow()
            assertEquals("n-2", mc.core.readSync()?.id)

            // 新建文字速记成功 → 覆盖缓存
            server.enqueue(ok(noteJson("n-3", "新文字")))
            repo.createTextNote(text = "一段文字", title = "新文字").getOrThrow()
            assertEquals("n-3", mc.core.readSync()?.id)

            // 修改同条速记标题 → 更新缓存；修改旧速记不顶掉最新
            server.enqueue(ok(noteJson("n-3", "改后标题")))
            repo.updateNote("n-3", title = "改后标题").getOrThrow()
            assertEquals("改后标题", mc.core.readSync()?.title)

            server.enqueue(ok(noteJson("n-1", "旧条改名")))
            repo.updateNote("n-1", title = "旧条改名").getOrThrow()
            assertEquals("n-3", mc.core.readSync()?.id)

            // 删除非缓存条目不清空缓存
            val beforeDeleteOther = mc.changes
            server.enqueue(MockResponse.Builder().code(204).build())
            repo.deleteNote("n-1").getOrThrow()
            assertEquals("n-3", mc.core.readSync()?.id)
            assertEquals(beforeDeleteOther, mc.changes)

            // 删除当前缓存的速记 → 清空缓存
            server.enqueue(MockResponse.Builder().code(204).build())
            repo.deleteNote("n-3").getOrThrow()
            assertNull(mc.core.readSync())

            // 无筛选首页返回空列表 → 保持清空
            mc.core.write(WidgetLastVoiceNote("n-stale", "旧", "2026-11-30T00:00:00Z"))
            server.enqueue(ok("""{"list":[],"total":0,"page":1,"page_size":20}"""))
            repo.listNotes(page = 1, pageSize = 20).getOrThrow()
            assertNull(mc.core.readSync())
        } finally {
            server.close()
        }
    }

    @Test
    fun `速记仓库读详情不改写缓存除非它就是缓存那条`() = runBlocking {
        val server = MockWebServer()
        server.start()
        try {
            val mc = MemoryCore(null)
            val repo = VoiceNoteRepositoryImpl(
                voiceNoteApi = TestRetrofit.voiceNoteApi(server.url("/api/v1/").toString()),
                fileApi = TestRetrofit.fileApi(server.url("/api/v1/").toString()),
                json = TestRetrofit.json,
                widgetVoiceNoteCache = mc.core,
            )

            // 先写入「最近一条」
            val latest = WidgetLastVoiceNote("n-1", "最近一条", "2026-11-30T09:00:00+08:00")
            mc.core.write(latest)
            val changesAfterWrite = mc.changes

            // 打开旧速记详情：缓存不得被顶成旧条目（getNote 用 updateIfMatches）
            server.enqueue(ok(noteJson("n-old", "旧速记")))
            repo.getNote("n-old").getOrThrow()
            assertEquals(latest, mc.core.readSync())
            assertEquals(changesAfterWrite, mc.changes)

            // 打开的就是缓存那条且服务端内容有变：缓存刷新标题/时间
            server.enqueue(ok(noteJson("n-1", "最近一条（改名）")))
            repo.getNote("n-1").getOrThrow()
            assertEquals("最近一条（改名）", mc.core.readSync()?.title)
            assertEquals(changesAfterWrite + 1, mc.changes)

            // 打开的就是缓存那条但内容未变：不重复重绘
            server.enqueue(ok(noteJson("n-1", "最近一条（改名）")))
            repo.getNote("n-1").getOrThrow()
            assertEquals(changesAfterWrite + 1, mc.changes)
        } finally {
            server.close()
        }
    }

    private fun noteJson(id: String, title: String) = """
        {"id":"$id","title":"$title","status":"ready","error_message":null,
         "segment_count":1,"duration_ms":3000,"text":"正文",
         "refined_text":null,"refine_status":"none","refine_instruction":null,
         "tags":[],"audio_urls":[],"created_at":"2026-11-30T09:00:00+08:00",
         "updated_at":"2026-11-30T09:00:00+08:00","transcribed_at":null}
    """.trimIndent()

    private fun ok(data: String) = MockResponse.Builder()
        .code(200)
        .body("""{"code":0,"message":"ok","data":$data}""")
        .build()
}
