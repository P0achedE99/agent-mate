package com.poachedegg.agentmate.ui.components

import android.annotation.SuppressLint
import android.app.Activity
import android.app.Application
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.PorterDuff
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.util.Log
import android.view.View
import android.view.ViewGroup
import android.webkit.ConsoleMessage
import android.webkit.JavascriptInterface
import android.webkit.RenderProcessGoneDetail
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.FrameLayout
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.core.graphics.createBitmap
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import java.io.ByteArrayInputStream
import java.util.Locale
import kotlin.math.ceil

/**
 * 公式的 KaTeX 离屏渲染：进程级单例 WebView 加载 assets 内置页面（KaTeX 0.19.1，
 * MIT），逐个公式 katex.render 后量测紧致宽高，按设备密度截图成 ARGB 位图交给
 * MathRenderCache 缓存。选位图而不是内联 WebView 的理由：消息列表里保持位图，
 * 滚动性能与缓存命中路径与上一代公式位图渲染一致；WebView 只在进程里有一份，
 * 公式再多也不产生每公式一个 WebView 的内存与布局开销。
 *
 * 安全模型与 MermaidDiagramView 同源：页面 CSP 只放行本地 assets（脚本、样式、
 * 字体）与 data: 图片，WebView 关闭文件/内容访问与一切网络加载，shouldOverride
 * UrlLoading 全量拦截跳转，shouldInterceptRequest 对非 assets 请求一律返回空响应；
 * 公式源文本经 JSON 转义后作为字符串参数进入页面，桥方法只有三个且参数在宿主侧
 * 校验（宽高不合法按渲染失败处理，不取异常值设布局）。
 *
 * 健壮性：页面就绪握手超时、单次渲染超时、KaTeX 解析错误、WebView 渲染进程崩溃
 * 都按渲染失败处理（缓存 null，显示层回退公式源文本），不会崩溃或卡住列表；
 * 失败的宿主实例按有限次预算延迟重建，重建设备性问题不会无限循环。
 *
 * 线程模型：WebView 只在主线程创建与操作；render 挂起在 Dispatchers.Main 上，
 * 内部互斥锁保证同一时刻页面里只有一份公式（量测与截图针对当前内容）。
 */

/** 日志标签：页面与渲染问题必须可查，公式内容不进日志 */
private const val KATEX_LOG_TAG = "KaTeXMath"

/** 内置页面地址（assets/katex/katex.html，含 katex.min.js/css 与字体） */
private const val KATEX_PAGE_URL = "file:///android_asset/katex/katex.html"

/** 单次渲染超时：KaTeX 渲染是同步计算，正常毫秒级完成，超时按失败回退 */
internal const val KATEX_RENDER_TIMEOUT_MS = 5_000L

/** 页面就绪握手超时：脚本被拒载等情况下页面上不会有任何回调，必须有出口 */
internal const val KATEX_PAGE_READY_TIMEOUT_MS = 8_000L

/**
 * 挂窗宿主的固定截图视口：宽 2048（病态超宽公式按此压字号，与缓存位图 4096
 * 上限内留出保护边），高 1024（一屏以内的块级公式富余）。固定尺寸是帧稳定
 * 的前提：WebView 挂到窗口上之后由系统按固定尺寸布局与提交帧，截图不再与
 * 每公式一次的视图改尺寸竞争。
 */
internal const val KATEX_VIEW_WIDTH_PX = 2048
internal const val KATEX_VIEW_HEIGHT_PX = 1024

internal object KaTeXMathRenderer {

    /** 死亡宿主的重建预算：设备级故障（WebView 拒载等）重试有限次，不无限循环 */
    private const val MAX_REBUILDS = 3

    /** 桥回传宽高的合理上界（css px）：超出即视为异常回传，按失败处理 */
    internal const val MAX_MEASURED_CSS = 100_000

    private var installed = false
    private var appContext: Context? = null
    private var host: KaTeXHost? = null
    private val renderMutex = Mutex()

    /** 前台活动：离屏 WebView 挂到它的窗口上，Chromium 才有稳定的 vsync 帧 */
    internal var foregroundActivity: Activity? = null

    /** 应用启动时注入唯一的 app context（幂等；见 AgentMateApp.onCreate） */
    fun ensureInstalled(context: Context) {
        if (installed) return
        installed = true
        appContext = context.applicationContext
        (appContext as? Application)?.registerActivityLifecycleCallbacks(
            object : Application.ActivityLifecycleCallbacks {
                override fun onActivityResumed(activity: Activity) {
                    foregroundActivity = activity
                }

                override fun onActivityDestroyed(activity: Activity) {
                    if (foregroundActivity === activity) foregroundActivity = null
                    // 离屏 WebView 挂在该活动的窗口上：活动销毁即判死宿主，防泄漏
                    host?.let { current ->
                        if (current.isHostedBy(activity)) {
                            host = null
                            current.destroy()
                        }
                    }
                }

                // 其余回调与公式渲染无关，留空
                override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) {}
                override fun onActivityStarted(activity: Activity) {}
                override fun onActivityPaused(activity: Activity) {}
                override fun onActivityStopped(activity: Activity) {}
                override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) {}
            }
        )
    }

    /**
     * 渲染一个公式键；失败返回 null（调用方缓存 null 并用源文本兜底）。
     * 取消传播：发起方取消只影响它自己（缓存层已用独立作用域兜住计算）。
     */
    suspend fun render(key: MathRenderKey): ImageBitmap? {
        val context = appContext ?: return null
        return withContext(Dispatchers.Main) {
            try {
                renderMutex.withLock {
                    var bitmap: ImageBitmap? = null
                    for (attempt in 0..MAX_REBUILDS) {
                        val current = host ?: runCatching { KaTeXHost(context) }
                            .onFailure { Log.w(KATEX_LOG_TAG, "WebView 创建失败：${it.javaClass.simpleName}") }
                            .getOrNull()
                        if (current == null) break
                        host = current
                        bitmap = current.render(key)
                        if (!current.isDead) break
                        // 宿主已判死（握手超时/渲染进程崩溃/超时自杀）：销毁重建再试
                        host = null
                        current.destroy()
                        bitmap = null
                    }
                    bitmap
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                Log.w(KATEX_LOG_TAG, "渲染管线异常：${e.javaClass.simpleName}")
                null
            }
        }
    }
}

/**
 * JS 桥：WebView 的 JavaBridge 线程不能直接碰挂起状态，统一 post 回主线程。
 * 三个方法只回传 token 化的量测结果、错误与页面就绪握手；宽高是 JS 侧取整后的
 * 整数，异常值（NaN 转换结果、负数、离谱大数）由宿主在 isPlausibleMeasuredSize
 * 里挡下。构造回调命名刻意避开成员方法名（同名时 Kotlin 调用解析会把桥里的
 * lambda 调到成员方法自己，形成主线程自递归，见 MermaidBridge 的教训）。
 */
internal class KaTeXMathBridge(
    private val readyCallback: (Int) -> Unit,
    private val resultCallback: (token: Int, width: Int, height: Int) -> Unit,
    private val errorCallback: (token: Int, message: String) -> Unit,
    private val post: (() -> Unit) -> Unit,
) {
    @JavascriptInterface
    fun onPageReady(dprScaled: Int) {
        post { readyCallback(dprScaled) }
    }

    @JavascriptInterface
    fun onResult(token: Int, width: Int, height: Int) {
        post { resultCallback(token, width, height) }
    }

    @JavascriptInterface
    fun onError(token: Int, message: String?) {
        val fresh = message ?: ""
        post { errorCallback(token, fresh) }
    }
}

/** 公式颜色转 CSS 颜色串：不透明走 #RRGGBB，带透明度走 #RRGGBBAA（纯函数，便于单测） */
internal fun mathColorCss(argb: Int): String {
    val alpha = (argb ushr 24) and 0xFF
    val rgb = argb and 0x00FFFFFF
    return if (alpha == 0xFF) {
        String.format(Locale.ROOT, "#%06X", rgb)
    } else {
        String.format(Locale.ROOT, "#%06X%02X", rgb, alpha)
    }
}

/** 位图字号换算成页面 css 字号：WebView 的 1 css px = density 物理像素（纯函数，便于单测） */
internal fun katexFontCssPx(sizePx: Int, density: Float): Float =
    if (density > 0f) sizePx / density else 0f

/** css 尺寸换算截图位图尺寸（物理 px，向上取整；纯函数，便于单测） */
internal fun captureSizePx(cssSize: Int, density: Float): Int = ceil(cssSize * density).toInt()

/** 桥回传宽高的合法性校验：至少 1 css px，且不超过异常回报上界（纯函数，便于单测） */
internal fun isPlausibleMeasuredSize(width: Int, height: Int): Boolean =
    width in 1..KaTeXMathRenderer.MAX_MEASURED_CSS && height in 1..KaTeXMathRenderer.MAX_MEASURED_CSS

/**
 * JSON 字符串字面量转义（含引号包裹）：公式源文本与颜色串进入页面脚本的唯一
 * 通道，必须保证转义后的字面量在 JS 里恒等于原串（反引号脚本注入的唯一防线）。
 * 纯 Kotlin 实现：JVM 单测的 android.jar 桩会把 org.json.JSONObject.quote 替成
 * 返回默认值的空壳，不能用于会被单测断言的组装函数。
 */
internal fun jsonQuote(value: String): String {
    val sb = StringBuilder(value.length + 2)
    sb.append('"')
    for (ch in value) {
        when {
            ch == '\\' -> sb.append("\\\\")
            ch == '"' -> sb.append("\\\"")
            ch == '\n' -> sb.append("\\n")
            ch == '\r' -> sb.append("\\r")
            ch == '\t' -> sb.append("\\t")
            ch < ' ' -> sb.append(String.format(Locale.ROOT, "\\u%04X", ch.code))
            else -> sb.append(ch)
        }
    }
    sb.append('"')
    return sb.toString()
}

/**
 * 组装下发页面的渲染脚本：token 与公式经 JSON 转义，异常由页面侧 catch 回报。
 * 纯函数便于单测（断言转义与参数就位，不执行 JS）。
 */
internal fun buildRenderScript(
    token: Int,
    latex: String,
    displayMode: Boolean,
    colorCss: String,
    fontCssPx: Float,
): String =
    "try { window.renderMath($token, ${jsonQuote(latex)}, $displayMode, " +
        "${jsonQuote(colorCss)}, ${fontCssPx.formatJsNumber()}) }" +
        " catch (e) { window.AmBridge && window.AmBridge.onError($token, String(e)) }"

/** 浮点数的 JS 字面量：固定小数点与 Locale.ROOT，避免平台小数分隔符差异 */
private fun Float.formatJsNumber(): String = String.format(Locale.ROOT, "%.3f", this)

/** 桥回传的单次量测结果 */
private sealed interface MeasureOutcome {
    data class Size(val widthCss: Int, val heightCss: Int) : MeasureOutcome
    data class Failure(val message: String) : MeasureOutcome
}

/**
 * 离屏 WebView 宿主：整个进程最多一份（由 KaTeXMathRenderer 持有），页面加载后
 * 常驻，逐公式渲染。WebView 以固定尺寸挂到前台活动的窗口上（屏幕外平移，
 * 不可触达、不进无障碍树）——未挂窗的 WebView 没有稳定的 vsync 帧提交，逐公式
 * 改视图尺寸后立即截图会拿到空白或只栅格化了一部分的帧（首版实测：位图缺块、
 * 右侧被裁）。固定尺寸 + 挂窗后，帧随 vsync 稳定提交，量测的两轮 rAF 又保证
 * 内容变化至少落过两帧，截图时当前内容必然已提交。
 * 失败出口与 MermaidHost 相同的两层：页面就绪握手（字体预热完成后回调）从
 * loadUrl 起计时；握手通过后的每次渲染再挂 5 秒超时。渲染进程崩溃或判死
 * （dead）后不再向该 WebView 发送任何指令。
 */
private class KaTeXHost(private val context: Context) {

    private val main = Handler(Looper.getMainLooper())

    /** 宿主侧备用的 css→物理像素比例；页面握手时上报的 devicePixelRatio 优先 */
    private val fallbackDensity = context.resources.displayMetrics.density

    /** 页面实际的 css→物理像素比例：握手时随 dpr 上报（放大 100 倍取整），
     *  截图窗口与页面缩放自洽（WebView 的缩放未必等于宿主 resources 的 density） */
    private var pageDensity = 0f

    /** 页面就绪握手结果：true 就绪 / false 初始化失败 */
    private val pageReady = CompletableDeferred<Boolean>()

    /** 固定视口的首次布局完成：true 已布局 / false 宿主判死（等待者放行） */
    private val laidOut = CompletableDeferred<Boolean>()

    /** 挂靠的活动窗口（宿主存活期间持有；活动销毁时由渲染器判死并销毁） */
    private var hostingActivity: Activity? = null

    /** 固定尺寸截图的复用画布：每公式新建 8MB 位图不可接受 */
    private val scratchBitmap = createBitmap(KATEX_VIEW_WIDTH_PX, KATEX_VIEW_HEIGHT_PX)
    private val scratchCanvas = Canvas(scratchBitmap)

    /** 当前在途渲染：token 对应的量测结果槽位 */
    private var pendingToken = -1
    private var pendingMeasure: CompletableDeferred<MeasureOutcome>? = null
    private var token = 0
    private var dead = false
    private var destroyed = false
    private var renderTimeout: Runnable? = null
    private var pageReadyTimeout: Runnable? = null

    val isDead: Boolean get() = dead

    fun isHostedBy(activity: Activity): Boolean = hostingActivity === activity

    private val bridge = KaTeXMathBridge(
        readyCallback = { dprScaled -> handlePageReady(dprScaled) },
        resultCallback = { arrivedToken, width, height ->
            handleMeasure(arrivedToken, MeasureOutcome.Size(width, height))
        },
        errorCallback = { arrivedToken, message ->
            handleMeasure(arrivedToken, MeasureOutcome.Failure(message))
        },
        post = { action -> main.post(action) },
    )

    val view: WebView = buildWebView(context)

    init {
        // 从 loadUrl 起计时的握手超时：与页面事件完全无关，脚本拒载也照常触发
        schedulePageReadyTimeout()
        attachToActivityWindow()
    }

    /** 以固定尺寸挂到前台活动的窗口：屏幕外平移、不参与无障碍与触控 */
    private fun attachToActivityWindow() {
        val activity = KaTeXMathRenderer.foregroundActivity
        if (activity == null) {
            Log.w(KATEX_LOG_TAG, "无前台活动，WebView 未挂窗，截图帧可能不完整")
            laidOut.complete(true) // 直接进入未挂窗兜底路径，别卡住等待者
            return
        }
        val decor = activity.window.decorView as? ViewGroup
        if (decor == null) {
            Log.w(KATEX_LOG_TAG, "活动窗口不支持挂载，WebView 未挂窗")
            laidOut.complete(true)
            return
        }
        hostingActivity = activity
        view.translationX = -(KATEX_VIEW_WIDTH_PX + 64).toFloat()
        view.importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
        view.contentDescription = null
        view.isFocusable = false
        view.isClickable = false
        view.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ ->
            if (!laidOut.isCompleted && view.width == KATEX_VIEW_WIDTH_PX) laidOut.complete(true)
        }
        decor.addView(
            view,
            FrameLayout.LayoutParams(KATEX_VIEW_WIDTH_PX, KATEX_VIEW_HEIGHT_PX),
        )
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun buildWebView(context: Context): WebView = WebView(context).apply {
        settings.javaScriptEnabled = true
        // 离线兜底：assets 之外的任何网络加载一律直接失败
        settings.blockNetworkLoads = true
        settings.blockNetworkImage = true
        settings.cacheMode = WebSettings.LOAD_NO_CACHE
        // assets（file:///android_asset）不受 allowFileAccess 影响，本地文件系统则被禁止
        settings.allowFileAccess = false
        settings.allowContentAccess = false
        @Suppress("DEPRECATION")
        settings.allowFileAccessFromFileURLs = false
        @Suppress("DEPRECATION")
        settings.allowUniversalAccessFromFileURLs = false
        settings.mediaPlaybackRequiresUserGesture = true
        settings.javaScriptCanOpenWindowsAutomatically = false
        settings.setGeolocationEnabled(false)
        settings.setSupportZoom(false)
        settings.builtInZoomControls = false
        settings.displayZoomControls = false
        // 固定文字缩放：公式字号由宿主显式下发（含用户字号倍率），系统 textZoom
        // 不能再叠加放大，否则截图字号与换算的截图窗口不一致
        settings.textZoom = 100
        setBackgroundColor(android.graphics.Color.TRANSPARENT)
        isVerticalScrollBarEnabled = false
        isHorizontalScrollBarEnabled = false
        addJavascriptInterface(bridge, "AmBridge")
        webViewClient = object : WebViewClient() {
            // 页面不提供任何可交互内容：一切形式的跳转一律拦下
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean = true

            // 只放行本应用 assets 的请求，其余（含一切网络请求）返回空响应
            override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest): WebResourceResponse? {
                val url = request.url
                val allowed = url.scheme == "file" && url.path?.startsWith("/android_asset/") == true
                if (allowed) return null
                return WebResourceResponse("text/plain", "utf-8", ByteArrayInputStream(ByteArray(0)))
            }

            override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
                Log.w(
                    KATEX_LOG_TAG,
                    "load error ${request.url ?: "?"}: ${(error.description?.toString() ?: "").take(200)}",
                )
                // 主框架加载失败（assets 读取异常等）判初始化失败；子资源只留痕
                if (request.isForMainFrame) failPage()
            }

            override fun onRenderProcessGone(view: WebView, detail: RenderProcessGoneDetail): Boolean {
                // 渲染进程被系统回收时系统默认处置（返回 false）会把应用进程一起杀掉，
                // 必须接管：判死并让渲染器走重建路径（本 WebView 已失效）
                Log.w(KATEX_LOG_TAG, "render process gone")
                dead = true
                cancelRenderTimeout()
                pendingMeasure?.complete(MeasureOutcome.Failure("render process gone"))
                pageReady.complete(false)
                return true
            }
        }
        webChromeClient = object : WebChromeClient() {
            override fun onConsoleMessage(consoleMessage: ConsoleMessage): Boolean {
                // 页面 console 只留级别、来源与消息前 200 字符，公式内容不进日志
                Log.w(
                    KATEX_LOG_TAG,
                    "console ${consoleMessage.messageLevel()} " +
                        "${(consoleMessage.sourceId() ?: "").take(200)}:${consoleMessage.lineNumber()} " +
                        (consoleMessage.message() ?: "").take(200),
                )
                return true
            }
        }
        loadUrl(KATEX_PAGE_URL)
    }

    /**
     * 渲染一个公式键：等页面就绪与视口布局 → 下发渲染 → 等量测结果 → 超出固定
     * 视口的公式压一档字号重渲 → 截图裁切。返回 null 表示失败（解析错误、超时、
     * 宿主死亡）。
     */
    suspend fun render(key: MathRenderKey): ImageBitmap? {
        if (dead || key.sizePx <= 0) return null
        if (!pageReady.await()) return null
        if (dead || pageDensity <= 0f) return null
        if (!laidOut.await()) return null
        if (dead || pageDensity <= 0f) return null
        // 固定视口（2048px）比缓存位图上限（4096px）小：压字号阈值跟随视口，
        // 公式必须完整落在截图窗口内
        val captureCap = minOf(MAX_MATH_BITMAP_DIM, KATEX_VIEW_WIDTH_PX - 2)
        var measured = measureOnce(key, katexFontCssPx(key.sizePx, pageDensity)) ?: return null
        val longestPx = captureSizePx(maxOf(measured.widthCss, measured.heightCss), pageDensity)
        if (longestPx > captureCap) {
            // 病态超宽公式：按既有口径把渲染字号压一档重渲一次（显示层横向滚动），
            // 截图取压字号后的量测结果
            val downscaled = resolveMathRenderSizePx(key.sizePx, longestPx, captureCap)
            measured = measureOnce(key, katexFontCssPx(downscaled, pageDensity)) ?: return null
        }
        val bitmap = capture(measured.widthCss, measured.heightCss)
        if (bitmap != null) {
            // 成功也留一行痕（不含公式内容）：真机上量测/截图错位可从日志对数
            Log.i(
                KATEX_LOG_TAG,
                "rendered ${measured.widthCss}x${measured.heightCss} css, " +
                    "dpr=$pageDensity, capture=${bitmap.width}x${bitmap.height}px",
            )
        }
        return bitmap
    }

    /** 单次渲染：token 化下发脚本，等桥回传量测或超时 */
    private suspend fun measureOnce(key: MathRenderKey, fontCssPx: Float): MeasureOutcome.Size? {
        if (dead || fontCssPx <= 0f) return null
        token += 1
        val expected = token
        val deferred = CompletableDeferred<MeasureOutcome>()
        pendingToken = expected
        pendingMeasure = deferred
        view.evaluateJavascript(
            buildRenderScript(expected, key.formula, key.display, mathColorCss(key.colorArgb), fontCssPx),
            null,
        )
        scheduleRenderTimeout(expected)
        val outcome = try {
            deferred.await()
        } finally {
            cancelRenderTimeout()
            if (pendingToken == expected) {
                pendingToken = -1
                pendingMeasure = null
            }
        }
        if (dead) return null
        return when (outcome) {
            is MeasureOutcome.Size -> outcome.takeIf { isPlausibleMeasuredSize(it.widthCss, it.heightCss) }
            is MeasureOutcome.Failure -> {
                Log.w(KATEX_LOG_TAG, "render error: ${outcome.message.take(200)}")
                null
            }
        }
    }

    /**
     * 量测通过：把当前帧截图成 ARGB 位图并按量测尺寸裁切（带 1px 透明保护边）。
     * 视图以固定尺寸挂窗、由系统布局，截图只在复用画布上取当前已提交的帧——
     * 量测前的两轮 rAF 保证了内容变化至少提交过两帧，这里不再有尺寸竞争。
     */
    private fun capture(widthCss: Int, heightCss: Int): ImageBitmap? {
        if (dead || pageDensity <= 0f) return null
        // +1px 透明保护边：量测向上取整的残余小数不会把公式边缘裁掉
        val widthPx = (captureSizePx(widthCss, pageDensity) + 1)
            .coerceIn(1, minOf(KATEX_VIEW_WIDTH_PX, view.width))
        val heightPx = (captureSizePx(heightCss, pageDensity) + 1)
            .coerceIn(1, minOf(KATEX_VIEW_HEIGHT_PX, view.height))
        if (widthPx <= 0 || heightPx <= 0) return null
        scratchCanvas.drawColor(Color.TRANSPARENT, PorterDuff.Mode.CLEAR)
        view.draw(scratchCanvas)
        val cropped = Bitmap.createBitmap(scratchBitmap, 0, 0, widthPx, heightPx)
        return cropped.asImageBitmap()
    }

    /** 桥回传回流：过期 token 直接丢弃，只完成当前在途的量测槽位 */
    private fun handleMeasure(arrivedToken: Int, outcome: MeasureOutcome) {
        if (arrivedToken != pendingToken) return
        pendingMeasure?.complete(outcome)
    }

    /** 渲染超时兜底：到点仍无结果就作废 token 并按失败完成（晚到结果一并丢弃） */
    private fun scheduleRenderTimeout(expected: Int) {
        cancelRenderTimeout()
        val timeout = Runnable {
            renderTimeout = null
            if (dead || pendingToken != expected) return@Runnable
            pendingMeasure?.complete(MeasureOutcome.Failure("render timeout"))
        }
        renderTimeout = timeout
        main.postDelayed(timeout, KATEX_RENDER_TIMEOUT_MS)
    }

    private fun cancelRenderTimeout() {
        renderTimeout?.let { main.removeCallbacks(it) }
        renderTimeout = null
    }

    /** 握手到达：字体预热完成，页面缩放一并上报，挂起的渲染请求（如有）自然放行 */
    private fun handlePageReady(dprScaled: Int) {
        if (dead) {
            Log.w(KATEX_LOG_TAG, "page ready after timeout, ignored")
            return
        }
        cancelPageReadyTimeout()
        // 异常 dpr（未取到、离谱值）退回宿主 density：渲染至少可试，量测错位再谈
        pageDensity = (dprScaled / 100.0f).takeIf { it in 0.5f..8f } ?: fallbackDensity
        Log.i(KATEX_LOG_TAG, "page ready dpr=$pageDensity")
        pageReady.complete(true)
    }

    /** 页面就绪握手超时：判死并放行（false）挂起的等待者，后续请求按失败回退 */
    private fun schedulePageReadyTimeout() {
        cancelPageReadyTimeout()
        val timeout = Runnable {
            pageReadyTimeout = null
            if (pageReady.isCompleted || dead) return@Runnable
            Log.w(KATEX_LOG_TAG, "page ready handshake timeout")
            failPage()
        }
        pageReadyTimeout = timeout
        main.postDelayed(timeout, KATEX_PAGE_READY_TIMEOUT_MS)
    }

    private fun cancelPageReadyTimeout() {
        pageReadyTimeout?.let { main.removeCallbacks(it) }
        pageReadyTimeout = null
    }

    /** 初始化失败：判死、放行等待者（false）；重建交给 KaTeXMathRenderer 的预算循环 */
    private fun failPage() {
        if (dead) return
        dead = true
        cancelRenderTimeout()
        pendingMeasure?.complete(MeasureOutcome.Failure("page init failed"))
        pageReady.complete(false)
    }

    fun destroy() {
        // dead 与 destroyed 分开：判死（超时/崩溃等）先于重建循环里的 destroy 调用，
        // 销毁动作必须真正执行（摘视图、destroy），不能用 dead 短路
        if (destroyed) return
        destroyed = true
        dead = true
        cancelRenderTimeout()
        cancelPageReadyTimeout()
        if (!pageReady.isCompleted) pageReady.complete(false)
        if (!laidOut.isCompleted) laidOut.complete(false)
        pendingMeasure?.complete(MeasureOutcome.Failure("host destroyed"))
        (view.parent as? ViewGroup)?.removeView(view)
        hostingActivity = null
        view.destroy()
    }
}
