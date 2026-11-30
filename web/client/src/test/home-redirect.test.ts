import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia, type Pinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { defineComponent, h } from 'vue'
import { RouterView } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import router from '@/router'
import { useAuthStore } from '@/stores/auth'
import { useConversationsStore } from '@/stores/conversations'

/**
 * 首页落点（登录后直达主对话，与安卓端一致）：
 * - / 不再渲染启动页：路由守卫取或建主对话后重定向到 /c/<id>；
 * - store 已有主对话 ID（侧栏列表 / 同步事件见过 is_main）时复用，不发请求；
 * - 取不到（网络错误等）退回 /new 启动页，不白屏、不成环；
 * - 未登录访问 / 仍去登录页，登录后进入主对话；
 * - 启动页挪到 /new，渲染原首页内容（主对话卡片 + 智能体卡片）。
 *
 * 布局壳换成只透传 RouterView 的桩：这里验证的是路由行为，不拉侧栏 /
 * 顶栏 / 同步通道；视图懒加载先预热（测试环境首次动态 import 可能悬挂，
 * 与 invite.test.ts 同款处理）。
 */
vi.mock('@/layouts/AppLayout.vue', async () => {
  const { defineComponent: define, h: hh } = await import('vue')
  const { RouterView: View } = await import('vue-router')
  return {
    default: define({
      name: 'AppLayoutPassthrough',
      setup: () => () => hh(View),
    }),
  }
})

let stub: FetchStub
let pinia: Pinia
const wrappers: VueWrapper[] = []

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

/** 只渲染顶层 RouterView 的宿主：让 /new 真正把启动页渲染出来 */
const Host = defineComponent({
  name: 'RouterHost',
  setup: () => () => h(RouterView),
})

/** 挂渲染宿主：与路由守卫共用同一份 pinia（守卫经 active pinia 取 store） */
function mountHost(): VueWrapper {
  const wrapper = mount(Host, { global: { plugins: [pinia, i18n, router] } })
  wrappers.push(wrapper)
  return wrapper
}

function mainConversationDto(id = 'main-1') {
  return {
    id,
    agent_id: 'agent-1',
    agent: {
      id: 'agent-1',
      name: '通用助手',
      avatar_file_id: null,
      avatar_url: null,
      theme_color: null,
    },
    title: '主对话',
    pinned: false,
    archived: false,
    is_main: true,
    folder_id: null,
    variables: {},
    memory_enabled: true,
    last_message_at: null,
    rolling_summary_state: { has_summary: false, summarized_message_count: 0 },
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

function userDto() {
  return {
    id: 'u-1',
    email: 'u@example.com',
    nickname: '小明',
    avatar_file_id: null,
    role: 'user',
    status: 'active',
    must_change_password: false,
    created_at: '2026-01-01T00:00:00Z',
  }
}

/** 已登录：走真实的「Cookie 刷新令牌恢复登录态」启动路径 */
function stubAuthedSession() {
  localStorage.setItem('am.session', '1')
  stub.on('POST', '/auth/token/refresh', () =>
    envelope({
      access_token: 'access-1',
      refresh_token: null,
      token_type: 'Bearer',
      access_token_expires_in: 7200,
      refresh_token_expires_in: 2592000,
    }),
  )
  stub.on('GET', '/users/me', () => envelope(userDto()))
}

function stubMainConversation(id = 'main-1') {
  stub.on('GET', '/conversations/main', () => envelope(mainConversationDto(id)))
}

function stubEmptyAgents() {
  stub.on('GET', '/agents', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
}

beforeEach(async () => {
  document.body.innerHTML = ''
  stub = installFetchStub()
  localStorage.clear()
  pinia = createPinia()
  setActivePinia(pinia)
  // 预热懒加载视图：重定向目标路由的组件在导航确认前就要加载
  await Promise.all([import('@/views/HomeView.vue'), import('@/views/ConversationView.vue')])
})

afterEach(() => {
  for (const wrapper of wrappers.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  stub.restore()
})

describe('登录态打开 /', () => {
  it('取或建主对话后重定向到 /c/<主对话 id>，并记入 store 供下次复用', async () => {
    stubAuthedSession()
    stubMainConversation()

    await router.push('/')

    expect(router.currentRoute.value.name).toBe('conversation')
    expect(router.currentRoute.value.fullPath).toBe('/c/main-1')
    expect(stub.calls.filter((call) => call.url.endsWith('/conversations/main'))).toHaveLength(1)
    expect(useConversationsStore().mainConversationId).toBe('main-1')
  })

  it('store 已有主对话 ID 时直接复用，不再发取或建请求', async () => {
    stubAuthedSession()
    stubMainConversation()
    useConversationsStore().mainConversationId = 'cached-9'

    await router.push('/')

    expect(router.currentRoute.value.fullPath).toBe('/c/cached-9')
    expect(stub.calls.some((call) => call.url.endsWith('/conversations/main'))).toBe(false)
  })

  it('取主对话失败退回 /new 启动页：正常渲染不白屏', async () => {
    stubAuthedSession()
    stub.on('GET', '/conversations/main', () =>
      jsonResponse(errorEnvelope(50000, '服务开小差了'), 500),
    )
    stubEmptyAgents()

    await router.push('/')
    expect(router.currentRoute.value.name).toBe('new-chat')

    // 落点渲染出启动页（问候语 + 主对话卡片），而不是空白
    const wrapper = mountHost()
    await flushPromises()
    expect(wrapper.text()).toContain('今天要做点什么？')
    expect(wrapper.find('[data-testid="home-main-conversation"]').exists()).toBe(true)
  })
})

describe('未登录打开 /', () => {
  it('先去登录页（不带 redirect）；登录后进入主对话', async () => {
    stub.on('POST', '/auth/login', () =>
      envelope({
        token: {
          access_token: 'access-1',
          refresh_token: null,
          token_type: 'Bearer',
          access_token_expires_in: 7200,
          refresh_token_expires_in: 2592000,
        },
        user: userDto(),
      }),
    )
    stubMainConversation()

    await router.push('/')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('login')
    expect(router.currentRoute.value.query.redirect).toBeUndefined()

    // 与登录页同一动作：store.login 成功后回 /
    await useAuthStore().login({
      email: 'u@example.com',
      password: 'password-8',
      deviceName: 'vitest',
      platform: 'web',
    })
    await router.replace('/')
    await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe('/c/main-1')
  })

  it('未登录访问其他受保护页仍带 redirect（原回跳语义不变）', async () => {
    await router.push('/agents')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('login')
    expect(router.currentRoute.value.query.redirect).toBe('/agents')
  })
})

describe('启动页 /new', () => {
  it('直接访问 /new 渲染启动页：问候语、主对话卡片与智能体空态', async () => {
    stubAuthedSession()
    stubEmptyAgents()

    await router.push('/new')
    const wrapper = mountHost()
    await flushPromises()

    expect(router.currentRoute.value.name).toBe('new-chat')
    expect(wrapper.text()).toContain('今天要做点什么？')
    expect(wrapper.find('[data-testid="home-main-conversation"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('还没有可用的智能体')
  })

  it('启动页「主对话」卡片仍能取或建主对话并进入', async () => {
    stubAuthedSession()
    stubMainConversation()
    stubEmptyAgents()

    await router.push('/new')
    const wrapper = mountHost()
    await flushPromises()

    await wrapper.find('[data-testid="home-main-conversation"]').trigger('click')
    await flushPromises()

    expect(stub.calls.some((call) => call.url.endsWith('/conversations/main'))).toBe(true)
    expect(router.currentRoute.value.fullPath).toBe('/c/main-1')
  })
})
