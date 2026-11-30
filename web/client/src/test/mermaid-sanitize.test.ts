import { beforeAll, describe, expect, it } from 'vitest'
import { renderMarkdown, renderMermaid, sanitizeMermaidSvg } from '@/lib/chat/markdown'

/**
 * Mermaid SVG 净化（加固 1）的标签修复与第二道防线：
 *
 * - mermaid 的节点/连线标签用 <foreignObject><div><span>文字</span></div></foreignObject>
 *   绘制（flowchart 默认 htmlLabels:true），纯 SVG profile 会把文字整棵删掉——
 *   这正是「网页端流程图没有字」的根因；修复后 svg+html 双 profile 放行标签结构；
 * - 用真实 mermaid 输出（流程图/时序图/甘特图）证明文字保留；
 * - 用构造的攻击串证明第二道防线仍拦得住 script、on* 事件属性与 javascript: 链接
 *   （包括藏在标签内部的）。
 */

// jsdom 没有 SVG 几何 API，mermaid 量文字尺寸需要 getBBox；固定返回值只影响布局
// 数值，不影响输出 SVG 的结构，足够测「标签是否被净化器保留」
type BBox = { x: number; y: number; width: number; height: number }
const svgProto = SVGElement.prototype as unknown as Record<string, unknown>
if (typeof svgProto.getBBox !== 'function') {
  svgProto.getBBox = function (): BBox {
    return { x: 0, y: 0, width: 80, height: 20 }
  }
}

/** 净化后的 SVG 解析回 DOM（走 HTML 解析器，与组件 innerHTML 注入路径一致） */
function parse(html: string): HTMLElement {
  const host = document.createElement('div')
  host.innerHTML = html
  return host
}

beforeAll(async () => {
  // loadRenderer 执行后 loadedPurify 才可用（sanitizeMermaidSvg 依赖它）
  await renderMarkdown('初始化净化器')
})

describe('Mermaid 净化：标签文字保留（真实渲染输出）', () => {
  it('流程图：节点文字、连线文字与自带样式都在 foreignObject 里存活', async () => {
    const svg = await renderMermaid('flowchart TD\nA[开始节点] -->|是| B[结束节点]', false)
    const clean = sanitizeMermaidSvg(svg)
    const host = parse(clean)

    const labels = host.querySelectorAll('foreignObject')
    expect(labels.length).toBeGreaterThan(0)
    // 文字确实存活在 foreignObject 内部（span/div 结构完整），而非游离文本
    const labelByText = Array.from(labels).map((l) => l.textContent ?? '')
    expect(labelByText.some((t) => t.includes('开始节点'))).toBe(true)
    expect(labelByText.some((t) => t.includes('结束节点'))).toBe(true)
    expect(labelByText.some((t) => t.includes('是'))).toBe(true)
    expect(host.querySelector('foreignObject div span')).not.toBeNull()

    // mermaid 自带 <style>（主题色、字体）不被挪走或删除
    expect(host.querySelector('svg > style')).not.toBeNull()
    // 图形元素（连线、节点框、箭头）与根属性不被误删
    expect(host.querySelectorAll('path, rect, marker').length).toBeGreaterThan(0)
    const root = host.querySelector('svg')
    expect(root?.getAttribute('xmlns')).toBe('http://www.w3.org/2000/svg')
    expect(root?.getAttribute('viewBox')).not.toBeNull()
    expect(root?.getAttribute('style')).not.toBeNull()
  })

  it('时序图：消息与参与者文字保留', async () => {
    const svg = await renderMermaid(
      'sequenceDiagram\nparticipant 张三 as 张三\n张三->>李四: 你好\n李四-->>张三: 收到了',
      false,
    )
    const clean = sanitizeMermaidSvg(svg)
    expect(clean).toContain('你好')
    expect(clean).toContain('收到了')
    expect(clean).toContain('张三')
    // 时序图用纯 SVG 文本节点绘制标签，同样不被误删
    expect(parse(clean).querySelectorAll('text').length).toBeGreaterThan(0)
  })

  it('甘特图：任务文字保留', async () => {
    const svg = await renderMermaid('gantt\nsection 排期\n需求评审 :a1, 2026-01-01, 3d', false)
    const clean = sanitizeMermaidSvg(svg)
    expect(clean).toContain('需求评审')
    expect(clean).toContain('排期')
  })
})

describe('Mermaid 净化：第二道防线（构造的恶意输出）', () => {
  it('script、on* 事件属性、javascript: 链接（含藏在标签内部）全部拦截，标签结构保留', () => {
    const dirty = [
      '<svg xmlns="http://www.w3.org/2000/svg" onload="alert(\'root\')">',
      '<script>alert(\'脚本\')</script>',
      '<defs><marker id="m" onload="alert(\'marker\')"><path d="M0,0 L10,5 L0,10 z"/></marker></defs>',
      '<g class="node"><rect width="10" height="10" onclick="alert(\'rect\')"></rect>',
      '<foreignObject width="80" height="40"><div xmlns="http://www.w3.org/1999/xhtml">',
      '<span class="nodeLabel" onmouseover="alert(\'span\')">节点文字</span>',
      '<img src="x" onerror="alert(\'img\')">',
      '<iframe srcdoc="&lt;script&gt;alert(\'iframe\')&lt;/script&gt;"></iframe>',
      '<a href="javascript:alert(\'href\')">链接</a>',
      '<a xlink:href="javascript:alert(\'xlink\')">链接2</a>',
      '<p onfocus="alert(\'p\')" formaction="javascript:alert(\'fa\')">段落</p>',
      '</div></foreignObject></g>',
      '<a href="javascript:alert(\'svg-a\')"><text onanimationstart="alert(\'text\')">外链</text></a>',
      '</svg>',
    ].join('')
    const clean = sanitizeMermaidSvg(dirty)

    expect(clean).not.toContain('<script')
    expect(clean).not.toContain('<iframe')
    expect(clean).not.toMatch(/\son[\w-]+\s*=/i) // 无任何 on* 事件属性
    expect(clean).not.toContain('javascript:') // 无 javascript: URI（属性层面）
    expect(clean).not.toContain('formaction')
    expect(clean).not.toContain('srcdoc')
    // 所有载荷（alert 调用）随载体一起消失
    expect(clean).not.toContain('alert')

    // 攻击串里的合法标签结构与文字不受连坐
    expect(clean).toContain('<foreignObject')
    expect(clean).toContain('<div')
    expect(clean).toContain('<span')
    expect(clean).toContain('节点文字')
    expect(clean).toContain('<text')
    expect(clean).toContain('<rect')
  })

  it('svg 内 <style> 标签保留（mermaid 主题样式），xmlns 等属性不被误删', () => {
    const clean = sanitizeMermaidSvg(
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" style="max-width:40px;">' +
        '<style>#am .label{fill:#333;font-family:sans-serif}</style>' +
        '<g transform="translate(2,2)"><rect width="6" height="6"/></g></svg>',
    )
    expect(clean).toContain('<style>')
    expect(clean).toContain('fill:#333')
    expect(clean).toContain('xmlns="http://www.w3.org/2000/svg"')
    expect(clean).toContain('viewBox="0 0 10 10"')
    expect(clean).toContain('max-width:40px')
    expect(clean).toContain('transform="translate(2,2)"')
  })

  it('标签内外链图片沿用 Markdown 管线策略：剥 src 进 data-src，不自动加载', () => {
    const clean = sanitizeMermaidSvg(
      '<svg xmlns="http://www.w3.org/2000/svg"><foreignObject width="80" height="40">' +
        '<div xmlns="http://www.w3.org/1999/xhtml"><img src="https://evil.example/x.png"></div>' +
        '</foreignObject></svg>',
    )
    expect(clean).not.toMatch(/\ssrc="/)
    expect(clean).toContain('data-src="https://evil.example/x.png"')
    expect(clean).toContain('data-blocked-src="1"')
  })
})
