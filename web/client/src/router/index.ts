import { createRouter, createWebHistory, type RouteLocationNormalizedLoaded } from 'vue-router'
import { toast } from 'vue-sonner'
import { i18n } from '@/locales'
import { apiGetMainConversation } from '@/api/conversations'
import { useAuthStore } from '@/stores/auth'
import { useConversationsStore } from '@/stores/conversations'

/**
 * 路由表。/、/new 与 /c/:id 共用 AppLayout 布局壳；
 * /design 仅供开发期检查设计系统，不进布局壳。
 */
const router = createRouter({
  history: createWebHistory(),
  scrollBehavior: () => ({ top: 0 }),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: () => import('@/views/LoginView.vue'),
      meta: { public: true },
    },
    {
      // 邀请制：首次登录强制设置新密码（整页，不在布局壳内、不显示导航）
      path: '/first-password',
      name: 'first-password',
      component: () => import('@/views/ForceChangePasswordView.vue'),
      meta: { requiresAuth: true },
    },
    {
      // 公开分享页（B11）：不需要登录的整页，在布局壳之外；已登录访问也不跳转
      path: '/share/:token',
      name: 'share',
      component: () => import('@/views/ShareView.vue'),
      meta: { public: true },
    },
    // 设计系统检查页只在开发模式注册
    ...(import.meta.env.DEV
      ? [
          {
            path: '/design',
            name: 'design',
            component: () => import('@/views/DesignView.vue'),
            meta: { public: true },
          },
        ]
      : []),
    {
      path: '/',
      component: () => import('@/layouts/AppLayout.vue'),
      meta: { requiresAuth: true },
      children: [
        {
          // 登录后的默认落点（与安卓端一致）：/ 不再渲染启动页，直接进主对话——
          // store 已有主对话 ID（侧栏列表/同步事件见过 is_main）就复用，没有才调
          // 取或建接口；失败（网络错误等）退回 /new 启动页兜底，不白屏也不成环
          // （/new 自身无守卫）。组件仅是理论上的兜底渲染，正常总会被重定向带走
          path: '',
          name: 'home',
          component: () => import('@/views/HomeView.vue'),
          beforeEnter: async () => {
            const conversations = useConversationsStore()
            if (conversations.mainConversationId) {
              return { name: 'conversation', params: { id: conversations.mainConversationId } }
            }
            try {
              const conversation = await apiGetMainConversation()
              // 与侧栏固定入口同口径记下 ID：下次进 / 不再重复发请求
              conversations.mainConversationId = conversation.id
              return { name: 'conversation', params: { id: conversation.id } }
            } catch {
              return { name: 'new-chat' }
            }
          },
        },
        {
          // 启动页（原 /）：主对话卡片 + 内置/我的智能体卡片；侧栏「新对话」入口到这里
          path: 'new',
          name: 'new-chat',
          component: () => import('@/views/HomeView.vue'),
        },
        {
          path: 'c/:id',
          name: 'conversation',
          component: () => import('@/views/ConversationView.vue'),
        },
        {
          path: 'agents',
          name: 'agents',
          component: () => import('@/views/AgentsView.vue'),
        },
        {
          path: 'agents/new',
          name: 'agent-new',
          component: () => import('@/views/AgentEditView.vue'),
        },
        {
          path: 'agents/:id',
          name: 'agent-detail',
          component: () => import('@/views/AgentEditView.vue'),
        },
        {
          // 自定义工具管理（F8）
          path: 'tools',
          name: 'tools',
          component: () => import('@/views/ToolsView.vue'),
        },
        {
          // MCP 服务器管理（F9）
          path: 'mcp',
          name: 'mcp',
          component: () => import('@/views/McpView.vue'),
        },
        {
          // 自动化（H1–H4）：定时任务、动作编排、运行记录、Webhook 触发
          path: 'automations',
          name: 'automations',
          component: () => import('@/views/AutomationsView.vue'),
        },
        {
          // 自主任务（T3）：下达目标 → 子 agent 后台执行；列表 / 新建 / 干预
          path: 'tasks',
          name: 'agent-tasks',
          component: () => import('@/views/AgentTasksView.vue'),
        },
        {
          // 任务详情：步骤时间线、结果、用量与干预
          path: 'tasks/:taskId',
          name: 'agent-task-detail',
          component: () => import('@/views/AgentTaskDetailView.vue'),
        },
        {
          // 长期记忆管理（E 节）
          path: 'memory',
          name: 'memory',
          component: () => import('@/views/MemoryView.vue'),
        },
        {
          // 待办清单（H5）：筛选、一句话解析、增删改查、完成/重开/延后
          path: 'todos',
          name: 'todos',
          component: () => import('@/views/TodosView.vue'),
        },
        {
          // 统一收件箱（M4）：提醒 / 待确认 / 自动化结果的分类页签、
          // 状态筛选与动作；角标数据源见 stores/inbox.ts
          path: 'inbox',
          name: 'inbox',
          component: () => import('@/views/InboxView.vue'),
        },
        {
          // 通知中心（N7 / T1）：列表、已读、清空；角标在顶栏铃铛上
          path: 'notifications',
          name: 'notifications',
          component: () => import('@/views/NotificationsView.vue'),
        },
        {
          // 记账（P1–P4 / F7 预算）：一句话解析记一笔、流水、月度统计与预算
          path: 'finance',
          name: 'finance',
          component: () => import('@/views/FinanceView.vue'),
        },
        {
          // 口述速记：列表与录制（V1–V3）
          path: 'voice-notes',
          name: 'voice-notes',
          component: () => import('@/views/VoiceNotesView.vue'),
        },
        {
          // 笔记（M4）：标签筛选、搜索、新建/编辑/删除；从回答存笔记的落点
          path: 'notes',
          name: 'notes',
          component: () => import('@/views/NotesView.vue'),
        },
        {
          // 速记详情：独立路由，可从命令面板直达、刷新不丢位置
          path: 'voice-notes/:noteId',
          name: 'voice-note-detail',
          component: () => import('@/views/VoiceNotesView.vue'),
        },
        {
          // 知识库列表（M2A）
          path: 'knowledge',
          name: 'knowledge',
          component: () => import('@/views/knowledge/KnowledgeListView.vue'),
        },
        {
          // 知识库详情：文档 / 检索测试 / 分块预览 / 设置
          path: 'knowledge/:kbId',
          name: 'knowledge-detail',
          component: () => import('@/views/knowledge/KnowledgeDetailView.vue'),
        },
        {
          // 用量统计（J1）
          path: 'stats',
          name: 'stats',
          component: () => import('@/views/StatsView.vue'),
        },
        {
          // 邀请制：用户管理（仅管理员）
          path: 'admin/users',
          name: 'admin-users',
          component: () => import('@/views/AdminUsersView.vue'),
          meta: { admin: true },
        },
        {
          // 系统设置（仅管理员）：登录页公告
          path: 'admin/settings',
          name: 'admin-settings',
          component: () => import('@/views/AdminSettingsView.vue'),
          meta: { admin: true },
        },
        {
          // 运行监控（仅管理员）：服务健康、Worker 心跳、队列积压、对话生成与最近失败
          path: 'admin/monitor',
          name: 'admin-monitor',
          component: () => import('@/views/AdminMonitorView.vue'),
          meta: { admin: true },
        },
        {
          path: 'settings',
          component: () => import('@/views/settings/SettingsLayoutView.vue'),
          children: [
            { path: '', redirect: { name: 'settings-account' } },
            {
              path: 'account',
              name: 'settings-account',
              component: () => import('@/views/settings/AccountSettingsView.vue'),
              // meta.title 是文案键：顶栏据此显示页面名（见 TopBar.pageTitle）
              meta: { title: 'settings.nav.account' },
            },
            {
              path: 'chat',
              name: 'settings-chat',
              component: () => import('@/views/settings/ChatSettingsView.vue'),
              meta: { title: 'settings.nav.chat' },
            },
            {
              path: 'data',
              name: 'settings-data',
              component: () => import('@/views/settings/AccountDataSettingsView.vue'),
              meta: { title: 'settings.nav.data' },
            },
            {
              path: 'providers',
              name: 'settings-providers',
              component: () => import('@/views/settings/ProvidersSettingsView.vue'),
              meta: { title: 'settings.nav.providers' },
            },
            {
              path: 'appearance',
              name: 'settings-appearance',
              component: () => import('@/views/settings/AppearanceSettingsView.vue'),
              meta: { title: 'settings.nav.appearance' },
            },
          ],
        },
      ],
    },
    {
      path: '/:pathMatch(.*)*',
      name: 'not-found',
      component: () => import('@/views/NotFoundView.vue'),
      meta: { public: true },
    },
  ],
})

router.beforeEach(async (to) => {
  const auth = useAuthStore()
  // 启动流程：先按刷新令牌恢复登录态，再判断目标页的权限。
  // 把 to 传进去：首次导航期间 currentRoute 还没解析完，公开页判定以目标路由为准
  await auth.bootstrap(to)

  if (to.matched.some((r) => r.meta.requiresAuth) && !auth.isAuthenticated) {
    // 只有确认游客（令牌失效/无令牌）才送回登录页；
    // 启动中或重连中（令牌还在、服务器暂时不可达）放行，由布局壳
    // 显示整屏加载/重连界面，避免闪一下登录页或误清登录态
    if (auth.status === 'guest') {
      return { name: 'login', query: to.fullPath === '/' ? {} : { redirect: to.fullPath } }
    }
  }
  // 邀请制：必须先设置新密码时只能停留在改密页。
  // 判定不能嵌在「未登录」分支里：直接登录成功后 isAuthenticated 已为真，
  // 嵌在里面拦不住这条路径，用户会先闪进首页、白发请求等 403 才被钩子带走
  if (
    to.matched.some((r) => r.meta.requiresAuth) &&
    auth.isAuthenticated &&
    auth.mustChangePassword &&
    to.name !== 'first-password'
  ) {
    return { name: 'first-password', query: { redirect: to.fullPath } }
  }
  // 管理员页面仅 admin 可入；静默送回会让人摸不着头脑，给一条说明。
  // home 的 beforeEnter 会继续把人送到主对话（取不到才落启动页）
  if (to.matched.some((r) => r.meta.admin) && auth.user?.role !== 'admin') {
    toast.error(i18n.global.t('nav.adminOnly'))
    return { name: 'home' }
  }
  // 已登录访问登录页时回到首页（/ 会解析到主对话；改密优先级更高）
  if (auth.isAuthenticated && !auth.mustChangePassword && to.name === 'login') {
    return { path: '/' }
  }
})

/**
 * 不需要登录的路由（分享页、登录页等 meta.public 页）：启动流程在这些页面上
 * 不强制把用户带走去改密/登录——公开页是给访客看的，打断等于把链接内容藏起来。
 * 尚未匹配任何记录（首次导航完成前的起始位置）按非公开处理：保守地保持原行为。
 */
export function isPublicRoute(route: RouteLocationNormalizedLoaded): boolean {
  return route.matched.length > 0 && !route.matched.some((r) => r.meta.requiresAuth)
}

export default router
