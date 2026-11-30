/**
 * 浏览器与系统描述（登录设备名）。
 *
 * 从 userAgent 解析主浏览器与操作系统，格式如「Chrome 130 · Windows」，
 * 超出契约的 64 字符上限时截断。解析不出时退化为「浏览器」。
 */

interface UaRule {
  pattern: RegExp
  name: string
}

// 顺序即优先级：Edge 的 UA 也含 Chrome，必须先判 Edge
const BROWSER_RULES: UaRule[] = [
  { pattern: /Edg(?:e|A|iOS)?\/([\d.]+)/, name: 'Edge' },
  { pattern: /OPR\/([\d.]+)/, name: 'Opera' },
  { pattern: /Firefox\/([\d.]+)/, name: 'Firefox' },
  { pattern: /Chrome\/([\d.]+)/, name: 'Chrome' },
  { pattern: /Version\/([\d.]+).*Safari/, name: 'Safari' },
]

const OS_RULES: UaRule[] = [
  { pattern: /Windows NT 10\.0/, name: 'Windows' },
  { pattern: /Windows NT ([\d.]+)/, name: 'Windows' },
  { pattern: /Mac OS X ([\d_.]+)/, name: 'macOS' },
  { pattern: /Android ([\d.]+)/, name: 'Android' },
  { pattern: /(?:iPhone|iPad).*OS ([\d_]+)/, name: 'iOS' },
  { pattern: /CrOS/, name: 'ChromeOS' },
  { pattern: /Linux/, name: 'Linux' },
]

function major(version: string | undefined): string {
  if (!version) return ''
  const main = version.split('.')[0]
  return main && main.length > 0 ? ` ${main}` : ''
}

export function describeDevice(userAgent = navigator.userAgent): string {
  let label = '浏览器'
  for (const rule of BROWSER_RULES) {
    const match = userAgent.match(rule.pattern)
    if (match) {
      label = `${rule.name}${major(match[1])}`
      break
    }
  }

  let os = ''
  for (const rule of OS_RULES) {
    if (rule.pattern.test(userAgent)) {
      os = rule.name
      break
    }
  }

  const text = os ? `${label} · ${os}` : label
  return text.length > 64 ? text.slice(0, 64) : text
}
