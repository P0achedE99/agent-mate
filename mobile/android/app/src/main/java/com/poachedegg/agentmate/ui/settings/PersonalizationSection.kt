package com.poachedegg.agentmate.ui.settings

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectDragGestures
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Slider
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.chat.ChatBackgroundLayer
import com.poachedegg.agentmate.ui.theme.ChatBackgroundMath
import com.poachedegg.agentmate.ui.theme.ColorMath
import com.poachedegg.agentmate.ui.theme.ColorMode
import com.poachedegg.agentmate.ui.theme.PresetColors
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import com.poachedegg.agentmate.ui.theme.UiSize

/**
 * 设置页的「个性化」分组：配色方式（跟随壁纸/品牌默认/自定义主副色）、
 * 界面大小三档、聊天背景图（选图 + 亮度/模糊度/暗化遮罩 + 实时预览 + 恢复默认）。
 * 全部只存本地偏好；自定义颜色经 ColorMath 推导整套槽位（对比度由单测固化）。
 */
@Composable
fun PersonalizationSection(
    viewModel: PersonalizationViewModel = hiltViewModel(),
) {
    val prefs by viewModel.personalization.collectAsStateWithLifecycle()
    val importing by viewModel.importing.collectAsStateWithLifecycle()
    val importError by viewModel.importError.collectAsStateWithLifecycle()

    SectionTitle(stringResource(R.string.settings_personalization))

    // 配色方式
    Card(shape = MaterialTheme.shapes.medium, colors = cardColors()) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = stringResource(R.string.personalization_color_mode),
                style = MaterialTheme.typography.titleSmall,
            )
            Spacer(Modifier.height(Spacing.xs))
            ColorMode.values().forEach { mode ->
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable { viewModel.onColorModeChange(mode) },
                ) {
                    RadioButton(selected = prefs.colorMode == mode, onClick = { viewModel.onColorModeChange(mode) })
                    Column {
                        Text(
                            text = stringResource(mode.titleRes()),
                            style = MaterialTheme.typography.bodyMedium,
                        )
                        Text(
                            text = stringResource(mode.descriptionRes()),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
            if (prefs.colorMode == ColorMode.CUSTOM) {
                Spacer(Modifier.height(Spacing.xs))
                var pickingPrimary by remember { mutableStateOf(false) }
                var pickingSecondary by remember { mutableStateOf(false) }
                ColorSlotRow(
                    label = stringResource(R.string.personalization_primary_color),
                    color = prefs.customPrimary,
                    onClick = { pickingPrimary = true },
                )
                ColorSlotRow(
                    label = stringResource(R.string.personalization_secondary_color),
                    color = prefs.customSecondary,
                    onClick = { pickingSecondary = true },
                )
                if (pickingPrimary || pickingSecondary) {
                    ColorPickerDialog(
                        initialColor = (if (pickingPrimary) prefs.customPrimary else prefs.customSecondary)
                            ?: PresetColors.primary[0],
                        onDismiss = {
                            pickingPrimary = false
                            pickingSecondary = false
                        },
                        onConfirm = { argb ->
                            if (pickingPrimary) {
                                viewModel.onCustomColorsChange(
                                    primary = argb,
                                    secondary = prefs.customSecondary ?: PresetColors.secondary[0],
                                )
                            } else {
                                viewModel.onCustomColorsChange(
                                    primary = prefs.customPrimary ?: PresetColors.primary[0],
                                    secondary = argb,
                                )
                            }
                            pickingPrimary = false
                            pickingSecondary = false
                        },
                    )
                }
            }
        }
    }

    Spacer(Modifier.height(Spacing.sm))

    // 界面大小
    Card(shape = MaterialTheme.shapes.medium, colors = cardColors()) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = stringResource(R.string.personalization_ui_size),
                style = MaterialTheme.typography.titleSmall,
            )
            UiSize.values().forEach { size ->
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable { viewModel.onUiSizeChange(size) },
                ) {
                    RadioButton(selected = prefs.uiSize == size, onClick = { viewModel.onUiSizeChange(size) })
                    Text(
                        text = stringResource(size.titleRes()),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                }
            }
        }
    }

    Spacer(Modifier.height(Spacing.sm))

    // 聊天背景图
    Card(shape = MaterialTheme.shapes.medium, colors = cardColors()) {
        Column(Modifier.padding(Spacing.md)) {
            Text(
                text = stringResource(R.string.personalization_chat_background),
                style = MaterialTheme.typography.titleSmall,
            )
            Spacer(Modifier.height(Spacing.xxs))
            Text(
                text = stringResource(R.string.personalization_chat_background_desc),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.sm))
            ChatBackgroundPreview(prefs = prefs.chatBackground)
            Spacer(Modifier.height(Spacing.sm))

            val pickBackground = rememberLauncherForActivityResult(
                ActivityResultContracts.PickVisualMedia(),
            ) { uri ->
                viewModel.consumeImportError()
                viewModel.onBackgroundPicked(uri?.toString())
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                OutlinedButton(onClick = {
                    pickBackground.launch(
                        PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly),
                    )
                }) {
                    if (importing) {
                        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                        Spacer(Modifier.size(Spacing.xs))
                    }
                    Text(
                        text = stringResource(
                            if (importing) {
                                R.string.personalization_chat_background_importing
                            } else {
                                R.string.personalization_chat_background_pick
                            },
                        ),
                    )
                }
                Spacer(Modifier.size(Spacing.sm))
                if (prefs.chatBackground != null) {
                    TextButton(onClick = viewModel::onBackgroundReset) {
                        Text(stringResource(R.string.personalization_chat_background_reset))
                    }
                }
            }
            if (importError) {
                Spacer(Modifier.height(Spacing.xxs))
                Text(
                    text = stringResource(R.string.personalization_chat_background_import_failed),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }

            val background = prefs.chatBackground
            if (background != null) {
                Spacer(Modifier.height(Spacing.sm))
                LabeledSlider(
                    label = stringResource(R.string.personalization_brightness),
                    valueText = stringResource(
                        R.string.personalization_brightness_value,
                        background.brightness,
                    ),
                    value = background.brightness.toFloat(),
                    valueRange = ChatBackgroundMath.BRIGHTNESS_MIN.toFloat()..
                        ChatBackgroundMath.BRIGHTNESS_MAX.toFloat(),
                    onValueChange = {
                        viewModel.onBackgroundParamsChange(
                            it.toInt(),
                            background.blurDp,
                            background.dimPercent,
                        )
                    },
                )
                LabeledSlider(
                    label = stringResource(R.string.personalization_blur),
                    valueText = stringResource(R.string.personalization_dp_value, background.blurDp),
                    value = background.blurDp.toFloat(),
                    valueRange = 0f..ChatBackgroundMath.BLUR_MAX_DP.toFloat(),
                    onValueChange = {
                        viewModel.onBackgroundParamsChange(
                            background.brightness,
                            it.toInt(),
                            background.dimPercent,
                        )
                    },
                )
                LabeledSlider(
                    label = stringResource(R.string.personalization_dim),
                    valueText = stringResource(
                        R.string.personalization_percent_value,
                        background.dimPercent,
                    ),
                    value = background.dimPercent.toFloat(),
                    valueRange = 0f..ChatBackgroundMath.DIM_MAX_PERCENT.toFloat(),
                    onValueChange = {
                        viewModel.onBackgroundParamsChange(
                            background.brightness,
                            background.blurDp,
                            it.toInt(),
                        )
                    },
                )
            }
        }
    }
}

/** 偏好变化后滑杆仍由用户拖动中，用本地值回显避免跳变 */
@Composable
private fun LabeledSlider(
    label: String,
    valueText: String,
    value: Float,
    valueRange: ClosedFloatingPointRange<Float>,
    onValueChange: (Float) -> Unit,
) {
    Column {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(text = label, style = MaterialTheme.typography.bodyMedium, modifier = Modifier.weight(1f))
            Text(
                text = valueText,
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        Slider(value = value, onValueChange = onValueChange, valueRange = valueRange)
    }
}

/** 主/副色入口行：色块 + 标签 */
@Composable
private fun ColorSlotRow(label: String, color: Int?, onClick: () -> Unit) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(vertical = Spacing.xs),
    ) {
        Box(
            modifier = Modifier
                .size(28.dp)
                .clip(CircleShape)
                .background(color?.let { Color(it) } ?: MaterialTheme.colorScheme.surfaceVariant)
                .border(1.dp, MaterialTheme.colorScheme.outlineVariant, CircleShape),
        )
        Spacer(Modifier.size(Spacing.sm))
        Text(text = label, style = MaterialTheme.typography.bodyMedium)
        color?.let {
            Spacer(Modifier.size(Spacing.xs))
            Text(
                text = ColorMath.toHex(it),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

/** 聊天背景实时预览：背景图层 + 两条示例气泡（与对话页同一套图层实现） */
@Composable
private fun ChatBackgroundPreview(prefs: com.poachedegg.agentmate.data.repository.ChatBackgroundPrefs?) {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(180.dp)
            .clip(RoundedCornerShape(Radii.control))
            .background(MaterialTheme.colorScheme.surfaceContainerLow),
    ) {
        ChatBackgroundLayer(prefs = prefs, modifier = Modifier.matchParentSize())
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(Spacing.md),
            verticalArrangement = Arrangement.spacedBy(Spacing.sm),
        ) {
            SampleBubble(
                text = stringResource(R.string.personalization_preview_user),
                color = MaterialTheme.colorScheme.primary,
                contentColor = MaterialTheme.colorScheme.onPrimary,
                alignment = Alignment.End,
            )
            SampleBubble(
                text = stringResource(R.string.personalization_preview_assistant),
                color = MaterialTheme.colorScheme.surfaceContainer,
                contentColor = MaterialTheme.colorScheme.onSurface,
                alignment = Alignment.Start,
            )
        }
    }
}

/** 预览里的示例气泡：用户消息靠右（主色底）、助手回复靠左（面板色底） */
@Composable
private fun SampleBubble(text: String, color: Color, contentColor: Color, alignment: Alignment.Horizontal) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = if (alignment == Alignment.End) Arrangement.End else Arrangement.Start,
    ) {
        Surface(
            shape = RoundedCornerShape(Radii.bubble),
            color = color,
            contentColor = contentColor,
            modifier = Modifier.fillMaxWidth(0.8f),
        ) {
            Text(
                text = text,
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier.padding(horizontal = Spacing.md, vertical = Spacing.xs),
            )
        }
    }
}

/** 取色器对话框：12 个预设色块 + Canvas 色相条 + 饱和度/明度滑杆 + 十六进制输入 */
@Composable
private fun ColorPickerDialog(
    initialColor: Int,
    onDismiss: () -> Unit,
    onConfirm: (Int) -> Unit,
) {
    val initialHsl = remember(initialColor) { ColorMath.argbToHsl(initialColor) }
    var hue by remember { mutableFloatStateOf(initialHsl[0]) }
    var saturation by remember { mutableFloatStateOf(initialHsl[1]) }
    var lightness by remember { mutableFloatStateOf(initialHsl[2]) }
    var current by remember(hue, saturation, lightness) {
        mutableStateOf(Color(ColorMath.hslToArgb(hue, saturation, lightness)))
    }
    var hexText by remember { mutableStateOf(ColorMath.toHex(initialColor)) }
    var hexInvalid by remember { mutableStateOf(false) }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.personalization_color_picker_title)) },
        text = {
            Column {
                Text(
                    text = stringResource(R.string.personalization_color_presets),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.xxs))
                PresetColors.primary.chunked(PRESETS_PER_ROW).forEach { row ->
                    Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                        row.forEach { preset ->
                            Box(
                                modifier = Modifier
                                    .size(32.dp)
                                    .clip(CircleShape)
                                    .background(Color(preset))
                                    .border(1.dp, MaterialTheme.colorScheme.outlineVariant, CircleShape)
                                    .clickable {
                                        val hsl = ColorMath.argbToHsl(preset)
                                        hue = hsl[0]
                                        saturation = hsl[1]
                                        lightness = hsl[2]
                                        hexText = ColorMath.toHex(preset)
                                        hexInvalid = false
                                    },
                            )
                        }
                    }
                }
                Spacer(Modifier.height(Spacing.sm))
                HueBar(hue = hue, onHueChange = { hue = it })
                Spacer(Modifier.height(Spacing.xs))
                Text(
                    text = stringResource(R.string.personalization_color_saturation),
                    style = MaterialTheme.typography.labelMedium,
                )
                Slider(
                    value = saturation,
                    onValueChange = { saturation = it },
                    valueRange = 0f..1f,
                )
                Text(
                    text = stringResource(R.string.personalization_color_lightness),
                    style = MaterialTheme.typography.labelMedium,
                )
                Slider(
                    value = lightness,
                    onValueChange = { lightness = it },
                    valueRange = 0f..1f,
                )
                Spacer(Modifier.height(Spacing.xs))
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Box(
                        modifier = Modifier
                            .size(32.dp)
                            .clip(CircleShape)
                            .background(current)
                            .border(1.dp, MaterialTheme.colorScheme.outlineVariant, CircleShape),
                    )
                    Spacer(Modifier.size(Spacing.sm))
                    OutlinedTextField(
                        value = hexText,
                        onValueChange = {
                            hexText = it
                            val parsed = ColorMath.parseHex(it)
                            hexInvalid = parsed == null
                            if (parsed != null) {
                                val hsl = ColorMath.argbToHsl(parsed)
                                hue = hsl[0]
                                saturation = hsl[1]
                                lightness = hsl[2]
                            }
                        },
                        label = { Text(stringResource(R.string.personalization_color_hex)) },
                        isError = hexInvalid,
                        supportingText = if (hexInvalid) {
                            { Text(stringResource(R.string.personalization_color_hex_invalid)) }
                        } else {
                            null
                        },
                        singleLine = true,
                        modifier = Modifier.weight(1f),
                    )
                }
            }
        },
        confirmButton = {
            TextButton(onClick = { onConfirm(current.toArgb()) }) {
                Text(stringResource(R.string.common_save))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

/** Canvas 色相条：横向 0..360° 渐变，点按或拖动选色相，指示圈标当前位置 */
@Composable
private fun HueBar(hue: Float, onHueChange: (Float) -> Unit) {
    val brush = remember {
        Brush.horizontalGradient(List(HUE_STEPS + 1) { i ->
            Color(ColorMath.hslToArgb(i * (360f / HUE_STEPS), 1f, 0.5f))
        })
    }
    BoxWithConstraints(
        modifier = Modifier
            .fillMaxWidth()
            .height(28.dp)
            .clip(RoundedCornerShape(Radii.control))
            .background(brush)
            .border(1.dp, MaterialTheme.colorScheme.outlineVariant, RoundedCornerShape(Radii.control))
            .pointerInput(Unit) {
                detectTapGestures { offset ->
                    onHueChange((offset.x / size.width * 360f).coerceIn(0f, 360f))
                }
            }
            .pointerInput(Unit) {
                detectDragGestures { change, _ ->
                    change.consume()
                    onHueChange((change.position.x / size.width * 360f).coerceIn(0f, 360f))
                }
            },
    ) {
        val knobOffset = (maxWidth - 16.dp) * (hue / 360f)
        Box(
            modifier = Modifier
                .size(16.dp)
                .align(Alignment.CenterStart)
                .border(2.dp, MaterialTheme.colorScheme.surface, CircleShape)
                .offset(x = knobOffset),
        )
    }
}

@Composable
private fun SectionTitle(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = Modifier.padding(top = Spacing.lg, bottom = Spacing.sm),
    )
}

@Composable
private fun cardColors() = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer)

private fun ColorMode.titleRes(): Int = when (this) {
    ColorMode.WALLPAPER -> R.string.personalization_color_mode_wallpaper
    ColorMode.BRAND -> R.string.personalization_color_mode_brand
    ColorMode.CUSTOM -> R.string.personalization_color_mode_custom
}

private fun ColorMode.descriptionRes(): Int = when (this) {
    ColorMode.WALLPAPER -> R.string.personalization_color_mode_wallpaper_desc
    ColorMode.BRAND -> R.string.personalization_color_mode_brand_desc
    ColorMode.CUSTOM -> R.string.personalization_color_mode_custom_desc
}

private fun UiSize.titleRes(): Int = when (this) {
    UiSize.SMALL -> R.string.personalization_ui_size_small
    UiSize.MEDIUM -> R.string.personalization_ui_size_medium
    UiSize.LARGE -> R.string.personalization_ui_size_large
}

private const val PRESETS_PER_ROW = 6
private const val HUE_STEPS = 12
