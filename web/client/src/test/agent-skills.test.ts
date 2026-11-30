import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import { toast } from 'vue-sonner'
import AgentSkillsPanel from '@/components/agents/AgentSkillsPanel.vue'
import AgentForm from '@/components/agents/AgentForm.vue'
import { chatToolNameKey } from '@/lib/builtin-tools'
import type { SkillItem } from '@/api/skills'
import type { Agent } from '@/api/agents'
import type { Provider } from '@/api/providers'

/* 技能包区（智能体表单内）：清单渲染与挂载勾选、新建表单的校验与 .md 文件
 * 读取、编辑 / 删除、保存智能体时挂载变更的请求体、skill_read 工具名映射 */

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))
vi.mock('@/api/skills', () => ({
  apiListSkills: vi.fn(),
  apiGetSkill: vi.fn(),
  apiCreateSkill: vi.fn(),
  apiUpdateSkill: vi.fn(),
  apiDeleteSkill: vi.fn(),
  apiGetAgentSkills: vi.fn(),
  apiPutAgentSkills: vi.fn(),
  SKILL_MOUNT_MAX: 20,
  SKILL_TRIGGER_MAX_COUNT: 20,
  SKILL_TRIGGER_MAX_LENGTH: 30,
}))
vi.mock('@/api/knowledge', () => ({
  apiListKnowledgeBases: vi.fn(async () => ({ list: [], total: 0, page: 1, pageSize: 100 })),
}))
vi.mock('@/api/tools', () => ({
  apiListTools: vi.fn(async () => ({ list: [], total: 0, page: 1, pageSize: 100 })),
}))
vi.mock('@/api/mcp', () => ({
  apiListMcpServers: vi.fn(async () => ({ list: [], total: 0, page: 1, pageSize: 100 })),
}))
vi.mock('@/api/files', () => ({
  apiUploadFile: vi.fn(),
}))
vi.mock('@/api/agents', () => ({
  apiCreateAgent: vi.fn(),
  apiUpdateAgent: vi.fn(),
  apiGenerateAgentAvatar: vi.fn(),
}))
vi.mock('@/lib/chat/image', () => ({
  isSupportedImage: () => true,
  prepareSquareAvatar: vi.fn(),
}))

import {
  apiListSkills,
  apiGetSkill,
  apiCreateSkill,
  apiUpdateSkill,
  apiDeleteSkill,
  apiGetAgentSkills,
  apiPutAgentSkills,
} from '@/api/skills'
import { apiCreateAgent, apiUpdateAgent } from '@/api/agents'
import { apiListKnowledgeBases } from '@/api/knowledge'

function skill(overrides: Partial<SkillItem> = {}): SkillItem {
  return {
    id: 'sk-1',
    name: '路由器配置',
    description: '家里路由器的配置步骤',
    content: '第一步：重启路由器。',
    triggers: ['路由器', 'wifi'],
    enabled: true,
    metadataGenerated: true,
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function mountPanel(skillIds: string[] = []) {
  return mount(AgentSkillsPanel, {
    props: { skillIds },
    global: { plugins: [createPinia(), i18n] },
  })
}

function mountForm(agent: Agent | null) {
  return mount(AgentForm, {
    props: { agent, chatProviders: [] as Provider[] },
    global: { plugins: [createPinia(), i18n] },
  })
}

const AGENT: Agent = {
  id: 'a-1',
  name: '我的助手',
  description: '',
  avatarFileId: null,
  avatarUrl: null,
  themeColor: null,
  variables: [],
  systemPrompt: '',
  modelConfig: { providerId: '', modelId: '', temperature: 0.7, topP: 1, maxOutputTokens: 4096 },
  greeting: '',
  suggestedQuestions: [],
  enabledTools: [],
  knowledgeBaseIds: [],
  memoryEnabled: true,
  memoryScope: 'global',
  tone: null,
  toneCustom: '',
  allowSubagent: false,
  isBuiltin: false,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListSkills).mockResolvedValue({
    list: [skill(), skill({ id: 'sk-2', name: '报销流程', description: '公司报销怎么走', triggers: ['报销'] })],
    total: 2,
    page: 1,
    pageSize: 100,
  })
  vi.mocked(apiListKnowledgeBases).mockResolvedValue({
    list: [],
    total: 0,
    page: 1,
    pageSize: 100,
  })
  vi.mocked(apiGetAgentSkills).mockResolvedValue([])
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('技能包区：渲染与挂载勾选', () => {
  it('列出本人技能包（名称与描述）；加载失败给重试入口', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-skill-option-sk-1"]').text()).toContain('路由器配置')
    expect(wrapper.find('[data-testid="agent-skill-option-sk-1"]').text()).toContain(
      '家里路由器的配置步骤',
    )
    expect(wrapper.find('[data-testid="agent-skill-option-sk-2"]').text()).toContain('报销流程')

    vi.mocked(apiListSkills).mockRejectedValue(new Error('网络断开'))
    const failed = mountPanel()
    await flushPromises()
    expect(failed.find('[data-testid="skills-reload"]').exists()).toBe(true)
  })

  it('勾选 / 取消勾选更新挂载清单（v-model 双向），勾满 20 个后拦截', async () => {
    const wrapper = mountPanel(['sk-1'])
    await flushPromises()
    await wrapper.find('[data-testid="agent-skill-option-sk-2"] input').setValue(true)
    // emitted 的形状是 [事件参数列表]，参数本身是清单数组
    let emitted = wrapper.emitted('update:skillIds')?.at(-1)?.[0] as string[] | undefined
    expect(emitted).toEqual(['sk-1', 'sk-2'])

    // 已挂满 20 个时再勾选拦截：DOM 回写未勾选、不更新清单
    const full = mountPanel(Array.from({ length: 20 }, (_, i) => `id-${i}`))
    await flushPromises()
    await full.find('[data-testid="agent-skill-option-sk-1"] input').setValue(true)
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('最多只能挂载 20 个技能包')
    expect(full.emitted('update:skillIds')).toBeUndefined()

    // 取消勾选从清单里移除：两个都挂着时取消一个，剩下另一个
    const both = mountPanel(['sk-1', 'sk-2'])
    await flushPromises()
    await both.find('[data-testid="agent-skill-option-sk-1"] input').setValue(false)
    emitted = both.emitted('update:skillIds')?.at(-1)?.[0] as string[] | undefined
    expect(emitted).toEqual(['sk-2'])
  })
})

describe('技能包区：新建表单（校验与文件读取）', () => {
  async function openEditor() {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-testid="skill-create"]').trigger('click')
    await flushPromises()
    return wrapper
  }

  it('校验：名称与正文必填、触发词超限报错', async () => {
    const wrapper = await openEditor()
    await wrapper.find('[data-testid="skill-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('请输入名称')
    expect(wrapper.text()).toContain('请输入正文或上传 .md 文件')
    expect(vi.mocked(apiCreateSkill)).not.toHaveBeenCalled()

    await wrapper.find('#skill-name').setValue('路由器配置')
    await wrapper.find('#skill-content').setValue('第一步：重启。')
    await wrapper.find('#skill-triggers').setValue('a, b, '.padEnd(65, '词'))
    await wrapper.find('[data-testid="skill-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('触发词最多 20 个、每个不超过 30 个字')
    expect(vi.mocked(apiCreateSkill)).not.toHaveBeenCalled()
  })

  it('上传 .md 读取文件文本进正文；非 .md 文件拒绝', async () => {
    const wrapper = await openEditor()
    const input = wrapper.find('input[type="file"]')
    const md = new File(['# 配置步骤\n重启即可'], 'router.md', { type: 'text/markdown' })
    Object.defineProperty(input.element, 'files', { value: [md], configurable: true })
    await input.trigger('change')
    // FileReader 的 load 是宏任务，v-model 渲染再要一个回合
    await flushPromises()
    await flushPromises()
    const textarea = wrapper.find('#skill-content').element as HTMLTextAreaElement
    expect(textarea.value).toBe('# 配置步骤\n重启即可')

    const bad = new File(['x'], 'photo.png', { type: 'image/png' })
    Object.defineProperty(input.element, 'files', { value: [bad], configurable: true })
    await input.trigger('change')
    await flushPromises()
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('只支持 .md 或纯文本文件')
  })

  it('创建：描述与触发词留空不提交（服务端自动生成）；metadata_generated=false 留在表单里补全', async () => {
    const wrapper = await openEditor()
    await wrapper.find('#skill-name').setValue('路由器配置')
    await wrapper.find('#skill-content').setValue('第一步：重启。')

    // 生成失败路径：编辑器不关闭，回填服务端结果并给提示
    vi.mocked(apiCreateSkill).mockResolvedValue(
      skill({ description: '第一步：重启。', triggers: [], metadataGenerated: false }),
    )
    await wrapper.find('[data-testid="skill-save"]').trigger('click')
    await flushPromises()
    const body = vi.mocked(apiCreateSkill).mock.calls[0]![0]
    expect(body.name).toBe('路由器配置')
    expect(body.content).toBe('第一步：重启。')
    expect(body.description).toBeUndefined()
    expect(body.triggers).toBeUndefined()
    expect(wrapper.find('[data-testid="skill-editor"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('建议补全')
  })

  it('创建：元数据齐全（metadata_generated=true）关闭编辑器并提示已自动生成', async () => {
    const wrapper = await openEditor()
    await wrapper.find('#skill-name').setValue('路由器配置')
    await wrapper.find('#skill-content').setValue('第一步：重启。')
    vi.mocked(apiCreateSkill).mockResolvedValue(skill({ metadataGenerated: true }))
    await wrapper.find('[data-testid="skill-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="skill-editor"]').exists()).toBe(false)
    expect(vi.mocked(toast.success)).toHaveBeenCalledWith(
      '技能包已保存，描述与触发词由模型自动生成，可随时在编辑里调整',
    )
  })

  it('编辑：回填当前值，触发词按逗号拆成数组提交', async () => {
    const wrapper = mountPanel()
    await flushPromises()
    vi.mocked(apiGetSkill).mockResolvedValue(skill())
    await wrapper.find('[data-testid="agent-skill-edit-sk-1"]').trigger('click')
    await flushPromises()
    expect((wrapper.find('#skill-name').element as HTMLInputElement).value).toBe('路由器配置')

    await wrapper.find('#skill-triggers').setValue('路由器, wifi, 断网')
    vi.mocked(apiUpdateSkill).mockResolvedValue(skill({ triggers: ['路由器', 'wifi', '断网'] }))
    await wrapper.find('[data-testid="skill-save"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiUpdateSkill)).toHaveBeenCalledWith('sk-1', {
      name: '路由器配置',
      content: '第一步：重启路由器。',
      description: '家里路由器的配置步骤',
      triggers: ['路由器', 'wifi', '断网'],
    })
    expect(wrapper.find('[data-testid="skill-editor"]').exists()).toBe(false)
  })
})

describe('技能包区：删除', () => {
  it('带确认删除；成功后从挂载清单里移除', async () => {
    const wrapper = mountPanel(['sk-1', 'sk-2'])
    await flushPromises()
    await wrapper.find('[data-testid="agent-skill-delete-sk-1"]').trigger('click')
    await flushPromises()
    // 确认框经 Dialog 传送门渲染在 body 上，确认文案带名称
    expect(document.body.textContent).toContain('删除技能包「路由器配置」')

    vi.mocked(apiDeleteSkill).mockResolvedValue(undefined)
    const confirmBtn = document.body.querySelector<HTMLButtonElement>(
      '[data-testid="skill-delete-confirm"]',
    )
    expect(confirmBtn).not.toBeNull()
    confirmBtn!.click()
    await flushPromises()
    await flushPromises()
    expect(vi.mocked(apiDeleteSkill)).toHaveBeenCalledWith('sk-1')
    const emitted = wrapper.emitted('update:skillIds')?.at(-1)?.[0] as string[] | undefined
    expect(emitted).toEqual(['sk-2'])
  })
})

describe('保存智能体时持久化挂载（请求体）', () => {
  it('编辑：清单变化时 PUT /agents/{id}/skills 带全量 skill_ids（顺序即挂载顺序）', async () => {
    vi.mocked(apiGetAgentSkills).mockResolvedValue(['sk-1'])
    vi.mocked(apiUpdateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm({ ...AGENT })
    await flushPromises()

    await wrapper.find('[data-testid="agent-skill-option-sk-2"] input').setValue(true)
    await flushPromises()
    await wrapper.find('input#agent-name').setValue('我的助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(vi.mocked(apiPutAgentSkills)).toHaveBeenCalledTimes(1)
    const [agentId, ids] = vi.mocked(apiPutAgentSkills).mock.calls[0]!
    expect(agentId).toBe('a-1')
    expect(ids).toEqual(['sk-1', 'sk-2'])
  })

  it('新建：保存成功后用新智能体 ID 回传挂载清单', async () => {
    const created = { ...AGENT, id: 'a-new' }
    vi.mocked(apiCreateAgent).mockResolvedValue(created)
    const wrapper = mountForm(null)
    await flushPromises()
    await wrapper.find('[data-testid="agent-skill-option-sk-2"] input').setValue(true)
    await flushPromises()
    await wrapper.find('input#agent-name').setValue('助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(vi.mocked(apiPutAgentSkills)).toHaveBeenCalledWith('a-new', ['sk-2'])
  })

  it('编辑：清单没变时不发挂载请求', async () => {
    vi.mocked(apiGetAgentSkills).mockResolvedValue(['sk-1'])
    vi.mocked(apiUpdateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm({ ...AGENT })
    await flushPromises()
    await wrapper.find('input#agent-name').setValue('改名')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(vi.mocked(apiPutAgentSkills)).not.toHaveBeenCalled()
  })

  it('已停用的技能包在 PUT 前剔除（后端 15103 拒绝挂停用项），并提示', async () => {
    // sk-2 在挂载后被人停用：回显时它仍在挂载清单里
    vi.mocked(apiGetAgentSkills).mockResolvedValue(['sk-1', 'sk-2'])
    vi.mocked(apiListSkills).mockResolvedValue({
      list: [
        skill(),
        skill({ id: 'sk-2', name: '报销流程', description: 'd', triggers: [], enabled: false }),
      ],
      total: 2,
      page: 1,
      pageSize: 100,
    })
    vi.mocked(apiUpdateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm({ ...AGENT })
    await flushPromises()

    await wrapper.find('input#agent-name').setValue('改名')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    // 只 PUT 了启用的那条，停用的被剔除（剔除后的清单与回显快照不同，
    // 所以尽管 form.skillIds 没变也会发 PUT）
    const [agentId, ids] = vi.mocked(apiPutAgentSkills).mock.calls[0]!
    expect(agentId).toBe('a-1')
    expect(ids).toEqual(['sk-1'])
    expect(vi.mocked(toast.info)).toHaveBeenCalledWith('1 个已停用的技能包已从挂载清单中剔除')
  })

  it('挂载保存失败：留在表单（不跳详情）；编辑路径重试照常再更新智能体再发挂载', async () => {
    vi.mocked(apiGetAgentSkills).mockResolvedValue([])
    vi.mocked(apiUpdateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm({ ...AGENT })
    await flushPromises()
    await wrapper.find('[data-testid="agent-skill-option-sk-1"] input').setValue(true)
    await flushPromises()

    // 第一次保存：智能体更新成功，挂载 PUT 失败 → 留在表单并显示原因
    //（非 ApiError 的异常显示通用失败文案）
    vi.mocked(apiPutAgentSkills).mockRejectedValueOnce(new Error('网络断开'))
    await wrapper.find('input#agent-name').setValue('我的助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.emitted('saved')).toBeUndefined()
    expect(wrapper.text()).toContain('操作失败，请稍后再试')

    // 重试（用户可能又改了字段）：编辑路径照常先更新智能体再发挂载
    vi.mocked(apiPutAgentSkills).mockResolvedValueOnce(['sk-1'])
    await wrapper.find('input#agent-name').setValue('我的助手二')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(vi.mocked(apiUpdateAgent)).toHaveBeenCalledTimes(2)
    expect(vi.mocked(apiUpdateAgent).mock.calls[1]![1].name).toBe('我的助手二')
    expect(vi.mocked(apiPutAgentSkills)).toHaveBeenCalledTimes(2)
    expect(wrapper.emitted('saved')).toHaveLength(1)
  })

  it('新建路径挂载保存失败：重试只补挂载请求，不重复创建智能体', async () => {
    const created = { ...AGENT, id: 'a-new' }
    vi.mocked(apiCreateAgent).mockResolvedValue(created)
    const wrapper = mountForm(null)
    await flushPromises()
    await wrapper.find('[data-testid="agent-skill-option-sk-1"] input').setValue(true)
    await flushPromises()

    // 第一次保存：智能体创建成功，挂载 PUT 失败 → 留在表单
    vi.mocked(apiPutAgentSkills).mockRejectedValueOnce(new Error('网络断开'))
    await wrapper.find('input#agent-name').setValue('助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper.emitted('saved')).toBeUndefined()

    // 重试：只补挂载请求，apiCreateAgent 不再调用（不产生重复智能体）
    vi.mocked(apiPutAgentSkills).mockResolvedValueOnce(['sk-1'])
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(vi.mocked(apiCreateAgent)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiPutAgentSkills)).toHaveBeenCalledTimes(2)
    expect(vi.mocked(apiPutAgentSkills).mock.calls[1]).toEqual(['a-new', ['sk-1']])
    expect(wrapper.emitted('saved')).toHaveLength(1)
    expect(wrapper.emitted('saved')![0][0]).toMatchObject({ id: 'a-new' })
  })
})

describe('已停用技能包的勾选与启用开关', () => {
  function disabledList() {
    return {
      list: [
        skill(),
        skill({ id: 'sk-2', name: '报销流程', description: 'd', triggers: [], enabled: false }),
      ],
      total: 2,
      page: 1,
      pageSize: 100,
    }
  }

  it('停用项复选框禁用，勾选无效（后端 15103 拒绝挂停用项）', async () => {
    vi.mocked(apiListSkills).mockResolvedValue(disabledList())
    const wrapper = mountPanel()
    await flushPromises()
    const box = wrapper.find('[data-testid="agent-skill-checkbox-sk-2"]')
    expect((box.element as HTMLInputElement).disabled).toBe(true)
    await box.setValue(true)
    expect(wrapper.emitted('update:skillIds')).toBeUndefined()
  })

  it('停用项即使出现在挂载清单里也显示为未勾选；启用开关可恢复（PUT 全量回传）', async () => {
    // 初次加载返回停用清单，开关后的重新加载返回已启用的清单
    vi.mocked(apiListSkills)
      .mockResolvedValueOnce(disabledList())
      .mockResolvedValueOnce({
        list: [skill(), skill({ id: 'sk-2', name: '报销流程', description: 'd', triggers: [] })],
        total: 2,
        page: 1,
        pageSize: 100,
      })
    const wrapper = mountPanel(['sk-2'])
    await flushPromises()
    const box = wrapper.find('[data-testid="agent-skill-checkbox-sk-2"]')
    expect((box.element as HTMLInputElement).checked).toBe(false)

    vi.mocked(apiUpdateSkill).mockResolvedValue(skill({ id: 'sk-2', enabled: true }))
    await wrapper.find('[data-testid="agent-skill-toggle-sk-2"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiUpdateSkill)).toHaveBeenCalledWith('sk-2', {
      name: '报销流程',
      content: '第一步：重启路由器。',
      enabled: true,
    })
    // 重新加载后复选框恢复可用
    const box2 = wrapper.find('[data-testid="agent-skill-checkbox-sk-2"]')
    expect((box2.element as HTMLInputElement).disabled).toBe(false)
  })

  it('停用挂载中的技能包：从挂载清单里剔除', async () => {
    // 停用前 sk-2 是启用的且挂在清单里
    vi.mocked(apiListSkills).mockResolvedValue({
      list: [skill(), skill({ id: 'sk-2', name: '报销流程', description: 'd', triggers: [] })],
      total: 2,
      page: 1,
      pageSize: 100,
    })
    const wrapper = mountPanel(['sk-2'])
    await flushPromises()
    vi.mocked(apiUpdateSkill).mockResolvedValue(skill({ id: 'sk-2', enabled: false }))
    await wrapper.find('[data-testid="agent-skill-toggle-sk-2"]').trigger('click')
    await flushPromises()
    const emitted = wrapper.emitted('update:skillIds')?.at(-1)?.[0] as string[] | undefined
    expect(emitted).toEqual([])
  })
})

describe('上传防线与正文长度校验', () => {
  async function openEditor() {
    const wrapper = mountPanel()
    await flushPromises()
    await wrapper.find('[data-testid="skill-create"]').trigger('click')
    await flushPromises()
    return wrapper
  }

  it('超过 2 MB 的文件在读取前拒绝', async () => {
    const wrapper = await openEditor()
    const input = wrapper.find('input[type="file"]')
    const big = new File(['x'.repeat(1024)], 'big.md', { type: 'text/markdown' })
    Object.defineProperty(big, 'size', { value: 3 * 1024 * 1024, configurable: true })
    Object.defineProperty(input.element, 'files', { value: [big], configurable: true })
    await input.trigger('change')
    await flushPromises()
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('文件超过 2 MB，请精简后再上传')
    expect((wrapper.find('#skill-content').element as HTMLTextAreaElement).value).toBe('')
  })

  it('html / csv 类型被拒绝（白名单只收 Markdown 与纯文本）', async () => {
    const wrapper = await openEditor()
    const input = wrapper.find('input[type="file"]')
    const html = new File(['<p>x</p>'], 'page.html', { type: 'text/html' })
    Object.defineProperty(input.element, 'files', { value: [html], configurable: true })
    await input.trigger('change')
    await flushPromises()
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('只支持 .md 或纯文本文件')
  })

  it('正文超过 20000 字时校验报错，不发起创建请求', async () => {
    const wrapper = await openEditor()
    await wrapper.find('#skill-name').setValue('路由器配置')
    await wrapper.find('#skill-content').setValue('长'.repeat(20001))
    await wrapper.find('[data-testid="skill-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('正文不能超过 20000 个字')
    expect(vi.mocked(apiCreateSkill)).not.toHaveBeenCalled()
  })
})

describe('工具名映射（skill_read）', () => {
  it('skill_read 属运行时内置工具名，走 agents.tool.skill_read 显示名', () => {
    expect(chatToolNameKey('skill_read')).toBe('skill_read')
    expect(chatToolNameKey('no_such_tool')).toBeNull()
  })
})
