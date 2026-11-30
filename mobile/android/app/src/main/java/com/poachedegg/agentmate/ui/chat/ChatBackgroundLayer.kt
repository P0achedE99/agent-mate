package com.poachedegg.agentmate.ui.chat

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.os.Build
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.blur
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.FilterQuality
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.material3.MaterialTheme
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.repository.ChatBackgroundPrefs
import com.poachedegg.agentmate.ui.theme.ChatBackgroundMath
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * 对话页消息区的背景图层（个性化）：主题面板色遮罩保证任何图上文字都读得清。
 * 亮度走 ColorFilter 缩放；模糊度在 Android 12+ 用 Modifier.blur（RenderEffect），
 * 更低版本降级为「位图缩小后再放大显示」的近似模糊（双线性过滤把像素糊开），
 * 视觉上略逊于 RenderEffect，属可接受的降级（ChatBackgroundMath.downscaleFactor）。
 * 只画消息区背后：抽屉、列表与其它页面不应用，调用方决定放置位置。
 */
@Composable
fun ChatBackgroundLayer(
    prefs: ChatBackgroundPrefs?,
    modifier: Modifier = Modifier,
) {
    prefs?.path ?: return
    val context = LocalContext.current
    // 参数变化时重算显示位图（降级模糊按缩放系数重建）
    val display by produceState<Bitmap?>(null, prefs.path, prefs.blurDp) {
        value = withContext(Dispatchers.IO) {
            runCatching {
                val source = BitmapFactory.decodeFile(prefs.path) ?: return@runCatching null
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                    source
                } else {
                    val factor = ChatBackgroundMath.downscaleFactor(prefs.blurDp)
                    if (factor >= 1f) {
                        source
                    } else {
                        val small = Bitmap.createScaledBitmap(
                            source,
                            (source.width * factor).toInt().coerceAtLeast(1),
                            (source.height * factor).toInt().coerceAtLeast(1),
                            true,
                        )
                        if (small !== source) source.recycle()
                        small
                    }
                }
            }.getOrNull()
        }
    }
    val bitmap = display ?: return

    Box(modifier = modifier.fillMaxSize()) {
        val blurDp = with(LocalDensity.current) {
            ChatBackgroundMath.blurRadiusDp(prefs.blurDp).toDp()
        }
        Image(
            bitmap = bitmap.asImageBitmap(),
            contentDescription = stringResource(R.string.chat_background_description),
            contentScale = ContentScale.Crop,
            colorFilter = ColorFilter.colorMatrix(
                androidx.compose.ui.graphics.ColorMatrix(
                    ChatBackgroundMath.brightnessColorMatrix(prefs.brightness),
                ),
            ),
            // Android 12+ 才有真模糊；低版本已在位图阶段缩小，这里只做放大糊化
            modifier = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                Modifier.matchParentSize().blur(blurDp)
            } else {
                Modifier.matchParentSize()
            },
            filterQuality = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                FilterQuality.Medium
            } else {
                // 放大小位图时用低质量过滤，得到近似模糊的过渡
                FilterQuality.Low
            },
        )
        // 暗化遮罩：与主题面板色同色，滑杆 0..100% → 透明度 0..0.9
        Box(
            modifier = Modifier
                .matchParentSize()
                .background(
                    MaterialTheme.colorScheme.surfaceContainer.copy(
                        alpha = ChatBackgroundMath.dimAlpha(prefs.dimPercent),
                    ),
                ),
        )
    }
}
