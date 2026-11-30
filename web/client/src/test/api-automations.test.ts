import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { ApiError } from '@/api/client'
import {
  apiCreateAutomation,
  apiDeleteAutomation,
  apiListAutomationRuns,
  apiListAutomations,
  apiParseAutomation,
  apiRotateAutomationWebhookToken,
  apiRunAutomation,
  apiToggleAutomation,
  apiUpdateAutomation,
} from '@/api/automations'

/**
 * 自动化接口封装（H1–H4）：DTO → 驼峰模型的映射、一次性 webhook 令牌、
 * secret 只写语义（留空省略 = 保留原密钥）、运行记录宽松映射。全部走 fetch 桩。
 */

let stub: FetchStub

function automationDto(over: Record<string, unknown> = {}) {
  return {
    id: 'a-1',
    name: '每天邮件摘要',
    description: '每天早上汇总邮件',
    enabled: true,
    agent_id: 'agent-1',
    prompt: '看看今天的邮件并给我一份摘要',
    trigger: { type: 'schedule', cron: '0 9 * * *', run_at: null },
    actions: [{ type: 'notify' }],
    webhook_token_set: false,
    deliver_to_conversation: false,
    conversation_id: null,
    next_run_at: '2026-11-29T01:00:00Z',
    last_run_at: '2026-11-28T01:00:00Z',
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-02T00:00:00Z',
    ...over,
  }
}

function runDto(over: Record<string, unknown> = {}) {
  return {
    id: 'r-1',
    automation_id: 'a-1',
    status: 'success',
    trigger_type: 'schedule',
    started_at: '2026-11-28T01:00:00Z',
    finished_at: '2026-11-28T01:00:20Z',
    duration_ms: 20000,
    output: '今天的邮件摘要……',
    error_message: null,
    usage: { input_tokens: 10, output_tokens: 20 },
    conversation_id: 'c-1',
    action_results: [
      { type: 'notify', ok: true, error: null, status_code: null },
      { type: 'webhook', ok: false, error: '连接被拒绝', status_code: 502 },
      '脏数据',
      null,
    ],
    created_at: '2026-11-28T00:59:00Z',
    ...over,
  }
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('自动化接口封装', () => {
  it('列表：DTO 映射成驼峰模型；webhook 动作带 secretSet/secretMasked', async () => {
    stub.on('GET', '/automations', () =>
      envelope({
        list: [
          automationDto(),
          automationDto({
            id: 'a-2',
            trigger: { type: 'webhook', cron: null, run_at: null },
            webhook_token_set: true,
            deliver_to_conversation: true,
            conversation_id: 'conv-9',
            next_run_at: null,
            actions: [
              { type: 'notify', title_template: null },
              { type: 'create_todo', title_template: '处理{{output}}' },
              { type: 'webhook', url: 'https://example.com/hook', secret_set: true, secret_masked: 'ab****yz' },
            ],
          }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
      }),
    )
    const result = await apiListAutomations({ page: 1, pageSize: 20 })
    expect(result.total).toBe(2)
    expect(result.list[0]).toMatchObject({
      id: 'a-1',
      agentId: 'agent-1',
      trigger: { type: 'schedule', cron: '0 9 * * *', runAt: null },
      webhookTokenSet: false,
      deliverToConversation: false,
      conversationId: null,
      nextRunAt: '2026-11-29T01:00:00Z',
    })
    const webhook = result.list[1]!
    expect(webhook.trigger).toEqual({ type: 'webhook', cron: null, runAt: null })
    // 对话里创建的自动化：deliver_to_conversation 与 conversation_id 原样映射
    expect(webhook.deliverToConversation).toBe(true)
    expect(webhook.conversationId).toBe('conv-9')
    expect(webhook.webhookTokenSet).toBe(true)
    expect(webhook.actions[2]).toEqual({
      type: 'webhook',
      titleTemplate: null,
      url: 'https://example.com/hook',
      secretSet: true,
      secretMasked: 'ab****yz',
    })
    // 非 webhook 动作不出现 secret 字段
    expect(webhook.actions[0]).not.toHaveProperty('secretSet')
  })

  it('创建：请求体用 snake_case；webhook 触发器的一次性令牌透传', async () => {
    stub.on('POST', '/automations', (call) => {
      expect(call.body).toMatchObject({
        name: '外部触发',
        description: '',
        agent_id: 'agent-1',
        prompt: '处理它',
        trigger: { type: 'webhook' },
        actions: [
          { type: 'notify' },
          { type: 'create_todo', title_template: '待办 {{output}}' },
          { type: 'webhook', url: 'https://example.com/hook', secret: 's3cret' },
        ],
      })
      return jsonResponse(
        {
          code: 0,
          message: '成功',
          data: { ...automationDto({ trigger: { type: 'webhook', cron: null }, webhook_token_set: true }), webhook_token: 'tok-1' },
        },
        201,
      )
    })
    const result = await apiCreateAutomation({
      name: '外部触发',
      description: '',
      agentId: 'agent-1',
      prompt: '处理它',
      trigger: { type: 'webhook' },
      actions: [
        { type: 'notify' },
        { type: 'create_todo', titleTemplate: '待办 {{output}}' },
        { type: 'webhook', url: 'https://example.com/hook', secret: 's3cret' },
      ],
    })
    expect(result.webhookToken).toBe('tok-1')
    expect(result.automation.id).toBe('a-1')
  })

  it('创建：非 webhook 触发器响应没有令牌时返回 null', async () => {
    stub.on('POST', '/automations', () => jsonResponse({ code: 0, message: '成功', data: automationDto() }, 201))
    const result = await apiCreateAutomation({
      name: '定时',
      agentId: 'agent-1',
      prompt: '摘要',
      trigger: { type: 'schedule', cron: '0 9 * * *' },
    })
    expect(result.webhookToken).toBeNull()
  })

  it('修改：webhook 动作 secret 留空时省略字段（保留原密钥）；改为 webhook 时令牌透传', async () => {
    stub.on('PATCH', '/automations/a-1', (call) => {
      expect(call.body).toMatchObject({
        name: '新名字',
        trigger: { type: 'webhook' },
        actions: [{ type: 'webhook', url: 'https://example.com/hook' }],
      })
      // 请求体里不得出现空 secret
      expect(JSON.stringify(call.body)).not.toContain('secret')
      return {
        code: 0,
        message: '成功',
        data: { ...automationDto({ trigger: { type: 'webhook', cron: null }, webhook_token_set: true }), webhook_token: 'tok-2' },
      }
    })
    const result = await apiUpdateAutomation('a-1', {
      name: '新名字',
      description: '',
      agentId: 'agent-1',
      prompt: '摘要',
      trigger: { type: 'webhook' },
      actions: [{ type: 'webhook', url: 'https://example.com/hook' }],
    })
    expect(result.webhookToken).toBe('tok-2')
  })

  it('开关：POST toggle 带 enabled；204 删除不解析响应体', async () => {
    stub.on('POST', '/automations/a-1/toggle', (call) => {
      expect(call.body).toEqual({ enabled: false })
      return envelope(automationDto({ enabled: false }))
    })
    const updated = await apiToggleAutomation('a-1', false)
    expect(updated.enabled).toBe(false)

    let deleted = false
    stub.on('DELETE', '/automations/a-1', () => {
      deleted = true
      return new Response(null, { status: 204 })
    })
    await apiDeleteAutomation('a-1')
    expect(deleted).toBe(true)
  })

  it('手动运行：202 返回排队中的运行记录；409/13805 抛出后端中文说明', async () => {
    stub.on('POST', '/automations/a-1/run', () => jsonResponse({ code: 0, message: '成功', data: runDto({ status: 'queued', started_at: null, duration_ms: null, output: null, conversation_id: null }) }, 202))
    const run = await apiRunAutomation('a-1')
    expect(run.status).toBe('queued')

    stub.on('POST', '/automations/a-1/run', () =>
      jsonResponse(errorEnvelope(13805, '该自动化已有一次运行在进行中，请等它结束后再试'), 409),
    )
    await expect(apiRunAutomation('a-1')).rejects.toMatchObject({
      status: 409,
      code: '13805',
      message: '该自动化已有一次运行在进行中，请等它结束后再试',
    } satisfies Partial<ApiError>)
  })

  it('运行记录列表：action_results 宽松映射（脏数据条目丢弃）', async () => {
    stub.on('GET', '/automations/a-1/runs', () =>
      envelope({ list: [runDto()], total: 1, page: 1, page_size: 10 }),
    )
    const result = await apiListAutomationRuns('a-1', { page: 1, pageSize: 10 })
    expect(result.list[0]).toMatchObject({
      id: 'r-1',
      conversationId: 'c-1',
      durationMs: 20000,
    })
    expect(result.list[0]!.actionResults).toEqual([
      { type: 'notify', ok: true, error: null, statusCode: null },
      { type: 'webhook', ok: false, error: '连接被拒绝', statusCode: 502 },
    ])
  })

  it('轮换令牌：返回新的明文令牌', async () => {
    stub.on('POST', '/automations/a-1/webhook-token/rotate', () =>
      envelope({ webhook_token: 'tok-new' }),
    )
    await expect(apiRotateAutomationWebhookToken('a-1')).resolves.toBe('tok-new')
  })

  it('起草：草稿映射成驼峰；cron 为 null 时保留 null', async () => {
    stub.on('POST', '/automations/parse', (call) => {
      expect(call.body).toEqual({ text: '每天早上九点看看邮件' })
      return envelope({
        name: '每天邮件摘要',
        trigger: { type: 'schedule', cron: null },
        prompt: '看看今天的邮件并给我一份摘要',
        actions: [
          { type: 'notify', title_template: null },
          { type: 'create_todo', title_template: null },
        ],
      })
    })
    const draft = await apiParseAutomation('每天早上九点看看邮件')
    expect(draft).toEqual({
      name: '每天邮件摘要',
      trigger: { type: 'schedule', cron: null, runAt: null },
      prompt: '看看今天的邮件并给我一份摘要',
      actions: [
        { type: 'notify', titleTemplate: null },
        { type: 'create_todo', titleTemplate: null },
      ],
    })
  })

  it('起草：once 草稿带 run_at（驼峰化为 runAt）；创建/修改请求把 runAt 转回 run_at', async () => {
    stub.on('POST', '/automations/parse', () =>
      envelope({
        name: '明晚跑一次',
        trigger: { type: 'once', cron: null, run_at: '2026-11-29T20:00:00+08:00' },
        prompt: '检查一次',
        actions: [],
      }),
    )
    const draft = await apiParseAutomation('明晚八点跑一次')
    expect(draft.trigger).toEqual({
      type: 'once',
      cron: null,
      runAt: '2026-11-29T20:00:00+08:00',
    })

    // once 触发器的入参在线上转成 run_at
    stub.on('POST', '/automations', (call) => {
      expect(call.body).toMatchObject({ trigger: { type: 'once', run_at: '2026-11-29T12:00:00.000Z' } })
      return jsonResponse(
        { code: 0, message: '成功', data: automationDto({ id: 'a-once', trigger: { type: 'once', cron: null, run_at: '2026-11-29T12:00:00.000Z' }, next_run_at: '2026-11-29T12:00:00.000Z' }) },
        201,
      )
    })
    await apiCreateAutomation({
      name: '明晚跑一次',
      agentId: 'agent-1',
      prompt: '检查一次',
      trigger: { type: 'once', runAt: '2026-11-29T12:00:00.000Z' },
    })
    expect(stub.calls.some((c) => c.method === 'POST' && c.url.endsWith('/automations'))).toBe(true)
  })
})
