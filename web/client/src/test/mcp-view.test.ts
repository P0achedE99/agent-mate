import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import type { Component } from 'vue'
import zhCN from '@/locales/zh-CN'
import McpView from '@/views/McpView.vue'
import appRouter from '@/router'
import type { McpServer } from '@/api/mcp'

/* MCP 服务器页（F9）：三态、新建/编辑请求体、鉴权头掩码与留空不改、
 * 发现工具的成功与失败（status=error / 13602 / 13603）、删除的引用冲突两个分支 */

vi.mock('@/api/mcp', () => ({
  apiListMcpServers: vi.fn(),
  apiCreateMcpServer: vi.fn(),
  apiGetMcpServer: vi.fn(),
  apiUpdateMcpServer: vi.fn(),
  apiDeleteMcpServer: vi.fn(),
  apiDiscoverMcpServer: vi.fn(),
}))

import { ApiError } from '@/api/client'
import {
  apiCreateMcpServer,
  apiDeleteMcpServer,
  apiDiscoverMcpServer,
  apiListMcpServers,
  apiUpdateMcpServer,
} from '@/api/mcp'

const SERVER: McpServer = {
  id: 'mcp-1',
  name: 'filesystem',
  description: '文件系统访问',
  transport: 'streamable_http',
  url: 'https://mcp.example.com/fs',
  hasAuthHeader: true,
  authHeaderMasked: 'Bearer ey****9x',
  sensitive: false,
  tools: [
    {
      name: 'read_file',
      description: '读取指定路径的文件内容',
      inputSchema: { type: 'object', properties: { path: { type: 'string' } } },
    },
  ],
  status: 'ok',
  lastError: null,
  discoveredAt: '2026-01-01T00:00:00Z',
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

function mountView(component: Component) {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  return mount(component, { global: { plugins: [createPinia(), i18n] } })
}

function bodyButton(testid: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll('button')].find(
    (b) => b.getAttribute('data-testid') === testid,
  )
}

async function clickBodyButton(testid: string) {
  const button = bodyButton(testid)
  expect(button, `button ${testid} 应该出现`).toBeTruthy()
  button!.click()
  await flushPromises()
}

async function setBodyValue(testid: string, value: string) {
  const el = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  expect(el, `input ${testid} 应该出现`).toBeTruthy()
  el!.value = value
  el!.dispatchEvent(new Event('input', { bubbles: true }))
  await flushPromises()
}

function bodyText(): string {
  return document.body.textContent ?? ''
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListMcpServers).mockResolvedValue({
    list: [SERVER],
    total: 1,
    page: 1,
    pageSize: 100,
  })
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('MCP 页三态（F9）', () => {
  it('路由表：/mcp 需要登录', () => {
    const resolved = appRouter.resolve({ name: 'mcp' })
    expect(resolved.matched.length).toBeGreaterThan(0)
    expect(resolved.matched.some((r) => r.meta.requiresAuth)).toBe(true)
  })

  it('加载中显示骨架屏', () => {
    vi.mocked(apiListMcpServers).mockReturnValue(new Promise(() => {}))
    const wrapper = mountView(McpView)
    expect(wrapper.find('[data-testid="mcp-loading"]').exists()).toBe(true)
  })

  it('失败时展示原因并可重试', async () => {
    vi.mocked(apiListMcpServers).mockRejectedValue(new ApiError('网络连接中断，请稍后重试', 0, 'network_error', true))
    const wrapper = mountView(McpView)
    await flushPromises()
    expect(wrapper.find('[data-testid="mcp-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('网络连接中断，请稍后重试')

    vi.mocked(apiListMcpServers).mockResolvedValue({ list: [SERVER], total: 1, page: 1, pageSize: 100 })
    await wrapper.find('[data-testid="mcp-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="mcp-list"]').exists()).toBe(true)
    expect(apiListMcpServers).toHaveBeenCalledTimes(2)
  })

  it('空态给引导', async () => {
    vi.mocked(apiListMcpServers).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })
    const wrapper = mountView(McpView)
    await flushPromises()
    expect(wrapper.find('[data-testid="mcp-empty"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('还没有 MCP 服务器')
  })

  it('列表展示名称、传输方式、状态标记、工具数与最近发现时间；已配置鉴权头时显示掩码', async () => {
    const wrapper = mountView(McpView)
    await flushPromises()
    const item = wrapper.find('[data-testid="mcp-item-mcp-1"]')
    expect(item.exists()).toBe(true)
    expect(item.text()).toContain('filesystem')
    expect(item.text()).toContain('Streamable HTTP')
    expect(item.text()).toContain('正常')
    expect(item.text()).toContain('1 个工具')
    expect(item.text()).toContain('最近发现')
    expect(item.text()).toContain('Bearer ey****9x')
  })
})

describe('新建 / 编辑（F9）', () => {
  it('新建：提交契约请求体；不填鉴权头不带 auth_header', async () => {
    vi.mocked(apiCreateMcpServer).mockResolvedValue(SERVER)
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-create"]').trigger('click')
    await flushPromises()

    await setBodyValue('mcp-name', 'filesystem')
    await setBodyValue('mcp-url', 'https://mcp.example.com/fs')
    await clickBodyButton('mcp-save')

    expect(apiCreateMcpServer).toHaveBeenCalledWith({
      name: 'filesystem',
      description: '',
      transport: 'streamable_http',
      url: 'https://mcp.example.com/fs',
      sensitive: false,
    })
  })

  it('新建：地址不是 http(s) 时本地拦下', async () => {
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-create"]').trigger('click')
    await flushPromises()

    await setBodyValue('mcp-name', 'fs')
    await setBodyValue('mcp-url', 'ftp://mcp.example.com')
    await clickBodyButton('mcp-save')
    expect(bodyText()).toContain('地址需要是 http(s) 地址')
    expect(apiCreateMcpServer).not.toHaveBeenCalled()
  })

  it('编辑：鉴权头显示掩码；留空提交不带 auth_header（保持不变）', async () => {
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-edit-mcp-1"]').trigger('click')
    await flushPromises()
    expect(bodyText()).toContain('Bearer ey****9x')
    const authInput = document.querySelector<HTMLInputElement>('[data-testid="mcp-auth-header"]')
    expect(authInput?.value).toBe('')

    vi.mocked(apiUpdateMcpServer).mockResolvedValue(SERVER)
    await setBodyValue('mcp-name', 'fs2')
    await clickBodyButton('mcp-save')
    expect(apiUpdateMcpServer).toHaveBeenCalledWith(
      'mcp-1',
      expect.objectContaining({ name: 'fs2' }),
    )
    expect(vi.mocked(apiUpdateMcpServer).mock.calls[0]![1].authHeader).toBeUndefined()
  })

  it('编辑：填了鉴权头才提交 auth_header', async () => {
    vi.mocked(apiUpdateMcpServer).mockResolvedValue(SERVER)
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-edit-mcp-1"]').trigger('click')
    await flushPromises()
    await setBodyValue('mcp-auth-header', 'Bearer unit-test-token')
    await clickBodyButton('mcp-save')
    expect(vi.mocked(apiUpdateMcpServer).mock.calls[0]![1].authHeader).toBe('Bearer unit-test-token')
  })
})

describe('发现工具（F9）', () => {
  it('发现成功：展示工具清单（名称、描述、参数 schema 摘要）', async () => {
    vi.mocked(apiDiscoverMcpServer).mockResolvedValue(SERVER)
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-discover-mcp-1"]').trigger('click')
    await flushPromises()

    const panel = wrapper.find('[data-testid="mcp-tools-mcp-1"]')
    expect(panel.exists()).toBe(true)
    expect(panel.text()).toContain('read_file')
    expect(panel.text()).toContain('读取指定路径的文件内容')
    expect(panel.text()).toContain('path: string')
  })

  it('不点「发现工具」也能展开已发现的清单：收起后再展开仍然可见', async () => {
    const wrapper = mountView(McpView)
    await flushPromises()
    expect(wrapper.find('[data-testid="mcp-tools-mcp-1"]').exists()).toBe(false)

    await wrapper.find('[data-testid="mcp-toggle-mcp-1"]').trigger('click')
    const panel = wrapper.find('[data-testid="mcp-tools-mcp-1"]')
    expect(panel.exists()).toBe(true)
    expect(panel.text()).toContain('read_file')

    await wrapper.find('[data-testid="mcp-toggle-mcp-1"]').trigger('click')
    expect(wrapper.find('[data-testid="mcp-tools-mcp-1"]').exists()).toBe(false)

    await wrapper.find('[data-testid="mcp-toggle-mcp-1"]').trigger('click')
    expect(wrapper.find('[data-testid="mcp-tools-mcp-1"]').exists()).toBe(true)
    expect(apiDiscoverMcpServer).not.toHaveBeenCalled()
  })

  it('发现连接失败（200 + status=error）：展示 last_error，不抛错误弹层', async () => {
    vi.mocked(apiDiscoverMcpServer).mockResolvedValue({
      ...SERVER,
      status: 'error',
      lastError: '连接超时',
      tools: [],
    })
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-discover-mcp-1"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="mcp-last-error-mcp-1"]').text()).toContain('连接超时')
    expect(wrapper.text()).toContain('0 个工具')
  })

  it('status=error 的服务器刷新后：失败原因在卡片上常显，不依赖展开或再发现', async () => {
    vi.mocked(apiListMcpServers).mockResolvedValue({
      list: [{ ...SERVER, status: 'error', lastError: '连接超时', tools: [] }],
      total: 1,
      page: 1,
      pageSize: 100,
    })
    const wrapper = mountView(McpView)
    await flushPromises()

    expect(wrapper.find('[data-testid="mcp-last-error-mcp-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="mcp-last-error-mcp-1"]').text()).toContain('连接超时')
    expect(apiDiscoverMcpServer).not.toHaveBeenCalled()
  })

  it('发现进行中连点只发一次请求（防抖）', async () => {
    vi.mocked(apiDiscoverMcpServer).mockReturnValue(new Promise(() => {}))
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-discover-mcp-1"]').trigger('click')
    await wrapper.find('[data-testid="mcp-discover-mcp-1"]').trigger('click')
    expect(apiDiscoverMcpServer).toHaveBeenCalledTimes(1)
  })

  it('13602（地址被拒）与 13603（太频繁）有对应文案', async () => {
    vi.mocked(apiDiscoverMcpServer).mockRejectedValue(
      new ApiError('目标地址不是公网地址，已拒绝连接', 422, '13602'),
    )
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-discover-mcp-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="mcp-discover-error-mcp-1"]').text()).toContain(
      '目标地址不是公网 http(s) 地址',
    )

    vi.mocked(apiDiscoverMcpServer).mockRejectedValue(
      new ApiError('发现请求太多，请稍后再试', 429, '13603'),
    )
    await wrapper.find('[data-testid="mcp-discover-mcp-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="mcp-discover-error-mcp-1"]').text()).toContain(
      '发现请求太频繁',
    )
    expect(apiDiscoverMcpServer).toHaveBeenCalledTimes(2)
  })
})

describe('删除的引用冲突两个分支（F9）', () => {
  it('直接删除成功', async () => {
    vi.mocked(apiDeleteMcpServer).mockResolvedValue(undefined)
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-delete-mcp-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('mcp-delete-confirm')
    expect(apiDeleteMcpServer).toHaveBeenCalledWith('mcp-1')
    expect(document.body.textContent).not.toContain('正在使用这个服务器')
  })

  it('409/13604：弹出「有 N 个智能体在用」；取消不删', async () => {
    vi.mocked(apiDeleteMcpServer).mockRejectedValue(
      new ApiError('有 3 个智能体正在启用这个 MCP 服务器的工具', 409, '13604', false, {
        agent_count: 3,
      }),
    )
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-delete-mcp-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('mcp-delete-confirm')

    expect(document.body.textContent).toContain('有智能体正在使用这个服务器')
    expect(document.body.textContent).toContain('有 3 个智能体正在启用「filesystem」')
    await clickBodyButton('mcp-conflict-cancel')
    expect(apiDeleteMcpServer).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).not.toContain('正在使用这个服务器')
  })

  it('级联删除：cascade=true 重新调用并刷新列表，条目消失', async () => {
    // 列表第一次返回含该条目，级联后刷新返回空：断言条目真的消失而不是恒真
    vi.mocked(apiListMcpServers)
      .mockResolvedValueOnce({ list: [SERVER], total: 1, page: 1, pageSize: 100 })
      .mockResolvedValueOnce({ list: [], total: 0, page: 1, pageSize: 100 })
    vi.mocked(apiDeleteMcpServer)
      .mockRejectedValueOnce(
        new ApiError('有 2 个智能体正在启用这个 MCP 服务器的工具', 409, '13604', false, {
          agent_count: 2,
        }),
      )
      .mockResolvedValueOnce(undefined)
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-delete-mcp-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('mcp-delete-confirm')
    await clickBodyButton('mcp-conflict-cascade')
    expect(apiDeleteMcpServer).toHaveBeenLastCalledWith('mcp-1', true)
    expect(apiListMcpServers).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="mcp-item-mcp-1"]').exists()).toBe(false)
  })

  it('级联进行中「取消」被禁用，不会中途关掉确认框', async () => {
    vi.mocked(apiDeleteMcpServer)
      .mockRejectedValueOnce(
        new ApiError('有 2 个智能体正在启用这个 MCP 服务器的工具', 409, '13604', false, {
          agent_count: 2,
        }),
      )
      // 级联请求挂起：对话框应停在原地且取消不可点
      .mockReturnValue(new Promise(() => {}))
    const wrapper = mountView(McpView)
    await flushPromises()
    await wrapper.find('[data-testid="mcp-delete-mcp-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('mcp-delete-confirm')

    await clickBodyButton('mcp-conflict-cascade')
    const cascade = bodyButton('mcp-conflict-cascade')!
    expect(cascade.getAttribute('aria-busy')).toBe('true')
    expect(bodyButton('mcp-conflict-cancel')!.disabled).toBe(true)
    expect(document.body.textContent).toContain('有智能体正在使用这个服务器')
    expect(wrapper.find('[data-testid="mcp-item-mcp-1"]').exists()).toBe(true)
  })
})
