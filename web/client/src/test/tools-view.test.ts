import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import type { Component } from 'vue'
import zhCN from '@/locales/zh-CN'
import ToolsView from '@/views/ToolsView.vue'
import appRouter from '@/router'
import type { Tool } from '@/api/tools'

/* 工具管理页（F8）：三态、表单校验与提交请求体、导入流程、试调面板、
 * 删除的引用冲突两个分支 */

// 保留真实模块的纯函数与常量（importRequestBodyBytes 等预检逻辑），只桩掉网络函数
vi.mock('@/api/tools', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/tools')>()
  return {
    ...actual,
    apiListTools: vi.fn(),
    apiGetTool: vi.fn(),
    apiCreateTool: vi.fn(),
    apiUpdateTool: vi.fn(),
    apiDeleteTool: vi.fn(),
    apiTestTool: vi.fn(),
    apiImportToolsFromOpenAPI: vi.fn(),
  }
})

import { ApiError } from '@/api/client'
import {
  apiCreateTool,
  apiDeleteTool,
  apiImportToolsFromOpenAPI,
  apiListTools,
  apiTestTool,
  apiUpdateTool,
} from '@/api/tools'

const TOOL: Tool = {
  id: 't-1',
  name: 'query_weather',
  displayName: '天气查询',
  description: '查询城市天气',
  kind: 'http',
  definition: {
    baseUrl: 'https://api.example.com/v1',
    method: 'GET',
    path: '/weather/{city}',
    headers: [],
    query: [],
    body: { type: 'none', template: '' },
    auth: { type: 'header', headerName: 'X-Api-Key' },
    parameters: [
      { name: 'city', type: 'string', required: true, description: '城市', in: 'path' },
      { name: 'days', type: 'integer', required: false, description: '天数', in: 'query', default: 3 },
    ],
    timeoutMs: 10000,
  },
  hasApiKey: true,
  apiKeyMasked: 'aB****xZ',
  sensitive: false,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

const SENSITIVE_TOOL: Tool = {
  ...TOOL,
  id: 't-2',
  name: 'send_mail',
  displayName: '发邮件',
  sensitive: true,
  hasApiKey: false,
  apiKeyMasked: null,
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

/** 对话框内容 portal 到 body：按钮在 body 里找 */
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

/** 对话框里的输入框在 body 里找：setValue + 派发 input 让 v-model 生效 */
async function setBodyValue(testid: string, value: string) {
  const el = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  expect(el, `input ${testid} 应该出现`).toBeTruthy()
  el!.value = value
  el!.dispatchEvent(new Event('input', { bubbles: true }))
  await flushPromises()
}

/** 对话框内文本断言统一走 body（teleport 不在 wrapper 树里） */
function bodyText(): string {
  return document.body.textContent ?? ''
}

/** 选导入文件：jsdom 的 FileReader.load 是宏任务，setTimeout 让读文件先完成。
 *  对话框内容不是同步挂载的：全量并行跑满时 flushPromises 可能等不到它，
 *  等输入框真的出现再继续，而不是靠碰运气。 */
async function pickImportFile(wrapper: ReturnType<typeof mount>, content: string) {
  await vi.waitFor(() => {
    expect(wrapper.find('[data-testid="tool-import-input"]').exists()).toBe(true)
  })
  const fileInput = wrapper.find('[data-testid="tool-import-input"]')
  const element = fileInput.element as HTMLInputElement
  Object.defineProperty(element, 'files', {
    value: [new File([content], 'openapi.json', { type: 'application/json' })],
    configurable: true,
  })
  await fileInput.trigger('change')
  // FileReader 的 load 事件走宏任务，机器满载时要等不止一轮才触发；trigger 等过
  // nextTick，「解析中」此时必已上屏（同步路径——体积预检直接拒绝——则从未出现），
  // 所以等到它消失就是读文件 + 解析全部结束的确定信号，不能只固定等一轮
  await vi.waitFor(() => {
    expect(document.querySelector('[data-testid="tool-import-parsing"]')).toBeNull()
  })
  await flushPromises()
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListTools).mockResolvedValue({
    list: [TOOL, SENSITIVE_TOOL],
    total: 2,
    page: 1,
    pageSize: 100,
  })
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('工具管理页三态（F8）', () => {
  it('加载中显示骨架屏', () => {
    vi.mocked(apiListTools).mockReturnValue(new Promise(() => {}))
    const wrapper = mountView(ToolsView)
    expect(wrapper.find('[data-testid="tools-loading"]').exists()).toBe(true)
  })

  it('失败时展示原因并可重试', async () => {
    vi.mocked(apiListTools).mockRejectedValue(new ApiError('网络连接中断，请稍后重试', 0, 'network_error', true))
    const wrapper = mountView(ToolsView)
    await flushPromises()
    expect(wrapper.find('[data-testid="tools-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('网络连接中断，请稍后重试')

    vi.mocked(apiListTools).mockResolvedValue({ list: [TOOL], total: 1, page: 1, pageSize: 100 })
    await wrapper.find('[data-testid="tools-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="tools-list"]').exists()).toBe(true)
    expect(apiListTools).toHaveBeenCalledTimes(2)
  })

  it('空态给引导', async () => {
    vi.mocked(apiListTools).mockResolvedValue({ list: [], total: 0, page: 1, pageSize: 100 })
    const wrapper = mountView(ToolsView)
    await flushPromises()
    expect(wrapper.find('[data-testid="tools-empty"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('还没有自定义工具')
  })

  it('列表展示名称、描述、方法路径摘要、敏感标记与密钥标记', async () => {
    const wrapper = mountView(ToolsView)
    await flushPromises()
    const item = wrapper.find('[data-testid="tool-item-t-1"]')
    expect(item.exists()).toBe(true)
    expect(item.text()).toContain('天气查询')
    expect(item.text()).toContain('query_weather')
    expect(item.text()).toContain('查询城市天气')
    expect(item.text()).toContain('GET /weather/{city}')
    expect(item.text()).toContain('已配置密钥')
    expect(item.text()).not.toContain('敏感')
    const sensitiveItem = wrapper.find('[data-testid="tool-item-t-2"]')
    expect(sensitiveItem.text()).toContain('敏感')
    expect(sensitiveItem.text()).not.toContain('已配置密钥')
    expect(sensitiveItem.text()).toContain('未配置密钥')
  })
})

describe('新建 / 编辑表单（F8）', () => {
  async function openCreateForm() {
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-create"]').trigger('click')
    await flushPromises()
    return wrapper
  }

  it('空表单提交被本地校验拦下，不发请求', async () => {
    await openCreateForm()
    await clickBodyButton('tool-save')
    expect(bodyText()).toContain('工具名必须以字母或下划线开头')
    expect(bodyText()).toContain('请输入显示名')
    expect(bodyText()).toContain('接口地址必须是带主机名的 http(s) 地址')
    expect(apiCreateTool).not.toHaveBeenCalled()
  })

  it('路径占位符引用了未声明的参数：本地指出与后端同义的说明', async () => {
    await openCreateForm()
    await setBodyValue('tool-name', 'query_weather')
    await setBodyValue('tool-display-name', '天气查询')
    await setBodyValue('tool-base-url', 'https://api.example.com/v1')
    await setBodyValue('tool-path', '/weather/{city}')
    await clickBodyButton('tool-save')
    expect(bodyText()).toContain('路径引用了未声明的参数 city')
    expect(apiCreateTool).not.toHaveBeenCalled()
  })

  it('填写完整后提交：请求体是契约形状（含 path 必填参数与超时）', async () => {
    vi.mocked(apiCreateTool).mockResolvedValue(TOOL)
    const wrapper = await openCreateForm()
    await setBodyValue('tool-name', 'query_weather')
    await setBodyValue('tool-display-name', '天气查询')
    await setBodyValue('tool-base-url', 'https://api.example.com/v1/')
    await setBodyValue('tool-path', '/weather/{city}')

    // 第一行参数声明 city：in 切到 path（Select 组件发 update:modelValue）
    const selects = wrapper.findAllComponents({ name: 'Select' })
    // Select 顺序：方法、鉴权方式、请求体类型、参数1类型、参数1位置
    await selects[4]!.vm.$emit('update:modelValue', 'path')
    await setBodyValue('tool-param-name-0', 'city')
    await setBodyValue('tool-param-description-0', '城市名称')

    await clickBodyButton('tool-save')
    expect(apiCreateTool).toHaveBeenCalledTimes(1)
    const input = vi.mocked(apiCreateTool).mock.calls[0]![0]
    expect(input).toMatchObject({
      name: 'query_weather',
      displayName: '天气查询',
      definition: {
        baseUrl: 'https://api.example.com/v1',
        method: 'GET',
        path: '/weather/{city}',
        parameters: [{ name: 'city', type: 'string', required: true, in: 'path' }],
        timeoutMs: 10000,
      },
      sensitive: false,
    })
    // 没填密钥就不带 api_key
    expect(input.apiKey).toBeUndefined()
  })

  it('JSON 请求体模板：不合法拦下、引用未声明参数拦下、声明后通过', async () => {
    vi.mocked(apiCreateTool).mockResolvedValue(TOOL)
    const wrapper = await openCreateForm()
    const selects = wrapper.findAllComponents({ name: 'Select' })
    // Select 顺序：方法(0)、鉴权方式(1)、请求体类型(2)、参数类型(3)、参数位置(4)
    await selects[2]!.vm.$emit('update:modelValue', 'json')
    // 等 v-if 的模板输入框渲染出来再填
    await flushPromises()

    // json 模板不合法直接拦
    await setBodyValue('tool-body-template', '{"title": }')
    await clickBodyButton('tool-save')
    expect(bodyText()).toContain('请求体模板必须是合法的 JSON')

    // 合法 JSON 但引用未声明的参数也拦
    await setBodyValue('tool-body-template', '{"title": "{{title}}"}')
    await clickBodyButton('tool-save')
    expect(bodyText()).toContain('请求体模板 引用了未声明的参数 title')
    expect(apiCreateTool).not.toHaveBeenCalled()

    // 声明参数后通过，请求体模板原样提交
    await setBodyValue('tool-param-name-0', 'title')
    await setBodyValue('tool-name', 'create_todo')
    await setBodyValue('tool-display-name', '建待办')
    await setBodyValue('tool-base-url', 'https://api.example.com')
    await clickBodyButton('tool-save')
    expect(apiCreateTool).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiCreateTool).mock.calls[0]![0].definition.body).toEqual({
      type: 'json',
      template: '{"title": "{{title}}"}',
    })
  })

  it('编辑时密钥显示掩码，留空提交不带 api_key', async () => {
    vi.mocked(apiListTools).mockResolvedValue({ list: [TOOL], total: 1, page: 1, pageSize: 100 })
    const wrapper = mountView(ToolsView)
    await flushPromises()
    // 列表按钮在 wrapper 树里（未附加到 document），对话框按钮才 portal 到 body
    await wrapper.find('[data-testid="tool-edit-t-1"]').trigger('click')
    await flushPromises()
    expect(bodyText()).toContain('aB****xZ')
    const apiKeyInput = document.querySelector<HTMLInputElement>('[data-testid="tool-api-key"]')
    expect(apiKeyInput?.value).toBe('')

    vi.mocked(apiUpdateTool).mockResolvedValue(TOOL)
    await setBodyValue('tool-name', 'query_weather_2')
    await clickBodyButton('tool-save')
    expect(apiUpdateTool).toHaveBeenCalledWith(
      't-1',
      expect.objectContaining({ name: 'query_weather_2' }),
    )
    expect(vi.mocked(apiUpdateTool).mock.calls[0]![1].apiKey).toBeUndefined()
  })
})

describe('删除的引用冲突两个分支（F8）', () => {
  it('直接删除成功：DELETE 不带 cascade', async () => {
    vi.mocked(apiDeleteTool).mockResolvedValue(undefined)
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tool-delete-t-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('tool-delete-confirm')
    expect(apiDeleteTool).toHaveBeenCalledWith('t-1')
    expect(document.body.textContent).not.toContain('正在使用这个工具')
  })

  it('409/13104：弹出「有 N 个智能体在用」；取消不删', async () => {
    vi.mocked(apiDeleteTool).mockRejectedValue(
      new ApiError('有 2 个智能体正在启用这个工具，请先在智能体设置里取消启用，或使用级联删除', 409, '13104', false, {
        agent_count: 2,
      }),
    )
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tool-delete-t-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('tool-delete-confirm')

    expect(document.body.textContent).toContain('有智能体正在使用这个工具')
    expect(document.body.textContent).toContain('有 2 个智能体正在启用「天气查询」')
    await clickBodyButton('tool-conflict-cancel')
    // 只有第一次 409 的调用，没有级联删除
    expect(apiDeleteTool).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).not.toContain('正在使用这个工具')
  })

  it('级联删除：cascade=true 重新调用并刷新列表，条目消失', async () => {
    // 列表第一次返回含该条目，级联后刷新返回空：断言条目真的消失而不是恒真
    vi.mocked(apiListTools)
      .mockResolvedValueOnce({ list: [TOOL, SENSITIVE_TOOL], total: 2, page: 1, pageSize: 100 })
      .mockResolvedValueOnce({ list: [SENSITIVE_TOOL], total: 1, page: 1, pageSize: 100 })
    vi.mocked(apiDeleteTool)
      .mockRejectedValueOnce(
        new ApiError('有 2 个智能体正在启用这个工具', 409, '13104', false, { agent_count: 2 }),
      )
      .mockResolvedValueOnce(undefined)
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tool-delete-t-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('tool-delete-confirm')
    await clickBodyButton('tool-conflict-cascade')
    expect(apiDeleteTool).toHaveBeenLastCalledWith('t-1', true)
    expect(apiListTools).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="tool-item-t-1"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="tool-item-t-2"]').exists()).toBe(true)
  })

  it('级联进行中「取消」被禁用，不会中途关掉确认框', async () => {
    vi.mocked(apiDeleteTool)
      .mockRejectedValueOnce(
        new ApiError('有 2 个智能体正在启用这个工具', 409, '13104', false, { agent_count: 2 }),
      )
      // 级联请求挂起：对话框应停在原地且取消不可点
      .mockReturnValue(new Promise(() => {}))
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tool-delete-t-1"]').trigger('click')
    await flushPromises()
    await clickBodyButton('tool-delete-confirm')

    await clickBodyButton('tool-conflict-cascade')
    expect(bodyButton('tool-conflict-cascade')!.getAttribute('aria-busy')).toBe('true')
    expect(bodyButton('tool-conflict-cancel')!.disabled).toBe(true)
    expect(wrapper.find('[data-testid="tool-item-t-1"]').exists()).toBe(true)
  })
})

describe('导入 OpenAPI（F8）', () => {
  it('选文件解析 → 勾选 → 逐个创建', async () => {
    vi.mocked(apiImportToolsFromOpenAPI).mockResolvedValue([
      {
        name: 'list_pets',
        displayName: '列出宠物',
        description: '列出全部宠物',
        definition: TOOL.definition,
      },
      {
        name: 'create_pet',
        displayName: '新建宠物',
        description: '',
        definition: TOOL.definition,
      },
    ])
    vi.mocked(apiCreateTool).mockResolvedValue(TOOL)
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-import"]').trigger('click')
    await flushPromises()

    await pickImportFile(wrapper, '{"openapi":"3.0.0"}')

    expect(apiImportToolsFromOpenAPI).toHaveBeenCalledWith('{"openapi":"3.0.0"}')
    expect(document.body.textContent).toContain('解析出 2 个候选工具')
    expect(document.body.textContent).toContain('列出宠物')
    expect(document.body.textContent).toContain('新建宠物')

    // 取消勾选第二个候选（两个 input：全选 + 候选；候选 input 按 aria-label 找）
    const checkboxes = [
      ...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
    ]
    const createPet = checkboxes.find((c) => c.getAttribute('aria-label') === '新建宠物')
    expect(createPet).toBeTruthy()
    createPet!.checked = false
    createPet!.dispatchEvent(new Event('change', { bubbles: true }))
    await flushPromises()

    await clickBodyButton('tool-import-submit')
    await flushPromises()
    expect(apiCreateTool).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiCreateTool).mock.calls[0]![0]).toMatchObject({
      name: 'list_pets',
      displayName: '列出宠物',
      description: '列出全部宠物',
    })
  })

  it('解析失败（文档不合法 422/13105）：展示后端中文说明', async () => {
    vi.mocked(apiImportToolsFromOpenAPI).mockRejectedValue(
      new ApiError('缺少 paths 字段或 paths 不是对象，不是合法的 OpenAPI 文档', 422, '13105'),
    )
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-import"]').trigger('click')
    await flushPromises()

    await pickImportFile(wrapper, '{}')

    expect(document.body.textContent).toContain('缺少 paths 字段或 paths 不是对象')
    expect(apiCreateTool).not.toHaveBeenCalled()
  })

  it('体积预检按 JSON 转义后的请求体算：原文不到 1 MiB 也可能超限', async () => {
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-import"]').trigger('click')
    await flushPromises()

    // 60 万个引号：文件本体 60 万字节 < 1 MiB，转义后翻倍超过 1 MiB，应被本地拦下
    await pickImportFile(wrapper, '"'.repeat(600_000))
    // 大文件的读取在满载时可能跨多个宏任务：等条件成立再断言，而不是假设读完了
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain('文档超过 1 MiB 限制')
    })
    expect(apiImportToolsFromOpenAPI).not.toHaveBeenCalled()

    // 对照：转义后仍在限内的文档正常送往后端
    await pickImportFile(wrapper, '"'.repeat(400_000))
    await vi.waitFor(() => {
      expect(apiImportToolsFromOpenAPI).toHaveBeenCalledTimes(1)
    })
  })

  it('部分失败：成功的候选标为已完成，再次点「创建所选」只提交失败的', async () => {
    vi.mocked(apiImportToolsFromOpenAPI).mockResolvedValue([
      {
        name: 'list_pets',
        displayName: '列出宠物',
        description: '列出全部宠物',
        definition: TOOL.definition,
      },
      {
        name: 'create_pet',
        displayName: '新建宠物',
        description: '',
        definition: TOOL.definition,
      },
    ])
    vi.mocked(apiCreateTool)
      .mockResolvedValueOnce(TOOL) // 第一个候选成功
      .mockRejectedValueOnce(new ApiError('工具名已存在', 422, '13101')) // 第二个失败
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-import"]').trigger('click')
    await flushPromises()
    await pickImportFile(wrapper, '{"openapi":"3.0.0"}')

    await clickBodyButton('tool-import-submit')
    expect(apiCreateTool).toHaveBeenCalledTimes(2)
    // 成功的行标「已创建」且勾选被禁用；失败原因可见
    expect(document.querySelectorAll('[data-testid^="tool-import-done-"]').length).toBe(1)
    const checkboxes = [
      ...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'),
    ]
    const listPets = checkboxes.find((c) => c.getAttribute('aria-label') === '列出宠物')!
    const createPet = checkboxes.find((c) => c.getAttribute('aria-label') === '新建宠物')!
    expect(listPets.disabled).toBe(true)
    expect(listPets.checked).toBe(false)
    expect(createPet.disabled).toBe(false)
    expect(document.body.textContent).toContain('已创建')
    expect(document.body.textContent).toContain('工具名已存在')
    expect(document.querySelector('[data-testid="tool-import-dialog"]')).toBeTruthy()

    // 再次点击只提交失败的那个候选，不重复创建已成功的
    vi.mocked(apiCreateTool).mockResolvedValueOnce(TOOL)
    await clickBodyButton('tool-import-submit')
    expect(apiCreateTool).toHaveBeenCalledTimes(3)
    expect(vi.mocked(apiCreateTool).mock.calls[2]![0].name).toBe('create_pet')
  })
})

describe('导入之外的路由与试调错误（F8）', () => {
  it('路由表：/tools 需要登录', () => {
    const resolved = appRouter.resolve({ name: 'tools' })
    expect(resolved.matched.length).toBeGreaterThan(0)
    expect(resolved.matched.some((r) => r.meta.requiresAuth)).toBe(true)
  })

  it('试调 422 / 429：展示后端中文说明，可再次发起', async () => {
    vi.mocked(apiTestTool)
      .mockRejectedValueOnce(new ApiError('缺少必填参数 city', 422, '13106'))
      .mockRejectedValueOnce(new ApiError('试调太频繁，请稍后再试', 429, '13107', true))
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tool-test-open-t-1"]').trigger('click')
    await flushPromises()

    await clickBodyButton('tool-test-run')
    expect(document.querySelector('[data-testid="tool-test-error"]')!.textContent).toContain(
      '缺少必填参数 city',
    )

    await clickBodyButton('tool-test-run')
    expect(document.querySelector('[data-testid="tool-test-error"]')!.textContent).toContain(
      '试调太频繁',
    )
    expect(apiTestTool).toHaveBeenCalledTimes(2)
  })

  it('表单校验：path 声明的参数在路径中没有占位符时给出含占位符原文的说明', async () => {
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-create"]').trigger('click')
    await flushPromises()
    await setBodyValue('tool-name', 'query_weather')
    await setBodyValue('tool-display-name', '天气查询')
    await setBodyValue('tool-base-url', 'https://api.example.com')
    await setBodyValue('tool-path', '/weather/now')
    // 参数 city 的位置切到 path（Select 顺序：方法、鉴权、请求体、参数类型、参数位置）
    const selects = wrapper.findAllComponents({ name: 'Select' })
    await selects[4]!.vm.$emit('update:modelValue', 'path')
    await setBodyValue('tool-param-name-0', 'city')
    await clickBodyButton('tool-save')
    // 文案里的 {city} 占位符是字面量而非插值，确认 vue-i18n 按原文渲染
    expect(bodyText()).toContain('声明在 path 里，但路径中没有 {city} 占位符')
    expect(apiCreateTool).not.toHaveBeenCalled()
  })

  it('表单校验：请求头/查询参数行没填名称时给提示，不再静默丢弃', async () => {
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-create"]').trigger('click')
    await flushPromises()
    // 表单对话框 portal 到 body：加行按钮也在 body 里点
    await clickBodyButton('tool-add-header')
    await clickBodyButton('tool-add-query')
    await clickBodyButton('tool-save')
    expect(bodyText()).toContain('有请求头行没有填名称')
    expect(bodyText()).toContain('有查询参数行没有填名称')
    expect(apiCreateTool).not.toHaveBeenCalled()
  })

  it('鉴权方式为「无」时不提交密钥，密钥值会去掉首尾空白', async () => {
    // 第一次保存让后端拒绝（422）：对话框留在原地，便于连续改鉴权方式再保存
    vi.mocked(apiCreateTool)
      .mockRejectedValueOnce(new ApiError('工具名已存在', 422, '13101'))
      .mockResolvedValueOnce(TOOL)
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tools-create"]').trigger('click')
    await flushPromises()
    await setBodyValue('tool-name', 'query_weather')
    await setBodyValue('tool-display-name', '天气查询')
    await setBodyValue('tool-base-url', 'https://api.example.com')

    // 密钥输入框只在鉴权方式非「无」时出现：切到 Bearer 填一个带空白的密钥
    const selects = wrapper.findAllComponents({ name: 'Select' })
    await selects[1]!.vm.$emit('update:modelValue', 'bearer')
    await flushPromises()
    await setBodyValue('tool-api-key', '  unit-test-secret  ')

    // 切回「无」：已填的密钥随输入框一起不再提交
    await selects[1]!.vm.$emit('update:modelValue', 'none')
    await flushPromises()
    await clickBodyButton('tool-save')
    expect(vi.mocked(apiCreateTool).mock.calls[0]![0].apiKey).toBeUndefined()

    // 再切到 Bearer 保存：同一密钥按 trim 后的值提交
    await selects[1]!.vm.$emit('update:modelValue', 'bearer')
    await flushPromises()
    await clickBodyButton('tool-save')
    expect(vi.mocked(apiCreateTool).mock.calls[1]![0].apiKey).toBe('unit-test-secret')
  })
})

describe('试调面板（F8）', () => {
  async function openTestPanel() {
    const wrapper = mountView(ToolsView)
    await flushPromises()
    await wrapper.find('[data-testid="tool-test-open-t-1"]').trigger('click')
    await flushPromises()
  }

  it('填参数试调：请求体是参数映射；展示状态码、耗时与响应预览', async () => {
    vi.mocked(apiTestTool).mockResolvedValue({
      success: true,
      statusCode: 200,
      durationMs: 120,
      contentType: 'application/json',
      bodyPreview: '{"temp":20}',
      errorMessage: null,
    })
    await openTestPanel()

    await setBodyValue('tool-test-arg-city', '北京')
    await clickBodyButton('tool-test-run')

    // days 有默认值 3，预填后随请求一起发
    expect(apiTestTool).toHaveBeenCalledWith('t-1', { city: '北京', days: 3 })
    const result = document.querySelector('[data-testid="tool-test-result"]')
    expect(result).toBeTruthy()
    expect(result!.textContent).toContain('调用成功')
    expect(result!.textContent).toContain('状态码 200')
    expect(result!.textContent).toContain('耗时 120 ms')
    expect(result!.textContent).toContain('application/json')
    expect(result!.textContent).toContain('{"temp":20}')
  })

  it('失败结果展示 error_message；类型不对的参数本地先拦', async () => {
    vi.mocked(apiTestTool).mockResolvedValue({
      success: false,
      statusCode: 404,
      durationMs: 521,
      contentType: 'application/json',
      bodyPreview: '{"error":"not found"}',
      errorMessage: '目标接口返回 404，请检查工具的请求配置',
    })
    await openTestPanel()

    // days 声明为 integer：填非数字本地拦下，不发请求
    await setBodyValue('tool-test-arg-days', 'abc')
    await clickBodyButton('tool-test-run')
    expect(bodyText()).toContain('参数 days 必须是整数')
    expect(apiTestTool).not.toHaveBeenCalled()

    await setBodyValue('tool-test-arg-days', '3')
    await setBodyValue('tool-test-arg-city', '北京')
    await clickBodyButton('tool-test-run')
    const result = document.querySelector('[data-testid="tool-test-result"]')
    expect(result!.textContent).toContain('调用失败')
    expect(result!.textContent).toContain('目标接口返回 404')
  })
})
