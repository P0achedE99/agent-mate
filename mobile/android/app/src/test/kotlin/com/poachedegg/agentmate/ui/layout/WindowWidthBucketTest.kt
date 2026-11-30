package com.poachedegg.agentmate.ui.layout

import androidx.compose.material3.windowsizeclass.ExperimentalMaterial3WindowSizeClassApi
import androidx.compose.material3.windowsizeclass.WindowSizeClass
import androidx.compose.material3.windowsizeclass.WindowWidthSizeClass
import androidx.compose.ui.unit.DpSize
import androidx.compose.ui.unit.dp
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 大屏尺寸分级与双栏选中状态机（纯逻辑，JVM 固化）：
 * 分类走官方 material3-window-size-class 的 calculateFromSize（600/840 断点），
 * 映射与档位决策、双栏选中流转在本项目的纯函数层。
 */
@OptIn(ExperimentalMaterial3WindowSizeClassApi::class)
class WindowWidthBucketTest {

    /** 官方分类 → 本项目三档（与组合层 rememberWindowWidthBucket 同一条路径） */
    private fun bucketFor(widthDp: Int): WindowWidthBucket =
        WindowSizeClass.calculateFromSize(DpSize(widthDp.dp, 800.dp)).widthSizeClass.toWidthBucket()

    // ---- 尺寸分级边界：官方断点 600 / 840 ----

    @Test
    fun `599 是紧凑档`() {
        assertEquals(WindowWidthBucket.COMPACT, bucketFor(599))
        assertEquals(WindowWidthSizeClass.Compact, WindowSizeClass.calculateFromSize(DpSize(599.dp, 800.dp)).widthSizeClass)
    }

    @Test
    fun `600 起是中等档`() {
        assertEquals(WindowWidthBucket.MEDIUM, bucketFor(600))
        assertEquals(WindowWidthSizeClass.Medium, WindowSizeClass.calculateFromSize(DpSize(600.dp, 800.dp)).widthSizeClass)
    }

    @Test
    fun `839 仍是中等档`() {
        assertEquals(WindowWidthBucket.MEDIUM, bucketFor(839))
    }

    @Test
    fun `840 起是展开档`() {
        assertEquals(WindowWidthBucket.EXPANDED, bucketFor(840))
        assertEquals(WindowWidthSizeClass.Expanded, WindowSizeClass.calculateFromSize(DpSize(840.dp, 800.dp)).widthSizeClass)
    }

    @Test
    fun `手机竖屏与平板竖屏落位`() {
        assertEquals(WindowWidthBucket.COMPACT, bucketFor(392))
        assertEquals(WindowWidthBucket.MEDIUM, bucketFor(800))
    }

    /**
     * 旋转后宽度互换：同一块屏，竖屏宽 800 / 横屏宽 1280——档位只由宽度决定，
     * 互换后的宽度落入更高档（800 → 中等，1280 → 展开），高度参数不影响结果。
     */
    @Test
    fun `旋转后宽度互换按新宽度重新分档`() {
        assertEquals(WindowWidthBucket.MEDIUM, bucketFor(800))
        assertEquals(WindowWidthBucket.EXPANDED, bucketFor(1280))
        // 高度互换（800x1280 vs 1280x800）不改变同一宽度参数的档位
        val portrait = WindowSizeClass.calculateFromSize(DpSize(800.dp, 1280.dp)).widthSizeClass.toWidthBucket()
        val landscape = WindowSizeClass.calculateFromSize(DpSize(1280.dp, 800.dp)).widthSizeClass.toWidthBucket()
        assertEquals(WindowWidthBucket.MEDIUM, portrait)
        assertEquals(WindowWidthBucket.EXPANDED, landscape)
        // 折叠屏外屏（紧凑）展开后（中等）档位抬升
        assertEquals(WindowWidthBucket.COMPACT, bucketFor(480))
        assertEquals(WindowWidthBucket.MEDIUM, bucketFor(720))
    }

    // ---- 双栏与常驻侧栏启用决策 ----

    @Test
    fun `双栏只在展开宽度启用`() {
        assertFalse(isListDetailEnabled(WindowWidthBucket.COMPACT))
        assertFalse(isListDetailEnabled(WindowWidthBucket.MEDIUM))
        assertTrue(isListDetailEnabled(WindowWidthBucket.EXPANDED))
    }

    /**
     * 新口径（MuMu 640dp 实测修订）：中等宽度维持手机做法（汉堡抽屉 + 单栏），
     * 600 与 839 都落在「中等 = 抽屉」；只有 840 起的展开档才常驻侧栏并启用双栏。
     */
    @Test
    fun `中等宽度仍是汉堡抽屉只有展开档才常驻侧栏与双栏`() {
        assertFalse(isPermanentDrawerEnabled(WindowWidthBucket.COMPACT))
        assertFalse(isPermanentDrawerEnabled(WindowWidthBucket.MEDIUM))
        assertTrue(isPermanentDrawerEnabled(WindowWidthBucket.EXPANDED))
        // 边界逐点核对：599 紧凑、600 与 839 中等（抽屉）、840 展开（常驻 + 双栏）
        assertFalse(isPermanentDrawerEnabled(bucketFor(599)))
        assertFalse(isPermanentDrawerEnabled(bucketFor(600)))
        assertFalse(isPermanentDrawerEnabled(bucketFor(839)))
        assertFalse(isListDetailEnabled(bucketFor(839)))
        assertTrue(isPermanentDrawerEnabled(bucketFor(840)))
        assertTrue(isListDetailEnabled(bucketFor(840)))
    }

    // ---- 双栏选中状态机 ----

    @Test
    fun `列表路由初始无选中占位`() {
        val selection = ListDetailSelection.fromRoute(null)
        assertFalse(selection.hasSelection)
        assertEquals(null, selection.selectedId)
    }

    @Test
    fun `详情路由直进时初始选中路由参数`() {
        val selection = ListDetailSelection.fromRoute("agent-1")
        assertTrue(selection.hasSelection)
        assertTrue(selection.isSelected("agent-1"))
        assertFalse(selection.isSelected("agent-2"))
    }

    @Test
    fun `点选切换详情`() {
        val selection = ListDetailSelection.fromRoute(null).select("a").select("b")
        assertEquals("b", selection.selectedId)
    }

    @Test
    fun `重复选中同一项返回原对象不触发重组`() {
        val selection = ListDetailSelection.fromRoute(null).select("a")
        assertSame(selection, selection.select("a"))
        assertNotEquals(selection, selection.select("b"))
    }

    @Test
    fun `删除或右栏返回清空选中回占位`() {
        val selection = ListDetailSelection.fromRoute("a").clear()
        assertFalse(selection.hasSelection)
        assertEquals(null, selection.selectedId)
    }
}
