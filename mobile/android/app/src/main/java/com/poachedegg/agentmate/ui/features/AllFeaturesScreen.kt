package com.poachedegg.agentmate.ui.features

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.KeyboardArrowRight
import androidx.compose.material.icons.outlined.AccountBalanceWallet
import androidx.compose.material.icons.outlined.BarChart
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.Notifications
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Psychology
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.DrawerMenuButton
import com.poachedegg.agentmate.ui.navigation.Routes
import com.poachedegg.agentmate.ui.theme.Spacing

/** 全部功能页里的一行入口（图标 + 名称，点击进对应页面） */
private data class FeatureEntry(
    val icon: ImageVector,
    val iconDescriptionRes: Int,
    val labelRes: Int,
    val route: String,
)

/**
 * 全部功能页（抽屉「查看全部」进入）：记账、通知中心、口述速记、知识库、
 * 记忆、统计。工具、MCP 按需求只在网站上提供，这里不出现。
 */
@Composable
fun AllFeaturesScreen(
    onNavigate: (String) -> Unit,
    onOpenDrawer: () -> Unit = {},
) {
    val entries = listOf(
        FeatureEntry(
            icon = Icons.Outlined.AccountBalanceWallet,
            iconDescriptionRes = R.string.nav_finance,
            labelRes = R.string.nav_finance,
            route = Routes.FINANCE,
        ),
        FeatureEntry(
            icon = Icons.Outlined.Notifications,
            iconDescriptionRes = R.string.notifications_title,
            labelRes = R.string.notifications_title,
            route = Routes.NOTIFICATIONS,
        ),
        FeatureEntry(
            icon = Icons.Outlined.Mic,
            iconDescriptionRes = R.string.voicenote_entry,
            labelRes = R.string.voicenote_entry,
            route = Routes.VOICE_NOTES,
        ),
        FeatureEntry(
            icon = Icons.Outlined.Folder,
            iconDescriptionRes = R.string.knowledge_title,
            labelRes = R.string.knowledge_title,
            // 全部功能进入的知识库/记忆是顶级入口（汉堡按钮）；设置进入用返回箭头
            route = Routes.knowledge(topLevel = true),
        ),
        FeatureEntry(
            icon = Icons.Outlined.Psychology,
            iconDescriptionRes = R.string.memory_title,
            labelRes = R.string.memory_title,
            route = Routes.memory(topLevel = true),
        ),
        FeatureEntry(
            icon = Icons.Outlined.BarChart,
            iconDescriptionRes = R.string.nav_stats,
            labelRes = R.string.nav_stats,
            route = Routes.STATS,
        ),
    )

    Column(
        modifier = Modifier
            .fillMaxSize()
            .statusBarsPadding()
            .verticalScroll(rememberScrollState()),
    ) {
        // 页头：64dp 内容高度，汉堡 + 标题左对齐（跨切片规格）
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .height(64.dp)
                .padding(horizontal = Spacing.xl),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            // 常驻侧栏（展开宽度）下抽屉已在左侧，汉堡自动隐藏
            DrawerMenuButton(onOpenDrawer, modifier = Modifier.padding(end = Spacing.xs))
            Text(
                text = stringResource(R.string.all_features_title),
                style = MaterialTheme.typography.headlineSmall,
            )
        }

        entries.forEach { entry ->
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable { onNavigate(entry.route) }
                    .padding(horizontal = Spacing.xl, vertical = Spacing.md),
            ) {
                Icon(
                    entry.icon,
                    contentDescription = stringResource(entry.iconDescriptionRes),
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.size(24.dp),
                )
                Spacer(Modifier.width(Spacing.md))
                Text(
                    text = stringResource(entry.labelRes),
                    style = MaterialTheme.typography.bodyLarge,
                    modifier = Modifier.weight(1f),
                )
                Icon(
                    Icons.AutoMirrored.Outlined.KeyboardArrowRight,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }

        Spacer(Modifier.height(Spacing.lg))
    }
}
