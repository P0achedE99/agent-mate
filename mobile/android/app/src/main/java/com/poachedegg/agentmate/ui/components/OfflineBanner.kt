package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.WifiOff
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 离线提示条（离线缓存）：不阻塞内容浏览的单行横幅。文案由调用方按原因给
 * （横幅只负责排版）：真断网「当前离线…」；有网但连不上服务器「连不上服务
 * 器…」+「重试」动作；服务器繁忙（限流/5xx）「正在自动重试 / 请稍后重试」。
 * 对话页、抽屉与全部会话页共用；颜色全部取自主题色板，不硬编码
 * （仓库有硬编码颜色守卫测试）。
 */
@Composable
fun OfflineBanner(
    modifier: Modifier = Modifier,
    text: String = stringResource(R.string.offline_banner_content),
    /** 非空时在尾部显示「重试」动作（恢复态下特别需要；真断网也可点，无害） */
    onRetry: (() -> Unit)? = null,
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceVariant,
        modifier = modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier
                .padding(start = Spacing.sm, top = Spacing.xs, bottom = Spacing.xs, end = Spacing.xs),
        ) {
            Icon(
                Icons.Outlined.WifiOff,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(14.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Text(
                text = text,
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.weight(1f),
            )
            if (onRetry != null) {
                TextButton(
                    onClick = onRetry,
                    contentPadding = androidx.compose.foundation.layout.PaddingValues(
                        horizontal = Spacing.sm,
                        vertical = 0.dp,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.common_retry),
                        style = MaterialTheme.typography.labelMedium,
                    )
                }
            }
        }
    }
}
