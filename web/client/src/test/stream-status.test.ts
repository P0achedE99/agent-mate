import { describe, expect, it } from 'vitest'
import { deriveStreamStatus } from '@/lib/chat/stream-status'
import type { ToolCallRecord } from '@/api/conversations'

/**
 * 流式状态行推导（首字前的「思考中 / 调用工具中」）：表驱动覆盖产品口径的
 * 四条规则——非生成中不显示、正文首字到达后不显示、工具未收齐（含待确认）
 * 是调用工具中、其余（含工具结果已回正文未出的轮次间隙）是思考中。
 */

function call(overrides: Partial<ToolCallRecord> = {}): ToolCallRecord {
  return {
    callId: 'c1',
    toolName: 'web_search',
    arguments: {},
    success: null,
    resultSummary: null,
    ...overrides,
  }
}

describe('deriveStreamStatus：状态行推导', () => {
  it.each([
    {
      name: '非生成中（历史/已结束）→ 不显示',
      input: { streaming: false, content: '', toolCalls: [] },
      expected: null,
    },
    {
      name: '非生成中且有正文 → 不显示',
      input: { streaming: false, content: '回答', toolCalls: [call({ success: true })] },
      expected: null,
    },
    {
      name: '刚开流：无正文无工具 → 思考中',
      input: { streaming: true, content: '', toolCalls: [] },
      expected: 'thinking',
    },
    {
      name: '思考增量已到、正文未出 → 思考中',
      input: { streaming: true, content: '', toolCalls: [] },
      expected: 'thinking',
    },
    {
      name: '工具调用尚未返回结果 → 调用工具中',
      input: { streaming: true, content: '', toolCalls: [call({ success: null })] },
      expected: 'tooling',
    },
    {
      name: '敏感工具待确认（success 为空带确认态）→ 调用工具中',
      input: {
        streaming: true,
        content: '',
        toolCalls: [
          call({
            success: null,
            confirm: {
              status: 'pending',
              approved: null,
              requestedAt: 0,
              error: null,
              readonly: false,
            },
          }),
        ],
      },
      expected: 'tooling',
    },
    {
      name: '多个调用部分返回 → 调用工具中',
      input: {
        streaming: true,
        content: '',
        toolCalls: [call({ callId: 'c1', success: true, resultSummary: 'ok' }), call({ callId: 'c2' })],
      },
      expected: 'tooling',
    },
    {
      name: '工具结果已回、正文未出（轮次间隙）→ 回到思考中',
      input: {
        streaming: true,
        content: '',
        toolCalls: [call({ success: true, resultSummary: '晴' })],
      },
      expected: 'thinking',
    },
    {
      name: '正文首字到达 → 不显示（含在途工具）',
      input: { streaming: true, content: '北', toolCalls: [call({ success: null })] },
      expected: null,
    },
    {
      name: '只有空白增量不算正文 → 仍按无正文推导',
      input: { streaming: true, content: '  ', toolCalls: [] },
      expected: 'thinking',
    },
    {
      name: '正文开始后 → 不显示',
      input: { streaming: true, content: '北京今天晴', toolCalls: [] },
      expected: null,
    },
  ])('$name', ({ input, expected }) => {
    expect(deriveStreamStatus(input)).toBe(expected)
  })
})
