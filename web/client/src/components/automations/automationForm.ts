/**
 * 自动化新建/编辑表单的纯逻辑（无 Vue 依赖，便于测试）。
 *
 * 触发器是三选一：定时（cron）、只跑一次（once，选一个日期时间）或外部
 * Webhook。动作是三个开关式条目（通知 / 建待办 / Webhook），提交时按固定
 * 顺序合成数组（契约：按顺序执行）。webhook 动作的 secret 只写不读：编辑时
 * 留空表示保留原密钥，因此表单里另带 secretSet / secretMasked 两个只读展示
 * 字段。once 的时间在表单里用 datetime-local 的本地图值（runAtLocal）承载，
 * 提交时转成带时区的 ISO。
 */
import type {
  AutomationActionInput,
  AutomationDraft,
  AutomationItem,
  AutomationTriggerInput,
} from '@/api/automations'
import { validateCron } from './cronDescribe'

export interface AutomationFormState {
  name: string
  description: string
  agentId: string
  prompt: string
  triggerType: 'schedule' | 'once' | 'webhook'
  /** 常用预设键或 'custom'（手改 cron 后自动落到 custom） */
  cronPreset: string
  cron: string
  /** once 触发器的运行时间，datetime-local 的本地图值（YYYY-MM-DDTHH:mm） */
  runAtLocal: string
  notifyEnabled: boolean
  todoEnabled: boolean
  todoTitleTemplate: string
  webhookEnabled: boolean
  webhookUrl: string
  /** 只写：留空表示不修改（编辑时保留原密钥） */
  webhookSecret: string
  /** 只读展示：原动作是否已设置密钥与掩码 */
  webhookSecretSet: boolean
  webhookSecretMasked: string | null
  /**
   * 编辑回填时的原动作类型顺序：提交时按它输出。后端按「同一位置」继承
   * webhook 密钥，表单若按固定顺序重排，非网页端创建的自动化密钥会对不上
   * 位置而丢失；新开的动作排在原顺序之后。
   */
  actionOrder: string[]
}

/** 常用预设（与 cronDescribe 的人话翻译一一对应）；custom 只是哨兵键 */
export const CRON_PRESETS = [
  { key: 'hourly', cron: '0 * * * *' },
  { key: 'daily9', cron: '0 9 * * *' },
  { key: 'weekday9', cron: '0 9 * * 1-5' },
  { key: 'monday9', cron: '0 9 * * 1' },
] as const

export type CronPresetKey = (typeof CRON_PRESETS)[number]['key'] | 'custom'

export function emptyAutomationForm(): AutomationFormState {
  return {
    name: '',
    description: '',
    agentId: '',
    prompt: '',
    triggerType: 'schedule',
    cronPreset: 'daily9',
    cron: '0 9 * * *',
    runAtLocal: '',
    notifyEnabled: false,
    todoEnabled: false,
    todoTitleTemplate: '',
    webhookEnabled: false,
    webhookUrl: '',
    webhookSecret: '',
    webhookSecretSet: false,
    webhookSecretMasked: null,
    actionOrder: [],
  }
}

/** ISO 时间 → datetime-local 本地图值（YYYY-MM-DDTHH:mm）；空值或非法返回空串 */
export function isoToLocalInput(iso: string | null | undefined): string {
  if (!iso) return ''
  const time = new Date(iso).getTime()
  if (!Number.isFinite(time)) return ''
  const d = new Date(time)
  const pad = (n: number): string => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** datetime-local 本地图值 → 带时区的 ISO；空值或非法返回 null */
export function localInputToIso(value: string): string | null {
  if (!value) return null
  const time = new Date(value).getTime()
  if (!Number.isFinite(time)) return null
  return new Date(time).toISOString()
}

/** 编辑回填；cron 命中预设就选中预设，否则落到自定义 */
export function automationToForm(item: AutomationItem): AutomationFormState {
  const form = emptyAutomationForm()
  form.name = item.name
  form.description = item.description
  form.agentId = item.agentId
  form.prompt = item.prompt
  form.triggerType = item.trigger.type
  if (item.trigger.type === 'schedule' && item.trigger.cron) {
    form.cron = item.trigger.cron
    const preset = CRON_PRESETS.find((p) => p.cron === item.trigger.cron)
    form.cronPreset = preset ? preset.key : 'custom'
  }
  if (item.trigger.type === 'once') {
    form.runAtLocal = isoToLocalInput(item.trigger.runAt)
  }
  for (const action of item.actions) {
    form.actionOrder.push(action.type)
    if (action.type === 'notify') form.notifyEnabled = true
    else if (action.type === 'create_todo') {
      form.todoEnabled = true
      form.todoTitleTemplate = action.titleTemplate ?? ''
    } else if (action.type === 'webhook') {
      form.webhookEnabled = true
      form.webhookUrl = action.url ?? ''
      form.webhookSecretSet = action.secretSet ?? false
      form.webhookSecretMasked = action.secretMasked ?? null
    }
  }
  return form
}

/**
 * 起草结果预填：名称/触发器/提示词/动作整体替换；智能体与描述草稿里没有，
 * 保留表单当前值。cron 解析不出（null）时保留当前 cron 让用户补填；once
 * 草稿带 run_at 时预填日期时间，解析不出留空让用户补填。
 */
export function draftToForm(draft: AutomationDraft, base: AutomationFormState): AutomationFormState {
  const form = { ...base }
  if (draft.name.trim()) form.name = draft.name.slice(0, 64)
  form.triggerType = draft.trigger.type
  if (draft.trigger.type === 'schedule') {
    form.cronPreset = draft.trigger.cron
      ? (CRON_PRESETS.find((p) => p.cron === draft.trigger.cron)?.key ?? 'custom')
      : 'custom'
    if (draft.trigger.cron) form.cron = draft.trigger.cron
  }
  if (draft.trigger.type === 'once') {
    form.runAtLocal = isoToLocalInput(draft.trigger.runAt)
  }
  if (draft.prompt.trim()) form.prompt = draft.prompt.slice(0, 8000)
  form.notifyEnabled = false
  form.todoEnabled = false
  form.todoTitleTemplate = ''
  form.webhookEnabled = false
  form.webhookUrl = ''
  form.webhookSecret = ''
  form.webhookSecretSet = false
  form.webhookSecretMasked = null
  form.actionOrder = []
  for (const action of draft.actions) {
    form.actionOrder.push(action.type)
    if (action.type === 'notify') form.notifyEnabled = true
    else if (action.type === 'create_todo') {
      form.todoEnabled = true
      form.todoTitleTemplate = action.titleTemplate ?? ''
    } else if (action.type === 'webhook') {
      // 草稿里的 webhook 动作不带 url 与 secret：让用户自行填写
      form.webhookEnabled = true
    }
  }
  return form
}

/** 表单校验：返回文案键；null 表示通过。逐项短路，第一条错误即返回 */
export function validateAutomationForm(form: AutomationFormState): string | null {
  const name = form.name.trim()
  if (!name) return 'automations.errorNameRequired'
  if (name.length > 64) return 'automations.errorNameTooLong'
  if (form.description.length > 1024) return 'automations.errorDescriptionTooLong'
  if (!form.agentId) return 'automations.errorAgentRequired'
  const prompt = form.prompt.trim()
  if (!prompt) return 'automations.errorPromptRequired'
  if (prompt.length > 8000) return 'automations.errorPromptTooLong'
  if (form.triggerType === 'schedule') {
    const cron = form.cron.trim()
    if (!cron) return 'automations.errorCronRequired'
    if (validateCron(cron) !== null) return 'automations.errorCronInvalid'
  }
  if (form.triggerType === 'once') {
    if (!form.runAtLocal) return 'automations.errorOnceRequired'
    const iso = localInputToIso(form.runAtLocal)
    if (!iso) return 'automations.errorOnceInvalid'
    // 与后端同口径（422/13800）：必须晚于当前时刻；上限 365 天交给后端说明
    if (new Date(iso).getTime() <= Date.now()) return 'automations.errorOncePast'
  }
  if (form.todoEnabled && form.todoTitleTemplate.length > 500) {
    return 'automations.errorTitleTemplateTooLong'
  }
  if (form.webhookEnabled) {
    const url = form.webhookUrl.trim()
    if (!url) return 'automations.errorWebhookUrlRequired'
    try {
      const parsed = new URL(url)
      // 与后端同口径只收 https（带密钥的请求头不能明文穿越公网），且必须有主机名
      if (parsed.protocol !== 'https:' || !parsed.hostname) {
        return 'automations.errorWebhookUrlInvalid'
      }
    } catch {
      return 'automations.errorWebhookUrlInvalid'
    }
    if (url.length > 2048) return 'automations.errorWebhookUrlInvalid'
    if (form.webhookSecret.length > 1024) return 'automations.errorSecretTooLong'
  }
  return null
}

/**
 * 开关式动作 → 有序数组；空模板与空密钥直接省略。编辑时按原动作顺序输出
 * （后端按同位置继承 webhook 密钥，重排会让密钥对不上位置），原顺序之外
 * 新开的动作按 通知 / 建待办 / Webhook 的固定相对顺序追加在末尾。
 */
export function formToActionInputs(form: AutomationFormState): AutomationActionInput[] {
  const byType = new Map<string, AutomationActionInput>()
  if (form.notifyEnabled) byType.set('notify', { type: 'notify' })
  if (form.todoEnabled) {
    const titleTemplate = form.todoTitleTemplate.trim()
    byType.set('create_todo', {
      type: 'create_todo',
      ...(titleTemplate ? { title_template: titleTemplate } : {}),
    })
  }
  if (form.webhookEnabled) {
    const secret = form.webhookSecret.trim()
    byType.set('webhook', {
      type: 'webhook',
      url: form.webhookUrl.trim(),
      // secret 只写：留空省略 = 修改时保留同位置原动作的密钥
      ...(secret ? { secret } : {}),
    })
  }
  const ordered: AutomationActionInput[] = []
  for (const type of form.actionOrder) {
    const action = byType.get(type)
    if (action) {
      ordered.push(action)
      byType.delete(type)
    }
  }
  return [...ordered, ...byType.values()]
}

function formToTrigger(form: AutomationFormState): AutomationTriggerInput {
  if (form.triggerType === 'schedule') return { type: 'schedule', cron: form.cron.trim() }
  if (form.triggerType === 'once') {
    // 提交前已过校验（必填且合法）；这里解析失败兜底传原值，由后端给出明确说明
    return { type: 'once', runAt: localInputToIso(form.runAtLocal) ?? form.runAtLocal }
  }
  return { type: 'webhook' }
}

/** 表单提交的统一形状：创建与修改同构（enabled 不在这里，开关在列表上调） */
export interface AutomationFormSubmit {
  name: string
  description: string
  agentId: string
  prompt: string
  trigger: AutomationTriggerInput
  actions: AutomationActionInput[]
}

/**
 * 表单 → 提交入参（创建与修改同构：修改接口的 trigger / actions 是整体
 * 替换语义，编辑时整表提交；webhook 动作 secret 留空即省略 = 保留原密钥；
 * 描述允许空串，即「清空描述」；enabled 不在这里，后端缺省 true）。
 */
export function formToCreateInput(form: AutomationFormState): AutomationFormSubmit {
  return {
    name: form.name.trim(),
    description: form.description.trim(),
    agentId: form.agentId,
    prompt: form.prompt.trim(),
    trigger: formToTrigger(form),
    actions: formToActionInputs(form),
  }
}
