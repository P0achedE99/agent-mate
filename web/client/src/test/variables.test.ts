import { describe, expect, it } from 'vitest'
import { parsePromptPlaceholders, VARIABLE_NAME_PATTERN } from '@/lib/agents/variables'

/** 变量解析边界口径（与后端 agents 模块一致） */
describe('parsePromptPlaceholders', () => {
  it('提取合法变量并按首次出现顺序去重', () => {
    const r = parsePromptPlaceholders('你在{{城市}}工作，服务{{人名}}；{{城市}}很好。')
    expect(r.variables).toEqual(['城市', '人名'])
    expect(r.invalid).toEqual([])
  })

  it('变量名允许字母、数字、下划线与中文，1 到 32 个字符', () => {
    expect(VARIABLE_NAME_PATTERN.test('city_name_2')).toBe(true)
    expect(VARIABLE_NAME_PATTERN.test('城市')).toBe(true)
    expect(VARIABLE_NAME_PATTERN.test('a')).toBe(true)
    expect(VARIABLE_NAME_PATTERN.test('a'.repeat(32))).toBe(true)
    expect(VARIABLE_NAME_PATTERN.test('a'.repeat(33))).toBe(false)
    expect(VARIABLE_NAME_PATTERN.test('')).toBe(false)
    expect(VARIABLE_NAME_PATTERN.test('含 空格')).toBe(false)
    expect(VARIABLE_NAME_PATTERN.test('带-横线')).toBe(false)
  })

  it('不做 trim：{{ 名字 }} 含空格不合法，名字不被提取', () => {
    const r = parsePromptPlaceholders('{{ 名字 }}')
    expect(r.variables).toEqual([])
    expect(r.invalid).toEqual(['{{ 名字 }}'])
  })

  it('嵌套：{{a {{b}} 整体不合法，b 不单独提取', () => {
    const r = parsePromptPlaceholders('{{a {{b}}}} 尾部')
    expect(r.variables).toEqual([])
    expect(r.invalid).toEqual(['{{a {{b}}'])
  })

  it('未闭合：{{name 记为不合法且包含原文', () => {
    const r = parsePromptPlaceholders('正常{{城市}}然后未闭合{{name')
    expect(r.variables).toEqual(['城市'])
    expect(r.invalid).toEqual(['{{name'])
  })

  it('空占位符与含空格占位符不合法', () => {
    const r = parsePromptPlaceholders('好{{}}的{{a b}}')
    expect(r.variables).toEqual([])
    expect(r.invalid).toEqual(['{{}}', '{{a b}}'])
  })

  it('相邻占位符都提取', () => {
    const r = parsePromptPlaceholders('{{a}}{{b}}')
    expect(r.variables).toEqual(['a', 'b'])
    expect(r.invalid).toEqual([])
  })

  it('没有占位符时返回空', () => {
    expect(parsePromptPlaceholders('普通提示词')).toEqual({ variables: [], invalid: [] })
  })
})
