import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import {
  addNoteTag,
  apiCreateNote,
  apiCreateNoteFromMessage,
  apiDeleteNote,
  apiListNoteTags,
  apiListNotes,
  apiUpdateNote,
  NOTE_EXCERPT_MAX_LENGTH,
  NOTE_TAG_MAX_COUNT,
  NOTE_TAG_MAX_LENGTH,
  parseTagInput,
  resolveNoteExcerpt,
} from '@/api/notes'
import { emptyNoteForm, noteFormToCreateInput, noteFormToPatch, noteToForm } from '@/components/notes/noteForm'
import type { NoteItem } from '@/api/notes'

/**
 * 笔记接口封装（note 组）：纯逻辑（标签输入解析、单标签校验、划选片段的
 * 子串校验、表单 patch diff）直接断言；接口包装走 fetch 桁核对路径、查询串
 * 与请求体形状（from-message 的 snake_case 字段名）。
 */

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('标签输入解析（parseTagInput）', () => {
  it('按逗号 / 顿号 / 分号 / 换行拆分并去首尾空白', () => {
    expect(parseTagInput('工作, 重要；周报、 待办\n紧急')).toEqual([
      '工作',
      '重要',
      '周报',
      '待办',
      '紧急',
    ])
  })

  it('去重并丢弃空段', () => {
    expect(parseTagInput('工作,,工作,  工作 ,')).toEqual(['工作'])
  })
})

describe('单标签校验（addNoteTag）', () => {
  it('空标签 / 超长 / 重复 / 超个数分别报对应错误', () => {
    expect(addNoteTag('   ', [])).toEqual({ ok: false, error: 'empty' })
    expect(addNoteTag('啊'.repeat(NOTE_TAG_MAX_LENGTH + 1), [])).toEqual({
      ok: false,
      error: 'tooLong',
    })
    expect(addNoteTag('工作', ['工作'])).toEqual({ ok: false, error: 'duplicate' })
    const full = Array.from({ length: NOTE_TAG_MAX_COUNT }, (_, i) => `t${i}`)
    expect(addNoteTag('另一', full)).toEqual({ ok: false, error: 'tooMany' })
  })

  it('合法标签去空白后通过；恰好 20 字与第 10 个都在边界内', () => {
    expect(addNoteTag('  工作  ', [])).toEqual({ ok: true, tag: '工作' })
    expect(addNoteTag('啊'.repeat(NOTE_TAG_MAX_LENGTH), [])).toEqual({
      ok: true,
      tag: '啊'.repeat(NOTE_TAG_MAX_LENGTH),
    })
    const nine = Array.from({ length: NOTE_TAG_MAX_COUNT - 1 }, (_, i) => `t${i}`)
    expect(addNoteTag('t9', nine)).toEqual({ ok: true, tag: 't9' })
  })
})

describe('划选片段校验（resolveNoteExcerpt）', () => {
  const content = '第一段回答正文，带 **加粗**。\n第二段内容。'

  it('没有选区 / 只有空白 → 存整条（none）', () => {
    expect(resolveNoteExcerpt(content, null)).toEqual({ mode: 'whole', reason: 'none' })
    expect(resolveNoteExcerpt(content, '   ')).toEqual({ mode: 'whole', reason: 'none' })
    expect(resolveNoteExcerpt(content, '')).toEqual({ mode: 'whole', reason: 'none' })
  })

  it('超过 2000 字 → 存整条（tooLong）', () => {
    const long = '啊'.repeat(NOTE_EXCERPT_MAX_LENGTH + 1)
    expect(resolveNoteExcerpt(content, long)).toEqual({ mode: 'whole', reason: 'tooLong' })
  })

  it('不是正文子串（渲染后文本与原文对不上）→ 存整条（notSubstring）', () => {
    // 「加粗」两个字是原文子串（在 **加粗** 里），能命中；这里选一段渲染文本里
    // 有、原文里没有的话（渲染去掉了 ** 标记，且换行被折成空格）
    expect(resolveNoteExcerpt(content, '带 加粗')).toEqual({ mode: 'whole', reason: 'notSubstring' })
    expect(resolveNoteExcerpt(content, '不存在的一句话')).toEqual({
      mode: 'whole',
      reason: 'notSubstring',
    })
  })

  it('正文原文的子串（去首尾空白）→ 用作 excerpt', () => {
    expect(resolveNoteExcerpt(content, '  第一段回答正文，带 **加粗**。  ')).toEqual({
      mode: 'excerpt',
      excerpt: '第一段回答正文，带 **加粗**。',
    })
  })
})

describe('表单转换（noteForm）', () => {
  const original: NoteItem = {
    id: 'n-1',
    title: '旧标题',
    content: '旧正文',
    tags: ['工作'],
    source: null,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-02T00:00:00Z',
  }

  it('patch 只包含变化的字段；没有变化时是空对象（空 patch 后端 422）', () => {
    const form = noteToForm(original)
    expect(noteFormToPatch(form, original)).toEqual({})
    expect(
      noteFormToPatch({ ...form, title: '新标题 ', content: '新正文', tags: ['a', 'b'] }, original),
    ).toEqual({ title: '新标题', content: '新正文', tags: ['a', 'b'] })
  })

  it('新建入参标题去空白、tags 原样整组提交', () => {
    expect(
      noteFormToCreateInput({ title: ' 标题 ', content: '正文', tags: ['工作', '重要'] }),
    ).toEqual({ title: '标题', content: '正文', tags: ['工作', '重要'] })
    expect(noteFormToCreateInput(emptyNoteForm())).toEqual({ title: '', content: '', tags: [] })
  })
})

describe('笔记接口封装', () => {
  function noteDto(over: Record<string, unknown> = {}) {
    return {
      id: 'n-1',
      title: '周报要点',
      content: '## 要点\n- 完成 A',
      tags: ['工作'],
      source: null,
      created_at: '2026-11-01T00:00:00Z',
      updated_at: '2026-11-02T00:00:00Z',
      ...over,
    }
  }

  it('列表：tag/q 进查询串，来源与标签驼峰化', async () => {
    stub.on('GET', '/notes', () =>
      envelope({
        list: [
          noteDto({
            source: { conversation_id: 'c-1', message_id: 'm-1' },
            tags: ['工作', '重要'],
          }),
        ],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    const result = await apiListNotes({ tag: '工作', q: '周报', page: 1, pageSize: 20 })
    const url = new URL(stub.calls[0]!.url, 'http://localhost')
    expect(url.pathname).toBe('/api/v1/notes')
    expect(url.searchParams.get('tag')).toBe('工作')
    expect(url.searchParams.get('q')).toBe('周报')
    expect(result.list[0]).toMatchObject({
      tags: ['工作', '重要'],
      source: { conversationId: 'c-1', messageId: 'm-1' },
    })
  })

  it('标签清单：note_count 映射成 noteCount', async () => {
    stub.on('GET', '/notes/tags', () =>
      envelope({ list: [{ tag: '工作', note_count: 3 }], total: 1, page: 1, page_size: 1 }),
    )
    const tags = await apiListNoteTags()
    expect(tags).toEqual([{ tag: '工作', noteCount: 3 }])
  })

  it('新建：只有提供了 tags 才带 tags 字段', async () => {
    stub.on('POST', '/notes', () => envelope(noteDto()))
    await apiCreateNote({ title: '周报要点', content: '正文' })
    expect(stub.calls[0]!.body).toEqual({ title: '周报要点', content: '正文' })
  })

  it('from-message：body 是 snake_case；excerpt 只在划选片段时携带', async () => {
    stub.on('POST', '/notes/from-message', () =>
      envelope(noteDto({ source: { conversation_id: 'c-1', message_id: 'm-1' } })),
    )
    await apiCreateNoteFromMessage({
      conversationId: 'c-1',
      messageId: 'm-1',
      excerpt: '选中的片段',
      tags: ['工作'],
    })
    expect(stub.calls[0]!.url).toContain('/notes/from-message')
    expect(stub.calls[0]!.body).toEqual({
      conversation_id: 'c-1',
      message_id: 'm-1',
      excerpt: '选中的片段',
      tags: ['工作'],
    })

    await apiCreateNoteFromMessage({ conversationId: 'c-1', messageId: 'm-1', tags: [] })
    expect(stub.calls[1]!.body).toEqual({
      conversation_id: 'c-1',
      message_id: 'm-1',
      tags: [],
    })
  })

  it('修改 / 删除：patch 只带出现的字段，删除走 DELETE', async () => {
    stub.on('PATCH', '/notes/n-1', () => envelope(noteDto()))
    stub.on('DELETE', '/notes/n-1', () => envelope(null))
    await apiUpdateNote('n-1', { tags: ['重要'] })
    expect(stub.calls[0]!.method).toBe('PATCH')
    expect(stub.calls[0]!.body).toEqual({ tags: ['重要'] })
    await apiDeleteNote('n-1')
    expect(stub.calls[1]!.method).toBe('DELETE')
  })
})
