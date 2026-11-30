import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import zh from '@/locales/zh-CN'

/**
 * 文案键覆盖守护：zh-CN 是默认语言、其余语言回落到它，所以代码里用到的每个键
 * 都必须能在 zh-CN 里取到文案——缺键的界面会直接把「chat.addDocument」这样的
 * 原始键名显示给用户。本用例扫描 src 下（不含本目录）的调用点：
 * - 静态键：t('…') / $t('…') / i18n.global.t('…') / te('…')，以及 msg(t, '…')
 *   这类把键后缀交给 helper 拼前缀的间接层；
 * - 动态键：t(`…${…}…`) 模板拼接，按 FAMILY_VALUES 里各拼接规则的取值清单展开。
 * 新增静态键缺失会直接失败；新增动态家族必须登记进 FAMILY_VALUES，否则失败并
 * 提示补表——这是为了防止拼接出来的键绕过检查。
 */

/** vitest 的工作目录是包根（web/client）；从仓库根直跑时落到 web/client 下 */
function srcDir(): string {
  const cwd = process.cwd()
  const direct = join(cwd, 'src')
  if (statSync(direct, { throwIfNoEntry: false })?.isDirectory()) return direct
  return join(cwd, 'web', 'client', 'src')
}
const SRC_DIR = srcDir()

type Messages = Record<string, unknown>

function flatten(node: Messages, prefix = ''): string[] {
  const keys: string[] = []
  for (const [key, value] of Object.entries(node)) {
    const path = prefix ? `${prefix}.${key}` : key
    if (value && typeof value === 'object') keys.push(...flatten(value as Messages, path))
    else keys.push(path)
  }
  return keys
}

const zhKeys = new Set(flatten(zh as Messages))

/** 收集 src 下的 .ts/.vue；测试代码与 *.d.ts（生成物/声明）不作为文案使用方 */
function walk(dir: string): string[] {
  const out: string[] = []
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) {
      if (name === 'test') continue
      out.push(...walk(p))
    } else if (/\.(ts|vue)$/.test(name) && !name.endsWith('.d.ts')) out.push(p)
  }
  return out
}

/** 键形制：至少两段、小写开头的点分标识符（与仓库现有键一致） */
const KEY_SHAPE = /^[a-z][a-zA-Z0-9]*(?:\.[a-zA-Z0-9_]+)+$/

const T_RE = /(?<![\w$.])(?:i18n\.global\.)?\$?t\(\s*(['"])((?:[^'"\\\n])*)\1/g
const TE_RE = /(?<![\w$.])(?:i18n\.global\.)?te\(\s*(['"])((?:[^'"\\\n])*)\1/g
/** 无插值的模板串等价静态键；有插值的算动态家族 */
const DYN_RE = /(?<![\w$.])(?:i18n\.global\.)?\$?t\(\s*`([^`]*)`/g
/** 键前缀间接层：msg(t, '后缀')，完整键 = 前缀 + 后缀 */
const INDIRECT_RE = /(?<![\w$.])msg\(\s*t\s*,\s*(['"])((?:[^'"\\\n])*)\1/g
const INDIRECT_PREFIX: Record<string, string> = {
  'components/tools/toolDefinition.ts': 'tools.definition.',
}

/** 动态键家族 → 前缀之后的取值后缀。取值来源：
 * - agents.tool：lib/builtin-tools.ts 的 BUILTIN_TOOLS + RUNTIME_TOOL_NAMES；
 * - automations.status / runTrigger / triggerType / action、
 *   knowledge.doc.*、mcp.*、memory.type、stats.businessType、todos.* 等：
 *   api/schema.d.ts 里对应 schema 的枚举值；
 * - cron.weekday：cronDescribe 的 getUTCDay()（0=日…6=六）；
 * - automations.cron.preset：automationForm.ts 的 CRON_PRESETS + 'custom'；
 * - finance.category：api/finance.ts 的 INCOME/EXPENSE_CATEGORIES；
 * - nav：NavList 的 FEATURES；auth：AuthShell 的 POINTS；
 * - settings.theme/accent/nav/platform：各设置页与 lib/theme/accents.ts 的选项；
 * - stats.range / todos.snoozeOption：视图内的固定选项数组；
 * - tools.authType/bodyType/paramIn/paramType：api/schema.d.ts 的 Tool* 枚举。 */
const FAMILY_VALUES: Record<string, string[]> = {
  'admin.role.${}': ['user', 'admin'],
  'agentTasks.detail.terminalNote.${}': ['failed', 'timeout', 'cancelled'],
  'agentTasks.pauseReason.${}': ['user', 'confirm', 'limit', 'error'],
  'agentTasks.status.${}': ['queued', 'running', 'paused', 'completed', 'failed', 'cancelled', 'timeout'],
  'agentTasks.stepStatus.${}': ['running', 'done', 'failed', 'skipped'],
  'agentTasks.stepType.${}': ['think', 'tool', 'message'],
  'agentTasks.tab.${}': ['active', 'paused', 'completed', 'ended'],
  'agents.tool.${}': [
    'web_search',
    'fetch_url',
    'get_current_time',
    'calculator',
    'get_weather',
    'knowledge_search',
    'image_generation',
    'todo_manage',
    'expense_manage',
    'memory_manage',
    'read_attachment',
    'generate_image',
    'voice_note_manage',
    'automation_manage',
  ],
  'auth.${}': ['brandSlogan', 'brandPoint1', 'brandPoint2', 'brandPoint3'],
  'automations.action.${}': ['notify', 'create_todo', 'webhook'],
  'automations.cron.preset.${}': ['hourly', 'daily9', 'weekday9', 'monday9', 'custom'],
  'automations.cron.weekday.${}': ['0', '1', '2', '3', '4', '5', '6'],
  'automations.runTrigger.${}': ['schedule', 'webhook', 'manual'],
  'automations.status.${}': ['queued', 'running', 'success', 'failed', 'timeout', 'skipped'],
  'automations.triggerType.${}': ['schedule', 'once', 'webhook'],
  'finance.category.${}.${}': [
    'expense.food',
    'expense.transport',
    'expense.shopping',
    'expense.housing',
    'expense.entertainment',
    'expense.medical',
    'expense.education',
    'expense.social',
    'expense.other',
    'income.salary',
    'income.bonus',
    'income.investment',
    'income.other',
  ],
  'finance.category.expense.${}': [
    'food',
    'transport',
    'shopping',
    'housing',
    'entertainment',
    'medical',
    'education',
    'social',
    'other',
  ],
  'voiceNote.minutes.source.${}': ['auto', 'manual'],
  'knowledge.chunking.strategy.${}': ['fixed', 'separator'],
  'knowledge.doc.kind.${}': ['pdf', 'docx', 'xlsx', 'pptx', 'txt', 'md', 'html', 'csv', 'url'],
  'knowledge.doc.stage.${}': ['parse', 'ocr', 'chunk', 'embed', 'index'],
  'knowledge.doc.status.${}': ['all', 'pending', 'processing', 'ready', 'failed'],
  'knowledge.scope.${}': ['all', 'mine', 'shared'],
  'knowledge.statusCount.${}': ['pending', 'processing', 'ready', 'failed'],
  'knowledge.tab.${}': ['documents', 'search', 'preview', 'settings'],
  'knowledge.visibility.${}': ['private', 'shared'],
  'knowledge.visibilityHint.${}': ['private', 'shared'],
  'mcp.status.${}': ['never_connected', 'ok', 'error'],
  'mcp.transport.${}': ['streamable_http', 'sse'],
  'inbox.kind.${}': ['reminder', 'confirm', 'automation', 'feed', 'notice'],
  'inbox.resolution.${}': ['done', 'dismissed', 'approved', 'rejected', 'expired'],
  'inbox.state.${}': ['open', 'resolved', 'archived'],
  'memory.type.${}': ['profile', 'preference', 'ongoing', 'event'],
  'notes.tagError.${}': ['empty', 'tooLong', 'duplicate', 'tooMany'],
  'nav.${}': [
    'agents',
    'memory',
    'knowledge',
    'tools',
    'mcp',
    'stats',
    'automations',
    'tasks',
    'todos',
    'inbox',
    'voiceNotes',
    'notes',
    'finance',
    // 管理员分区（NavList 的 ADMIN_LINKS，仅 admin 渲染）
    'adminUsers',
    'adminSettings',
  ],
  'notifications.type.${}': [
    'reminder_due',
    'budget_alert',
    'automation_finished',
    'subagent_report',
    'system',
    'generic',
  ],
  'providers.capability.${}': [
    'chat',
    'embedding',
    'rerank',
    'asr',
    'tts',
    'search',
    'fetch',
    'ocr',
    'image_generation',
    'video_generation',
  ],
  'providers.status.${}': ['enabled', 'disabled'],
  'providers.type.${}': ['openai_compatible', 'anthropic', 'gemini', 'deepseek_tools'],
  'settings.accent.${}': ['indigo', 'violet', 'emerald', 'amber', 'rose', 'cyan'],
  'settings.nav.${}': ['account', 'chat', 'data', 'providers', 'appearance'],
  'settings.accountData.storageCat.${}': ['conversation', 'voice', 'knowledge_base', 'avatar'],
  'settings.platform.${}': ['web', 'android'],
  'settings.theme.${}': ['light', 'dark', 'system'],
  'stats.businessType.${}': [
    'chat',
    'embedding',
    'rerank',
    'asr',
    'tts',
    'search',
    'fetch',
    'ocr',
    'image_generation',
    'video_generation',
  ],
  'stats.range.${}': ['7', '30', '90'],
  'stats.profile.range.${}': ['7', '30', '90'],
  'stats.profile.weekday.${}': ['1', '2', '3', '4', '5', '6', '7'],
  'todos.repeat.${}': ['daily', 'weekly', 'monthly', 'yearly'],
  'todos.repeat.unit.${}': ['daily', 'weekly', 'monthly', 'yearly'],
  'todos.snoozeOption.${}': ['10', '60', '1440', '4320'],
  'todos.source.${}': ['manual', 'agent', 'voice', 'automation'],
  'tools.authType.${}': ['none', 'bearer', 'header', 'query'],
  'tools.bodyType.${}': ['none', 'json', 'form'],
  'tools.paramIn.${}': ['path', 'query', 'header', 'body'],
  'tools.paramType.${}': ['string', 'number', 'integer', 'boolean'],
  'voiceNote.record.micError.${}': ['denied', 'notFound', 'busy', 'unsupported', 'unknown'],
  'voiceNote.refineStatus.${}': ['none', 'pending', 'processing', 'ready', 'failed'],
  'voiceNote.status.${}': ['all', 'pending', 'transcribing', 'ready', 'failed'],
}

/** 暂不展开的家族（登记原因，防止被当成漏网）：
 * - tools.definition.${}：键后缀全部经 msg(t, '…') 间接层传递，静态扫描已逐个核对；
 * - chat.call.failed${}${}：网站通话在途改造正在调整这组键，由该任务补登记。 */
const FAMILY_UNMAPPED: Record<string, string> = {
  'tools.definition.${}': '键后缀经 msg(t, …) 间接层传递，静态键扫描已覆盖',
  'chat.call.failed${}${}': '网站通话在途改造负责这组键，暂不在此展开',
}

/** 调用方在取文案之前就过滤掉的家族取值（不会真的被 t() 翻译，zh-CN 缺它们不算缺失）：
 * - todos.source.manual：sourceLabel 对 manual 返回 null，不渲染徽标；
 * - voiceNote.refineStatus.none：refineStatusText 对 none 返回空串。 */
const FAMILY_GUARDED: Record<string, string> = {
  'todos.source.manual': 'sourceLabel 对 manual 返回 null，不渲染文案',
  'voiceNote.refineStatus.none': 'refineStatusText 对 none 返回空串，不取文案',
}

const staticKeys = new Map<string, string[]>()
const families = new Map<string, string[]>()

function record(map: Map<string, string[]>, key: string, rel: string) {
  const list = map.get(key) ?? []
  if (!list.includes(rel)) list.push(rel)
  map.set(key, list)
}

for (const file of walk(SRC_DIR)) {
  const rel = file.slice(SRC_DIR.length).replaceAll('\\', '/')
  const text = readFileSync(file, 'utf8')
  for (const re of [T_RE, TE_RE]) {
    re.lastIndex = 0
    let m: RegExpExecArray | null
    while ((m = re.exec(text))) {
      const key = m[2] ?? ''
      if (!KEY_SHAPE.test(key)) continue
      record(staticKeys, key, rel)
    }
  }
  INDIRECT_RE.lastIndex = 0
  let im: RegExpExecArray | null
  while ((im = INDIRECT_RE.exec(text))) {
    const key = `${INDIRECT_PREFIX[rel] ?? ''}${im[2] ?? ''}`
    if (KEY_SHAPE.test(key)) record(staticKeys, key, rel)
  }
  DYN_RE.lastIndex = 0
  let d: RegExpExecArray | null
  while ((d = DYN_RE.exec(text))) {
    const tpl = d[1] ?? ''
    if (!tpl.includes('${')) {
      if (KEY_SHAPE.test(tpl)) record(staticKeys, tpl, rel)
      continue
    }
    const pattern = tpl.replace(/\$\{[^}]*\}/g, '${}')
    record(families, pattern, rel)
  }
}

describe('文案键覆盖（zh-CN 覆盖全部静态键）', () => {
  it('静态用到的键都在 zh-CN 里', () => {
    const missing = [...staticKeys.keys()].filter((key) => !zhKeys.has(key)).sort()
    const detail = missing.map((key) => `${key}  <-  ${(staticKeys.get(key) ?? []).join(', ')}`)
    // 失败信息里带使用处文件，先补 zh-CN 对应键再让用例变绿
    expect(detail, '以下键在代码里用到、但 zh-CN.ts 里没有').toEqual([])
  })

  it('动态家族都登记了取值清单，展开后的键都在 zh-CN 里', () => {
    const unregistered = [...families.keys()].filter(
      (pattern) => !FAMILY_VALUES[pattern] && !FAMILY_UNMAPPED[pattern],
    )
    expect(
      unregistered.sort(),
      '新的动态键家族必须登记进 FAMILY_VALUES（或说明登记进 FAMILY_UNMAPPED 的原因）',
    ).toEqual([])

    const expanded: string[] = []
    for (const [pattern, values] of Object.entries(FAMILY_VALUES)) {
      const prefix = pattern.split('${')[0] ?? ''
      for (const value of values) expanded.push(`${prefix}${value}`)
    }
    const missing = [...new Set(expanded)].filter(
      (key) => !zhKeys.has(key) && !FAMILY_GUARDED[key],
    ).sort()
    expect(missing, '动态展开后的键在 zh-CN.ts 里缺失').toEqual([])
  })
})
