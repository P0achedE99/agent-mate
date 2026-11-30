import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import {
  AGENT_TASK_STATUSES,
  apiCancelAgentTask,
  apiCreateAgentTask,
  apiDeleteAgentTask,
  apiGetAgentTask,
  apiListAgentTaskSteps,
  apiListAgentTasks,
  apiListAgentTasksByStatuses,
  apiPauseAgentTask,
  apiResumeAgentTask,
  isAgentTaskStatus,
  mapAgentTaskProgressSteps,
} from '@/api/agentTasks'

/**
 * 自主任务接口（agent-task 组，T3 / 第二棒）：列表查询串、多状态并发展开合并、
 * 详情步骤映射、创建请求体（context / 约束按需携带，含费用上限）、暂停 /
 * 恢复的请求体（guidance；恢复可放宽 max_rounds / cost_limit，没填不发）、
 * 取消无体、progress 事件的步骤映射、业务码透出。
 * 全部走 fetch 桩，不连真实后端。
 */

let stub: FetchStub

function taskDto(over: Record<string, unknown> = {}) {
  return {
    id: 'task-1',
    conversation_id: null,
    agent_id: 'agent-1',
    goal: '调研并总结',
    context: null,
    constraints: { time_limit_minutes: 90 },
    status: 'queued',
    pause_reason: null,
    guidance: null,
    rounds_used: 0,
    duration_ms: null,
    usage: null,
    cost_amount: null,
    result: null,
    error_message: null,
    report_status: 'skipped',
    dispatch_message_id: null,
    started_at: null,
    finished_at: null,
    created_at: '2026-11-28T09:00:00Z',
    updated_at: '2026-11-28T09:00:00Z',
    ...over,
  }
}

function stepDto(over: Record<string, unknown> = {}) {
  return {
    index: 1,
    type: 'think',
    title: '拆解目标',
    input_summary: '目标原文',
    output_summary: '3 个子问题',
    status: 'done',
    duration_ms: 1200,
    created_at: '2026-11-28T09:01:00Z',
    ...over,
  }
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('任务列表', () => {
  it('查询串带 status / conversation_id / page / page_size，映射成驼峰', async () => {
    stub.on('GET', '/agent-tasks', () =>
      envelope({ list: [taskDto()], total: 1, page: 2, page_size: 20 }),
    )
    const result = await apiListAgentTasks({
      status: 'completed',
      conversationId: 'c-1',
      page: 2,
      pageSize: 20,
    })
    const url = stub.calls[0]!.url
    const query = new URL(url, 'http://localhost').searchParams
    expect(query.get('status')).toBe('completed')
    expect(query.get('conversation_id')).toBe('c-1')
    expect(query.get('page')).toBe('2')
    expect(query.get('page_size')).toBe('20')
    expect(result).toEqual({
      list: [expect.objectContaining({ id: 'task-1', status: 'queued', timeLimitMinutes: 90 })],
      total: 1,
      page: 2,
      pageSize: 20,
    })
  })

  it('省略过滤时不带多余参数', async () => {
    stub.on('GET', '/agent-tasks', () => envelope({ list: [], total: 0, page: 1, page_size: 20 }))
    await apiListAgentTasks()
    expect(stub.calls[0]!.url).toBe('/api/v1/agent-tasks')
  })
})

describe('「进行中」多状态列表', () => {
  it('queued / running 并发各取一页，按创建时间倒序合并，total 取和', async () => {
    stub.on('GET', '/agent-tasks', (call) => {
      const url = new URL(call.url, 'http://localhost')
      const status = url.searchParams.get('status')
      if (status === 'running') {
        return envelope({
          list: [
            taskDto({ id: 'task-running', status: 'running', created_at: '2026-11-28T09:10:00Z' }),
          ],
          total: 1,
          page: 1,
          page_size: 20,
        })
      }
      return envelope({
        list: [
          taskDto({ id: 'task-old', created_at: '2026-11-28T08:00:00Z' }),
          taskDto({ id: 'task-new', created_at: '2026-11-28T09:20:00Z' }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
      })
    })
    const result = await apiListAgentTasksByStatuses(['queued', 'running'], { page: 1, pageSize: 20 })
    expect(result.total).toBe(3)
    expect(result.page).toBe(1)
    // 倒序：最新的 running 在前
    expect(result.list.map((task) => task.id)).toEqual(['task-new', 'task-running', 'task-old'])
    // 每个状态各发一次请求，都带自己的 status
    const statuses = stub.calls.map((call) => new URL(call.url, 'http://localhost').searchParams.get('status'))
    expect(statuses.sort()).toEqual(['queued', 'running'])
  })
})

describe('任务详情与步骤', () => {
  it('详情内嵌步骤映射为驼峰', async () => {
    stub.on('GET', '/agent-tasks/task-1', () =>
      envelope({
        ...taskDto({
          status: 'completed',
          duration_ms: 61_000,
          usage: { input_tokens: 100, output_tokens: 200, cost: '0.35' },
          cost_amount: 35,
          result: '# 结论',
          started_at: '2026-11-28T09:01:00Z',
          finished_at: '2026-11-28T09:02:01Z',
        }),
        steps: [stepDto(), stepDto({ index: 2, type: 'tool', title: '搜索', status: 'running', duration_ms: null, input_summary: null, output_summary: null })],
      }),
    )
    const detail = await apiGetAgentTask('task-1')
    expect(detail.status).toBe('completed')
    expect(detail.durationMs).toBe(61_000)
    expect(detail.usage).toEqual({ inputTokens: 100, outputTokens: 200, cost: '0.35' })
    expect(detail.costAmount).toBe(35)
    expect(detail.steps).toHaveLength(2)
    expect(detail.steps[1]).toMatchObject({ index: 2, type: 'tool', status: 'running', durationMs: null })
  })

  it('步骤分页列表走 /steps', async () => {
    stub.on('GET', '/agent-tasks/task-1/steps', (call) => {
      const query = new URL(call.url, 'http://localhost').searchParams
      expect(query.get('page_size')).toBe('100')
      return envelope({ list: [stepDto()], total: 1, page: 1, page_size: 100 })
    })
    const result = await apiListAgentTaskSteps('task-1', { page: 1, pageSize: 100 })
    expect(result.list[0]).toMatchObject({ index: 1, inputSummary: '目标原文', outputSummary: '3 个子问题' })
  })
})

describe('创建任务', () => {
  it('必带 agent_id 与 goal；context 为空串不带；constraints 只带给定的时限', async () => {
    stub.on('POST', '/agent-tasks', () =>
      jsonResponse(envelope(taskDto({ status: 'queued' })), 201),
    )
    // 入参的去空白在视图层（buildCreateBody）完成，api 侧按契约透传
    const created = await apiCreateAgentTask({
      agentId: 'agent-1',
      goal: '调研并总结',
      context: '背景：A 项目',
      timeLimitMinutes: 120,
    })
    expect(created.status).toBe('queued')
    expect(stub.calls[0]!.body).toEqual({
      agent_id: 'agent-1',
      goal: '调研并总结',
      context: '背景：A 项目',
      constraints: { time_limit_minutes: 120 },
    })
  })

  it('费用上限（cost_limit，单位「分」）只在给值时进 constraints', async () => {
    stub.on('POST', '/agent-tasks', () => jsonResponse(envelope(taskDto()), 201))
    await apiCreateAgentTask({ agentId: 'agent-1', goal: '做它', costLimit: 500 })
    expect(stub.calls[0]!.body).toEqual({
      agent_id: 'agent-1',
      goal: '做它',
      constraints: { cost_limit: 500 },
    })

    await apiCreateAgentTask({ agentId: 'agent-1', goal: '做它', timeLimitMinutes: 60, costLimit: 1050 })
    expect(stub.calls[1]!.body).toEqual({
      agent_id: 'agent-1',
      goal: '做它',
      constraints: { time_limit_minutes: 60, cost_limit: 1050 },
    })
  })

  it('省略 context 与时限时不带相应字段（时限由服务端缺省 90）', async () => {
    stub.on('POST', '/agent-tasks', () => jsonResponse(envelope(taskDto()), 201))
    await apiCreateAgentTask({ agentId: 'agent-1', goal: '做它' })
    expect(stub.calls[0]!.body).toEqual({ agent_id: 'agent-1', goal: '做它' })
  })
})

describe('干预动作', () => {
  it('暂停：带 guidance 时请求体是 { guidance }，不带时无请求体', async () => {
    stub.on('POST', '/agent-tasks/task-1/pause', () => envelope(taskDto({ status: 'paused', pause_reason: 'user' })))
    const paused = await apiPauseAgentTask('task-1', { guidance: '先停一下' })
    expect(paused.status).toBe('paused')
    expect(stub.calls[0]!.body).toEqual({ guidance: '先停一下' })

    await apiPauseAgentTask('task-1')
    expect(stub.calls[1]!.body).toBeUndefined()
  })

  it('恢复：全空时无请求体', async () => {
    stub.on('POST', '/agent-tasks/task-1/resume', () => envelope(taskDto({ status: 'queued', pause_reason: null })))
    const resumed = await apiResumeAgentTask('task-1')
    expect(resumed.status).toBe('queued')
    expect(stub.calls[0]!.body).toBeUndefined()
  })

  it('恢复：guidance 追加指示；max_rounds 与 cost_limit（分）只在给值时携带', async () => {
    stub.on('POST', '/agent-tasks/task-1/resume', () => envelope(taskDto({ status: 'queued', pause_reason: null })))
    await apiResumeAgentTask('task-1', { guidance: '跳过第二步' })
    expect(stub.calls[0]!.body).toEqual({ guidance: '跳过第二步' })

    await apiResumeAgentTask('task-1', { maxRounds: 50 })
    expect(stub.calls[1]!.body).toEqual({ max_rounds: 50 })

    await apiResumeAgentTask('task-1', { costLimit: 1050 })
    expect(stub.calls[2]!.body).toEqual({ cost_limit: 1050 })

    await apiResumeAgentTask('task-1', { guidance: '继续', maxRounds: 30, costLimit: 500 })
    expect(stub.calls[3]!.body).toEqual({ guidance: '继续', max_rounds: 30, cost_limit: 500 })
  })

  it('取消：无请求体', async () => {
    stub.on('POST', '/agent-tasks/task-1/cancel', () => envelope(taskDto({ status: 'cancelled' })))
    const cancelled = await apiCancelAgentTask('task-1')
    expect(cancelled.status).toBe('cancelled')
    expect(stub.calls[0]!.body).toBeUndefined()
  })
})

describe('业务码透出', () => {
  it('422/14101 智能体不允许派发：message 与 code 都给到调用方', async () => {
    stub.on('POST', '/agent-tasks', () => jsonResponse(errorEnvelope(14101, '该智能体不允许派发子任务'), 422))
    await expect(apiCreateAgentTask({ agentId: 'agent-x', goal: '做它' })).rejects.toMatchObject({
      status: 422,
      code: '14101',
      message: '该智能体不允许派发子任务',
    })
  })

  it('429/14102 并发上限与 429/14105 每日上限', async () => {
    stub.on('POST', '/agent-tasks', () => jsonResponse(errorEnvelope(14102, '进行中的任务已达上限，请等已有任务完成后再试'), 429))
    await expect(apiCreateAgentTask({ agentId: 'agent-1', goal: '做它' })).rejects.toMatchObject({
      status: 429,
      code: '14102',
    })
  })

  it('409/14104 当前状态不允许该操作', async () => {
    stub.on('POST', '/agent-tasks/task-1/pause', () => jsonResponse(errorEnvelope(14104, '当前状态不允许该操作'), 409))
    await expect(apiPauseAgentTask('task-1')).rejects.toMatchObject({ status: 409, code: '14104' })
  })

  it('422/14100 参数不合法', async () => {
    stub.on('POST', '/agent-tasks', () => jsonResponse(errorEnvelope(14100, '请求参数不合法'), 422))
    await expect(apiCreateAgentTask({ agentId: 'agent-1', goal: '' })).rejects.toMatchObject({
      status: 422,
      code: '14100',
    })
  })
})

describe('状态枚举守卫', () => {
  it('AGENT_TASK_STATUSES 与契约一致，isAgentTaskStatus 识别合法值', () => {
    expect([...AGENT_TASK_STATUSES].sort()).toEqual(
      ['cancelled', 'completed', 'failed', 'paused', 'queued', 'running', 'timeout'].sort(),
    )
    expect(isAgentTaskStatus('running')).toBe(true)
    expect(isAgentTaskStatus('nope')).toBe(false)
    expect(isAgentTaskStatus(null)).toBe(false)
    expect(isAgentTaskStatus(undefined)).toBe(false)
  })
})

describe('删除终态任务', () => {
  it('DELETE /agent-tasks/{id}：204 无响应体', async () => {
    stub.on('DELETE', '/agent-tasks/task-1', () => new Response(null, { status: 204 }))
    await expect(apiDeleteAgentTask('task-1')).resolves.toBeUndefined()
    expect(stub.calls[0]!.method).toBe('DELETE')
    expect(stub.calls[0]!.url).toBe('/api/v1/agent-tasks/task-1')
    expect(stub.calls[0]!.body).toBeUndefined()
  })

  it('409/14104 任务尚未结束：message 与 code 透出', async () => {
    stub.on('DELETE', '/agent-tasks/task-1', () =>
      jsonResponse(errorEnvelope(14104, '任务尚未结束，请先取消再删除'), 409),
    )
    await expect(apiDeleteAgentTask('task-1')).rejects.toMatchObject({
      status: 409,
      code: '14104',
      message: '任务尚未结束，请先取消再删除',
    })
  })
})

describe('新字段映射与 progress 步骤（第二棒）', () => {
  it('任务映射带轮数 / 费用上限、步骤总数与汇报消息 ID', async () => {
    stub.on('GET', '/agent-tasks/task-1', () =>
      envelope({
        ...taskDto({
          constraints: { time_limit_minutes: 90, max_rounds: 20, cost_limit: 500 },
          steps_total: 7,
          report_status: 'reported',
          report_message_id: 'msg-report-1',
        }),
        steps: [],
      }),
    )
    const detail = await apiGetAgentTask('task-1')
    expect(detail.maxRounds).toBe(20)
    expect(detail.costLimit).toBe(500)
    expect(detail.stepsTotal).toBe(7)
    expect(detail.reportMessageId).toBe('msg-report-1')
  })

  it('constraints 未给上限时 maxRounds / costLimit 为 null，steps_total 缺省 0', async () => {
    stub.on('GET', '/agent-tasks/task-1', () =>
      envelope({ ...taskDto({ constraints: undefined }), steps: [] }),
    )
    const detail = await apiGetAgentTask('task-1')
    expect(detail.maxRounds).toBeNull()
    expect(detail.costLimit).toBeNull()
    expect(detail.stepsTotal).toBe(0)
  })

  it('mapAgentTaskProgressSteps：契约 TaskStep 形状映射为驼峰，坏条目丢弃', () => {
    const steps = mapAgentTaskProgressSteps([
      {
        index: 1,
        type: 'think',
        title: '拆解目标',
        input_summary: '目标原文',
        output_summary: '3 个子问题',
        status: 'done',
        duration_ms: 1200,
      },
      {
        index: 2,
        type: 'tool',
        title: '搜索价格',
        status: 'running',
        duration_ms: null,
      },
      // 坏条目：status 非法 / 缺 title / 非对象——整条丢弃
      { index: 3, type: 'tool', title: 'x', status: 'bogus' },
      { index: 4, type: 'tool', status: 'done' },
      'oops',
    ])
    expect(steps).toEqual([
      {
        index: 1,
        type: 'think',
        title: '拆解目标',
        inputSummary: '目标原文',
        outputSummary: '3 个子问题',
        status: 'done',
        durationMs: 1200,
      },
      {
        index: 2,
        type: 'tool',
        title: '搜索价格',
        inputSummary: null,
        outputSummary: null,
        status: 'running',
        durationMs: null,
      },
    ])
  })

  it('mapAgentTaskProgressSteps 与契约对齐：type 可省略（不丢弃条目），created_at 有就透传', () => {
    const steps = mapAgentTaskProgressSteps([
      // 契约 TaskStep.type 可省略：缺 type 不作为丢弃理由
      { index: 1, title: '无类型步骤', status: 'done', duration_ms: 5 },
      // type 非法同样透出 undefined（界面给兜底图标 / 文案）
      { index: 2, type: 'bogus', title: '非法类型', status: 'running', duration_ms: null },
      // 载荷若是 AgentTaskStep 形状（带 created_at），字段透传不丢
      {
        index: 3,
        type: 'tool',
        title: '带落库时间',
        status: 'done',
        duration_ms: 10,
        created_at: '2026-11-28T10:01:00Z',
      },
    ])
    expect(steps).toEqual([
      {
        index: 1,
        type: undefined,
        title: '无类型步骤',
        inputSummary: null,
        outputSummary: null,
        status: 'done',
        durationMs: 5,
        createdAt: undefined,
      },
      {
        index: 2,
        type: undefined,
        title: '非法类型',
        inputSummary: null,
        outputSummary: null,
        status: 'running',
        durationMs: null,
        createdAt: undefined,
      },
      {
        index: 3,
        type: 'tool',
        title: '带落库时间',
        inputSummary: null,
        outputSummary: null,
        status: 'done',
        durationMs: 10,
        createdAt: '2026-11-28T10:01:00Z',
      },
    ])
  })

  it('mapAgentTaskProgressSteps：steps 缺失或不是数组返回空列表', () => {
    expect(mapAgentTaskProgressSteps(undefined)).toEqual([])
    expect(mapAgentTaskProgressSteps(null)).toEqual([])
    expect(mapAgentTaskProgressSteps('nope')).toEqual([])
    expect(mapAgentTaskProgressSteps({})).toEqual([])
  })
})
