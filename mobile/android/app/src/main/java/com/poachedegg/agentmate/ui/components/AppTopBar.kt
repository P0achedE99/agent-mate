package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.outlined.Menu
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.layout.LocalPermanentDrawer
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 跨切片统一的顶栏规格（纯数据，供 JVM 单测固化，不引入 Compose 依赖）。
 */
object AppTopBarSpec {
    /** 状态栏内边距之外的内容高度 */
    const val CONTENT_HEIGHT_DP = 64

    /** 返回键与右侧动作按钮的触控区直径 */
    const val TOUCH_TARGET_DP = 48

    /**
     * 顶栏总高度 = 状态栏内边距 + 内容高度。先叠加状态栏内边距再给内容高度，
     * 是「标题与返回键完整落在状态栏下方」的结构保证。
     */
    fun totalHeightDp(statusBarInsetDp: Int): Int = statusBarInsetDp + CONTENT_HEIGHT_DP
}

/**
 * 顶栏左侧的抽屉入口按钮（2026-11-28 导航重构的汉堡）。紧凑与中等宽度显示
 * （中等维持手机做法）；展开宽度（≥ 840dp）抽屉常驻（导航根提供
 * [LocalPermanentDrawer]），此时自动隐藏——各页顶栏与 AppTopBar 的 menu
 * 槽都走这里，宽屏下不再出现点不开的汉堡按钮。
 */
@Composable
fun DrawerMenuButton(onOpenDrawer: () -> Unit, modifier: Modifier = Modifier) {
    if (LocalPermanentDrawer.current) return
    IconButton(onClick = onOpenDrawer, modifier = modifier) {
        Icon(
            Icons.Outlined.Menu,
            contentDescription = stringResource(R.string.cd_drawer_open),
        )
    }
}

/**
 * 通用顶栏。material3 的 TopAppBar/CenterAlignedTopAppBar 仍是实验性接口，
 * 按约定实验性接口只允许出现在 ui/theme 包里，这里用稳定组件组合出同等视觉：
 * 左返回、标题居中、右侧留出等宽占位保证标题真正居中。
 * 布局自加状态栏内边距（边到边下 Scaffold 的 topBar 槽位不会自动避让状态栏）。
 * [actions] 不为 null 时右侧渲染动作区（动作按钮用 IconButton，触控区即 48dp），
 * 为 null 时右侧用 48dp 占位保持标题居中。
 * [menu] 不为 null 时左侧渲染汉堡按钮（顶级页面入口，2026-11-28 导航重构），
 * 优先级高于 [onBack] 与占位；仅展开宽度（抽屉常驻）下汉堡自动隐藏，落到与
 * 「无 menu」相同的 48dp 占位，标题位置不动。
 */
@Composable
fun AppTopBar(
    title: String,
    onBack: (() -> Unit)? = null,
    modifier: Modifier = Modifier,
    actions: (@Composable RowScope.() -> Unit)? = null,
    menu: (() -> Unit)? = null,
) {
    Surface(color = MaterialTheme.colorScheme.surface, modifier = modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .statusBarsPadding()
                .height(AppTopBarSpec.CONTENT_HEIGHT_DP.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            when {
                menu != null -> DrawerMenuButton(menu)
                onBack != null ->
                    // M3 IconButton 默认触控区即 48dp（TOUCH_TARGET_DP），不另设尺寸避免图标热区外扩
                    IconButton(onClick = onBack) {
                        Icon(
                            Icons.AutoMirrored.Outlined.ArrowBack,
                            contentDescription = stringResource(R.string.cd_back),
                        )
                    }
                else -> Spacer(Modifier.width(AppTopBarSpec.TOUCH_TARGET_DP.dp))
            }
            Text(
                text = title,
                style = MaterialTheme.typography.titleLarge,
                textAlign = TextAlign.Center,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier
                    .weight(1f)
                    .padding(horizontal = Spacing.xs),
            )
            if (actions == null) {
                Spacer(Modifier.width(AppTopBarSpec.TOUCH_TARGET_DP.dp))
            } else {
                Row(
                    modifier = Modifier.heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    content = actions,
                )
            }
        }
    }
}
