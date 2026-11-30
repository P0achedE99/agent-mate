import { describe, expect, it } from 'vitest'
import { mapMessage, messageOriginOf } from '@/api/conversations'
import {
  isMainBannerDismissed,
  isMainConversationRestrictedAction,
  messageOriginKey,
  minutesUntilTomorrowSameTime,
  reminderCardActions,
  shouldFollowProactiveMessage,
} from '@/lib/chat/proactive'

/**
 * 主动消息（T1/T6）与主对话的纯逻辑：来源小标映射、message.appended 的
 * 落点跟随判断、提醒卡片的动作清单与「推迟到明天」的分钟数、主对话菜单
 * 裁剪、说明条本地存储、message 的 origin/card 映射。
 */

describe('来源小标映射（messageOriginKey）', () => {
  it('主动来源映射到各自的文案键后缀', () => {
    expect(messageOriginKey('reminder')).toBe('reminder')
    expect(messageOriginKey('automation')).toBe('automation')
    expect(messageOriginKey('system')).toBe('system')
  })

  it('task（子 agent 任务事件）与 task_report（兼容保留）都显示「任务汇报」小标', () => {
    expect(messageOriginKey('task')).toBe('taskReport')
    expect(messageOriginKey('task_report')).toBe('taskReport')
  })

  it('chat 与缺省（旧快照）返回 null，不显示小标', () => {
    expect(messageOriginKey('chat')).toBeNull()
    expect(messageOriginKey(undefined)).toBeNull()
    expect(messageOriginKey(null)).toBeNull()
    expect(messageOriginKey('bogus')).toBeNull()
  })
})

describe('message.appended 的落点跟随（shouldFollowProactiveMessage）', () => {
  it('空会话（还没有路径）的第一条主动消息：跟随', () => {
    expect(
      shouldFollowProactiveMessage({
        messageId: 'p1',
        parentMessageId: null,
        currentLeafId: null,
        streamingLeafId: null,
      }),
    ).toBe(true)
  })

  it('接在当前路径末尾（父节点 = 当前叶子）：跟随', () => {
    expect(
      shouldFollowProactiveMessage({
        messageId: 'p1',
        parentMessageId: 'a1',
        currentLeafId: 'a1',
        streamingLeafId: null,
      }),
    ).toBe(true)
  })

  it('本机正在流式生成（叶子被草稿占用）：不跟随，不打断生成视图', () => {
    expect(
      shouldFollowProactiveMessage({
        messageId: 'p1',
        parentMessageId: 'u1',
        currentLeafId: 'a-new',
        streamingLeafId: 'a-new',
      }),
    ).toBe(false)
    // 旁观接入中同样不跟随
    expect(
      shouldFollowProactiveMessage({
        messageId: 'p1',
        parentMessageId: 'u1',
        currentLeafId: 'a-join',
        streamingLeafId: 'a-join',
      }),
    ).toBe(false)
  })

  it('用户在看别的分支（父节点不是当前叶子）：只入树不动视图', () => {
    expect(
      shouldFollowProactiveMessage({
        messageId: 'p1',
        parentMessageId: 'a1',
        currentLeafId: 'a-old-branch',
        streamingLeafId: null,
      }),
    ).toBe(false)
    // 根消息但已有路径（理论上不出现）：不动视图
    expect(
      shouldFollowProactiveMessage({
        messageId: 'p1',
        parentMessageId: null,
        currentLeafId: 'a1',
        streamingLeafId: null,
      }),
    ).toBe(false)
  })
})

describe('提醒卡片的动作清单（reminderCardActions）', () => {
  it('按固定顺序返回后端建议的全部动作', () => {
    expect(
      reminderCardActions({
        type: 'reminder',
        taskId: 't1',
        title: '上课提醒',
        dueAt: null,
        repeat: false,
        missed: false,
        actions: ['snooze_tomorrow', 'complete', 'snooze_1h'],
      }),
    ).toEqual(['complete', 'snooze_1h', 'snooze_tomorrow'])
  })

  it('只显示后端清单内的动作；空清单 / 非卡片返回空', () => {
    expect(
      reminderCardActions({
        type: 'reminder',
        taskId: 't1',
        title: 'x',
        dueAt: null,
        repeat: false,
        missed: false,
        actions: ['complete'],
      }),
    ).toEqual(['complete'])
    expect(
      reminderCardActions({
        type: 'reminder',
        taskId: 't1',
        title: 'x',
        dueAt: null,
        repeat: false,
        missed: false,
        actions: [],
      }),
    ).toEqual([])
    expect(reminderCardActions(null)).toEqual([])
    expect(reminderCardActions(undefined)).toEqual([])
  })
})

describe('「推迟到明天」的分钟数（minutesUntilTomorrowSameTime）', () => {
  it('有原定时间：取次日同一钟点与原定时间的差（整 24 小时）', () => {
    const minutes = minutesUntilTomorrowSameTime({
      now: new Date('2026-11-28T09:30:00'),
      base: '2026-11-28T07:00:00',
    })
    expect(minutes).toBe(1440)
  })

  it('原定时间缺失或非法：按当前时间取整 24 小时', () => {
    expect(
      minutesUntilTomorrowSameTime({ now: new Date('2026-11-28T09:30:00'), base: null }),
    ).toBe(1440)
    expect(
      minutesUntilTomorrowSameTime({ now: new Date('2026-11-28T09:30:00'), base: 'not-a-date' }),
    ).toBe(1440)
  })

  it('带秒的原定时间四舍五入到分钟，结果不小于 1', () => {
    expect(
      minutesUntilTomorrowSameTime({
        now: new Date('2026-11-28T07:00:00'),
        base: '2026-11-28T07:00:30',
      }),
    ).toBe(1440)
    expect(minutesUntilTomorrowSameTime({ now: new Date(0), base: undefined })).toBeGreaterThanOrEqual(1)
  })
})

describe('主对话的列表菜单裁剪（isMainConversationRestrictedAction）', () => {
  it('重命名 / 移动文件夹 / 归档 / 删除对主对话隐藏', () => {
    expect(isMainConversationRestrictedAction('rename')).toBe(true)
    expect(isMainConversationRestrictedAction('moveToFolder')).toBe(true)
    expect(isMainConversationRestrictedAction('archive')).toBe(true)
    expect(isMainConversationRestrictedAction('delete')).toBe(true)
  })

  it('置顶不在保护之列（后端不拒绝），保留显示', () => {
    expect(isMainConversationRestrictedAction('pin')).toBe(false)
  })
})

describe('主对话说明条本地存储', () => {
  it('默认显示；dismiss 后不再显示', () => {
    localStorage.removeItem('agentmate.mainConversationBannerDismissed')
    expect(isMainBannerDismissed()).toBe(false)
    localStorage.setItem('agentmate.mainConversationBannerDismissed', '1')
    expect(isMainBannerDismissed()).toBe(true)
    localStorage.removeItem('agentmate.mainConversationBannerDismissed')
  })
})

describe('message 的 origin / card 映射（mapMessage）', () => {
  type MessageDto = import('@/api/schema').components['schemas']['Message']

  const baseDto: MessageDto = {
    id: 'm1',
    conversation_id: 'c1',
    role: 'assistant',
    content: '到点提醒',
    status: 'completed',
    origin: 'chat',
    created_at: '2026-11-28T07:00:00Z',
  }

  it('提醒消息带完整卡片', () => {
    // 契约的 card 按 type 开放（MessageCard 只有 type 字段）：完整形状按断言构造
    const reminderCardDto = {
      type: 'reminder',
      task_id: 't-9',
      title: '去上课',
      due_at: '2026-11-28T07:00:00Z',
      repeat: true,
      missed: true,
      actions: ['complete', 'snooze_1h', 'snooze_tomorrow'],
    } as MessageDto['card']
    const message = mapMessage({ ...baseDto, origin: 'reminder', card: reminderCardDto })
    expect(messageOriginOf(message)).toBe('reminder')
    expect(message.card).toEqual({
      type: 'reminder',
      taskId: 't-9',
      title: '去上课',
      dueAt: '2026-11-28T07:00:00Z',
      repeat: true,
      missed: true,
      actions: ['complete', 'snooze_1h', 'snooze_tomorrow'],
    })
  })

  it('未知卡片类型与形状不全的卡片降级为 null（纯文本展示）', () => {
    expect(mapMessage({ ...baseDto, card: { type: 'mystery' } }).card).toBeNull()
    const brokenCard = { type: 'reminder', title: '缺 task_id' } as unknown as MessageDto['card']
    expect(mapMessage({ ...baseDto, card: brokenCard }).card).toBeNull()
  })

  it('普通对话消息 origin 恒为 chat；缺省（旧快照）也按 chat', () => {
    expect(messageOriginOf(mapMessage({ ...baseDto, origin: 'chat' }))).toBe('chat')
    expect(mapMessage({ ...baseDto, origin: 'chat' }).card).toBeNull()
    // 旧快照缺 origin 字段：消费方按 chat 处理
    expect(messageOriginOf({ ...mapMessage(baseDto), origin: undefined })).toBe('chat')
  })
})
