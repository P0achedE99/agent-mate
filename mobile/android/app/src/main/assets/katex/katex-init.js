// KaTeX 离线渲染入口。独立成本地文件是内容安全策略的要求：
// script-src 不允许内联脚本，初始化代码必须放在 assets 里的外部脚本中。
//
// 宿主（Kotlin 侧）对每个公式调用一次 renderMath：渲染 → 等字体就绪 → 量测紧致
// 宽高，经桥回传；位图截图由宿主在原生侧完成，页面只负责布局与量测。
// 公式源文本不可信，全部经宿主 JSON 转义后作为字符串参数进入，页面不做任何
// 其他解释；katex.render 的 trust 关闭，\href 等需要信任的扩展一律不启用。
(function () {
  'use strict';

  // 宿主指定的渲染参数只允许落在 #math 容器的样式上（颜色、字号），
  // 不允许触及页面其它部分
  var box = null;
  function mathBox() {
    if (!box) box = document.getElementById('math');
    return box;
  }

  // KaTeX 0.19.1 dist 的全部 @font-face（family/weight/style 共 20 个 face，与
  // assets/katex/fonts 里的 woff/woff2 一一对应）。写死而不是解析样式表：
  // Chromium 把 file: 页面当不透明源，读 file: 样式表的 cssRules 会抛
  // SecurityError，解析式预载会静默退化为空清单——字体没载完就量测，量出的
  // 是回退字体的尺寸，截图窗口随之错小、公式右侧被裁掉。
  var FONTS = [
    ['KaTeX_AMS', '400', 'normal'],
    ['KaTeX_Caligraphic', '400', 'normal'],
    ['KaTeX_Caligraphic', '700', 'normal'],
    ['KaTeX_Fraktur', '400', 'normal'],
    ['KaTeX_Fraktur', '700', 'normal'],
    ['KaTeX_Main', '400', 'normal'],
    ['KaTeX_Main', '700', 'normal'],
    ['KaTeX_Main', '400', 'italic'],
    ['KaTeX_Main', '700', 'italic'],
    ['KaTeX_Math', '400', 'italic'],
    ['KaTeX_Math', '700', 'italic'],
    ['KaTeX_SansSerif', '400', 'normal'],
    ['KaTeX_SansSerif', '700', 'normal'],
    ['KaTeX_SansSerif', '400', 'italic'],
    ['KaTeX_Script', '400', 'normal'],
    ['KaTeX_Size1', '400', 'normal'],
    ['KaTeX_Size2', '400', 'normal'],
    ['KaTeX_Size3', '400', 'normal'],
    ['KaTeX_Size4', '400', 'normal'],
    ['KaTeX_Typewriter', '400', 'normal'],
  ];

  // 预热全部字体：加载完成之前量出的宽高是回退字体的尺寸，截图会错位。
  // 预热在页面就绪握手之前完成——宿主收到握手后发来的第一个渲染请求就不再有
  // 字体加载窗口。font-display:block 让加载期间按隐形文本占位，量测等 ready。
  function preloadFonts() {
    var loads = [];
    for (var i = 0; i < FONTS.length; i++) {
      var f = FONTS[i];
      // CSSFontFaceSet.load 的字体简写：style weight size family
      loads.push(document.fonts.load(f[2] + ' ' + f[1] + ' 16px ' + f[0]));
    }
    function done() {
      // 连同页面缩放一起握手：截图窗口按 devicePixelRatio 换算物理像素，
      // 与页面实际 css→物理比例自洽（WebView 的缩放可以不等于宿主侧
      // resources 里读到的 density）
      var dpr = Math.round((window.devicePixelRatio || 1) * 100);
      if (window.AmBridge && window.AmBridge.onPageReady) window.AmBridge.onPageReady(dpr);
    }
    Promise.all(loads).then(done, done);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', preloadFonts);
  } else {
    preloadFonts();
  }

  // 渲染单个公式并回报紧致宽高（css px，向上取整）。
  // token：宿主侧自增，宿主据此丢弃过期回传；displayMode：块级展示样式；
  // colorCss：宿主换算好的 CSS 颜色串；fontCssPx：容器字号（数字）。
  window.renderMath = function (token, tex, displayMode, colorCss, fontCssPx) {
    var fail = function (e) {
      if (window.AmBridge) window.AmBridge.onError(token, String(e && e.message ? e.message : e));
    };
    try {
      var el = mathBox();
      if (!el || typeof katex === 'undefined') {
        fail(new Error('KaTeX 页面未就绪'));
        return;
      }
      el.innerHTML = '';
      el.style.color = String(colorCss);
      el.style.fontSize = String(fontCssPx) + 'px';
      katex.render(String(tex), el, {
        displayMode: !!displayMode,
        throwOnError: true,
        trust: false,
        strict: false,
        output: 'html',
      });
      // 量测前等字体与两帧布局：字体替换后的紧致尺寸才可信。预热已在页面
      // 就绪前做完，这里的等待通常即刻返回；两轮 rAF 是兜底——万一渲染请求
      // 与预热竞速，字体就绪后的重排也要落到下一帧的量测里
      var measure = function () {
        try {
          var rendered = el.querySelector('.katex');
          if (!rendered) {
            fail(new Error('KaTeX 渲染结果缺失'));
            return;
          }
          var rect = rendered.getBoundingClientRect();
          if (window.AmBridge) {
            window.AmBridge.onResult(token, Math.ceil(rect.width), Math.ceil(rect.height));
          }
        } catch (e) {
          fail(e);
        }
      };
      var settle = function () {
        document.fonts.ready.then(function () {
          requestAnimationFrame(function () {
            document.fonts.ready.then(function () {
              requestAnimationFrame(measure);
            }, measure);
          });
        }, measure);
      };
      settle();
    } catch (e) {
      // KaTeX 解析错误（throwOnError）走这里：宿主按失败回退源文本
      fail(e);
    }
  };
})();
