<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { useI18n } from 'vue-i18n'
import {
  renderMarkdown,
  highlightCode,
  renderMermaid,
  sanitizeMermaidSvg,
} from '@/lib/chat/markdown'
import { useThemeStore } from '@/stores/theme'

/**
 * Markdown 正文渲染（B2）：
 * - markdown-it + DOMPurify 产出净化后的 HTML；
 * - 挂载后做一次「增强」：KaTeX 公式、shiki 代码高亮 + 复制按钮、Mermaid 图；
 * - 流式期间跳过高亮与 Mermaid（内容未定），结束后统一增强；
 * - 版本号防止并发的异步渲染乱序写回。
 */
const props = defineProps<{
  text: string
  /** 该消息正在流式生成：增量不高亮代码、不渲染 Mermaid */
  streaming?: boolean
}>()

const { t } = useI18n()
const theme = useThemeStore()

const container = ref<HTMLElement | null>(null)
const html = ref('')
let renderVersion = 0

async function rerender() {
  const version = ++renderVersion
  const nextHtml = await renderMarkdown(props.text)
  if (version !== renderVersion) return
  html.value = nextHtml
  await nextTick()
  if (version === renderVersion) await enhance(version)
}

watch(
  () => [props.text, props.streaming],
  () => void rerender(),
  { immediate: true },
)
// P2-9：主题切换后代码高亮需要按新主题重渲染
watch(
  () => theme.isDark,
  () => {
    if (props.text) void rerender()
  },
)

onBeforeUnmount(() => {
  renderVersion += 1
})

/** 挂载后的 DOM 增强：公式 → 代码块 → Mermaid */
async function enhance(version: number) {
  const root = container.value
  if (!root) return

  // 1. KaTeX 公式占位
  const mathNodes = [...root.querySelectorAll<HTMLElement>('.am-math:not([data-done])')]
  if (mathNodes.length > 0) {
    const { default: katex } = await import('katex')
    for (const el of mathNodes) {
      if (version !== renderVersion) return
      el.dataset.done = '1'
      const formula = decodeURIComponent(el.dataset.formula ?? '')
      try {
        el.innerHTML = katex.renderToString(formula, {
          displayMode: el.classList.contains('am-math-block'),
          throwOnError: false,
        })
      } catch {
        el.textContent = formula
      }
    }
  }

  // 2.5 外链图片默认不自动加载：点击占位后才真正请求（P2-12）
  for (const img of [...root.querySelectorAll<HTMLImageElement>('img[data-blocked-src]')]) {
    const src = img.getAttribute('data-src') ?? ''
    img.removeAttribute('src')
    img.setAttribute('role', 'button')
    img.setAttribute('tabindex', '0')
    img.setAttribute('alt', t('chat.imageBlocked'))
    img.classList.add('am-blocked-image', 'cursor-pointer')
    const load = () => {
      img.setAttribute('src', src)
      img.removeAttribute('data-blocked-src')
      img.classList.remove('am-blocked-image')
    }
    img.addEventListener('click', load, { once: true })
    img.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') load()
    })
  }

  // 2. 代码块：Mermaid 渲染 / shiki 高亮 + 复制按钮
  const codeNodes = [...root.querySelectorAll<HTMLElement>('pre > code')]
  for (const code of codeNodes) {
    if (version !== renderVersion) return
    const pre = code.parentElement as HTMLElement
    const lang = /language-([\w-]+)/.exec(code.className)?.[1] ?? ''
    if (lang === 'mermaid' && !props.streaming) {
      try {
        const svg = await renderMermaid(code.textContent ?? '', theme.isDark)
        if (version !== renderVersion) return
        // 加固 1：mermaid 输出再过一道 DOMPurify（SVG 配置），不直接信任其转义
        const holder = document.createElement('div')
        holder.className = 'am-mermaid overflow-x-auto rounded-card border border-line bg-panel p-3'
        holder.innerHTML = sanitizeMermaidSvg(svg)
        pre.replaceWith(holder)
        continue
      } catch {
        // 语法错误或渲染失败：保留原始代码展示
      }
    }
    if (!props.streaming && lang !== 'mermaid' && !pre.dataset.highlighted) {
      const source = code.textContent ?? ''
      const html2 = await highlightCode(source, lang, theme.isDark)
      if (version !== renderVersion) return
      if (html2) {
        const holder = document.createElement('div')
        holder.innerHTML = html2
        const highlighted = holder.firstElementChild
        if (highlighted) {
          pre.replaceWith(highlighted)
          attachCodeHeader(highlighted as HTMLElement, lang, source)
          continue
        }
      }
    }
    if (pre) attachCodeHeader(pre, lang, code.textContent ?? '')
  }
}

/**
 * 给代码块加语言标签与复制按钮。
 * 高亮路径与回退/流式路径统一为同一结构：div.am-code-block（圆角、边框、底色）
 * > header + pre。头部插在包裹层里、pre 之外——pre 是横向滚动容器，
 * 头部塞在里面会跟着代码左右滚，还会被 pre 的内边距往里推一圈（对不齐）。
 */
function attachCodeHeader(pre: HTMLElement, lang: string, source: string) {
  const wrapper = document.createElement('div')
  wrapper.className = 'am-code-block'
  wrapper.dataset.hasHeader = '1'
  const header = document.createElement('div')
  header.className =
    'am-code-header flex items-center justify-between border-b border-line bg-panel-secondary text-12 text-fg-secondary'
  const label = document.createElement('span')
  label.textContent = lang || 'text'
  const button = document.createElement('button')
  button.type = 'button'
  button.className =
    'inline-flex items-center gap-1 rounded-control px-2 py-0.5 outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40'
  button.textContent = t('chat.copyCode')
  button.addEventListener('click', () => {
    void navigator.clipboard?.writeText(source).then(
      () => toast.success(t('chat.copied')),
      () => toast.error(t('common.error')),
    )
  })
  header.append(label, button)
  pre.replaceWith(wrapper)
  wrapper.append(header, pre)
}

function onLinkClick(event: MouseEvent) {
  // 链接在新标签打开，避免把用户带离对话；noreferrer 不向目标页泄露当前页地址
  const anchor = (event.target as HTMLElement).closest('a')
  if (anchor && anchor.href && !anchor.href.startsWith(window.location.href)) {
    anchor.target = '_blank'
    anchor.rel = 'noopener noreferrer'
  }
}
</script>

<template>
  <!-- 内容来自 markdown-it 渲染并经 DOMPurify 净化 -->
  <div
    ref="container"
    class="am-prose max-w-full overflow-wrap:anywhere"
    @click="onLinkClick"
    v-html="html"
  />
</template>

<style>
/* 正文排版（am-prose）：不引入 Tailwind typography，用少量全局样式覆盖 */
.am-prose > *:first-child {
  margin-top: 0;
}
.am-prose > *:last-child {
  margin-bottom: 0;
}
.am-prose p,
.am-prose ul,
.am-prose ol,
.am-prose blockquote,
.am-prose table,
.am-prose .am-mermaid {
  margin: 0.5em 0;
}
.am-prose h1,
.am-prose h2,
.am-prose h3,
.am-prose h4 {
  margin: 0.9em 0 0.4em;
  font-weight: 600;
  line-height: 1.35;
}
.am-prose h1 {
  font-size: 1.25em;
}
.am-prose h2 {
  font-size: 1.15em;
}
.am-prose h3 {
  font-size: 1.05em;
}
.am-prose ul {
  list-style: disc;
  padding-left: 1.4em;
}
.am-prose ol {
  list-style: decimal;
  padding-left: 1.4em;
}
.am-prose li + li {
  margin-top: 0.2em;
}
.am-prose a {
  color: var(--am-color-primary);
  text-decoration: underline;
  text-underline-offset: 2px;
}
.am-prose blockquote {
  border-left: 3px solid var(--am-color-line);
  padding-left: 0.8em;
  color: var(--am-color-fg-secondary);
}
.am-prose code:not(pre code) {
  border-radius: 4px;
  background: var(--am-color-panel-secondary);
  padding: 0.1em 0.35em;
  font-size: 0.92em;
}
/* 裸 pre（增强完成前的一瞬）与包裹内代码区共用的基础排版 */
.am-prose pre {
  margin: 0.6em 0;
  padding: 0.75rem 1rem;
  font-size: 0.88em;
  line-height: 1.55;
  border-radius: var(--am-radius-card, 12px);
  border: 1px solid var(--am-color-line);
  background: var(--am-color-panel-secondary);
  overflow-x: auto;
}
/* 代码块包裹层（两条路径统一）：圆角、边框、底色都在包裹上；overflow hidden
   让头部贴包裹边并被圆角裁剪，横向滚动只发生在里面的 pre 上（头部不随代码滚） */
.am-prose .am-code-block {
  margin: 0.6em 0;
  border-radius: var(--am-radius-card, 12px);
  border: 1px solid var(--am-color-line);
  background: var(--am-color-panel-secondary);
  overflow: hidden;
}
/* 包裹内的代码区：重置外层 pre 的边框圆角，自己横向滚动；
   底色交给包裹（shiki 自带主题底色时其内联样式优先生效） */
.am-prose .am-code-block pre {
  margin: 0;
  border: 0;
  border-radius: 0;
  background: none;
}
/* 头部左右内边距与代码区一致（1rem）：语言标签与第一列代码左对齐，复制按钮贴右 */
.am-prose .am-code-header {
  padding: 0.25rem 1rem;
}
.am-prose table {
  border-collapse: collapse;
  font-size: 0.95em;
}
.am-prose th,
.am-prose td {
  border: 1px solid var(--am-color-line);
  padding: 0.35em 0.6em;
  text-align: left;
}
.am-prose th {
  background: var(--am-color-panel-secondary);
}
.am-prose img {
  max-width: 100%;
  border-radius: var(--am-radius-card, 12px);
}
.am-prose hr {
  border: 0;
  border-top: 1px solid var(--am-color-line);
  margin: 1em 0;
}
.am-prose .katex-display {
  overflow-x: auto;
}
</style>
