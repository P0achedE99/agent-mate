package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.local.ChatBackgroundStore
import com.poachedegg.agentmate.data.local.PreferencesDataSource
import com.poachedegg.agentmate.ui.theme.ChatBackgroundMath
import com.poachedegg.agentmate.ui.theme.ColorMode
import com.poachedegg.agentmate.ui.theme.UiSize
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.combine
import javax.inject.Inject
import javax.inject.Singleton

/** 聊天背景图偏好（图本体在应用私有目录，这里只存标记与显示参数） */
data class ChatBackgroundPrefs(
    /** 图片文件路径；null = 未设置（对话页不画背景） */
    val path: String?,
    /** 亮度 -100..+100 */
    val brightness: Int,
    /** 模糊度 0..25dp */
    val blurDp: Int,
    /** 暗化遮罩 0..100% */
    val dimPercent: Int,
)

/** 个性化偏好聚合（全部只存本地） */
data class PersonalizationPrefs(
    val colorMode: ColorMode = ColorMode.WALLPAPER,
    /** 自定义主/副色（ARGB）；非 CUSTOM 模式可为 null */
    val customPrimary: Int? = null,
    val customSecondary: Int? = null,
    val uiSize: UiSize = UiSize.MEDIUM,
    /** 无背景图时为 null */
    val chatBackground: ChatBackgroundPrefs? = null,
)

/** 外观偏好仓库：个性化偏好的读写入口与聊天背景图的文件管理 */
interface AppearanceRepository {
    /** 个性化偏好聚合流 */
    val personalization: Flow<PersonalizationPrefs>

    suspend fun setColorMode(mode: ColorMode)
    suspend fun setCustomColors(primary: Int, secondary: Int)
    suspend fun setUiSize(size: UiSize)

    /**
     * 从相册选图导入背景图（收选图器回传的 URI 字符串，解析在本仓库做，
     * 让 ViewModel 与 JVM 单测不依赖 android.net.Uri）；
     * 成功后背景标记置位、参数保持当前值。
     */
    suspend fun importChatBackground(uriString: String): Boolean

    /** 更新背景图显示参数（亮度/模糊/暗化），滑杆拖动时逐次写入 */
    suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int)

    /** 恢复默认：清图片本体与全部参数 */
    suspend fun resetChatBackground()
}

@Singleton
class AppearanceRepositoryImpl @Inject constructor(
    private val prefs: PreferencesDataSource,
    private val backgroundStore: ChatBackgroundStore,
) : AppearanceRepository {

    override val personalization: Flow<PersonalizationPrefs> = combine(
        combine(
            prefs.colorModeRaw,
            prefs.legacyDynamicColor,
            prefs.customPrimary,
            prefs.customSecondary,
            prefs.uiSizeRaw,
        ) { mode, legacyDynamic, primary, secondary, size ->
            AppearanceCore(mode, legacyDynamic, primary, secondary, size)
        },
        combine(
            prefs.chatBackgroundBrightness,
            prefs.chatBackgroundBlurDp,
            prefs.chatBackgroundDimPercent,
        ) { brightness, blurDp, dimPercent -> ChatBackgroundParams(brightness, blurDp, dimPercent) },
        prefs.chatBackgroundImported,
    ) { core, params, imported ->
        // 偏好标记为已导入但文件丢失（清数据/换机恢复）时视为未设置
        val path = if (imported) backgroundStore.pathOrNull() else null
        PersonalizationPrefs(
            colorMode = ColorMode.resolve(core.modeRaw, core.legacyDynamicColor),
            customPrimary = core.customPrimary,
            customSecondary = core.customSecondary,
            uiSize = UiSize.fromRaw(core.uiSizeRaw),
            chatBackground = path?.let {
                ChatBackgroundPrefs(
                    path = it,
                    brightness = params.brightness.coerceIn(
                        ChatBackgroundMath.BRIGHTNESS_MIN,
                        ChatBackgroundMath.BRIGHTNESS_MAX,
                    ),
                    blurDp = params.blurDp.coerceIn(0, ChatBackgroundMath.BLUR_MAX_DP),
                    dimPercent = params.dimPercent.coerceIn(0, ChatBackgroundMath.DIM_MAX_PERCENT),
                )
            },
        )
    }

    /** 配色方式与界面大小的原始偏好值（内部聚合用） */
    private data class AppearanceCore(
        val modeRaw: String?,
        val legacyDynamicColor: Boolean?,
        val customPrimary: Int?,
        val customSecondary: Int?,
        val uiSizeRaw: String?,
    )

    /** 背景图三个显示参数（内部聚合用） */
    private data class ChatBackgroundParams(val brightness: Int, val blurDp: Int, val dimPercent: Int)

    override suspend fun setColorMode(mode: ColorMode) = prefs.setColorMode(mode.raw)

    override suspend fun setCustomColors(primary: Int, secondary: Int) =
        prefs.setCustomColors(primary, secondary)

    override suspend fun setUiSize(size: UiSize) = prefs.setUiSize(size.raw)

    override suspend fun importChatBackground(uriString: String): Boolean {
        val ok = backgroundStore.import(uriString)
        if (ok) prefs.setChatBackgroundImported()
        return ok
    }

    override suspend fun setChatBackgroundParams(brightness: Int, blurDp: Int, dimPercent: Int) =
        prefs.setChatBackgroundParams(
            brightness = brightness.coerceIn(
                ChatBackgroundMath.BRIGHTNESS_MIN,
                ChatBackgroundMath.BRIGHTNESS_MAX,
            ),
            blurDp = blurDp.coerceIn(0, ChatBackgroundMath.BLUR_MAX_DP),
            dimPercent = dimPercent.coerceIn(0, ChatBackgroundMath.DIM_MAX_PERCENT),
        )

    override suspend fun resetChatBackground() {
        backgroundStore.delete()
        prefs.clearChatBackground()
    }
}
