import { afterEach, describe, expect, it, vi } from 'vitest'
import DOMPurify from 'dompurify'
import { renderMarkdown } from '@/lib/chat/markdown'

/** Markdown 渲染（B2）：外链图片改写为 data-src（P2-12），钩子不随调用累积 */

afterEach(() => {
  vi.restoreAllMocks()
})

describe('markdown 渲染：DOMPurify 钩子（P2-12）', () => {
  it('多次渲染后钩子只注册一份，外链图片仍被改写为 data-src', async () => {
    // 渲染器在首次调用时加载：先装探针再触发，addHook 只应发生在加载期一次
    const addHook = vi.spyOn(DOMPurify, 'addHook')
    const external = await renderMarkdown('![外链](https://cdn.example.com/a.png)')
    expect(external).toContain('data-src="https://cdn.example.com/a.png"')
    expect(external).toContain('data-blocked-src="1"')
    expect(external).not.toContain(' src="https://cdn.example.com/a.png"')

    // 反复调用不再叠加钩子（旧实现每次渲染都 addHook 且 removeHook 事件名对不上）
    await renderMarkdown('![再一](https://cdn.example.com/b.png)')
    await renderMarkdown('![又一](https://cdn.example.com/c.png)')
    expect(addHook).toHaveBeenCalledTimes(1)
    expect(addHook).toHaveBeenCalledWith('uponSanitizeElement', expect.any(Function))
  })

  it('本站地址与 data URI 的图片保留 src（可直接加载）', async () => {
    const sameOrigin = await renderMarkdown('![本站](/api/v1/files/abc/raw)')
    expect(sameOrigin).toContain('src="/api/v1/files/abc/raw"')
    expect(sameOrigin).not.toContain('data-src')

    const dataUri = await renderMarkdown('![数据](data:image/png;base64,iVBORw0KGgo=)')
    expect(dataUri).toContain('src="data:image/png;base64,iVBORw0KGgo="')
    expect(dataUri).not.toContain('data-src')
  })
})
