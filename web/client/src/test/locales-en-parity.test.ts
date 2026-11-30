import { describe, expect, it } from 'vitest'
import en from '@/locales/en'
import zh from '@/locales/zh-CN'

/**
 * 英文文案键齐平守护：zh-CN 是默认语言、en 缺键时回落中文，英文界面会把
 * 中文原句直接显示出来，所以两份文案的叶子键集合必须完全一致（含结构一致：
 * 同一路径两边要么都是字符串、要么都是对象，否则拍平后的叶子集合必然不同，
 * 下面的两个方向各查一次即可把「父级一边是对象、一边是字符串」的不一致暴露出来）。
 * zh-CN 新增键而 en 没跟上时，第一个用例失败并列出缺失键；反向多余键由第二个
 * 用例兜住（例如 en 里留了 zh-CN 已删掉的键）。第三个用例查插值占位符：漏写或
 * 拼错 {name} 这类占位符会让运行时取不到参数。两份文案都没有用「|」复数语法
 * （zh-CN 不分复数），en 也不引入。检查口径与 locales-coverage（zh-CN 是否
 * 覆盖代码里用到的键）互不相干。
 */

type Messages = Record<string, unknown>

/** 按路径拍平成叶子值（对象继续下钻，标量才算叶子） */
function leaves(node: Messages, prefix = ''): Map<string, unknown> {
  const out = new Map<string, unknown>()
  for (const [key, value] of Object.entries(node)) {
    const path = prefix ? `${prefix}.${key}` : key
    if (value && typeof value === 'object') {
      for (const [leaf, leafValue] of leaves(value as Messages, path)) out.set(leaf, leafValue)
    } else {
      out.set(path, value)
    }
  }
  return out
}

const zhLeaves = leaves(zh as Messages)
const enLeaves = leaves(en as Messages)

/** 插值占位符；{'@'} 这类字面量转义带引号，不会被当占位符匹配到 */
const PLACEHOLDER_RE = /\{([A-Za-z0-9_]+)\}/g

function placeholders(text: string): string[] {
  return [...text.matchAll(PLACEHOLDER_RE)].map((m) => m[1] ?? '').sort()
}

describe('英文文案键齐平（en-parity 守护）', () => {
  it('zh-CN 的每个叶子键在 en 里都有', () => {
    const missing = [...zhLeaves.keys()].filter((key) => !enLeaves.has(key)).sort()
    // 失败信息逐行列出缺失键；这些键在英文界面下会回落显示中文
    expect(
      missing,
      `en.ts 相比 zh-CN.ts 缺 ${missing.length} 个叶子键（英文界面会回落显示中文），逐个补进 en.ts：\n${missing.join('\n')}`,
    ).toEqual([])
  })

  it('en 没有 zh-CN 之外的叶子键', () => {
    const extra = [...enLeaves.keys()].filter((key) => !zhLeaves.has(key)).sort()
    expect(
      extra,
      `en.ts 存在 zh-CN.ts 没有的 ${extra.length} 个叶子键（键集合必须一致，请删除或改名）：\n${extra.join('\n')}`,
    ).toEqual([])
  })

  it('en 的插值占位符与 zh-CN 一致', () => {
    const mismatched: string[] = []
    for (const [key, zhValue] of zhLeaves) {
      const enValue = enLeaves.get(key)
      if (typeof zhValue !== 'string' || typeof enValue !== 'string') continue
      const zhPh = placeholders(zhValue).join(',')
      const enPh = placeholders(enValue).join(',')
      if (zhPh !== enPh) mismatched.push(`${key}: zh[{${zhPh}}] en[{${enPh}}]`)
    }
    expect(
      mismatched.sort(),
      `以下 ${mismatched.length} 个键的插值占位符在 en 与 zh-CN 不一致（漏写或拼错会让运行时取不到参数）：\n${mismatched.sort().join('\n')}`,
    ).toEqual([])
  })
})
