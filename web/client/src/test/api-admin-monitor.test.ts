import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { apiGetAdminMonitor } from '@/api/adminMonitor'
import { ApiError } from '@/api/client'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'

/**
 * 运行监控接口：请求 GET /api/v1/admin/monitor 并原样解包 data（快照为只读
 * 展示数据，snake_case 透传）；非 2xx 以 ApiError 抛出（403 非管理员 / 500）。
 */

const SNAPSHOT = {
  collected_at: '2026-11-28T10:00:00+08:00',
  version: 'dev',
  services: {
    status: 'ok',
    error: null,
    items: [{ name: 'database', healthy: true, latency_ms: 3, message: '' }],
  },
  worker: {
    status: 'ok',
    error: null,
    stale_after_s: 30,
    instances: [
      {
        instance_id: 'w-1',
        hostname: 'dev-box',
        pid: 1234,
        started_at: '2026-11-28T08:00:00+08:00',
        last_heartbeat_at: '2026-11-28T09:59:50+08:00',
        version: 'dev',
      },
    ],
  },
  queues: {
    status: 'ok',
    error: null,
    items: [
      {
        name: 'agentmate.title',
        messages_ready: 0,
        consumers: 1,
        retry: 0,
        dead: 0,
        missing: false,
        error: null,
      },
    ],
  },
  generations: {
    status: 'ok',
    in_flight: 2,
    oldest_started_at: '2026-11-28T09:58:00+08:00',
    scope: 'instance',
  },
  recent_failures: { status: 'ok', error: null, window_hours: 24, items: [] },
}

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
})

afterEach(() => {
  stub.restore()
})

describe('运行监控接口与契约对照', () => {
  it('GET /api/v1/admin/monitor 并解包 data：快照字段原样透传', async () => {
    stub.on('GET', '/admin/monitor', () => envelope(SNAPSHOT))
    const data = await apiGetAdminMonitor()
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/admin/monitor', method: 'GET' })
    expect(data).toEqual(SNAPSHOT)
    expect(data.services.items[0]?.latency_ms).toBe(3)
    expect(data.worker.instances[0]?.last_heartbeat_at).toBe('2026-11-28T09:59:50+08:00')
  })

  it('非管理员（403/11111）以 ApiError 抛出，message 可直接展示', async () => {
    stub.on('GET', '/admin/monitor', () =>
      jsonResponse(errorEnvelope(11111, '需要管理员权限'), 403),
    )
    const error = await apiGetAdminMonitor().catch((e: unknown) => e)
    expect(error).toBeInstanceOf(ApiError)
    expect(error).toMatchObject({ status: 403, code: '11111', message: '需要管理员权限' })
  })

  it('服务端错误（500）以 ApiError 抛出', async () => {
    stub.on('GET', '/admin/monitor', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用'), 500),
    )
    const error = await apiGetAdminMonitor().catch((e: unknown) => e)
    expect(error).toBeInstanceOf(ApiError)
    expect(error).toMatchObject({ status: 500, message: '服务暂时不可用' })
  })
})
