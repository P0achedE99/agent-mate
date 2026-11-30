package com.poachedegg.agentmate.ui.drawer

import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.ui.navigation.Routes
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 抽屉纯逻辑：入口清单与落点、两个「…」菜单的动作清单与落点、
 * 会话分区组装（主对话只在置顶区出现一次、置顶/最近互斥去重）、
 * 会话区条目键序（置顶小标题在主对话卡片之前）、
 * 抽屉宽度 min(屏宽 − 56dp, max(360dp, 屏宽 × 83%), 480dp)。
 */
class AppDrawerLogicTest {

    private fun conversation(
        id: String,
        pinned: Boolean = false,
        isMain: Boolean = false,
    ) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = if (isMain) "主对话" else "会话 $id",
        pinned = pinned,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = isMain,
    )

    // ---- 入口清单 ----

    @Test
    fun `入口清单固定五个且顺序正确`() {
        assertEquals(
            listOf(
                DrawerEntry.NEW_CHAT,
                DrawerEntry.AGENTS,
                DrawerEntry.AGENT_TASKS,
                DrawerEntry.AUTOMATION,
                DrawerEntry.TODO,
            ),
            drawerEntries,
        )
    }

    @Test
    fun `四个入口落对应顶级路由_新对话走抽屉内流程`() {
        assertEquals(DrawerEntryTarget.NewChat, drawerEntryTarget(DrawerEntry.NEW_CHAT))
        assertEquals(DrawerEntryTarget.Route("agents"), drawerEntryTarget(DrawerEntry.AGENTS))
        assertEquals(DrawerEntryTarget.Route("agentTasks"), drawerEntryTarget(DrawerEntry.AGENT_TASKS))
        assertEquals(DrawerEntryTarget.Route("automation"), drawerEntryTarget(DrawerEntry.AUTOMATION))
        assertEquals(DrawerEntryTarget.Route("todo"), drawerEntryTarget(DrawerEntry.TODO))
    }

    // ---- 菜单动作 ----

    @Test
    fun `置顶菜单只有多选整理`() {
        assertEquals(listOf(PinnedSectionAction.MULTI_SELECT), pinnedSectionActions)
    }

    @Test
    fun `最近菜单固定四项且顺序正确`() {
        assertEquals(
            listOf(
                RecentSectionAction.NEW_FOLDER,
                RecentSectionAction.MULTI_SELECT,
                RecentSectionAction.ARCHIVED,
                RecentSectionAction.ALL_SESSIONS,
            ),
            recentSectionActions,
        )
    }

    @Test
    fun `菜单动作落点_多选进全部会话页并开启多选`() {
        assertEquals(
            SectionActionTarget.Route(Routes.sessions(select = true)),
            sectionActionTarget(SectionActionKey.PIN_MULTI_SELECT),
        )
        assertEquals(
            SectionActionTarget.Route(Routes.sessions(select = true)),
            sectionActionTarget(SectionActionKey.RECENT_MULTI_SELECT),
        )
    }

    @Test
    fun `菜单动作落点_新建文件夹是抽屉内对话框`() {
        assertEquals(
            SectionActionTarget.DrawerDialog,
            sectionActionTarget(SectionActionKey.RECENT_NEW_FOLDER),
        )
    }

    @Test
    fun `菜单动作落点_已归档预选归档筛选_全部会话不带参数`() {
        assertEquals(
            SectionActionTarget.Route(Routes.sessions(archived = true)),
            sectionActionTarget(SectionActionKey.RECENT_ARCHIVED),
        )
        assertEquals(
            SectionActionTarget.Route(Routes.sessions()),
            sectionActionTarget(SectionActionKey.RECENT_ALL),
        )
    }

    // ---- 分区组装 ----

    @Test
    fun `主对话排置顶区第一行且只出现一次`() {
        val sections = assembleDrawerSections(
            main = conversation("c-main", isMain = true),
            pinnedQuery = listOf(conversation("c-p1", pinned = true), conversation("c-main", isMain = true)),
            loadedPages = listOf(
                conversation("c-main", isMain = true),
                conversation("c-p1", pinned = true),
                conversation("c-1"),
            ),
        )
        assertEquals("c-main", sections.main?.id)
        assertEquals(listOf("c-p1"), sections.pinned.map { it.id })
        assertEquals(listOf("c-1"), sections.recent.map { it.id })
    }

    @Test
    fun `主对话接口失败时回退到加载结果里的isMain`() {
        val sections = assembleDrawerSections(
            main = null,
            pinnedQuery = emptyList(),
            loadedPages = listOf(conversation("c-1"), conversation("c-main", isMain = true), conversation("c-2")),
        )
        assertEquals("c-main", sections.main?.id)
        assertEquals(listOf("c-1", "c-2"), sections.recent.map { it.id })
    }

    @Test
    fun `取或建与列表都没有主对话时主对话行为空`() {
        val sections = assembleDrawerSections(
            main = null,
            pinnedQuery = emptyList(),
            loadedPages = listOf(conversation("c-1")),
        )
        assertNull(sections.main)
        assertEquals(listOf("c-1"), sections.recent.map { it.id })
    }

    @Test
    fun `置顶会话不进最近区_最近区不带置顶`() {
        val sections = assembleDrawerSections(
            main = conversation("c-main", isMain = true),
            pinnedQuery = listOf(conversation("c-p1", pinned = true), conversation("c-p2", pinned = true)),
            loadedPages = listOf(conversation("c-1"), conversation("c-2")),
        )
        assertEquals(listOf("c-p1", "c-p2"), sections.pinned.map { it.id })
        assertEquals(listOf("c-1", "c-2"), sections.recent.map { it.id })
    }

    @Test
    fun `跨页与置顶页重复的会话按id去重`() {
        val sections = assembleDrawerSections(
            main = null,
            pinnedQuery = listOf(conversation("c-p1", pinned = true)),
            loadedPages = listOf(
                conversation("c-p1", pinned = true),
                conversation("c-1"),
                conversation("c-1"),
            ),
        )
        val allIds = sections.pinned.map { it.id } + sections.recent.map { it.id }
        assertEquals(listOf("c-p1", "c-1"), allIds)
    }

    @Test
    fun `空列表组装出三个空分区`() {
        val sections = assembleDrawerSections(main = null, pinnedQuery = emptyList(), loadedPages = emptyList())
        assertNull(sections.main)
        assertEquals(emptyList<Conversation>(), sections.pinned)
        assertEquals(emptyList<Conversation>(), sections.recent)
    }

    // ---- 置顶区小标题的显示条件 ----

    @Test
    fun `只有主对话时置顶区的小标题与菜单也存在`() {
        assertTrue(
            hasPinnedSection(main = conversation("c-main", isMain = true), pinned = emptyList()),
        )
        assertTrue(
            hasPinnedSection(main = null, pinned = listOf(conversation("c-p1", pinned = true))),
        )
    }

    @Test
    fun `主对话与置顶会话都没有时置顶区不渲染小标题`() {
        assertFalse(hasPinnedSection(main = null, pinned = emptyList()))
    }

    // ---- 会话区条目键序 ----

    @Test
    fun `条目键序_置顶小标题排在主对话卡片之前`() {
        val keys = drawerConversationItemKeys(
            main = conversation("c-main", isMain = true),
            pinned = listOf(conversation("c-p1", pinned = true)),
            recent = listOf(conversation("c-1")),
        )
        assertEquals(
            listOf("section-pinned", "drawer-main", "conv-c-p1", "section-recent", "conv-c-1"),
            keys,
        )
        assertTrue(keys.indexOf("section-pinned") < keys.indexOf("drawer-main"))
    }

    @Test
    fun `条目键序_没有主对话与置顶时不出置顶区条目`() {
        val keys = drawerConversationItemKeys(
            main = null,
            pinned = emptyList(),
            recent = listOf(conversation("c-1")),
        )
        assertEquals(listOf("section-recent", "conv-c-1"), keys)
    }

    @Test
    fun `条目键序_最近为空时给空态占位条目`() {
        val keys = drawerConversationItemKeys(
            main = conversation("c-main", isMain = true),
            pinned = emptyList(),
            recent = emptyList(),
        )
        assertEquals(listOf("section-pinned", "drawer-main", "section-recent", "recent-empty"), keys)
    }

    // ---- 标准抽屉宽度 min(屏宽 − 56dp, max(360dp, 屏宽 × 83%), 480dp) ----

    @Test
    fun `抽屉宽度_手机竖屏取屏宽减56dp`() {
        // 360dp 屏：min(304, max(360, 298.8), 480) = 304（右侧留 56dp 露出主内容）
        assertEquals(304.dp, drawerMaxWidth(screenWidth = 360.dp))
        // 384dp 屏：min(328, max(360, 318.72), 480) = 328（仍在「屏宽 − 56dp」段）
        assertEquals(328.dp, drawerMaxWidth(screenWidth = 384.dp))
    }

    @Test
    fun `抽屉宽度_中段屏宽落在360dp下限`() {
        // 416dp 屏：「屏宽 − 56dp」= 360 恰好触到下限（比例宽 345.28 < 360）
        assertEquals(360.dp, drawerMaxWidth(screenWidth = 416.dp))
        // 432dp 屏：屏宽 − 56dp = 376 已越过下限，取比例宽下限 360（比例 358.56 < 360）
        assertEquals(360.dp, drawerMaxWidth(screenWidth = 432.dp))
    }

    @Test
    fun `抽屉宽度_宽屏随屏宽变宽但不超过480dp`() {
        // 560dp 屏：min(504, max(360, 464.8), 480) = 464.8（进入 83% 比例段）
        assertEquals(464.8f, drawerMaxWidth(screenWidth = 560.dp).value, 0.01f)
        // 640dp 屏：比例宽 531.2 已越过 480dp 上限（MuMu 模拟器屏宽）
        assertEquals(480.dp, drawerMaxWidth(screenWidth = 640.dp))
        // 800dp 屏：min(744, 664, 480) = 480
        assertEquals(480.dp, drawerMaxWidth(screenWidth = 800.dp))
    }
}
