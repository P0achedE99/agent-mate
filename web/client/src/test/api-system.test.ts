import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { apiGetAdminSettings, apiGetSystemNotice, apiUpdateAdminSettings } from '@/api/system'
import { envelope, installFetchStub, type FetchStub } from './helpers'

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
})

afterEach(() => {
  stub.restore()
})

describe('系统设置接口与契约对照', () => {
  it('读取：GET /admin/settings，映射为驼峰视图模型', async () => {
    stub.on('GET', '/admin/settings', () =>
      envelope({
        login_notice: '系统将于周日晚间升级',
      }),
    )
    const settings = await apiGetAdminSettings()
    expect(stub.calls[0].url).toBe('/api/v1/admin/settings')
    expect(settings).toEqual({
      loginNotice: '系统将于周日晚间升级',
    })
  })

  it('保存：PUT /admin/settings，载荷是 snake_case 的 login_notice', async () => {
    stub.on('PUT', '/admin/settings', () => envelope({ login_notice: '' }))
    const saved = await apiUpdateAdminSettings({ loginNotice: '' })
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/admin/settings', method: 'PUT' })
    expect(stub.calls[0].body).toEqual({ login_notice: '' })
    expect(saved.loginNotice).toBe('')
  })

  it('登录页公告：公开接口不带登录令牌，返回 login_notice 文本', async () => {
    stub.on('GET', '/system/notice', () => envelope({ login_notice: '维护通知' }))
    const notice = await apiGetSystemNotice()
    expect(stub.calls[0].url).toBe('/api/v1/system/notice')
    // 公开（anonymous）请求：不携带 Authorization 头，登录页用户也没有令牌可带
    expect(stub.calls[0].headers.Authorization).toBeUndefined()
    expect(notice).toBe('维护通知')
  })
})
