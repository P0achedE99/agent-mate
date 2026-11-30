import { describe, expect, it } from 'vitest'
import {
  automationToForm,
  draftToForm,
  emptyAutomationForm,
  formToActionInputs,
  formToCreateInput,
  isoToLocalInput,
  localInputToIso,
  validateAutomationForm,
  type AutomationFormState,
} from '@/components/automations/automationForm'
import type { AutomationDraft, AutomationItem } from '@/api/automations'

/**
 * 自动化表单纯逻辑：webhook url 只收 https（与后端同口径）、编辑回填后的
 * 提交按原动作顺序输出（后端按同位置继承 webhook 密钥，重排会丢密钥）。
 */

function itemFixture(actions: AutomationItem['actions']): AutomationItem {
  return {
    id: 'a-1',
    name: '外部建待办',
    description: '',
    enabled: true,
    agentId: 'agent-1',
    prompt: '处理它',
    trigger: { type: 'webhook', cron: null, runAt: null },
    actions,
    webhookTokenSet: true,
    deliverToConversation: false,
    conversationId: null,
    nextRunAt: null,
    lastRunAt: null,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-02T00:00:00Z',
  }
}

function webhookForm(url: string): AutomationFormState {
  const form = emptyAutomationForm()
  form.name = '外部触发'
  form.agentId = 'agent-1'
  form.prompt = '处理它'
  form.triggerType = 'webhook'
  form.webhookEnabled = true
  form.webhookUrl = url
  return form
}

describe('validateAutomationForm（webhook url 只收 https）', () => {
  it('http 与非 https 协议的地址被拒，https 通过', () => {
    expect(validateAutomationForm(webhookForm('http://example.com/hook'))).toBe(
      'automations.errorWebhookUrlInvalid',
    )
    expect(validateAutomationForm(webhookForm('ftp://example.com/hook'))).toBe(
      'automations.errorWebhookUrlInvalid',
    )
    expect(validateAutomationForm(webhookForm('https://example.com/hook'))).toBeNull()
  })
})

describe('formToActionInputs（保持原动作顺序）', () => {
  it('非网页端创建的顺序（Webhook 在前）提交时不被重排，留空密钥省略字段', () => {
    const form = automationToForm(
      itemFixture([
        {
          type: 'webhook',
          titleTemplate: null,
          url: 'https://example.com/hook',
          secretSet: true,
          secretMasked: 'ab****yz',
        },
        { type: 'notify', titleTemplate: null, url: null },
      ]),
    )
    expect(form.actionOrder).toEqual(['webhook', 'notify'])
    // 修复前按 通知/建待办/Webhook 固定顺序输出，webhook 被排到末位，
    // 后端同位置继承不到原密钥
    expect(formToActionInputs(form)).toEqual([{ type: 'webhook', url: 'https://example.com/hook' }, { type: 'notify' }])
  })

  it('原顺序之外新开的动作按固定相对顺序追加在末尾', () => {
    const form = automationToForm(
      itemFixture([
        {
          type: 'webhook',
          titleTemplate: null,
          url: 'https://example.com/hook',
          secretSet: false,
          secretMasked: null,
        },
        { type: 'notify', titleTemplate: null, url: null },
      ]),
    )
    form.todoEnabled = true
    form.todoTitleTemplate = '处理{{output}}'
    expect(formToActionInputs(form).map((action) => action.type)).toEqual([
      'webhook',
      'notify',
      'create_todo',
    ])
  })
})

/** once（只跑一次）触发器：时间互转、校验、回填与草稿预填 */
describe('once 触发器（只跑一次）', () => {
  it('isoToLocalInput / localInputToIso 互转保持同一时刻；空值与非法输入给空兜底', () => {
    const local = isoToLocalInput('2026-11-30T10:00:00.000Z')
    expect(local).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/)
    // 回到同一时刻（datetime-local 只有分钟精度）
    const back = localInputToIso(local)
    expect(back).not.toBeNull()
    expect(new Date(back!).getTime()).toBe(new Date('2026-11-30T10:00:00.000Z').getTime())
    expect(isoToLocalInput(null)).toBe('')
    expect(isoToLocalInput('not-a-time')).toBe('')
    expect(localInputToIso('')).toBeNull()
    expect(localInputToIso('not-a-time')).toBeNull()
  })

  it('校验：必填 → 非法 → 必须晚于当前时刻，未来时间通过', () => {
    const form = emptyAutomationForm()
    form.name = '跑一次'
    form.agentId = 'agent-1'
    form.prompt = '处理它'
    form.triggerType = 'once'
    expect(validateAutomationForm(form)).toBe('automations.errorOnceRequired')
    form.runAtLocal = 'not-a-time'
    expect(validateAutomationForm(form)).toBe('automations.errorOnceInvalid')
    form.runAtLocal = '2001-01-01T09:00'
    expect(validateAutomationForm(form)).toBe('automations.errorOncePast')
    form.runAtLocal = '2100-01-01T09:00'
    expect(validateAutomationForm(form)).toBeNull()
  })

  it('编辑回填：once 的 runAt 进 runAtLocal；其他触发器留空', () => {
    const onceItem = { ...itemFixture([]), trigger: { type: 'once', cron: null, runAt: '2026-11-30T10:00:00.000Z' } as AutomationItem['trigger'] }
    const onceForm = automationToForm(onceItem)
    expect(onceForm.triggerType).toBe('once')
    expect(onceForm.runAtLocal).toBe(isoToLocalInput('2026-11-30T10:00:00.000Z'))
    expect(onceForm.runAtLocal).not.toBe('')

    const webhookForm = automationToForm(itemFixture([]))
    expect(webhookForm.triggerType).toBe('webhook')
    expect(webhookForm.runAtLocal).toBe('')
  })

  it('提交：once 表单输出 { type: once, runAt: ISO }', () => {
    const form = emptyAutomationForm()
    form.name = '跑一次'
    form.agentId = 'agent-1'
    form.prompt = '处理它'
    form.triggerType = 'once'
    form.runAtLocal = '2100-01-01T09:00'
    const input = formToCreateInput(form)
    expect(input.trigger).toEqual({ type: 'once', runAt: localInputToIso('2100-01-01T09:00') })
  })

  it('草稿预填：once 草稿切到 once 形态并预填日期时间；run_at 解析不出留空补填', () => {
    const base = emptyAutomationForm()
    const draft: AutomationDraft = {
      name: '明晚跑一次',
      trigger: { type: 'once', cron: null, runAt: '2026-11-30T10:00:00.000Z' },
      prompt: '检查一次',
      actions: [],
    }
    const filled = draftToForm(draft, base)
    expect(filled.triggerType).toBe('once')
    expect(filled.runAtLocal).toBe(isoToLocalInput('2026-11-30T10:00:00.000Z'))

    const missing = draftToForm(
      { ...draft, trigger: { type: 'once', cron: null, runAt: null } },
      base,
    )
    expect(missing.triggerType).toBe('once')
    expect(missing.runAtLocal).toBe('')
  })
})
