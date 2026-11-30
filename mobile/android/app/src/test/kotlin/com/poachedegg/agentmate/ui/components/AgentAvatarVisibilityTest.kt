package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 会话行智能体头像位的渲染判定（抽屉与「全部会话」页共用同一纯函数）：
 * 有头像 / 无头像有主题色 / 都没有，三种行形态。
 */
class AgentAvatarVisibilityTest {

    @Test
    fun `有头像地址就显示头像位`() {
        assertTrue(agentAvatarVisible(avatarUrl = "https://oss/a.png", themeColorHex = null))
        assertTrue(agentAvatarVisible(avatarUrl = "https://oss/a.png", themeColorHex = "#fdd450"))
    }

    @Test
    fun `无头像但有可解析主题色时显示空心圆环`() {
        assertTrue(agentAvatarVisible(avatarUrl = null, themeColorHex = "#fdd450"))
    }

    @Test
    fun `都没有时不占位`() {
        assertFalse(agentAvatarVisible(avatarUrl = null, themeColorHex = null))
    }

    @Test
    fun `主题色格式非法按无主题色处理`() {
        // 与 agentThemeColorOrNone 同一口径：非法格式不崩、不占位
        assertFalse(agentAvatarVisible(avatarUrl = null, themeColorHex = "not-a-color"))
        assertFalse(agentAvatarVisible(avatarUrl = null, themeColorHex = ""))
    }
}
