package com.poachedegg.agentmate.ui.splash

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.components.AppLogo
import com.poachedegg.agentmate.ui.navigation.Routes
import com.poachedegg.agentmate.ui.theme.LocalAgentMateMotion
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.delay

/**
 * 品牌启动页：系统 splash 之后的克制入场动效（logo 弹簧缩放 + 淡入）。
 * 恢复就绪后按登录态分流；刷新接口暂不可达（reconnecting）时不分流，
 * 停在启动页显示重连提示并提供手动重试。
 */
@Composable
fun SplashRoute(
    isLoggedIn: Boolean,
    reconnecting: Boolean,
    onRetry: () -> Unit,
    onReady: (destination: String) -> Unit,
) {
    var started by remember { mutableStateOf(false) }

    val motion = LocalAgentMateMotion.current
    val scale by animateFloatAsState(
        targetValue = if (started) 1f else 0.86f,
        animationSpec = motion.slow,
        label = "splash-scale",
    )
    val alpha by animateFloatAsState(
        targetValue = if (started) 1f else 0f,
        animationSpec = tween(durationMillis = 320),
        label = "splash-alpha",
    )

    LaunchedEffect(Unit) { started = true }

    // 恢复就绪后才分流；重连态不分流（isLoading 保持 true），避免把用户打回登录页
    LaunchedEffect(isLoggedIn, reconnecting) {
        if (!reconnecting) {
            delay(SPLASH_MIN_DURATION_MS)
            // 2026-11-28 导航重构：打开应用直接进主对话（经 main 引导取或建）
            onReady(if (isLoggedIn) Routes.MAIN else Routes.LOGIN)
        }
    }

    Box(
        modifier = Modifier.fillMaxSize(),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.Center,
        ) {
            AppLogo(
                size = 96.dp,
                modifier = Modifier
                    .graphicsLayer(scaleX = scale, scaleY = scale)
                    .alpha(alpha),
            )
            Spacer(Modifier.height(Spacing.lg))
            Text(
                text = stringResource(R.string.brand_slogan),
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.alpha(alpha),
            )
            if (reconnecting) {
                Spacer(Modifier.height(Spacing.lg))
                Text(
                    text = stringResource(R.string.splash_reconnecting),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.sm))
                androidx.compose.material3.TextButton(onClick = onRetry) {
                    Text(stringResource(R.string.splash_retry_now))
                }
            }
        }
    }
}

/** 停留下限只是防止闪屏：入场动效与登录态恢复并行，不再人为多等 1 秒（问题清单 #42） */
private const val SPLASH_MIN_DURATION_MS = 300L
