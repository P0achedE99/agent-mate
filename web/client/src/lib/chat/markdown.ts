/**
 * Markdown 渲染管线（B2）。
 *
 * 全部重依赖（markdown-it、DOMPurify、KaTeX、shiki、mermaid）走动态 import，
 * 只有对话路由真正渲染时才下载，不进首屏包。
 *
 * - LaTeX 公式：自定义 markdown-it 规则把 $…$ / $$…$$ 变成占位 span，
 *   由组件在挂载后用 KaTeX 渲染（公式内容经 encodeURIComponent 放进
 *   data-formula，避免被净化器剥离或破坏属性）；
 * - 代码高亮：shiki 双主题，流式期间不高亮（见组件），结束后调用；
 * - Mermaid：组件里检测 language-mermaid 代码块后调 renderMermaid。
 */

interface MathToken {
  content: string
}

/** 行内公式 $…$：不跨行、内容不以空白开头/结尾（避免把 "$100 and $50" 当公式） */
function inlineMathRule(
  state: { src: string; pos: number; push: (type: string, tag: string, n: number) => MathToken },
  silent: boolean,
): boolean {
  const src = state.src
  const start = state.pos
  if (src[start] !== '$' || src[start + 1] === '$') return false
  let end = start + 1
  let found = -1
  while (end < src.length) {
    const ch = src[end]
    if (ch === '\\') {
      end += 2
      continue
    }
    if (ch === '$') {
      found = end
      break
    }
    if (ch === '\n') break
    end++
  }
  if (found === -1) return false
  const content = src.slice(start + 1, found)
  if (!content.trim() || /^\s|\s$/.test(content)) return false
  if (!silent) state.push('math_inline', 'span', 0).content = content
  state.pos = found + 1
  return true
}

/** 块级公式 $$…$$：开闭各占一行 */
function blockMathRule(
  state: {
    src: string
    bMarks: number[]
    tShift: number[]
    eMarks: number[]
    line: number
    push: (type: string, tag: string, n: number) => MathToken
  },
  startLine: number,
  endLine: number,
  silent: boolean,
): boolean {
  const startPos = state.bMarks[startLine] + state.tShift[startLine]
  if (state.src.slice(startPos, startPos + 2) !== '$$') return false
  let found = -1
  let next = startLine + 1
  for (; next < endLine; next++) {
    const pos = state.bMarks[next] + state.tShift[next]
    if (state.src.slice(pos, pos + 2) === '$$') {
      found = pos
      break
    }
  }
  if (found === -1) return false
  if (silent) return true
  const token = state.push('math_block', 'div', 0)
  token.content = state.src.slice(startPos + 2, found).trim()
  token.content = token.content.replace(/\n/g, ' ')
  state.line = next + 1
  return true
}

function mathPlaceholder(formula: string, block: boolean): string {
  return `<span class="am-math${block ? ' am-math-block' : ''}" data-formula="${encodeURIComponent(formula)}"></span>`
}

type MarkdownRenderer = (text: string) => string

let rendererPromise: Promise<MarkdownRenderer> | null = null

async function loadRenderer(): Promise<MarkdownRenderer> {
  const [{ default: MarkdownIt }, { default: DOMPurify }, katexStyles] = await Promise.all([
    import('markdown-it'),
    import('dompurify'),
    import('katex/dist/katex.min.css'),
  ])
  void katexStyles
  loadedPurify = DOMPurify as unknown as { sanitize: (s: string, options?: object) => string }
  const md = new MarkdownIt({ html: false, linkify: true, breaks: true })
  md.inline.ruler.before('escape', 'math_inline', inlineMathRule as never)
  md.block.ruler.before('fence', 'math_block', blockMathRule as never)
  md.renderer.rules.math_inline = ((tokens: MathToken[], idx: number) =>
    mathPlaceholder(tokens[idx]!.content, false)) as never
  md.renderer.rules.math_block = ((tokens: MathToken[], idx: number) =>
    mathPlaceholder(tokens[idx]!.content, true)) as never
  // 外链图片默认不自动加载（P2-12）：src 剥离进 data-src，组件里点击后再加载；
  // 本站临时地址与 data URI 保留。钩子挂在全局净化实例上，只随加载器注册一次——
  // 放进每次渲染的闭包里会越积越多，拖慢且无法配对移除
  DOMPurify.addHook('uponSanitizeElement', (node, data) => {
    if (data.tagName !== 'img') return
    const el = node as Element
    const src = el.getAttribute('src')
    if (!src) return
    let sameOrigin = false
    try {
      const parsed = new URL(src, window.location.origin)
      sameOrigin = parsed.origin === window.location.origin
    } catch {
      sameOrigin = false
    }
    if (!sameOrigin && !src.startsWith('data:')) {
      el.setAttribute('data-src', src)
      el.removeAttribute('src')
      el.setAttribute('data-blocked-src', '1')
    }
  })
  return (text: string) => {
    const raw = md.render(text)
    // 净化兜底防 linkify 出意外标签
    return DOMPurify.sanitize(raw, { ADD_ATTR: ['data-formula', 'data-mode', 'data-src'] })
  }
}

/** 懒加载并渲染 Markdown 为净化后的 HTML */
export async function renderMarkdown(text: string): Promise<string> {
  rendererPromise ??= loadRenderer()
  const render = await rendererPromise
  return render(text)
}

// ---- 代码高亮（shiki，双主题） ----

const highlightCache = new Map<string, string>()
/** 缓存上限（P3：防长会话内存增长），超过后整表清空 */
const HIGHLIGHT_CACHE_LIMIT = 100

/** 高亮一段代码；lang 未识别时退回纯文本。流式期间不要调用（见组件） */
export async function highlightCode(code: string, lang: string, dark: boolean): Promise<string> {
  const key = `${lang}|${dark ? 'd' : 'l'}|${code}`
  const cached = highlightCache.get(key)
  if (cached) return cached
  const { codeToHtml } = await import('shiki')
  const theme = dark ? 'github-dark' : 'github-light'
  let html: string
  try {
    html = await codeToHtml(code, { lang: lang || 'text', theme })
  } catch {
    try {
      html = await codeToHtml(code, { lang: 'text', theme })
    } catch {
      html = ''
    }
  }
  if (highlightCache.size >= HIGHLIGHT_CACHE_LIMIT) highlightCache.clear()
  highlightCache.set(key, html)
  return html
}

// ---- Mermaid ----

let mermaidReady: Promise<{
  render: (id: string, code: string) => Promise<{ svg: string }>
}> | null = null
let mermaidTheme = ''
let mermaidSeq = 0

async function loadMermaid(dark: boolean) {
  if (mermaidReady && mermaidTheme === (dark ? 'dark' : 'default')) return mermaidReady
  mermaidTheme = dark ? 'dark' : 'default'
  mermaidReady = import('mermaid').then((m) => {
    m.default.initialize({
      startOnLoad: false,
      theme: mermaidTheme as 'dark' | 'default',
      securityLevel: 'strict',
    })
    return m.default as unknown as {
      render: (id: string, code: string) => Promise<{ svg: string }>
    }
  })
  return mermaidReady
}

/** 渲染 Mermaid 图为 SVG 字符串；语法错误时抛错由组件显示原始代码 */
export async function renderMermaid(code: string, dark: boolean): Promise<string> {
  const mermaid = await loadMermaid(dark)
  mermaidSeq += 1
  const { svg } = await mermaid.render(`am-mermaid-${mermaidSeq}`, code)
  return svg
}

/** 测试钩子：高亮缓存大小 */
export function markdownCacheStats() {
  return { highlight: highlightCache.size }
}

/** 加固 1：loadRenderer 已加载的 DOMPurify 实例（mermaid 渲染必然发生在其后） */
let loadedPurify: { sanitize: (s: string, options?: object) => string } | null = null

/**
 * 加固 1：Mermaid 输出的 SVG 再过一道 DOMPurify，
 * 即使上游 securityLevel 失效也不会注入脚本或事件处理器。
 *
 * 同时启用 svg 与 html 两个 profile：mermaid 的节点/连线标签（flowchart 默认
 * htmlLabels:true）用 <foreignObject><div><span>文字</span></div></foreignObject>
 * 绘制，纯 SVG profile 会把 foreignObject 连同整棵子树删掉，图里就没有文字了。
 * 放行标签结构不以牺牲防护为代价：标签内的 HTML 子元素仍受 html 白名单、
 * URI 协议检查与属性过滤约束（用例见 src/test/mermaid-sanitize.test.ts）。
 *
 * 额外声明 foreignObject 是 HTML 集成点（WHATWG 规范本就如此，DOMPurify 默认只认
 * annotation-xml）：不做这一步，DOMPurify 的命名空间检查会因 foreignObject 里的
 * div/span 处于 HTML 命名空间而把它们删掉。该声明只纠正命名空间归属判断，
 * 不放行任何标签或属性；<style>（mermaid 自带的主题样式）由 SVG profile 保留，
 * 删了它线条与文字的颜色会丢。
 */
export function sanitizeMermaidSvg(svg: string): string {
  if (!loadedPurify) throw new Error('渲染器未初始化')
  return loadedPurify.sanitize(svg, {
    USE_PROFILES: { svg: true, svgFilters: true, html: true },
    ADD_TAGS: ['foreignObject'],
    ADD_ATTR: ['tabindex'],
    FORBID_ATTR: ['onload', 'onclick', 'onerror', 'onmouseover', 'onfocus', 'onanimationstart', 'formaction'],
    HTML_INTEGRATION_POINTS: { 'annotation-xml': true, foreignobject: true },
  })
}
