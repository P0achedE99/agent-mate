package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 跨切片统一顶栏规格的算术固化：
 * 顶栏总高度 = 状态栏内边距 + 64dp 内容高度，内容高度与触控区口径固定。
 * AppTopBar 的实现先 statusBarsPadding() 再给 64dp 内容高度，正是按
 * [AppTopBarSpec.totalHeightDp] 的叠加顺序——本测试把这条叠加关系固化下来，
 * 防止后续把 64dp 误改成「含状态栏的总高度」而让标题重新压回状态栏。
 */
class AppTopBarSpecTest {

    @Test
    fun `内容高度与触控区符合跨切片规格`() {
        assertEquals(64, AppTopBarSpec.CONTENT_HEIGHT_DP)
        assertEquals(48, AppTopBarSpec.TOUCH_TARGET_DP)
    }

    @Test
    fun `总高度是状态栏内边距之上再加内容高度`() {
        // 无挖孔/手势条的典型状态栏
        assertEquals(64, AppTopBarSpec.totalHeightDp(0))
        // 模拟器常见的 37dp / 41dp 状态栏
        assertEquals(101, AppTopBarSpec.totalHeightDp(37))
        assertEquals(105, AppTopBarSpec.totalHeightDp(41))
        // 叠加顺序必须是「内边距 + 内容」，而不是 max（否则标题行仍会落在状态栏里）
        assertEquals(64 + 37, AppTopBarSpec.totalHeightDp(37))
    }
}
