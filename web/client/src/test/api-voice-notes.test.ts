import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, installFetchStub, jsonResponse, errorEnvelope, type FetchStub } from './helpers'
import {
  apiCreateVoiceNote,
  apiCreateVoiceNoteFromText,
  apiDeleteVoiceNote,
  apiGetVoiceNote,
  apiListVoiceNotes,
  apiRefineVoiceNote,
  apiRetryVoiceNote,
  apiUpdateVoiceNote,
} from '@/api/voiceNotes'

/** 口述速记接口封装（V1–V3）：路径、查询串与请求体 */

let stub: FetchStub

function noteDto(over: Record<string, unknown> = {}) {
  return {
    id: 'vn-1',
    title: '速记 2026-01-01 1',
    status: 'pending',
    source: 'audio',
    error_message: null,
    segment_count: 2,
    duration_ms: 65000,
    text: '',
    refined_text: null,
    refine_status: 'none',
    refine_instruction: null,
    tags: ['周会'],
    audio_urls: ['http://x/seg0.wav', null],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    transcribed_at: null,
    ...over,
  }
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('voice-notes 接口封装', () => {
  it('列表：默认请求 /voice-notes，映射分页与驼峰字段', async () => {
    stub.on('GET', '/voice-notes', () =>
      envelope({ list: [noteDto()], total: 1, page: 1, page_size: 20 }),
    )
    const result = await apiListVoiceNotes()
    expect(result.list).toHaveLength(1)
    const item = result.list[0]
    expect(item.id).toBe('vn-1')
    expect(item.errorMessage).toBeNull()
    expect(item.durationMs).toBe(65000)
    expect(item.audioUrls).toEqual(['http://x/seg0.wav', null])
    expect(item.tags).toEqual(['周会'])
  })

  it('列表：q / tag / status / 分页进查询串', async () => {
    stub.on('GET', '/voice-notes', () => envelope({ list: [], total: 0, page: 2, page_size: 20 }))
    await apiListVoiceNotes({ q: '周会', tag: '工作', status: 'ready', page: 2, pageSize: 20 })
    const url = stub.calls[0].url
    expect(url).toContain('/voice-notes?')
    expect(url).toContain('q=%E5%91%A8%E4%BC%9A')
    expect(url).toContain('tag=%E5%B7%A5%E4%BD%9C')
    expect(url).toContain('status=ready')
    expect(url).toContain('page=2')
    expect(url).toContain('page_size=20')
  })

  it('创建：segments 转 snake_case（file_id + duration_ms），可选字段省略时不出现', async () => {
    stub.on('POST', '/voice-notes', () => envelope(noteDto()), )
    const note = await apiCreateVoiceNote({
      segments: [
        { fileId: 'f-1', durationMs: 30000 },
        { fileId: 'f-2' },
      ],
    })
    expect(note.status).toBe('pending')
    const body = stub.calls[0].body as Record<string, unknown>
    expect(body.segments).toEqual([
      { file_id: 'f-1', duration_ms: 30000 },
      { file_id: 'f-2' },
    ])
    expect(body).not.toHaveProperty('title')
    expect(body).not.toHaveProperty('tags')
  })

  it('创建：带 title 与 tags 时一并提交', async () => {
    stub.on('POST', '/voice-notes', () => envelope(noteDto()))
    await apiCreateVoiceNote({
      segments: [{ fileId: 'f-1' }],
      title: '周会记录',
      tags: ['工作', '待办'],
    })
    const body = stub.calls[0].body as Record<string, unknown>
    expect(body.title).toBe('周会记录')
    expect(body.tags).toEqual(['工作', '待办'])
  })

  it('文字速记：POST /voice-notes/from-text，创建即就绪（source=text、无音频段）', async () => {
    stub.on('POST', '/voice-notes/from-text', (call) => {
      expect(call.body).toEqual({ text: '记一下周三开会', title: '周三例会', tags: ['工作'] })
      return envelope(
        noteDto({
          id: 'vn-text-1',
          status: 'ready',
          source: 'text',
          segment_count: 0,
          duration_ms: 0,
          text: '记一下周三开会',
          audio_urls: [],
          transcribed_at: '2026-01-01T00:00:00Z',
        }),
      )
    })
    const note = await apiCreateVoiceNoteFromText({
      title: '周三例会',
      text: '记一下周三开会',
      tags: ['工作'],
    })
    expect(note.source).toBe('text')
    expect(note.status).toBe('ready')
    expect(note.segmentCount).toBe(0)
    expect(note.audioUrls).toEqual([])

    // 标题与标签省略时不出现字段；正文原样提交
    stub.on('POST', '/voice-notes/from-text', () => envelope(noteDto({ source: 'text' })))
    await apiCreateVoiceNoteFromText({ text: '只有正文' })
    const body = stub.calls[1].body as Record<string, unknown>
    expect(body).toEqual({ text: '只有正文' })
  })

  it('文字速记：正文为空（422/13307）的后端中文说明原样抛出', async () => {
    stub.on('POST', '/voice-notes/from-text', () =>
      jsonResponse(errorEnvelope(13307, '文字速记的正文不能为空，且不能超过 4000 字'), 422),
    )
    await expect(apiCreateVoiceNoteFromText({ text: '   ' })).rejects.toThrow('文字速记的正文不能为空')
  })

  it('来源映射：source=text / audio 驼峰透传；旧响应缺 source 时按 audio 兜底', async () => {
    stub.on('GET', '/voice-notes', () =>
      envelope({ list: [noteDto({ source: 'text' }), noteDto({ id: 'vn-old', source: undefined })], total: 2, page: 1, page_size: 20 }),
    )
    const result = await apiListVoiceNotes()
    expect(result.list[0].source).toBe('text')
    expect(result.list[1].source).toBe('audio')
  })

  it('详情：按 ID 请求并映射', async () => {
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(
        noteDto({ status: 'ready', text: '第一段\n第二段', refine_status: 'ready', refined_text: '整理好了' }),
      ),
    )
    const note = await apiGetVoiceNote('vn-1')
    expect(note.status).toBe('ready')
    expect(note.text).toBe('第一段\n第二段')
    expect(note.refinedText).toBe('整理好了')
  })

  it('更新：PATCH 只带传入字段', async () => {
    stub.on('PATCH', '/voice-notes/vn-1', () => envelope(noteDto()))
    await apiUpdateVoiceNote('vn-1', { title: '新标题', tags: ['a', 'b'] })
    const call = stub.calls[0]
    expect(call.method).toBe('PATCH')
    expect(call.body).toEqual({ title: '新标题', tags: ['a', 'b'] })
  })

  it('删除：DELETE /voice-notes/{id}', async () => {
    stub.on('DELETE', '/voice-notes/vn-1', () => new Response(null, { status: 204 }))
    await apiDeleteVoiceNote('vn-1')
    expect(stub.calls[0].method).toBe('DELETE')
    expect(stub.calls[0].url).toContain('/voice-notes/vn-1')
  })

  it('重试：POST /retry，202 信封数据正常映射', async () => {
    stub.on('POST', '/voice-notes/vn-1/retry', () => envelope(noteDto({ status: 'transcribing' })))
    const note = await apiRetryVoiceNote('vn-1')
    expect(stub.calls[0].method).toBe('POST')
    expect(note.status).toBe('transcribing')
  })

  it('润色：带指令时提交 instruction，空白指令时不带请求体', async () => {
    stub.on('POST', '/voice-notes/vn-1/refine', () =>
      envelope(noteDto({ refine_status: 'pending' })),
    )
    await apiRefineVoiceNote('vn-1', '总结成三句话要点')
    expect(stub.calls[0].body).toEqual({ instruction: '总结成三句话要点' })

    stub.on('POST', '/voice-notes/vn-1/refine', () => envelope(noteDto()))
    await apiRefineVoiceNote('vn-1', '   ')
    expect(stub.calls[1].body).toBeUndefined()
  })
})
