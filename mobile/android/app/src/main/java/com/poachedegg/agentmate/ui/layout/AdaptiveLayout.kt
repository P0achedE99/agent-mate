package com.poachedegg.agentmate.ui.layout

import android.content.res.Configuration
import androidx.compose.material3.windowsizeclass.ExperimentalMaterial3WindowSizeClassApi
import androidx.compose.material3.windowsizeclass.WindowSizeClass
import androidx.compose.material3.windowsizeclass.WindowWidthSizeClass
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.unit.DpSize
import androidx.compose.ui.unit.dp

/**
 * 大屏布局的组合层粘合（官方 material3-window-size-class 1.4.0，版本随 Compose BOM）：
 * 宽度分类走官方 `WindowSizeClass.calculateFromSize`（600/840 断点由官方实现
 * 保证；按宽度分类的单档入口 fromWidth 在 1.4.0 是 internal，故经整尺寸入口），
 * 映射到本项目语义的三档 [WindowWidthBucket]，边界由 JVM 单测固化 599/600/839/840；
 * 常驻侧栏经 [LocalPermanentDrawer] 下发，汉堡按钮（AppTopBar 的 menu 槽与各页
 * 顶栏的 DrawerMenuButton）在抽屉常驻时据此自动隐藏。
 */

/** 抽屉是否常驻（仅展开宽度 ≥ 840dp 才用 PermanentNavigationDrawer，见 isPermanentDrawerEnabled）：导航根按档位提供 */
val LocalPermanentDrawer = staticCompositionLocalOf { false }

/** 官方宽度档 → 本项目三档语义（紧凑为兜底分支，官方枚举只有这三档） */
fun WindowWidthSizeClass.toWidthBucket(): WindowWidthBucket = when (this) {
    WindowWidthSizeClass.Medium -> WindowWidthBucket.MEDIUM
    WindowWidthSizeClass.Expanded -> WindowWidthBucket.EXPANDED
    else -> WindowWidthBucket.COMPACT
}

/**
 * 当前窗口宽度档：读 configuration 的窗口宽（dp）交给官方分类器。
 * 旋转 / 折叠 / 分屏时 Activity 不重建（manifest configChanges），configuration
 * 原地更新，本函数随之重算出新档位——档位切换只改变布局形态，页面状态不丢。
 */
@OptIn(ExperimentalMaterial3WindowSizeClassApi::class)
@Composable
fun rememberWindowWidthBucket(): WindowWidthBucket {
    val configuration: Configuration = LocalConfiguration.current
    val screenWidthDp = configuration.screenWidthDp
    return remember(screenWidthDp) {
        // 高度不参与分档，给 0 占位即可（宽度档只看宽度）
        WindowSizeClass.calculateFromSize(DpSize(screenWidthDp.dp, 0.dp))
            .widthSizeClass
            .toWidthBucket()
    }
}

/**
 * 对话页在大屏上的内容限宽（消息区与输入栏同宽，超出 840dp 居中，
 * 不在平板上被拉成一行很长的文字）。取展开档的下界：刚进入展开档时
 * 视觉上与中等档（满宽）连续，更宽时才明显收拢。
 */
val ChatContentMaxWidth = 840.dp
