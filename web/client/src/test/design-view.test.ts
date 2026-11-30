import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import DesignView from '../views/DesignView.vue'

function mountPage() {
  return mount(DesignView, {
    global: {
      plugins: [createPinia()],
    },
  })
}

describe('设计展示页', () => {
  it('渲染页头、锚点导航与全部区块标题', () => {
    const wrapper = mountPage()
    const text = wrapper.text()
    expect(text).toContain('设计系统')
    for (const heading of [
      '色彩',
      '字号',
      '间距与圆角',
      '阴影',
      '按钮',
      '输入框',
      '开关',
      '标签',
      '提示',
      '对话气泡',
      '加载态',
      '动效',
      '对比度',
    ]) {
      expect(text).toContain(heading)
    }
  })

  it('并列展示亮暗两套配色与品牌渐变色值', () => {
    const wrapper = mountPage()
    const text = wrapper.text()
    // 亮/暗底色与主色直接来自 tokens.json
    expect(text).toContain('#F7F7F8')
    expect(text).toContain('#0B0D12')
    expect(text).toContain('#3D5EF5')
    expect(text).toContain('#22D3EE')
    expect(text).toContain('亮色')
    expect(text).toContain('暗色')
  })

  it('渲染按钮四个变体与四种语义提示', () => {
    const wrapper = mountPage()
    const text = wrapper.text()
    // 按钮 4 变体 × 3 尺寸 + 禁用 + 加载 = 至少 14 个按钮（另有主题切换、动效开关）
    const buttonCount = wrapper.findAll('button').length
    expect(buttonCount).toBeGreaterThanOrEqual(18)
    for (const alertTitle of ['操作成功', '需要注意', '出错了']) {
      expect(text).toContain(alertTitle)
    }
  })

  it('展示对话气泡与流式光标', () => {
    const wrapper = mountPage()
    expect(wrapper.find('.cursor-stream').exists()).toBe(true)
    expect(wrapper.text()).toContain('帮我把这周的三份会议纪要整理成行动清单')
  })

  it('对比度表展示实时计算的比值', () => {
    const wrapper = mountPage()
    expect(wrapper.text()).toMatch(/\d+\.\d{2}:1/)
    expect(wrapper.text()).toContain('达标')
  })
})
