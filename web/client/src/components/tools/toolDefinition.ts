/**
 * 工具定义的客户端校验与模板引用解析（F8）。
 *
 * 规则与服务端 internal/module/tool/validate.go 一致：path 占位符支持
 * {{参数名}} 与 {参数名} 两种写法（双括号优先），请求头 / 查询参数 / 请求体
 * 模板里的 {{参数名}} 只能引用声明过的参数。前端先拦一遍能即时指出问题，
 * 后端仍是权威（422/13100），这里不替代后端校验。
 *
 * 校验文案经由调用方注入的 t 走 locales（本文件是纯 TS 模块，拿不到组件
 * 上下文）；长度口径与服务端同为 UTF-8 字节（Go 的 len 按字节算）。
 */
import type { ToolDefinition, ToolKVPair, ToolParameter } from '@/api/tools'

/** 参数/工具名规则：字母或下划线开头，只含字母数字下划线，1–64 */
const NAME_RE = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/

/** {{参数名}}（首尾允许空白） */
const PLACEHOLDER_RE = /\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}/g
/** path 里 {{参数名}} 与 {参数名} 两种写法（双括号优先，整体匹配不被拆开） */
const PATH_PLACEHOLDER_RE = /\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}|\{([A-Za-z_][A-Za-z0-9_]{0,63})\}/g

/** 用户不得自行设置的请求头（大小写不敏感）：由地址或 HTTP 栈决定 */
const FORBIDDEN_HEADERS = new Set(['host', 'content-length', 'transfer-encoding'])

/** 参数说明长度上限：与服务端一致，按 UTF-8 字节而非字符数（中文一个字 3 字节） */
const PARAM_DESCRIPTION_MAX_BYTES = 500

/** 提取文本里 {{参数名}} 引用（去重保序） */
export function templateRefs(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const m of text.matchAll(PLACEHOLDER_RE)) {
    const name = m[1]!
    if (!seen.has(name)) {
      seen.add(name)
      out.push(name)
    }
  }
  return out
}

/** 提取 path 里的占位符参数名（两种写法，去重保序） */
export function pathRefs(path: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const m of path.matchAll(PATH_PLACEHOLDER_RE)) {
    const name = m[1] ?? m[2] ?? ''
    if (name && !seen.has(name)) {
      seen.add(name)
      out.push(name)
    }
  }
  return out
}

type Translate = (key: string, params?: Record<string, unknown>) => string

/** 文案键都收在 tools.definition 下，避免与界面其它键混在一起 */
function msg(t: Translate, key: string, params?: Record<string, unknown>): string {
  return t(`tools.definition.${key}`, params)
}

/** UTF-8 编码后的字节数（服务端 len() 同口径） */
function utf8Bytes(text: string): number {
  return new TextEncoder().encode(text).length
}

/** 单个参数声明的本地校验错误；通过返回 undefined */
function checkParameter(p: ToolParameter, t: Translate): string | undefined {
  if (!NAME_RE.test(p.name)) {
    return msg(t, 'paramNameInvalid', { name: p.name || '(空)' })
  }
  if (p.in === 'path' && !p.required) {
    return msg(t, 'paramPathRequired', { name: p.name })
  }
  if (utf8Bytes(p.description) > PARAM_DESCRIPTION_MAX_BYTES) {
    return msg(t, 'paramDescriptionTooLong', { name: p.name })
  }
  return undefined
}

/** 默认值按参数类型换算；不合法返回 undefined 并给出错误（由调用方提示） */
export function coerceParameterDefault(
  p: ToolParameter,
  text: string,
  t: Translate,
): { value?: string | number | boolean; error?: string } {
  const trimmed = text.trim()
  if (trimmed === '') return {}
  switch (p.type) {
    case 'string':
      return { value: trimmed }
    case 'number': {
      const n = Number(trimmed)
      return Number.isFinite(n) ? { value: n } : { error: msg(t, 'paramDefaultNotNumber', { name: p.name }) }
    }
    case 'integer': {
      const n = Number(trimmed)
      return Number.isFinite(n) && Number.isInteger(n)
        ? { value: n }
        : { error: msg(t, 'paramDefaultNotInteger', { name: p.name }) }
    }
    case 'boolean':
      return trimmed === 'true' || trimmed === 'false'
        ? { value: trimmed === 'true' }
        : { error: msg(t, 'paramDefaultNotBoolean', { name: p.name }) }
  }
}

/** 校验单个键值对清单（请求头 / 查询参数）：返回第一条错误的说明 */
function checkKVPairs(pairs: ToolKVPair[], kind: 'header' | 'query', t: Translate): string | undefined {
  for (const kv of pairs) {
    if (kind === 'header') {
      if (!kv.name) return msg(t, 'headerNameEmpty')
      if (/[\s:]/.test(kv.name)) return msg(t, 'headerNameInvalid', { name: kv.name })
      if (FORBIDDEN_HEADERS.has(kv.name.toLowerCase())) {
        return msg(t, 'headerForbidden', { name: kv.name })
      }
    } else {
      if (!kv.name) return msg(t, 'queryNameEmpty')
      if (/\s/.test(kv.name)) return msg(t, 'queryNameInvalid', { name: kv.name })
    }
    if (/[\r\n]/.test(kv.value)) {
      return msg(t, kind === 'header' ? 'headerValueNewline' : 'queryValueNewline', { name: kv.name })
    }
  }
  return undefined
}

export interface DefinitionProblems {
  /** 各区块的错误说明；键与表单区块对应，全部通过时为空对象 */
  baseUrl?: string
  path?: string
  headers?: string
  query?: string
  body?: string
  auth?: string
  parameters?: string
  timeout?: string
}

/**
 * 校验工具定义，返回各区块的错误说明（空对象 = 通过）。
 * 模板引用检查的文案与后端保持同义，用户在后端仍拒绝时看到的是同一类说明。
 */
export function validateDefinition(def: ToolDefinition, t: Translate): DefinitionProblems {
  const problems: DefinitionProblems = {}

  const base = def.baseUrl.trim().replace(/\/+$/, '')
  let parsed: URL | null = null
  try {
    parsed = new URL(base)
  } catch {
    parsed = null
  }
  if (!parsed || (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || !parsed.host) {
    problems.baseUrl = msg(t, 'baseUrlInvalid')
  }

  // 参数声明先行：模板引用检查要用
  const declared = new Set<string>()
  for (const p of def.parameters) {
    const problem = checkParameter(p, t)
    if (problem) {
      problems.parameters = problems.parameters ?? problem
    }
    declared.add(p.name)
  }
  const dup = def.parameters.find((p, i) => def.parameters.findIndex((q) => q.name === p.name) !== i)
  if (dup && !problems.parameters) {
    problems.parameters = msg(t, 'paramNameDuplicate', { name: dup.name })
  }

  // path：以 / 开头、无空白；占位符与 in=path 声明一一对应
  const refs = pathRefs(def.path)
  if (def.path !== '') {
    if (!def.path.startsWith('/')) {
      problems.path = msg(t, 'pathMustStartSlash')
    } else if (/\s/.test(def.path)) {
      problems.path = msg(t, 'pathNoWhitespace')
    }
  }
  if (!problems.path) {
    const missing = refs.find((name) => !declared.has(name))
    if (missing) {
      problems.path = msg(t, 'pathUndeclaredRef', { name: missing })
    } else {
      for (const p of def.parameters) {
        if (p.in !== 'path') continue
        if (def.path === '') {
          problems.parameters = msg(t, 'pathParamButEmptyPath', { name: p.name })
          break
        }
        if (!refs.includes(p.name)) {
          problems.path = msg(t, 'pathParamMissingPlaceholder', { name: p.name })
          break
        }
      }
    }
  }

  problems.headers = checkKVPairs(def.headers, 'header', t)
  problems.query = checkKVPairs(def.query, 'query', t)

  // 模板引用：请求头 / 查询参数 / 请求体里的 {{参数名}} 必须已声明
  const checkTemplate = (where: string, text: string): string | undefined => {
    const missing = templateRefs(text).find((name) => !declared.has(name))
    return missing ? msg(t, 'templateUndeclaredRef', { where, name: missing }) : undefined
  }
  for (const kv of def.headers) {
    problems.headers = problems.headers ?? checkTemplate(msg(t, 'whereHeader', { name: kv.name }), kv.value)
  }
  for (const kv of def.query) {
    problems.query = problems.query ?? checkTemplate(msg(t, 'whereQuery', { name: kv.name }), kv.value)
  }
  switch (def.body.type) {
    case 'none':
      if (def.body.template.trim() !== '') {
        problems.body = msg(t, 'bodyNoneMustBeEmpty')
      }
      break
    case 'json':
      if (def.body.template.trim() === '') {
        problems.body = msg(t, 'bodyJsonRequired')
      } else {
        try {
          JSON.parse(def.body.template)
        } catch {
          problems.body = msg(t, 'bodyJsonInvalid')
          break
        }
        problems.body = checkTemplate(msg(t, 'whereBodyTemplate'), def.body.template)
      }
      break
    case 'form':
      problems.body = checkTemplate(msg(t, 'whereBodyTemplate'), def.body.template)
      break
  }

  // 鉴权
  if (def.auth.type === 'header') {
    if (!def.auth.headerName) {
      problems.auth = msg(t, 'authHeaderNameRequired')
    } else if (/[\s:\r\n]/.test(def.auth.headerName)) {
      problems.auth = msg(t, 'authHeaderNameInvalid')
    } else if (FORBIDDEN_HEADERS.has(def.auth.headerName.toLowerCase())) {
      problems.auth = msg(t, 'headerForbidden', { name: def.auth.headerName })
    }
  } else if (def.auth.type === 'query') {
    if (!def.auth.queryName || /[\s=&#\r\n]/.test(def.auth.queryName)) {
      problems.auth = msg(t, 'authQueryNameInvalid')
    }
  }

  // 超时
  if (!Number.isInteger(def.timeoutMs) || def.timeoutMs < 1000 || def.timeoutMs > 30000) {
    problems.timeout = msg(t, 'timeoutRange')
  }

  return problems
}
