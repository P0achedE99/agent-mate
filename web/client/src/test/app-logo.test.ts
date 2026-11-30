import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import AppLogo from '../components/brand/AppLogo.vue'

describe('AppLogo 品牌标志', () => {
  it('默认底板形态按目标边长就近向上选导出图标', () => {
    const wrapper = mount(AppLogo)
    const img = wrapper.find('img')
    expect(img.exists()).toBe(true)
    // 默认边长 36 → 48px 档位的底板图标
    expect(img.attributes('src')).toBe('/icons/icon-48.png')
    expect(img.attributes('width')).toBe('36')
    expect(img.attributes('height')).toBe('36')
    expect(img.attributes('alt')).toBe('AgentMate')
  })

  it('底板图标随边长切换档位且不缩小到低档位以下', () => {
    const small = mount(AppLogo, { props: { size: 20 } })
    expect(small.find('img').attributes('src')).toBe('/icons/icon-32.png')

    const large = mount(AppLogo, { props: { size: 200 } })
    expect(large.find('img').attributes('src')).toBe('/icons/icon-256.png')

    const huge = mount(AppLogo, { props: { size: 800 } })
    expect(huge.find('img').attributes('src')).toBe('/icons/icon-512.png')
  })

  it('mark 形态使用透明底的标志本体', () => {
    const wrapper = mount(AppLogo, { props: { variant: 'mark' } })
    expect(wrapper.find('img').attributes('src')).toBe('/icons/mark-256.png')
  })

  it('默认不显示文字标识，开启后渲染 AgentMate', () => {
    const plain = mount(AppLogo)
    expect(plain.text()).not.toContain('AgentMate')
    expect(plain.findAll('span')).toHaveLength(1) // 只有根容器

    const branded = mount(AppLogo, { props: { wordmark: true } })
    expect(branded.text()).toContain('AgentMate')
    // 根容器是 span，文字标识是内层 span
    expect(branded.findAll('span')[1].classes()).toContain('text-15')
  })

  it('文字标识支持大字号档位与附加类', () => {
    const wrapper = mount(AppLogo, {
      props: { wordmark: true, wordmarkSize: 'lg', wordmarkClass: 'hidden xl:block' },
    })
    const wordmark = wrapper.findAll('span')[1]
    expect(wordmark.classes()).toContain('text-20')
    expect(wordmark.classes()).toContain('hidden')
  })
})
