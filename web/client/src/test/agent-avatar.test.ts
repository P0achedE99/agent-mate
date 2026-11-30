import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import { agentAccentMix, agentAccentVars, isThemeColor } from '@/lib/agents/theme'

/**
 * 智能体头像（形象切片）与主题色工具：
 * - 有头像渲染图片，加载失败整体隐藏（不落回首字）；
 * - 无头像不渲染任何占位（用户确认的口径：不显示首字 / 图标）；
 * - 有主题色时带主题色描边；没有主题色时无颜色样式。
 */

beforeEach(() => {
  document.body.innerHTML = ''
})

afterEach(() => {
  document.body.innerHTML = ''
})

function mountAvatar(props: Record<string, unknown> = {}) {
  return mount(AgentAvatar, {
    props: { name: '旅行规划师', ...props },
  })
}

describe('AgentAvatar：无头像不渲染任何占位', () => {
  it('没有 avatarUrl 时不渲染任何元素（不再回退首字或品牌图标）', () => {
    const wrapper = mountAvatar({ avatarUrl: null })
    expect(wrapper.find('span').exists()).toBe(false)
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.text()).toBe('')
    // 根节点是 v-if 的注释占位（nodeType 8）：DOM 里没有任何可见元素
    expect(wrapper.element.nodeType).toBe(8)
  })

  it('avatarUrl 为空串同样不渲染', () => {
    const wrapper = mountAvatar({ avatarUrl: '' })
    expect(wrapper.find('img').exists()).toBe(false)
  })

  it('有 avatarUrl 时渲染图片', () => {
    const wrapper = mountAvatar({ avatarUrl: 'https://cdn.example.com/a.png' })
    const img = wrapper.find('img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/a.png')
    expect(img.attributes('alt')).toBe('旅行规划师')
  })

  it('图片加载失败后整体隐藏（地址过期场景），恢复地址后重新显示', async () => {
    const wrapper = mountAvatar({ avatarUrl: 'https://cdn.example.com/stale.png' })
    await wrapper.find('img').trigger('error')
    expect(wrapper.find('img').exists()).toBe(false)
    await wrapper.setProps({ avatarUrl: 'https://cdn.example.com/fresh.png' })
    expect(wrapper.find('img').exists()).toBe(true)
  })
})

describe('AgentAvatar：主题色描边', () => {
  it('有头像且有主题色时带主题色描边（boxShadow 含主题色）', () => {
    const wrapper = mountAvatar({
      avatarUrl: 'https://cdn.example.com/a.png',
      themeColor: '#34d399',
    })
    const style = wrapper.find('span').attributes('style') ?? ''
    expect(style).toContain('box-shadow')
    expect(style).toContain('#34d399')
  })

  it('有头像但没有主题色时不带颜色样式（与全局样式完全一致）', () => {
    const wrapper = mountAvatar({ avatarUrl: 'https://cdn.example.com/a.png', themeColor: null })
    const style = wrapper.find('span').attributes('style') ?? ''
    expect(style).not.toContain('box-shadow')
  })

  it('无头像时不渲染，主题色自然无处体现', () => {
    const wrapper = mountAvatar({ avatarUrl: null, themeColor: '#34d399' })
    expect(wrapper.find('span').exists()).toBe(false)
  })

  it('主题色形状不对（脏数据）时按无主题色处理', () => {
    const wrapper = mountAvatar({
      avatarUrl: 'https://cdn.example.com/a.png',
      themeColor: 'red',
    })
    const style = wrapper.find('span').attributes('style') ?? ''
    expect(style).not.toContain('box-shadow')
  })
})

describe('AgentAvatar：空心圆环（hollowRing，侧栏会话行口径）', () => {
  it('默认关闭：无头像有主题色仍不渲染（既有调用点行为不变）', () => {
    const wrapper = mountAvatar({ avatarUrl: null, themeColor: '#34d399' })
    expect(wrapper.find('[data-testid="agent-avatar-ring"]').exists()).toBe(false)
    expect(wrapper.element.nodeType).toBe(8)
  })

  it('无头像但有主题色：渲染空心主题色圆环（尺寸与描边色都在），无图片', () => {
    const wrapper = mountAvatar({
      avatarUrl: null,
      themeColor: '#34d399',
      hollowRing: true,
      size: 18,
    })
    const ring = wrapper.find('[data-testid="agent-avatar-ring"]')
    expect(ring.exists()).toBe(true)
    expect(wrapper.find('img').exists()).toBe(false)
    const style = ring.attributes('style') ?? ''
    expect(style).toContain('box-shadow')
    expect(style).toContain('#34d399')
    expect(style).toContain('18px')
  })

  it('开启后仍以图片优先：有头像时是图片 + 描边，不是空心圆环', () => {
    const wrapper = mountAvatar({
      avatarUrl: 'https://cdn.example.com/a.png',
      themeColor: '#34d399',
      hollowRing: true,
    })
    expect(wrapper.find('img').exists()).toBe(true)
    expect(wrapper.find('[data-testid="agent-avatar-ring"]').exists()).toBe(false)
  })

  it('开启但没有（或形状不对的）主题色：不渲染、不占位', () => {
    for (const themeColor of [null, 'red']) {
      const wrapper = mountAvatar({ avatarUrl: null, themeColor, hollowRing: true })
      expect(wrapper.find('[data-testid="agent-avatar-ring"]').exists()).toBe(false)
      expect(wrapper.element.nodeType).toBe(8)
      wrapper.unmount()
    }
  })
})

describe('主题色工具（lib/agents/theme）', () => {
  it('isThemeColor 只认 #rrggbb 小写', () => {
    expect(isThemeColor('#34d399')).toBe(true)
    expect(isThemeColor('#34D399')).toBe(false)
    expect(isThemeColor('#34d')).toBe(false)
    expect(isThemeColor('34d399')).toBe(false)
    expect(isThemeColor(null)).toBe(false)
    expect(isThemeColor(undefined)).toBe(false)
    expect(isThemeColor(123)).toBe(false)
  })

  it('agentAccentVars 返回覆盖全局主色的三个变量；无主题色返回 undefined', () => {
    const vars = agentAccentVars('#8b5cf6')
    expect(vars).toBeDefined()
    expect(vars!['--am-primary']).toContain('#8b5cf6')
    expect(vars!['--am-primary-hover']).toContain('#8b5cf6')
    expect(vars!['--am-primary-soft']).toContain('#8b5cf6')
    // 混入锚点是主题令牌：同一份表达式在亮 / 暗主题下都成立
    expect(vars!['--am-primary']).toContain('var(--am-text)')
    expect(agentAccentVars(null)).toBeUndefined()
    expect(agentAccentVars(undefined)).toBeUndefined()
  })

  it('agentAccentMix 按比例与锚点色混合；无主题色返回 undefined', () => {
    expect(agentAccentMix('#34d399', 32)).toBe('color-mix(in srgb, #34d399 32%, var(--am-border))')
    expect(agentAccentMix('#34d399', 6, 'var(--am-panel)')).toBe(
      'color-mix(in srgb, #34d399 6%, var(--am-panel))',
    )
    expect(agentAccentMix(null, 32)).toBeUndefined()
  })
})
