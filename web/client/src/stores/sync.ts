/**
 * 同步通道（第 5 节）：登录后订阅 /api/v1/events，登出关闭。
 *
 * - conversation.updated → 会话列表 store 原位更新（标题、置顶、归档、文件夹、智能体）；
 * - message.created → 通知当前会话视图插入消息（其他设备的消息）；
 * - message.appended → 系统追加的主动消息（到期提醒等）：刷新会话列表的
 *   最后一条时间、通知当前会话视图插入；在其他页面时弹带「查看」的轻提示，
 *   提醒消息在页面不可见时再发一条系统通知（无权限/不支持静默跳过）；
 * - message.updated → 服务端整条更新了一条已有消息（生图/生视频完成后把
 *   文件挂回消息等）：刷新会话列表新鲜度并通知订阅者整条替换（契约尚未
 *   进 openapi.yaml，按预计形状 { conversation_id, message } 防御性处理）；
 * - knowledge_document.updated → 通知知识库详情页原地更新文档进度行；
 * - notification.received → 未读角标 +1 并通知通知页插入列表顶部；
 * - automation.completed → 通知自动化页更新卡片最近一次运行并重载运行记录；
 * - agent_task.progress → 通知自主任务页与任务卡片刷新对应任务（载荷带
 *   任务 ID、状态与全量步骤，整页替换渲染；其余字段轮询 / 详情接口兜底）；
 * - agent.updated → 智能体形象（头像 / 主题色）变更（AI 生成头像的后台任务
 *   完成时触发）：通知订阅页面重新拉取该智能体，刷新头像与主题色；
 * - device.revoked → 服务端按用户广播、载荷带被下线设备的 ID：被下线的是本机
 *   （或兜底判定无法排除）才提示、关通道并回登录页；是其它设备只刷新设备列表；
 * - 其余用不到的事件（ping）不做界面，直接忽略。
 *
 * 消息订阅放模块级注册表：Set 不适合放进响应式 state，生命周期与会话视图一致。
 */
import { defineStore } from 'pinia'
import { toast } from 'vue-sonner'
import {
  createSyncChannel,
  type SyncChannel,
  type SyncConnectionState,
  type SyncStreamEvent,
} from '@/api/sync'
import { mapMessage, type ChatMessage } from '@/api/conversations'
import { mapKnowledgeDocument, type KnowledgeDocument } from '@/api/knowledge'
import { mapNotification, type NotificationItem } from '@/api/notifications'
import type { AutomationCompletedEvent } from '@/api/automations'
import {
  isAgentTaskStatus,
  mapAgentTaskProgressSteps,
  type AgentTaskStatus,
  type AgentTaskStepItem,
} from '@/api/agentTasks'
import { apiListDevices } from '@/api/auth'
import { getCurrentDeviceId } from '@/api/client'
import { useConversationsStore } from './conversations'
import { useNotificationsStore } from './notifications'
import { useInboxStore } from './inbox'
import { useAuthStore } from './auth'
import { i18n } from '@/locales'
import router from '@/router'

type MessageHandler = (message: ChatMessage) => void
type KnowledgeDocHandler = (document: KnowledgeDocument) => void
type NotificationHandler = (notification: NotificationItem) => void
type AutomationCompletedHandler = (event: AutomationCompletedEvent) => void

/**
 * 子 agent 任务进度事件（agent_task.progress）的载荷：任务 ID + 最新状态 +
 * 全量步骤（契约 TaskUpdateEventData：步骤是整页替换渲染，不是增量追加）。
 * steps 经防御性映射，形状不对的条目已丢弃。
 */
export interface AgentTaskProgressEvent {
  taskId: string
  status: AgentTaskStatus
  steps: AgentTaskStepItem[]
}

type AgentTaskProgressHandler = (event: AgentTaskProgressEvent) => void

/** 智能体形象变更（agent.updated）：只透出智能体 ID，内容由订阅方自行拉取 */
type AgentUpdatedHandler = (agentId: string) => void

/**
 * message.updated 事件（生成结果回挂：附件可能后到）。形状来自契约生成物
 * schema.d.ts 的 SyncEventMessageUpdated，与 SyncStreamEvent 联合同一来源；
 * dispatch 时仍对 data 做防御性校验，形状不对（旧后端/脏数据）就忽略。
 */
export type SyncEventMessageUpdated = Extract<SyncStreamEvent, { event: 'message.updated' }>

/** 模块级订阅表；会话视图挂载时注册、卸载时退订 */
const messageHandlers = new Set<MessageHandler>()

/** 知识库文档进度订阅表；知识库详情页挂载时注册、卸载时退订 */
const knowledgeDocHandlers = new Set<KnowledgeDocHandler>()

/** 通知推送订阅表；通知中心页挂载时注册、卸载时退订 */
const notificationHandlers = new Set<NotificationHandler>()

/** 自动化运行结束订阅表；自动化页挂载时注册、卸载时退订 */
const automationCompletedHandlers = new Set<AutomationCompletedHandler>()

/** 子 agent 任务进度订阅表；自主任务页挂载时注册、卸载时退订 */
const agentTaskProgressHandlers = new Set<AgentTaskProgressHandler>()

/** 智能体形象变更订阅表；智能体列表 / 首页 / 编辑页 / 对话页挂载时注册、卸载时退订 */
const agentUpdatedHandlers = new Set<AgentUpdatedHandler>()

/** 订阅「其他设备的新消息」；返回取消订阅函数 */
export function onSyncMessageCreated(handler: MessageHandler): () => void {
  messageHandlers.add(handler)
  return () => messageHandlers.delete(handler)
}

/** 「其它设备被下线」的载荷：被下线的设备 ID（不是本机，仅用于刷新设备列表） */
type DeviceRevokedHandler = (deviceId: string) => void

/** 其它设备被下线订阅表；设置页的「登录设备」卡片挂载时注册、卸载时退订 */
const deviceRevokedHandlers = new Set<DeviceRevokedHandler>()

/** 订阅「其它设备被下线」（本机不受影响，只刷新设备列表）；返回取消订阅函数 */
export function onSyncDeviceRevoked(handler: DeviceRevokedHandler): () => void {
  deviceRevokedHandlers.add(handler)
  return () => deviceRevokedHandlers.delete(handler)
}

/** 系统主动消息（message.appended）订阅表；会话视图挂载时注册、卸载时退订 */
const appendedHandlers = new Set<MessageHandler>()

/** 订阅「系统追加的主动消息」（message.appended）；返回取消订阅函数 */
export function onSyncMessageAppended(handler: MessageHandler): () => void {
  appendedHandlers.add(handler)
  return () => appendedHandlers.delete(handler)
}

/** 消息整条更新（message.updated）订阅表；会话视图挂载时注册、卸载时退订 */
const updatedHandlers = new Set<MessageHandler>()

/** 订阅「服务端整条更新了一条已有消息」（附件后到等）；返回取消订阅函数 */
export function onSyncMessageUpdated(handler: MessageHandler): () => void {
  updatedHandlers.add(handler)
  return () => updatedHandlers.delete(handler)
}

/** 是否正停留在该会话的对话页：正在看 → 只插消息流，不弹应用内提示 */
function isViewingConversation(conversationId: string): boolean {
  const current = router.currentRoute.value
  return current.name === 'conversation' && String(current.params.id ?? '') === conversationId
}

/**
 * 页面不可见时的系统通知（仅 origin=reminder 的主动消息）：浏览器不支持或
 * 没有授权（permission !== 'granted'）时静默跳过——这里绝不弹权限申请，
 * 授权入口留给设置页以后做。
 */
function notifyReminderSystem(message: ChatMessage): void {
  if (document.visibilityState === 'visible') return
  if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return
  const title =
    message.card?.type === 'reminder' && message.card.title
      ? message.card.title
      : i18n.global.t('sync.notificationTitle')
  try {
    new Notification(title, { body: message.content, tag: message.id })
  } catch {
    /* 个别环境构造通知即抛（无 SW 注册等）：静默降级为不打扰 */
  }
}

/** 订阅知识库文档处理进度（knowledge_document.updated）；返回取消订阅函数 */
export function onSyncKnowledgeDocumentUpdated(handler: KnowledgeDocHandler): () => void {
  knowledgeDocHandlers.add(handler)
  return () => knowledgeDocHandlers.delete(handler)
}

/** 订阅新通知推送（notification.received）；返回取消订阅函数 */
export function onSyncNotificationReceived(handler: NotificationHandler): () => void {
  notificationHandlers.add(handler)
  return () => notificationHandlers.delete(handler)
}

/** 订阅自动化运行结束（automation.completed）；返回取消订阅函数 */
export function onSyncAutomationCompleted(handler: AutomationCompletedHandler): () => void {
  automationCompletedHandlers.add(handler)
  return () => automationCompletedHandlers.delete(handler)
}

/** 订阅子 agent 任务进度（agent_task.progress）；返回取消订阅函数 */
export function onSyncAgentTaskProgress(handler: AgentTaskProgressHandler): () => void {
  agentTaskProgressHandlers.add(handler)
  return () => agentTaskProgressHandlers.delete(handler)
}

/** 订阅智能体形象变更（agent.updated，生成头像换上等）；返回取消订阅函数 */
export function onSyncAgentUpdated(handler: AgentUpdatedHandler): () => void {
  agentUpdatedHandlers.add(handler)
  return () => agentUpdatedHandlers.delete(handler)
}

export const useSyncStore = defineStore('sync', {
  state: () => ({
    channel: null as SyncChannel | null,
    state: 'idle' as SyncConnectionState,
    /** 已通知过的消息 ID，防重复插入 */
    seenMessageIds: new Set<string>(),
    /** 已处理过的通知 ID，防服务端补发重复事件时角标虚增 */
    seenNotificationIds: new Set<string>(),
    /** 已处理过的运行 ID，防服务端补发重复的完成事件时重复刷新 */
    seenAutomationRunIds: new Set<string>(),
    /** 进入 connecting 前的稳定状态：open 后据此识别「断线重连成功」 */
    reconnectFrom: null as SyncConnectionState | null,
  }),

  actions: {
    /** 登录后调用；重复调用安全（幂等） */
    ensureStarted() {
      // 待改密用户只能停留在改密页（几乎所有接口都会 403/11109），
      // 通道连上也只是反复打 403，等改密完成由布局壳重新拉起
      if (useAuthStore().mustChangePassword) return
      if (this.channel) return
      const channel = createSyncChannel({
        onStateChange: (state) => this.onChannelStateChange(state),
        onEvent: (event) => this.handleEvent(event),
      })
      this.channel = channel
      channel.start()
    },

    /**
     * 通道状态迁移：记录状态；从断线态（waiting/closed）重连成功时主动
     * 校准一次角标——服务端会在重连后补发离线期间的事件，只靠逐条 +1
     * 可能与真实口径有出入。尽力而为：失败只放弃本次对账，不打扰用户。
     */
    onChannelStateChange(state: SyncConnectionState) {
      const previous = this.state
      this.state = state
      if (state === 'connecting') {
        // 首次连接与重连都走 connecting：记住它前面的稳定状态供 open 时判断
        if (previous !== 'connecting') this.reconnectFrom = previous
        return
      }
      if (state === 'open') {
        const from = this.reconnectFrom
        this.reconnectFrom = null
        if (from === 'waiting' || from === 'closed') {
          const notifications = useNotificationsStore()
          // 随后的重连快照已包含离线期间的通知，服务端按 Last-Event-ID 补发的
          // 又是同一批：记下重连时刻，补发（created_at 不晚于它）只进列表、
          // 不进角标账本，否则角标会「快照 + k」虚高
          notifications.beginReplayCutoff(new Date().toISOString())
          // 校准尽力而为；失败留一条日志便于排障（不打扰用户，等下次校准）
          void notifications.refresh().catch((error) => {
            console.warn('[sync] 重连后的角标校准失败，等待下次校准', error)
          })
          // 收件箱摘要（侧栏与铃铛共用）也按服务端口径校准一次
          void useInboxStore()
            .refresh()
            .catch((error) => {
              console.warn('[sync] 重连后的收件箱摘要校准失败，等待下次校准', error)
            })
        }
      }
    },

    /** 登出或设备被吊销时关闭 */
    stop() {
      this.channel?.close()
      this.channel = null
      this.state = 'idle'
      this.seenMessageIds = new Set()
      this.seenNotificationIds = new Set()
      this.seenAutomationRunIds = new Set()
      this.reconnectFrom = null
      // 角标随登录态走：换账号后不得带着上一个账号的未读数
      useNotificationsStore().reset()
      useInboxStore().reset()
    },

    handleEvent(event: SyncStreamEvent) {
      // 外层异常隔离：任何一种事件处理抛出异常都不能冒泡到连接层，
      // 否则整条同步连接会被判为故障而断开重连；记日志后继续处理后续事件
      try {
        this.dispatch(event)
      } catch (error) {
        // 不限开发模式：生产上排障也需要这条痕迹（只记事件名，不落数据正文）
        console.warn(`[sync] 事件 ${event.event} 处理失败，已跳过`, error)
      }
    },

    dispatch(event: SyncStreamEvent) {
      const conversations = useConversationsStore()
      switch (event.event) {
        case 'conversation.updated': {
          conversations.applySyncEvent(event.data)
          return
        }
        case 'message.created': {
          const message = mapMessage(event.data.message)
          if (this.seenMessageIds.has(message.id)) return
          this.seenMessageIds.add(message.id)
          // 逐个隔离：一个订阅者抛错只跳过它自己，后面的订阅者照常收到通知
          for (const handler of [...messageHandlers]) {
            try {
              handler(message)
            } catch (error) {
              console.warn('[sync] message.created 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          return
        }
        case 'message.appended': {
          // 契约形状是 { conversation_id, message }；形状不对（旧后端/脏数据）
          // 时忽略这条事件，不能让映射抛异常打断分发
          const raw = event.data as
            | { conversation_id?: unknown; message?: unknown }
            | null
            | undefined
          if (
            !raw ||
            typeof raw !== 'object' ||
            typeof raw.conversation_id !== 'string' ||
            !raw.message ||
            typeof raw.message !== 'object'
          ) {
            console.warn('[sync] message.appended 缺少 conversation_id/message 字段，已忽略')
            return
          }
          const message = mapMessage(raw.message as Parameters<typeof mapMessage>[0])
          // 服务端补发（重连回放等）按消息 ID 去重：与 message.created 共用一个
          // 已见集合，同一条消息从哪条事件到达都只处理一次
          if (this.seenMessageIds.has(message.id)) return
          this.seenMessageIds.add(message.id)
          // 列表新鲜度（最后一条消息时间 + 重排，主对话恒第一）无论是否在看都刷新；
          // 列表里没有该会话（在后续页）时是空操作
          conversations.applyProactiveMessage(raw.conversation_id, message.createdAt)
          // 逐个隔离：会话视图的订阅在这里把消息插进消息树
          for (const handler of [...appendedHandlers]) {
            try {
              handler(message)
            } catch (error) {
              console.warn('[sync] message.appended 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          // 正在看这个会话：消息已就地插入，不打扰
          if (isViewingConversation(raw.conversation_id)) return
          // 别的页面：应用内轻提示带「查看」动作直达该会话
          toast.info(i18n.global.t('sync.appendedToast'), {
            action: {
              label: i18n.global.t('sync.viewMessage'),
              onClick: () => void router.push(`/c/${raw.conversation_id}`),
            },
          })
          // 提醒消息且页面不可见：再发一条系统通知（权限/支持性不足时静默跳过）
          if (message.origin === 'reminder') notifyReminderSystem(message)
          return
        }
        case 'message.updated': {
          // 契约形状是 { conversation_id, message }；形状不对（旧后端 / 脏数据）
          // 时忽略这条事件，不能让映射抛异常打断分发
          const raw = event.data as
            | { conversation_id?: unknown; message?: unknown }
            | null
            | undefined
          if (
            !raw ||
            typeof raw !== 'object' ||
            typeof raw.conversation_id !== 'string' ||
            !raw.message ||
            typeof raw.message !== 'object'
          ) {
            console.warn('[sync] message.updated 缺少 conversation_id/message 字段，已忽略')
            return
          }
          const message = mapMessage(raw.message as Parameters<typeof mapMessage>[0])
          // 列表新鲜度无论是否在看都刷新（该消息常是会话最新一条：生图/生视频
          // 完成后把文件挂回消息）；列表里没有该会话（在后续页）时是空操作
          conversations.applyProactiveMessage(raw.conversation_id, message.createdAt)
          // 逐个隔离：会话视图的订阅在这里把消息整条替换进消息树。
          // 替换是幂等的，重复到达的事件（重连回放等）不需要去重
          for (const handler of [...updatedHandlers]) {
            try {
              handler(message)
            } catch (error) {
              console.warn('[sync] message.updated 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          // 不在其他页面打扰：更新的是已有消息，没有「来新消息了」要通知
          return
        }
        case 'knowledge_document.updated': {
          // 契约形状是 { document }；形状不对（旧后端/脏数据）时忽略这条事件，
          // 不能让映射抛异常打断分发
          const raw = (event.data as { document?: unknown } | null | undefined)?.document
          if (!raw || typeof raw !== 'object') {
            console.warn('[sync] knowledge_document.updated 缺少 document 字段，已忽略')
            return
          }
          const doc = mapKnowledgeDocument(raw as Parameters<typeof mapKnowledgeDocument>[0])
          // 逐个隔离：同上，前面的订阅者抛错不影响后面的
          for (const handler of [...knowledgeDocHandlers]) {
            try {
              handler(doc)
            } catch (error) {
              console.warn('[sync] knowledge_document.updated 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          return
        }
        case 'notification.received': {
          // 契约形状是 { notification }；形状不对（旧后端/脏数据）时忽略这条事件，
          // 不能让映射抛异常打断分发
          const raw = (event.data as { notification?: unknown } | null | undefined)?.notification
          if (!raw || typeof raw !== 'object') {
            console.warn('[sync] notification.received 缺少 notification 字段，已忽略')
            return
          }
          const item = mapNotification(raw as Parameters<typeof mapNotification>[0])
          // 服务端补发（重连回放等）按 ID 去重，防止角标虚增、列表重复插入
          if (this.seenNotificationIds.has(item.id)) return
          this.seenNotificationIds.add(item.id)
          // 角标以 store 为准：页面在后台时只更新角标，列表插入交给订阅者
          useNotificationsStore().applyReceived(item)
          // 收件箱摘要（侧栏与铃铛角标的同一数据源）同步 +1
          useInboxStore().applyReceived()
          // 逐个隔离：同 message.created，前面的订阅者抛错不影响后面的
          for (const handler of [...notificationHandlers]) {
            try {
              handler(item)
            } catch (error) {
              console.warn('[sync] notification.received 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          return
        }
        case 'automation.completed': {
          // 契约形状是 { automation_id, run_id, status }；形状不对（旧后端/脏数据）
          // 时忽略这条事件，不能让映射抛异常打断分发
          const raw = event.data as
            | { automation_id?: unknown; run_id?: unknown; status?: unknown; summary?: unknown }
            | null
            | undefined
          if (
            !raw ||
            typeof raw !== 'object' ||
            typeof raw.automation_id !== 'string' ||
            typeof raw.run_id !== 'string'
          ) {
            console.warn('[sync] automation.completed 缺少 automation_id/run_id 字段，已忽略')
            return
          }
          // 服务端补发（重连回放等）按运行 ID 去重，避免重复刷新列表
          if (this.seenAutomationRunIds.has(raw.run_id)) return
          this.seenAutomationRunIds.add(raw.run_id)
          const payload: AutomationCompletedEvent = {
            automationId: raw.automation_id,
            runId: raw.run_id,
            status: raw.status === 'failed' ? 'failed' : 'done',
            summary: typeof raw.summary === 'string' ? raw.summary : null,
          }
          // 逐个隔离：前面的订阅者抛错不影响后面的
          for (const handler of [...automationCompletedHandlers]) {
            try {
              handler(payload)
            } catch (error) {
              console.warn('[sync] automation.completed 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          return
        }
        case 'agent_task.progress': {
          // 契约形状是 { task_id, status, steps }：任务 ID + 状态 + 全量步骤
          // （整页替换渲染）。steps 缺失或形状不对时按空列表透出（订阅方可
          // 据此清空或走详情接口重取），事件本身不因步骤丢弃。status 不是
          // 合法枚举值时整条忽略。
          const raw = event.data as { task_id?: unknown; status?: unknown; steps?: unknown } | null | undefined
          if (!raw || typeof raw !== 'object' || typeof raw.task_id !== 'string') {
            console.warn('[sync] agent_task.progress 缺少 task_id 字段，已忽略')
            return
          }
          if (!isAgentTaskStatus(raw.status)) {
            console.warn('[sync] agent_task.progress 的 status 不合法，已忽略')
            return
          }
          const payload: AgentTaskProgressEvent = {
            taskId: raw.task_id,
            status: raw.status,
            steps: mapAgentTaskProgressSteps(raw.steps),
          }
          // 逐个隔离：前面的订阅者抛错不影响后面的
          for (const handler of [...agentTaskProgressHandlers]) {
            try {
              handler(payload)
            } catch (error) {
              console.warn('[sync] agent_task.progress 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          return
        }
        case 'agent.updated': {
          // 契约形状是 { agent_id }；形状不对（旧后端 / 脏数据）时忽略这条事件
          const raw = event.data as { agent_id?: unknown } | null | undefined
          if (!raw || typeof raw !== 'object' || typeof raw.agent_id !== 'string') {
            console.warn('[sync] agent.updated 缺少 agent_id 字段，已忽略')
            return
          }
          // 逐个隔离：前面的订阅者抛错不影响后面的。刷新是幂等的重新拉取，
          // 重连回放的重复事件不需要去重
          for (const handler of [...agentUpdatedHandlers]) {
            try {
              handler(raw.agent_id)
            } catch (error) {
              console.warn('[sync] agent.updated 有订阅者抛出异常，已跳过该订阅者', error)
            }
          }
          return
        }
        case 'device.revoked': {
          // 服务端把事件按用户广播（载荷带被下线设备的 ID）：在设置页下线别的
          // 设备、或改密下线其它会话时本机也会收到，只有被下线的是本机才清登录态；
          // 其余情况只通知设备列表刷新（界面验收 D3）
          const raw = event.data as { device_id?: unknown } | null | undefined
          const revokedId =
            raw && typeof raw === 'object' && typeof raw.device_id === 'string'
              ? raw.device_id
              : null
          // 异常隔离同外层：异步处理里的失败不能冒泡到连接层
          void this.processDeviceRevoked(revokedId).catch((error) => {
            console.warn('[sync] device.revoked 处理失败，已跳过', error)
          })
          return
        }
        // ping：不做界面
        default:
          return
      }
    },

    /**
     * device.revoked 的判定与处理（可能经一次设备列表兜底查询，故为异步）：
     * - 被下线的是其它设备（或兜底判定确认本机还活着）→ 只通知设备列表刷新，
     *   登录态与通道保持不变；
     * - 被下线的是本机（或无法排除）→ 关通道、清登录态、送回登录页。
     */
    async processDeviceRevoked(revokedId: string | null) {
      const ownId = getCurrentDeviceId()
      let otherDeviceId: string | null =
        ownId !== null && revokedId !== null && revokedId !== ownId ? revokedId : null
      // 记不住自己的设备 ID（本地标记被清、登录时补记失败等）且拿不到可比较的
      // 被下线设备 ID 时，查一次设备列表兜底：列表里还有 is_current 的设备说明
      // 本机会话还活着，被下线的是别人；查不到（本机已被吊销、不进列表）按本机
      // 处理。载荷缺 device_id 但本机 ID 已知时不做这次查询——列表对不出被下线
      // 的是谁，保守按本机被下线（真的被下线时下一次 401 也会收敛到登出）
      if (otherDeviceId === null && ownId === null) {
        const aliveId = await detectAliveCurrentDevice()
        if (aliveId !== null) otherDeviceId = revokedId ?? aliveId
      }
      if (otherDeviceId !== null) {
        this.notifyOtherDeviceRevoked(otherDeviceId)
        return
      }
      // 本机被吊销：先关通道清登录态再跳转，路由守卫只在 guest 状态放行登录页
      this.stop()
      useAuthStore().resetToGuest()
      toast.error(i18n.global.t('sync.deviceRevoked'))
      void router.push({ name: 'login' })
    },

    /** 逐个隔离地通知「其它设备被下线」的订阅者（设置页刷新设备列表） */
    notifyOtherDeviceRevoked(deviceId: string) {
      for (const handler of [...deviceRevokedHandlers]) {
        try {
          handler(deviceId)
        } catch (error) {
          console.warn('[sync] device.revoked 有订阅者抛出异常，已跳过该订阅者', error)
        }
      }
    },
  },
})

/**
 * device.revoked 的兜底判定：设备列表里还有 is_current 的设备 → 本机会话还活着，
 * 返回它的 ID（非 null 即「被下线的是其它设备」）；本机已被吊销（is_current 不在
 * 列表里）或查询失败时返回 null，调用方按本机被下线处理（保守口径：真的被下线
 * 时下一次接口 401 也会把登录态清掉，两条路径都收敛到登出）。
 */
async function detectAliveCurrentDevice(): Promise<string | null> {
  try {
    const page = await apiListDevices({ page: 1, pageSize: 100 })
    const current = page.list.find((device) => device.isCurrent)
    return current?.id ?? null
  } catch {
    return null
  }
}
