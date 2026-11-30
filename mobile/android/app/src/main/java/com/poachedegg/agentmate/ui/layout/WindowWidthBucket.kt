package com.poachedegg.agentmate.ui.layout

/**
 * 窗口宽度三档（大屏布局 2026-11-29，MuMu 实测后修订口径）：
 * 紧凑（< 600dp，手机）与中等（600–839dp，折叠屏展开的一个方向、7–8 寸小平板
 * 竖持）都维持手机做法：汉堡抽屉 + 单栏导航（中等只保留「对话页限宽居中」这类
 * 无害处理——640dp 宽的屏上 840dp 上限不生效，主内容不会被 360dp 侧栏挤到 280dp）；
 * 展开（≥ 840dp，平板横屏 / 大折叠屏展开）才切换为常驻侧栏 + 列表详情双栏。
 * 三档边界取自官方 WindowWidthSizeClass 的 600/840 断点；分类本身走官方
 * material3-window-size-class（组合层，见 AdaptiveLayout），这里只承载档位的
 * 语义与依赖档位的纯决策。
 */
enum class WindowWidthBucket {
    COMPACT,
    MEDIUM,
    EXPANDED,
}

/**
 * 常驻侧栏只在展开宽度启用（纯决策，JVM 单测固化边界）：
 * 紧凑与中等都用 ModalNavigationDrawer（汉堡抽屉）。中等宽度若也常驻 360dp
 * 侧栏，主内容只剩 200+dp，输入框与说明文字会被挤成竖排（MuMu 640dp 实测）。
 */
fun isPermanentDrawerEnabled(bucket: WindowWidthBucket): Boolean =
    bucket == WindowWidthBucket.EXPANDED

/**
 * 列表 + 详情双栏与常驻侧栏同步启用：仅展开宽度（≥ 840dp）。
 * 中等宽度详情仍走整页导航（单栏），紧凑维持现状。
 */
fun isListDetailEnabled(bucket: WindowWidthBucket): Boolean =
    bucket == WindowWidthBucket.EXPANDED
