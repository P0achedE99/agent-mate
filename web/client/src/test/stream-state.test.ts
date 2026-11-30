import { describe, expect, it } from 'vitest'
import type { ChatStreamEvent } from '@/api/chat-stream'
import {
  applyStreamEvent,
  createDeltaCoalescer,
  createStreamDraft,
  draftStatus,
  isDeltaEvent,
  markConfirmsStopped,
} from '@/lib/chat/stream-state'

function ev(event: string, data?: unknown): ChatStreamEvent {
  return { event, data } as ChatStreamEvent
}

const START = ev('message.start', { message_id: 'a-1', model: 'deepseek-chat' })

describe('流式归并：完整事件序列', () => {
  it('message.start → thinking.delta → message.delta → tool.call/result → usage → message.done 按契约拼接', () => {
    let draft = createStreamDraft()
    const apply = (event: ChatStreamEvent) => {
      draft = applyStreamEvent(draft, event)
    }

    apply(START)
    apply(ev('thinking.delta', { delta: '先想' }))
    apply(ev('thinking.delta', { delta: '一下：用户要什么' }))
    apply(
      ev('tool.call', { call_id: 'call-1', tool_name: 'web_search', arguments: { query: '天气' } }),
    )
    apply(ev('tool.result', { call_id: 'call-1', success: true, summary: '已获取搜索结果' }))
    apply(ev('message.delta', { delta: '今天' }))
    apply(ev('message.delta', { delta: '天气晴' }))
    apply(ev('knowledge.hit', { chunks: [{ title: '知识条目', url: null, snippet: '片段' }] }))
    apply(ev('usage', { input_tokens: 812, output_tokens: 326, cost: '0.0021' }))
    apply(ev('message.done', { message_id: 'a-1', finish_reason: 'stop' }))

    // 正文拼接顺序
    expect(draft.content).toBe('今天天气晴')
    // 推理内容
    expect(draft.reasoning).toBe('先想一下：用户要什么')
    // 工具记录：call_id 配对，结果回填
    expect(draft.toolCalls).toEqual([
      {
        callId: 'call-1',
        toolName: 'web_search',
        arguments: { query: '天气' },
        success: true,
        resultSummary: '已获取搜索结果',
      },
    ])
    // 知识库命中并入引用
    expect(draft.citations).toHaveLength(1)
    expect(draft.citations[0]?.title).toBe('知识条目')
    // 用量
    expect(draft.usage).toEqual({ inputTokens: 812, outputTokens: 326, cost: '0.0021' })
    // 最终状态
    expect(draft.finishReason).toBe('stop')
    expect(draft.phase).toBe('done')
    expect(draftStatus(draft)).toBe('completed')
    expect(draft.messageId).toBe('a-1')
    expect(draft.model).toBe('deepseek-chat')
  })

  it('message.start 前到达的增量安全保留；未开始时状态是 generating', () => {
    let draft = applyStreamEvent(createStreamDraft(), ev('message.delta', { delta: '早到' }))
    draft = applyStreamEvent(draft, START)
    expect(draft.content).toBe('早到')
    expect(draftStatus(draft)).toBe('generating')
  })

  it('tool.result 先于 tool.call 到达（乱序）也能建记录', () => {
    let draft = applyStreamEvent(
      START && createStreamDraft(),
      ev('tool.result', { call_id: 'c9', success: false, summary: '超时' }),
    )
    draft = applyStreamEvent(
      draft,
      ev('tool.call', { call_id: 'c9', tool_name: 'fetch_url', arguments: {} }),
    )
    // result 先到时已有记录；call 后到不覆盖结果
    expect(draft.toolCalls).toHaveLength(1)
    expect(draft.toolCalls[0]).toMatchObject({
      callId: 'c9',
      success: false,
      resultSummary: '超时',
      toolName: 'fetch_url',
    })
  })
})

describe('流式归并：error 与 ping', () => {
  it('error 事件让消息状态变 failed，保留中文原因', () => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(draft, ev('message.delta', { delta: '部分内容' }))
    draft = applyStreamEvent(
      draft,
      ev('error', { code: 11510, message: '模型服务出现错误，请稍后再试' }),
    )
    expect(draft.phase).toBe('done')
    expect(draft.error).toEqual({ code: 11510, message: '模型服务出现错误，请稍后再试' })
    expect(draft.content).toBe('部分内容') // 已生成的部分保留
    expect(draftStatus(draft)).toBe('failed')
  })

  it('ping 不改变任何状态', () => {
    const before = applyStreamEvent(createStreamDraft(), START)
    const after = applyStreamEvent(before, ev('ping'))
    expect(after).toEqual(before)
  })

  it('data 缺失或结构不对的事件安全忽略', () => {
    const before = applyStreamEvent(createStreamDraft(), START)
    expect(applyStreamEvent(before, ev('message.delta'))).toEqual(before)
    expect(applyStreamEvent(before, ev('tool.result'))).toEqual(before)
    expect(applyStreamEvent(before, ev('totally.unknown', { whatever: 1 }))).toEqual(before)
  })
})

describe('流式归并：message.done 的四种 finish_reason', () => {
  it.each([
    ['stop', 'completed'],
    ['length', 'completed'],
    ['tool_limit', 'completed'],
    ['cancelled', 'stopped'],
  ] as const)('finish_reason=%s → 状态 %s', (reason, expected) => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(
      draft,
      ev('message.done', { message_id: 'a-1', finish_reason: reason }),
    )
    expect(draft.finishReason).toBe(reason)
    expect(draftStatus(draft)).toBe(expected)
  })

  it('confirm.required 也记为工具调用（待返回状态）', () => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(
      draft,
      ev('confirm.required', {
        call_id: 'c2',
        tool_name: 'fetch_url',
        arguments: { url: 'https://x' },
      }),
    )
    expect(draft.toolCalls).toHaveLength(1)
    expect(draft.toolCalls[0]).toMatchObject({ callId: 'c2', success: null })
  })
})

describe('敏感操作确认（confirm.required）', () => {
  const CONFIRM = ev('confirm.required', {
    call_id: 'c-confirm',
    tool_name: 'deploy_bot',
    arguments: { target: 'prod' },
  })

  it('登记待确认态：倒计时起点取事件到达时刻，本机可回答', () => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(draft, CONFIRM, { now: 1_000_000 })
    expect(draft.toolCalls[0]?.confirm).toEqual({
      status: 'pending',
      approved: null,
      requestedAt: 1_000_000,
      error: null,
      readonly: false,
    })
    // tool.call / 重复的 confirm.required（断线续传重放）不改倒计时起点
    draft = applyStreamEvent(draft, CONFIRM, { now: 2_000_000 })
    expect(draft.toolCalls[0]?.confirm?.requestedAt).toBe(1_000_000)
  })

  it('旁观接入草稿（confirmReadonly）登记只读确认态', () => {
    let draft = applyStreamEvent(createStreamDraft({ confirmReadonly: true }), START)
    draft = applyStreamEvent(draft, CONFIRM, { now: 1_000_000 })
    expect(draft.toolCalls[0]?.confirm).toMatchObject({ status: 'pending', readonly: true })
  })

  it('tool.call 重放不覆盖已有确认态：倒计时起点与状态保留，参数按最新更新', () => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(draft, CONFIRM, { now: 1_000_000 })
    draft = applyStreamEvent(
      draft,
      ev('tool.call', {
        call_id: 'c-confirm',
        tool_name: 'deploy_bot',
        arguments: { target: 'staging' },
      }),
    )
    expect(draft.toolCalls[0]?.confirm).toEqual({
      status: 'pending',
      approved: null,
      requestedAt: 1_000_000,
      error: null,
      readonly: false,
    })
    // 参数与工具名按事件更新，确认态原样保留
    expect(draft.toolCalls[0]).toMatchObject({ toolName: 'deploy_bot', arguments: { target: 'staging' } })
  })

  it('tool.result 清除确认态并回填结果：卡片收起为普通过程行', () => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(draft, CONFIRM, { now: 1_000_000 })
    draft = applyStreamEvent(
      draft,
      ev('tool.result', { call_id: 'c-confirm', success: false, summary: '用户拒绝了本次操作' }),
    )
    expect(draft.toolCalls[0]).toEqual({
      callId: 'c-confirm',
      toolName: 'deploy_bot',
      arguments: { target: 'prod' },
      success: false,
      resultSummary: '用户拒绝了本次操作',
    })
  })

  it('markConfirmsStopped：在途确认置为已停止，已回答与无确认的记录不动', () => {
    let draft = applyStreamEvent(createStreamDraft(), START)
    draft = applyStreamEvent(draft, CONFIRM, { now: 1_000_000 })
    // 第二个调用已提交批准（answered）
    draft = applyStreamEvent(draft, START)
    draft = applyStreamEvent(draft, ev('confirm.required', { call_id: 'c2', tool_name: 't', arguments: {} }))
    draft = {
      ...draft,
      toolCalls: draft.toolCalls.map((c) =>
        c.callId === 'c2' && c.confirm
          ? { ...c, confirm: { ...c.confirm, status: 'answered' as const, approved: true } }
          : c,
      ),
    }
    const stopped = markConfirmsStopped(draft)
    expect(stopped.toolCalls.find((c) => c.callId === 'c-confirm')?.confirm?.status).toBe('stopped')
    expect(stopped.toolCalls.find((c) => c.callId === 'c2')?.confirm?.status).toBe('answered')
    // 没有在途确认时返回原对象（视图可据此跳过重渲染）
    expect(markConfirmsStopped(stopped)).toBe(stopped)
  })
})

describe('增量归并器', () => {
  it('增量攒着按帧批量刷出，顺序不乱', async () => {
    const applied: ChatStreamEvent[] = []
    let scheduled: (() => void) | null = null
    const coalescer = createDeltaCoalescer(
      (batch) => applied.push(...batch),
      (cb) => {
        scheduled = cb
      },
    )
    coalescer.push(ev('message.delta', { delta: 'a' }))
    coalescer.push(ev('message.delta', { delta: 'b' }))
    expect(applied).toEqual([])
    coalescer.flush()
    expect(applied.map((e) => (e.data as { delta: string }).delta).join('')).toBe('ab')
    expect(coalescer.hasPending()).toBe(false)
    void scheduled
  })

  it('非增量事件可识别（走同步通道处理）', () => {
    expect(isDeltaEvent(ev('message.delta', { delta: 'x' }))).toBe(true)
    expect(isDeltaEvent(ev('thinking.delta', { delta: 'x' }))).toBe(true)
    expect(isDeltaEvent(ev('tool.call', {}))).toBe(false)
    expect(isDeltaEvent(ev('ping'))).toBe(false)
  })
})
