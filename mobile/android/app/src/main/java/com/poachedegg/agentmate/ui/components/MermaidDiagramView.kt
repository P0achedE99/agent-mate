package com.poachedegg.agentmate.ui.components

import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Color
import android.os.Handler
import android.os.Looper
import android.util.Log
import android.webkit.ConsoleMessage
import android.webkit.JavascriptInterface
import android.webkit.RenderProcessGoneDetail
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.luminance
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalWindowInfo
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.Radii
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject
import org.xml.sax.InputSource
import java.io.StringReader
import javax.xml.XMLConstants
import javax.xml.parsers.DocumentBuilderFactory
import javax.xml.transform.OutputKeys
import javax.xml.transform.TransformerFactory
import javax.xml.transform.dom.DOMSource
import javax.xml.transform.stream.StreamResult
import org.w3c.dom.Attr
import org.w3c.dom.Element
import org.w3c.dom.Node

/**
 * ```mermaid 代码块的离线渲染：WebView 加载 APK assets 里内置的 mermaid 脚本
 * （mermaid.html + mermaid.min.js + mermaid-init.js），不出网、不加载远程资源。
 * 没有原生 Mermaid 实现，这是唯一可行路径；渲染失败（语法错误、脚本未就绪、
 * 净化失败）回退为普通代码块。
 *
 * 图源文本来自模型输出，是不可信内容，防线有三层：
 * 1. 渲染前剥掉 `%%{...}%%` 指令（初始化参数写死在 mermaid-init.js 里）；
 * 2. 页面内容安全策略（mermaid.html 顶部 meta）+ WebView 各项安全设置 + 跳转拦截；
 * 3. 渲染结果按白名单重建 SVG（sanitizeMermaidSvg），只有净化过的 SVG 才会进
 *    缓存和页面。内置 mermaid 9.4.3 的 'strict' 模式只是 DOMPurify 默认净化，
 *    挡不住内容注入，暂不升级（升级要核对约 3 MB 脚本），所以这里的独立净化
 *    是与 Mermaid 版本无关的最终防线。
 */

/** 流式输出时图定义频繁变化，渲染加防抖：停顿超过这个间隔才真正进渲染管线 */
internal const val MERMAID_RENDER_DEBOUNCE_MS = 400L

/** 宽度变化（旋转/分屏拖动）后的重新量测防抖，量测是轻操作，间隔可以短一些 */
private const val MERMAID_REMEASURE_DEBOUNCE_MS = 150L

/** 页面就绪握手超时：从 loadUrl 起计时，脚本被拒载等情况下页面上不会有任何回调 */
internal const val MERMAID_PAGE_READY_TIMEOUT_MS = 8_000L

/** 单次渲染的超时：病态的图定义可能把 mermaid 的同步计算长时间卡住，必须给失败留出口 */
internal const val MERMAID_RENDER_TIMEOUT_MS = 15_000L

/** WebView 页面与加载问题的日志标签：网页报错必须可查，不能靠猜 */
private const val MERMAID_LOG_TAG = "MermaidView"

/** 日志里消息的最长长度：错误说明够用即可，不把图定义写进日志 */
private fun logClip(value: String?): String = (value ?: "").take(200)

/** 回报高度的合理下界：0 或负数的高度只会把图压没 */
internal const val MERMAID_MIN_HEIGHT_PX = 1

/** 回报高度的上界倍数：正常图不会超过几屏，异常回报（如 Int.MAX_VALUE）在这里截住 */
internal const val MERMAID_MAX_HEIGHT_SCREEN_RATIO = 4

/** 未量测到高度前的初始占位高度（dp）：布局高度必须有一个非零初值，首帧不塌缩 */
internal const val MERMAID_INITIAL_HEIGHT_DP = 160

/** 回报高度钳制到 [1px, 4×屏高]：布局高度不再由 JS 回报值直接决定（纯函数便于单测） */
internal fun clampMermaidHeightPx(rawCssPx: Int, densityPxPerCssPx: Float, screenHeightPx: Int): Int =
    (rawCssPx * densityPxPerCssPx)
        .toInt()
        .coerceIn(MERMAID_MIN_HEIGHT_PX, screenHeightPx * MERMAID_MAX_HEIGHT_SCREEN_RATIO)

/**
 * 剥掉图源码里的 `%%{...}%%` 指令（`%%{init: ...}%%` 等能改 htmlLabels、
 * dompurifyConfig 等配置，mermaid 9.4.3 无法禁用图内指令，渲染前直接剥掉）。
 * 指令体可能含嵌套大括号，所以匹配到最近的 `%%` 结束，而不是最近的 `}`。
 */
internal fun stripMermaidDirectives(code: String): String =
    code.replace(Regex("%%\\{[\\s\\S]*?%%"), "")

/** 已渲染 SVG 的缓存（源码 + 主题为键）：滚动回滚过的消息直接注入 SVG，不再进 JS 重渲染。
 *  只存 sanitizeMermaidSvg 净化过的 SVG——缓存复用走 innerHTML，绝不能绕过净化 */
internal object MermaidSvgCache {
    private const val MAX_ENTRIES = 8
    private val cache = LinkedHashMap<String, String>(16, 0.75f, true)

    @Synchronized
    fun peek(code: String, dark: Boolean): String? = cache[cacheKey(code, dark)]

    @Synchronized
    fun put(code: String, dark: Boolean, svg: String) {
        cache[cacheKey(code, dark)] = svg
        val iterator = cache.entries.iterator()
        while (cache.size > MAX_ENTRIES && iterator.hasNext()) {
            iterator.next()
            iterator.remove()
        }
    }

    private fun cacheKey(code: String, dark: Boolean) = "${if (dark) 'd' else 'l'}|$code"
}

/**
 * JS 桥：WebView 的 JavaBridge 线程不能直接碰 Compose 状态，统一 post 回主线程。
 * post 由构造注入（生产传主线程 Handler.post，测试传同步执行），转发逻辑可在 JVM
 * 单元测试里直接验证。
 */
internal class MermaidBridge(
    private val onSvg: (token: Int, svg: String) -> Unit,
    private val onHeight: (cssHeight: Int) -> Unit,
    private val onFailure: (token: Int, message: String) -> Unit,
    private val onReady: () -> Unit,
    private val post: (() -> Unit) -> Unit,
) {
    // 构造回调不能与 @JavascriptInterface 成员方法同名：Kotlin 的调用解析里同名
    // 成员函数优先于函数类型属性的 invoke 约定，lambda 里的 onSvgResult() 会调到
    // 成员方法自己而不是构造回调，形成 post→执行→再 post 的主线程无限循环（活锁）

    @JavascriptInterface
    fun onSvgResult(token: Int, svg: String?) {
        val freshSvg = svg ?: ""
        post { onSvg(token, freshSvg) }
    }

    @JavascriptInterface
    fun onMeasured(cssHeight: Int) {
        post { onHeight(cssHeight) }
    }

    @JavascriptInterface
    fun onError(token: Int, message: String?) {
        val freshMessage = message ?: ""
        post { onFailure(token, freshMessage) }
    }

    @JavascriptInterface
    fun onPageReady() {
        post { onReady() }
    }
}

/**
 * WebView 与其生命周期的宿主：整个组合期间只有这一个实例（在 AndroidView 的
 * factory 里创建、onRelease 里销毁），图定义变化经 update 提交、防抖后下发，
 * 流式输出不再每个增量新建一个 WebView。
 * 失败出口有两层：页面就绪握手（mermaid-init.js 成功执行后回调 onReady）从
 * loadUrl 起计时，超时判初始化失败；握手通过后的每次渲染再挂 15 秒超时。
 * 之前只有第二层、且它挂在 pageReady 门禁之后——脚本被拒载时门禁永不打开，
 * 管线在提交与渲染之间静默卡死，实测连超时都不会来。渲染进程崩溃或宿主判死
 * （dead）后不再向该 WebView 发送任何指令。
 */
private class MermaidHost(
    context: Context,
    private val onSvgResult: (code: String, dark: Boolean, svg: String) -> Unit,
    private val onMeasured: (cssHeight: Int) -> Unit,
    private val onError: () -> Unit,
) {
    private val main = Handler(Looper.getMainLooper())
    private val bridge = MermaidBridge(
        onSvg = { token, svg -> handleSvgResult(token, svg) },
        onHeight = { cssHeight -> onMeasured(cssHeight) },
        onFailure = { _, message ->
            // 任何错误都宣告本轮渲染结束，超时任务不再需要
            cancelRenderTimeout()
            Log.w(MERMAID_LOG_TAG, "render error: ${logClip(message)}")
            onError()
        },
        onReady = { handlePageReady() },
        post = { action -> main.post(action) },
    )

    /** 页面初始化脚本已确认执行成功 */
    private var pageReady = false
    private var pendingCode: String? = null
    private var pendingDark = false
    /** 已发起渲染对应的图定义与主题，用于丢弃过期结果 */
    private var renderingCode: String? = null
    private var renderingDark = false
    private var token = 0
    /** 当前画面成功显示的缓存键（"d|code" / "l|code"），宽度变化重量测时用它判断有无内容 */
    private var displayedKey: String? = null
    /** WebView 已失效（握手超时判死 / 渲染进程崩溃 / 实例销毁）后置位：一切指令不再发出 */
    private var dead = false
    private var renderTimeout: Runnable? = null
    private var pageReadyTimeout: Runnable? = null

    private val renderRunnable = Runnable { renderPending() }
    private val remeasureRunnable = Runnable { remeasure() }

    val view: WebView = buildWebView(context)

    init {
        // 从 loadUrl 起计时的握手超时：与页面事件完全无关，脚本拒载也照常触发
        schedulePageReadyTimeout()
    }

    /** 宿主是否已判死：组合层用它保证复位失败标记时不会把回退换成空白 */
    val isDead: Boolean get() = dead

    @SuppressLint("SetJavaScriptEnabled")
    private fun buildWebView(context: Context): WebView = WebView(context).apply {
        settings.javaScriptEnabled = true
        // 离线兜底：assets 之外的任何网络加载一律直接失败
        settings.blockNetworkLoads = true
        settings.blockNetworkImage = true
        settings.cacheMode = WebSettings.LOAD_NO_CACHE
        // assets（file:///android_asset）不受 allowFileAccess 影响，本地文件系统则被禁止
        settings.allowFileAccess = false
        // content:// 等内容提供方同样不可访问
        settings.allowContentAccess = false
        @Suppress("DEPRECATION")
        settings.allowFileAccessFromFileURLs = false
        @Suppress("DEPRECATION")
        settings.allowUniversalAccessFromFileURLs = false
        // 页面里的 JS 不能代替用户播放媒体，也不能自动开新窗口
        settings.mediaPlaybackRequiresUserGesture = true
        settings.javaScriptCanOpenWindowsAutomatically = false
        // 不提供定位能力
        settings.setGeolocationEnabled(false)
        // 关闭一切缩放（ pinch 与按钮），图随容器宽度自适应，交给用户手指滚动列表
        settings.setSupportZoom(false)
        settings.builtInZoomControls = false
        settings.displayZoomControls = false
        // 固定文字缩放：系统大字号只影响 Compose 侧正文，不放大图内文字，
        // 否则图内文字相对几何一起变大，标签会溢出节点框
        settings.textZoom = 100
        setBackgroundColor(Color.TRANSPARENT)
        isVerticalScrollBarEnabled = false
        isHorizontalScrollBarEnabled = false
        addJavascriptInterface(bridge, "AmBridge")
        webViewClient = object : WebViewClient() {
            // 图源不可信：任何形式的跳转（点击图里的链接、target=_blank 等）一律拦下
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean = true

            override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
                // 加载错误必须留痕：出错地址与说明（截 200 字符），排查不靠猜
                Log.w(
                    MERMAID_LOG_TAG,
                    "load error ${request.url ?: "?"}: ${logClip(error.description?.toString())}",
                )
                // 主框架加载失败（如个别老系统上 assets 加载异常）判渲染失败回退代码块；
                // 子资源失败只记录——页面本来就不允许加载任何子资源之外的东西
                if (request.isForMainFrame) main.post(onError)
            }

            @Suppress("DEPRECATION") // API 21 起系统已不再回调；按兜底要求保留
            override fun onTooManyRedirects(view: WebView, cancelCallback: android.os.Message, redirectCallback: android.os.Message) {
                Log.w(MERMAID_LOG_TAG, "too many redirects")
                cancelCallback.sendToTarget()
                onError()
            }

            override fun onRenderProcessGone(view: WebView, detail: RenderProcessGoneDetail): Boolean {
                // 渲染进程被系统回收或被超大图撑爆时，系统默认处置（返回 false）会把
                // 应用进程一起杀掉，必须接管。这个 WebView 实例此后已失效：置 dead 挡住
                // 一切后续指令并清空待处理任务；真正的 destroy 交给 onRelease 路径——
                // 对仍挂在视图树上的 WebView 立即 destroy 有厂商兼容性风险
                Log.w(MERMAID_LOG_TAG, "render process gone")
                dead = true
                cancelRenderTimeout()
                main.removeCallbacks(renderRunnable)
                main.removeCallbacks(remeasureRunnable)
                onError()
                return true
            }
        }
        // 页面（mermaid-init.js 等）的 console 报错接进应用日志：之前脚本被 CSP
        // 拒载只有 WebView 自己的 console 输出，应用侧看不到任何痕迹
        webChromeClient = object : WebChromeClient() {
            override fun onConsoleMessage(consoleMessage: ConsoleMessage): Boolean {
                // 只记级别、来源行号与消息前 200 个字符；图定义本身不进日志
                Log.w(
                    MERMAID_LOG_TAG,
                    "console ${consoleMessage.messageLevel()} " +
                        "${logClip(consoleMessage.sourceId())}:${consoleMessage.lineNumber()} " +
                        logClip(consoleMessage.message()),
                )
                return true
            }
        }
        // 宽度变化（旋转/分屏）后 SVG 会被 max-width:100% 等比缩放，布局高度要重新量
        addOnLayoutChangeListener { _, left, top, right, bottom, oldLeft, oldTop, oldRight, oldBottom ->
            if (right - left != oldRight - oldLeft) scheduleRemeasure()
        }
        loadUrl("file:///android_asset/mermaid/mermaid.html")
    }

    /** 提交一份图定义（安全起见传入的是已剥指令的文本）：防抖后渲染或注入缓存 */
    fun submit(code: String, dark: Boolean) {
        if (dead) return
        val key = cacheKey(code, dark)
        // 画面已经是这份图定义（同一流的无关重组会反复走 update）：不重复进防抖
        if (key == displayedKey) return
        pendingCode = code
        pendingDark = dark
        main.removeCallbacks(renderRunnable)
        main.postDelayed(renderRunnable, MERMAID_RENDER_DEBOUNCE_MS)
    }

    private fun flushPending() {
        if (pendingCode != null) {
            main.removeCallbacks(renderRunnable)
            renderPending()
        }
    }

    private fun renderPending() {
        // 门禁是握手而不是 onPageFinished：文档加载完成不代表初始化脚本执行过
        if (!pageReady || dead) return
        val code = pendingCode ?: return
        val dark = pendingDark
        val cached = MermaidSvgCache.peek(code, dark)
        if (cached != null) {
            // 缓存命中：只注入已净化 SVG，不进 mermaid 渲染管线
            displayedKey = cacheKey(code, dark)
            inject(cached)
            return
        }
        token += 1
        renderingCode = code
        renderingDark = dark
        view.evaluateJavascript(
            "try { window.renderMermaid($token, ${JSONObject.quote(code)}, $dark) }" +
                " catch (e) { window.AmBridge && window.AmBridge.onError($token, String(e)) }",
            null,
        )
        scheduleRenderTimeout()
    }

    /** 渲染结果回流：过期 token 直接丢弃，净化的入口在 Composable 侧 */
    private fun handleSvgResult(arrivedToken: Int, svg: String) {
        if (arrivedToken != token) return
        cancelRenderTimeout()
        val code = renderingCode ?: return
        if (code != pendingCode || renderingDark != pendingDark) return
        onSvgResult(code, renderingDark, svg)
    }

    /** 净化通过：写缓存并注入显示（提交序号校验：净化慢于防抖间隔时，旧结果不得盖回新画面） */
    fun injectSanitized(code: String, dark: Boolean, svg: String) {
        if (dead) return
        // injectSanitized 对应的是某次已发起的渲染；pending 已变成更新的提交，说明这份
        // 结果过期了，直接丢弃——否则新画面会被旧图覆盖
        if (code != pendingCode || dark != pendingDark) return
        displayedKey = cacheKey(code, dark)
        MermaidSvgCache.put(code, dark, svg)
        inject(svg)
    }

    /** 渲染超时兜底：到点仍无结果就作废 token（晚到结果一并丢弃）并置失败回退代码块 */
    private fun scheduleRenderTimeout() {
        cancelRenderTimeout()
        val expected = token
        val timeout = Runnable {
            renderTimeout = null
            if (dead || token != expected) return@Runnable
            token += 1
            onError()
        }
        renderTimeout = timeout
        main.postDelayed(timeout, MERMAID_RENDER_TIMEOUT_MS)
    }

    private fun cancelRenderTimeout() {
        renderTimeout?.let { main.removeCallbacks(it) }
        renderTimeout = null
    }

    /** 握手到达：初始化脚本确认执行成功，启动期间挂起的图定义立即进渲染管线 */
    private fun handlePageReady() {
        if (dead) {
            // 握手在判死（超时/渲染进程崩溃/销毁）后才到：留痕，排查超时回退时能看出页面其实活着
            Log.w(MERMAID_LOG_TAG, "page ready after timeout, ignored")
            return
        }
        pageReady = true
        cancelPageReadyTimeout()
        Log.i(MERMAID_LOG_TAG, "page ready")
        flushPending()
    }

    /** 页面就绪握手超时：超时未收到握手判初始化失败，判死并停止一切后续指令 */
    private fun schedulePageReadyTimeout() {
        cancelPageReadyTimeout()
        val timeout = Runnable {
            pageReadyTimeout = null
            if (pageReady || dead) return@Runnable
            Log.w(MERMAID_LOG_TAG, "page ready handshake timeout, fallback to code block")
            dead = true
            main.removeCallbacks(renderRunnable)
            main.removeCallbacks(remeasureRunnable)
            onError()
        }
        pageReadyTimeout = timeout
        main.postDelayed(timeout, MERMAID_PAGE_READY_TIMEOUT_MS)
    }

    private fun cancelPageReadyTimeout() {
        pageReadyTimeout?.let { main.removeCallbacks(it) }
        pageReadyTimeout = null
    }

    private fun inject(svg: String) {
        if (dead) return
        view.evaluateJavascript(
            "try { window.setDiagram(${JSONObject.quote(svg)}) }" +
                " catch (e) { window.AmBridge && window.AmBridge.onError($token, String(e)) }",
            null,
        )
    }

    private fun scheduleRemeasure() {
        if (displayedKey == null) return
        main.removeCallbacks(remeasureRunnable)
        main.postDelayed(remeasureRunnable, MERMAID_REMEASURE_DEBOUNCE_MS)
    }

    /** 宽度变了：重新注入当前画面（已是净化过的内容）并按新宽度量一次高度 */
    private fun remeasure() {
        if (dead || displayedKey == null) return
        view.evaluateJavascript(
            "try { window.setDiagram(document.getElementById('diagram').innerHTML) }" +
                " catch (e) { window.AmBridge && window.AmBridge.onError($token, String(e)) }",
            null,
        )
    }

    fun destroy() {
        dead = true
        cancelRenderTimeout()
        cancelPageReadyTimeout()
        main.removeCallbacks(renderRunnable)
        main.removeCallbacks(remeasureRunnable)
        view.destroy()
    }

    private fun cacheKey(code: String, dark: Boolean) = "${if (dark) 'd' else 'l'}|$code"
}

@SuppressLint("SetJavaScriptEnabled")
@Composable
internal fun MermaidDiagramView(
    code: String,
    modifier: Modifier = Modifier,
    fallback: @Composable () -> Unit,
) {
    // 图的线条与文字颜色随主题：底色明暗即主题明暗
    val dark = MaterialTheme.colorScheme.surface.luminance() < 0.5f
    // 渲染与缓存键都用剥掉指令后的文本；无障碍描述保留原文
    val safeCode = remember(code) { stripMermaidDirectives(code) }
    // 失败标记不能带 key：失败回调捕获在只执行一次的 factory 闭包里，带了 key 会在图
    // 定义一变时换掉状态对象，回退标记从此留在旧对象上（流式输出中回退彻底失效）。
    // 复位改由下面的 effect 在图定义/主题变化时显式进行
    var failed by remember { mutableStateOf(false) }
    // -1 表示尚未量到高度；CSS px 与 dp 一致，布局时再按密度换算
    var measuredCssHeight by remember { mutableIntStateOf(-1) }
    var host by remember { mutableStateOf<MermaidHost?>(null) }
    LaunchedEffect(code, dark) {
        failed = false
        measuredCssHeight = -1
        // 宿主已判死（握手超时、渲染进程崩溃等）时不能只复位：复位会把回退
        // 代码块换成一块永远不会再有结果的空白，必须立即重新置失败
        if (host?.isDead == true) failed = true
    }
    val density = LocalDensity.current
    // 高度钳制的上界用当前窗口高度（分屏/折叠态下比固定的屏高更准）
    val windowHeightPx = LocalWindowInfo.current.containerSize.height
    val scope = rememberCoroutineScope()
    // 无障碍描述在组合期解析文案（update 里的 view.getString 是 lint 警告的写法）
    val description = stringResource(R.string.markdown_mermaid_diagram_description, code)

    // 回报高度必须在组合期读取并变成 Modifier.height：update 只在重组时执行，
    // view.requestLayout() 也驱动不了 Compose 重新量测——只有组合期读到的状态
    // 变化才能触发重组、进而驱动布局
    val densityPx = with(density) { 1.dp.toPx() }
    val reportedHeightDp = with(density) {
        clampMermaidHeightPx(measuredCssHeight, densityPx, windowHeightPx).toDp()
    }

    Column(modifier = modifier) {
        // 失败回退为代码块；流式输出中图定义不完整导致的渲染失败同样走这里
        if (failed || safeCode.isBlank()) fallback()
        if (safeCode.isNotBlank()) {
            Surface(
                shape = RoundedCornerShape(Radii.control),
                color = MaterialTheme.colorScheme.surfaceContainerHighest,
                modifier = Modifier.fillMaxWidth(),
            ) {
                AndroidView(
                    factory = { factoryContext ->
                        MermaidHost(
                            context = factoryContext,
                            onSvgResult = { renderedCode, renderedDark, svg ->
                                scope.launch {
                                    // 净化放在默认调度器：XML 解析与重建不该挤主线程
                                    val clean = withContext(Dispatchers.Default) {
                                        sanitizeMermaidSvg(svg)
                                    }
                                    if (clean == null) {
                                        // 净化失败按渲染失败处理：回退成代码块
                                        Log.w(MERMAID_LOG_TAG, "sanitize failed, fallback to code block")
                                        failed = true
                                    } else {
                                        host?.injectSanitized(renderedCode, renderedDark, clean)
                                    }
                                }
                            },
                            onMeasured = { cssHeight -> measuredCssHeight = cssHeight },
                            onError = { failed = true },
                        ).also { host = it }.view
                    },
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(
                            when {
                                // 失败期间压到 0 但 WebView 本体留在组合里：流式输出中
                                // 失败/复位反复出现，销毁重建 WebView 的代价不可接受
                                failed -> 0.dp
                                // 未量到高度前用初始占位，首帧不塌成 1 像素
                                measuredCssHeight < 0 -> MERMAID_INITIAL_HEIGHT_DP.dp
                                else -> reportedHeightDp
                            },
                        ),
                    update = { view ->
                        // 无障碍：对读屏报出图定义原文，WebView 内容对读屏是黑盒
                        view.contentDescription = description
                        // 失败期间不再提交新的渲染；图定义变化经上面的 effect 复位后恢复
                        if (!failed) host?.submit(safeCode, dark)
                    },
                    onRelease = { released ->
                        host = null
                        released.destroy()
                    },
                )
            }
        }
    }
}

// ---- SVG 二次净化（与 Mermaid 版本无关的最终防线） ----

/** 解析前的文本预检：DTD/实体声明出现即净化失败（含被拆进注释或 CDATA 的写法，宁可错杀） */
private val MERMAID_SVG_FORBIDDEN = Regex("(?i)<!DOCTYPE|<!ENTITY")

/**
 * mermaid 9.4.3 疑似按 HTML 序列化输出，标签里会出现 `&nbsp;` 这类 XML 不认的
 * HTML 具名实体，直接解析会失败。解析前替换成对应的 Unicode 字符；只收录映射
 * 唯一且与 XML 预定义实体（&amp;/&lt;/&gt;/&quot;/&apos;）无冲突的名字。
 */
private val MERMAID_HTML_ENTITIES: Map<String, String> = mapOf(
    "nbsp" to "\u00A0", "ensp" to "\u2002", "emsp" to "\u2003", "thinsp" to "\u2009",
    "zwnj" to "\u200C", "zwj" to "\u200D", "lrm" to "\u200E", "rlm" to "\u200F",
    "shy" to "\u00AD", "middot" to "\u00B7", "mdash" to "\u2014", "ndash" to "\u2013",
    "hellip" to "\u2026", "copy" to "\u00A9", "reg" to "\u00AE", "trade" to "\u2122",
    "laquo" to "\u00AB", "raquo" to "\u00BB", "lsquo" to "\u2018", "rsquo" to "\u2019",
    "ldquo" to "\u201C", "rdquo" to "\u201D", "bull" to "\u2022", "deg" to "\u00B0",
    "plusmn" to "\u00B1", "times" to "\u00D7", "divide" to "\u00F7", "para" to "\u00B6",
    "sect" to "\u00A7", "micro" to "\u00B5", "cent" to "\u00A2", "pound" to "\u00A3",
    "yen" to "\u00A5", "euro" to "\u20AC", "larr" to "\u2190", "uarr" to "\u2191",
    "rarr" to "\u2192", "darr" to "\u2193", "harr" to "\u2194",
    "dagger" to "\u2020", "Dagger" to "\u2021", "permil" to "\u2030",
    "sup2" to "\u00B2", "sup3" to "\u00B3",
    "frac12" to "\u00BD", "frac14" to "\u00BC", "frac34" to "\u00BE",
)

private val MERMAID_HTML_ENTITY_REGEX =
    Regex("&(${MERMAID_HTML_ENTITIES.keys.joinToString("|")});")

/** 解析前替换 HTML 具名实体：只动 `&name;` 完整形式（`&amp;nbsp;` 不会被误替换） */
internal fun replaceMermaidHtmlEntities(text: String): String =
    MERMAID_HTML_ENTITY_REGEX.replace(text) { m -> MERMAID_HTML_ENTITIES.getValue(m.groupValues[1]) }

/** CSS 注释：可能被用来拆开危险关键字（在 ur 与 l( 之间夹注释的写法） */
private val MERMAID_CSS_COMMENT = Regex("/\\*[\\s\\S]*?\\*/")

/**
 * 样式里的危险构造：url(...) 可外链取资源，@import 可引入远程样式（连同语句参数
 * 一起剥到分号），expression(...) 是旧 IE 的脚本注入点。关键字的字符间允许空白
 * （u r l( 的拆写变体），`)*` 吃掉嵌套一层右括号的残尾；注释拆开的变体在剥注释
 * 之后自然归一。
 */
private val MERMAID_CSS_DANGEROUS = Regex(
    "(?i)u\\s*r\\s*l\\s*\\([^)]*\\)*|expression\\s*\\([^)]*\\)*|@\\s*import[^;]*;?",
)

/**
 * 剥掉样式文本/样式属性值里的 url(...)、@import、expression( )——大小写不敏感，
 * 连同被空白或注释拆开的变体。先剥注释（注释可以拆开关键字，且剥除不影响其余
 * CSS 语义），再在命中处定点剥除；选择器与正常声明原样保留，`#a rect` 这类
 * 依赖空格的后代选择器不被破坏。
 */
internal fun sanitizeMermaidCss(css: String): String =
    MERMAID_CSS_DANGEROUS.replace(css.replace(MERMAID_CSS_COMMENT, ""), "")

/** <image> 只放行位图类型的 data URI：svg 类型的 data URI 能内嵌脚本与外框元素 */
private val MERMAID_INLINE_IMAGE_DATA_URI =
    Regex("(?i)data:image/(?:png|jpeg|jpg|gif|webp);base64,.+")

// 元素与属性白名单按 SVG 1.1 常见输出取最小集合（区分大小写：XML 名字保真）。
// 不在名单里的元素一律不允许，on* 事件属性与外链 href 因此天然进不了结果。
private val MERMAID_SVG_ELEMENTS = setOf(
    "svg", "g", "defs", "symbol", "use", "marker", "pattern", "clipPath", "mask",
    "linearGradient", "radialGradient", "stop",
    "line", "rect", "circle", "ellipse", "polygon", "polyline", "path",
    "text", "tspan", "textPath", "style", "title", "desc", "image",
)

private val MERMAID_SVG_ATTRIBUTES = setOf(
    // 结构与几何
    "id", "class", "transform", "transform-origin", "x", "y", "x1", "x2", "y1", "y2", "cx", "cy",
    "r", "rx", "ry", "width", "height", "points", "d", "path", "dx", "dy",
    "viewBox", "preserveAspectRatio", "version", "xmlns", "xmlns:xlink",
    "textLength", "lengthAdjust", "startOffset", "method", "spacing", "offset",
    // marker / pattern / 渐变
    "refX", "refY", "markerWidth", "markerHeight", "markerUnits", "orient",
    "marker-start", "marker-mid", "marker-end",
    "patternUnits", "patternContentUnits", "patternTransform",
    "gradientUnits", "gradientTransform", "spreadMethod", "fx", "fy",
    // 表现属性
    "fill", "fill-rule", "stroke", "stroke-width", "stroke-dasharray", "stroke-dashoffset",
    "stroke-linecap", "stroke-linejoin", "stroke-miterlimit", "stroke-opacity",
    "fill-opacity", "opacity", "color", "display", "visibility", "overflow",
    "clip-path", "clip-rule", "mask", "filter",
    "font", "font-family", "font-size", "font-weight", "font-style",
    "text-anchor", "dominant-baseline", "alignment-baseline", "baseline-shift",
    "writing-mode", "letter-spacing", "word-spacing", "text-decoration",
    "paint-order", "vector-effect", "stop-color", "stop-opacity",
    // mermaid 实际输出 xml:space="preserve"（标签内连续空格不折叠），white-space 是
    // 个别版本的风格残留，两者都保留
    "white-space", "xml:space",
    "style", "role",
)

/** 这三类连子树一起丢：脚本、外框 HTML、内嵌页面，里面的任何内容都不保留 */
private val MERMAID_SVG_DROP_SUBTREE = setOf("script", "foreignObject", "iframe")

/**
 * 对 mermaid 返回的 SVG 做一次独立的净化：解析前文本预检（DTD/实体声明直接失败）
 * 并替换 HTML 具名实体；XML 解析后按白名单重建——白名单以外的元素被剥掉（文字
 * 内容保留）、<script>/<foreignObject>/<iframe> 连子树丢弃、所有 on* 属性进不了
 * 结果、href/xlink:href 只保留 `#` 开头的片段引用（<image> 额外允许位图 data:），
 * 样式文本与样式属性值里的 url()/@import/expression() 一并剥离，失败返回 null
 * 由调用方回退为代码块。
 * 解析器相关说明：Android 的 KXmlParser 不支持配置解析器 feature（setFeature 抛
 * ParserConfigurationException，isXIncludeAware 抛 UnsupportedOperationException，
 * 桌面 JDK 自带 Xerces 则支持——所以这些调用不能留），Android 实现本身不处理
 * DTD、不展开外部实体；两端共同的原则是只解析一次、不开启任何外部实体与
 * XInclude，DTD 在解析前就被文本预检挡下。不用 DOMPurify：内置 mermaid 的那份
 * 净化配置不可控，这里的规则只跟本函数走。
 */
internal fun sanitizeMermaidSvg(svg: String): String? = runCatching {
    if (MERMAID_SVG_FORBIDDEN.containsMatchIn(svg)) return@runCatching null
    val prepared = replaceMermaidHtmlEntities(svg)
    val factory = DocumentBuilderFactory.newInstance().apply {
        // 不按命名空间解析：直接按写进文档的名字（含前缀）走白名单，重建时原样带出
        isNamespaceAware = false
        // 实体引用不展开（标准 JAXP 属性，Android 与桌面实现都支持）
        isExpandEntityReferences = false
    }
    val parsed = factory.newDocumentBuilder().parse(InputSource(StringReader(prepared)))
    val root = parsed.documentElement
    if (root == null || root.nodeName != "svg") return@runCatching null
    val rebuilt = factory.newDocumentBuilder().newDocument()
    val newRoot = rebuilt.createElement("svg")
    copyAllowedAttributes(root, newRoot)
    rebuilt.appendChild(newRoot)
    appendAllowedChildren(rebuilt, newRoot, root)

    val transformerFactory = TransformerFactory.newInstance().apply {
        runCatching { setFeature(XMLConstants.FEATURE_SECURE_PROCESSING, true) }
        // Android 的 XMLConstants 没有这个常量，用属性名原文；实现不支持时忽略
        runCatching { setAttribute("http://javax.xml.XMLConstants/property/accessExternalDTD", "") }
        runCatching { setAttribute("http://javax.xml.XMLConstants/property/accessExternalStylesheet", "") }
    }
    val transformer = transformerFactory.newTransformer()
    // 不带 XML 声明：结果要作为 innerHTML 注入，声明会被 HTML 解析器当注释渲染
    transformer.setOutputProperty(OutputKeys.OMIT_XML_DECLARATION, "yes")
    val output = java.io.StringWriter()
    transformer.transform(DOMSource(rebuilt), StreamResult(output))
    output.toString()
}.onFailure {
    // 失败原因必须留痕（只记异常类型与说明，不记图内容），否则设备上无从排查
    Log.w(MERMAID_LOG_TAG, "净化失败：${it.javaClass.simpleName}: ${logClip(it.message ?: "")}")
}.getOrNull()

/** 递归把源节点下允许保留的内容拷进 targetParent；未知元素解包保留文字 */
private fun appendAllowedChildren(target: org.w3c.dom.Document, targetParent: Node, source: Node?) {
    var child = source?.firstChild
    while (child != null) {
        val next = child.nextSibling
        when (child.nodeType) {
            Node.ELEMENT_NODE -> {
                val name = child.nodeName
                when {
                    name in MERMAID_SVG_DROP_SUBTREE -> Unit
                    name !in MERMAID_SVG_ELEMENTS -> appendAllowedChildren(target, targetParent, child)
                    // 指向外部地址的 <image> 整个元素删除，而不是只删 href 留空壳
                    name == "image" && !hasOnlyLocalReferences(child as Element) -> Unit
                    else -> {
                        val element = target.createElement(name)
                        copyAllowedAttributes(child as Element, element)
                        targetParent.appendChild(element)
                        appendAllowedChildren(target, element, child)
                    }
                }
            }
            Node.TEXT_NODE, Node.CDATA_SECTION_NODE -> {
                val value = child.nodeValue
                // <style> 的 CSS 文本按样式值同样设防：url()/@import/expression() 剥掉
                targetParent.appendChild(
                    target.createTextNode(
                        if (targetParent.nodeName == "style") sanitizeMermaidCss(value) else value,
                    ),
                )
            }
            else -> Unit // 注释、处理指令等一律丢弃
        }
        child = next
    }
}

private fun copyAllowedAttributes(source: Element, target: Element) {
    val attributes = source.attributes
    for (i in 0 until attributes.length) {
        val attr = attributes.item(i) as Attr
        val name = attr.name
        val value = attr.value
        if (name == "href" || name == "xlink:href") {
            // 片段引用（#id）是 <use>/<textPath> 的正常用法，保留；<image> 的位图
            // data: 内嵌图也放行；其余一律剥掉，外链与外图由这里挡住
            val isInlineImage = source.nodeName == "image" && value.matches(MERMAID_INLINE_IMAGE_DATA_URI)
            if (value.startsWith("#") || isInlineImage) target.setAttribute(name, value)
            continue
        }
        // aria-* 随内容变化（aria-roledescription 等），按前缀放行
        if (name in MERMAID_SVG_ATTRIBUTES || name.startsWith("aria-")) {
            // style 属性值与样式文本同规格设防
            val safeValue = if (name == "style") sanitizeMermaidCss(value) else value
            if (safeValue.isNotEmpty()) target.setAttribute(name, safeValue)
        }
    }
}

/** <image> 的引用是否全部是本地片段或位图 data: 内嵌；有外链则整个元素不保留 */
private fun hasOnlyLocalReferences(element: Element): Boolean {
    val attributes = element.attributes
    for (i in 0 until attributes.length) {
        val attr = attributes.item(i) as Attr
        if (attr.name == "href" || attr.name == "xlink:href") {
            if (!attr.value.startsWith("#") && !attr.value.matches(MERMAID_INLINE_IMAGE_DATA_URI)) return false
        }
    }
    return true
}
