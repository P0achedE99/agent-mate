import { describe, expect, it } from 'vitest'
import zh from '@/locales/zh-CN'
import en from '@/locales/en'

/**
 * 文案键一致性（验收口径）：新增的 automations 节在中英文案里键必须一一
 * 对应（其余历史节允许英文回落中文，不在此检查范围）。
 */

type Messages = Record<string, unknown>

function flatten(node: Messages, prefix = ''): string[] {
  const keys: string[] = []
  for (const [key, value] of Object.entries(node)) {
    const path = prefix ? `${prefix}.${key}` : key
    if (value && typeof value === 'object') keys.push(...flatten(value as Messages, path))
    else keys.push(path)
  }
  return keys.sort()
}

describe('automations 文案键中英一致', () => {
  it('键集合完全相同', () => {
    const zhKeys = flatten(zh.automations as Messages)
    const enKeys = flatten((en as Messages).automations as Messages)
    expect(enKeys.filter((key) => !zhKeys.includes(key))).toEqual([])
    expect(zhKeys.filter((key) => !enKeys.includes(key))).toEqual([])
  })

  it('占位符一致：每个键的中英文插值参数相同（双向）', () => {
    // 只挑带 {xxx} 的叶子值对比占位符集合，占位符不一致会在运行期插出错误文案；
    // 中英两个方向都查：中文多参数或英文多参数都是错
    const placeholderRe = /\{(\w+)\}/g
    const collect = (node: Messages, prefix = ''): Record<string, Set<string>> => {
      const out: Record<string, Set<string>> = {}
      for (const [key, value] of Object.entries(node)) {
        const path = prefix ? `${prefix}.${key}` : key
        if (value && typeof value === 'object') Object.assign(out, collect(value as Messages, path))
        else {
          const names = new Set<string>()
          for (const match of String(value).matchAll(placeholderRe)) names.add(match[1] ?? '')
          out[path] = names
        }
      }
      return out
    }
    const zhPlaceholders = collect(zh.automations as Messages)
    const enPlaceholders = collect((en as Messages).automations as Messages)
    for (const [key, names] of Object.entries(zhPlaceholders)) {
      expect([...names].sort(), `键 ${key} 的中文占位符`).toEqual([...(enPlaceholders[key] ?? [])].sort())
    }
    for (const [key, names] of Object.entries(enPlaceholders)) {
      expect([...names].sort(), `键 ${key} 的英文占位符`).toEqual([...(zhPlaceholders[key] ?? [])].sort())
    }
  })
})
