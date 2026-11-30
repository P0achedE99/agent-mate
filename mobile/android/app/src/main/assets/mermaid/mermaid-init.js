// mermaid 9.4.3 的初始化与渲染入口。独立成本地文件是内容安全策略的要求：
// script-src 不允许内联脚本，初始化代码必须放在 assets 里的外部脚本中。
//
// 初始化参数写死在这里，不从图定义的 %%{init}%% 指令读取任何配置——图源文本来自
// 模型输出，不可信；宿主（Kotlin 侧）在渲染前还会把 %%{...}%% 指令行剥掉，这里是
// 第二道保险。内置 mermaid 9.4.3 的 'strict' 模式挡不住内容注入（它只是 DOMPurify
// 默认净化），渲染结果的最终把关在宿主的 SVG 白名单重建。
(function () {
  'use strict';

  // htmlLabels 关掉：标签一律渲染成 SVG <text>/<tspan>，输出里不再出现
  // <foreignObject>（里面是 HTML，宿主白名单会整棵丢弃，标签会跟着消失）
  var BASE_CONFIG = {
    startOnLoad: false,
    securityLevel: 'strict',
    flowchart: { htmlLabels: false, useMaxWidth: true },
    class: { htmlLabels: false, useMaxWidth: true },
  };

  // 渲染一段图源码。主题由宿主按深浅色下发（布尔值，不来自不可信输入）；
  // 渲染结果不直接写进页面，先交回宿主净化，由宿主决定是否注入。
  // token 由宿主下发，用于丢弃过期渲染（图定义在流式输出中已被更新的结果）。
  window.renderMermaid = function (token, code, dark) {
    try {
      mermaid.initialize(Object.assign({}, BASE_CONFIG, { theme: dark ? 'dark' : 'default' }));
      var box = document.getElementById('diagram');
      box.innerHTML = '';
      // 内置的 9.4.3 里 render 是同步接口，直接返回 SVG 字符串；带 { svg } 的
      // 对象与 Promise（10 起）也一并兼容，升级内置版本时这段不用再改
      var outcome = mermaid.render('am-mmd-' + Date.now(), code);
      var ok = function (result) {
        var svg = result && typeof result === 'object' ? result.svg : result;
        if (typeof svg !== 'string') {
          fail(new Error('mermaid.render 返回的不是 SVG 字符串'));
          return;
        }
        if (window.AmBridge) window.AmBridge.onSvgResult(token, svg);
      };
      var fail = function (e) {
        if (window.AmBridge) window.AmBridge.onError(token, String(e && e.message ? e.message : e));
      };
      if (outcome && typeof outcome.then === 'function') {
        outcome.then(ok, fail);
      } else {
        ok(outcome);
      }
    } catch (e) {
      if (window.AmBridge) window.AmBridge.onError(token, String(e && e.message ? e.message : e));
    }
  };

  // 注入宿主净化过的 SVG（首次渲染、缓存命中、宽度变化重测量共用），并回报容器
  // 高度；WebView 默认缩放下 CSS px 与 dp 一致，宿主按此设置布局高度实现自适应
  window.setDiagram = function (svg) {
    document.getElementById('diagram').innerHTML = svg;
    requestAnimationFrame(function () {
      if (window.AmBridge) {
        window.AmBridge.onMeasured(document.body.scrollHeight);
      }
    });
  };

  // 页面就绪握手：初始化脚本成功执行后主动告知宿主。宿主从 loadUrl 起计时，
  // 超时未收到握手即判定页面初始化失败、回退代码块——脚本被拒载（CSP、assets
  // 读取失败等）时宿主不会再苦等一个永远不会来的渲染结果。
  // 脚本在 <head> 里执行，此刻 <body> 可能还没解析出来（#diagram 不存在）；
  // 等 DOMContentLoaded 之后再握手，宿主收到握手就会立刻下发渲染
  function notifyPageReady() {
    if (window.AmBridge && window.AmBridge.onPageReady) window.AmBridge.onPageReady();
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', notifyPageReady);
  } else {
    notifyPageReady();
  }
})();
