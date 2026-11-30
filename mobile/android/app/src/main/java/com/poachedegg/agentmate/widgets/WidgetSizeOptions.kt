package com.poachedegg.agentmate.widgets

import android.appwidget.AppWidgetManager
import android.content.Context
import android.content.res.Configuration
import android.os.Bundle

/**
 * 从 AppWidgetManager 提供的选项 Bundle 中提取当前朝向下的实际宽高（dp）。
 * Android 约定：竖屏用 MIN_WIDTH × MAX_HEIGHT，横屏用 MAX_WIDTH × MIN_HEIGHT；
 * 若当前朝向的键缺失（部分桌面只填一组），则回退到另一组，仍无则返回 0。
 */
internal fun widgetSizeDp(context: Context, options: Bundle): Pair<Int, Int> {
    val isLandscape =
        context.resources.configuration.orientation == Configuration.ORIENTATION_LANDSCAPE
    val width = if (isLandscape) {
        options.getInt(AppWidgetManager.OPTION_APPWIDGET_MAX_WIDTH, 0)
            .takeIf { it > 0 } ?: options.getInt(AppWidgetManager.OPTION_APPWIDGET_MIN_WIDTH, 0)
    } else {
        options.getInt(AppWidgetManager.OPTION_APPWIDGET_MIN_WIDTH, 0)
            .takeIf { it > 0 } ?: options.getInt(AppWidgetManager.OPTION_APPWIDGET_MAX_WIDTH, 0)
    }
    val height = if (isLandscape) {
        options.getInt(AppWidgetManager.OPTION_APPWIDGET_MIN_HEIGHT, 0)
            .takeIf { it > 0 } ?: options.getInt(AppWidgetManager.OPTION_APPWIDGET_MAX_HEIGHT, 0)
    } else {
        options.getInt(AppWidgetManager.OPTION_APPWIDGET_MAX_HEIGHT, 0)
            .takeIf { it > 0 } ?: options.getInt(AppWidgetManager.OPTION_APPWIDGET_MIN_HEIGHT, 0)
    }
    return width to height
}
