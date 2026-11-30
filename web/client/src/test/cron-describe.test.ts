import { describe, expect, it } from 'vitest'
import { describeCron, nextCronRun, parseCron, validateCron } from '@/components/automations/cronDescribe'

/**
 * cron 人话翻译与「下次运行」预览（纯逻辑）。
 * 服务端按 UTC+8 解释 cron：固定「现在」为 2026-11-28T10:00:00Z
 * （即 UTC+8 墙上时间 2026-11-28 18:00，星期六），断言才可复现。
 */

const NOW = new Date('2026-11-28T10:00:00Z')

describe('parseCron（语法解析）', () => {
  it('合法表达式：星号、步进、单值、区间、枚举与组合', () => {
    expect(parseCron('0 9 * * *')).not.toBeNull()
    expect(parseCron('*/15 * * * *')).not.toBeNull()
    expect(parseCron('0 9 * * 1-5')).not.toBeNull()
    expect(parseCron('0 9 1,15 * *')).not.toBeNull()
    expect(parseCron('5-45/10 8-18 * * 1-5')).not.toBeNull()
    expect(parseCron('0 9 * * 7')).not.toBeNull()
  })

  it('不合法表达式：段数、越界、步进为 0、非数字', () => {
    expect(parseCron('0 9 * *')).toBeNull()
    expect(parseCron('0 9 * * * *')).toBeNull()
    expect(parseCron('60 * * * *')).toBeNull()
    expect(parseCron('* 24 * * *')).toBeNull()
    expect(parseCron('0 9 0 * *')).toBeNull()
    expect(parseCron('0 9 * 13 *')).toBeNull()
    expect(parseCron('0 9 * * 8')).toBeNull()
    expect(parseCron('*/0 * * * *')).toBeNull()
    expect(parseCron('a b * * *')).toBeNull()
    expect(parseCron('0-10-20 * * * *')).toBeNull()
    expect(parseCron('0 9 * * MON')).toBeNull()
  })

  it('周字段 0 与 7 都归一到周日', () => {
    expect(parseCron('0 9 * * 7')?.daysOfWeek).toEqual(new Set([0]))
    expect(parseCron('0 9 * * 0')?.daysOfWeek).toEqual(new Set([0]))
  })
})

describe('describeCron（人话翻译描述符）', () => {
  it('每 n 分钟 / 每小时档', () => {
    expect(describeCron('* * * * *')).toEqual({ key: 'automations.cron.everyMinute', args: {} })
    expect(describeCron('*/5 * * * *')).toEqual({ key: 'automations.cron.everyMinutes', args: { n: 5 } })
    expect(describeCron('0 * * * *')).toEqual({ key: 'automations.cron.everyHour', args: {} })
    expect(describeCron('0 */2 * * *')).toEqual({ key: 'automations.cron.everyHours', args: { n: 2 } })
  })

  it('每天 / 工作日 / 每周 / 每月的固定时刻', () => {
    expect(describeCron('0 9 * * *')).toEqual({ key: 'automations.cron.daily', args: { time: '09:00' } })
    expect(describeCron('30 8 * * *')).toEqual({ key: 'automations.cron.daily', args: { time: '08:30' } })
    expect(describeCron('0 9 * * 1-5')).toEqual({ key: 'automations.cron.weekdays', args: { time: '09:00' } })
    expect(describeCron('0 9 * * 1')).toEqual({
      key: 'automations.cron.weekly',
      args: { time: '09:00' },
      weekdays: [1],
    })
    expect(describeCron('0 9 * * 0')).toEqual({
      key: 'automations.cron.weekly',
      args: { time: '09:00' },
      weekdays: [0],
    })
    expect(describeCron('0 9 * * 1,3')).toEqual({
      key: 'automations.cron.weeklyMulti',
      args: { time: '09:00' },
      weekdays: [1, 3],
    })
    expect(describeCron('0 9 1 * *')).toEqual({ key: 'automations.cron.monthly', args: { time: '09:00', day: 1 } })
  })

  it('复杂组合翻译不出：返回 null（由界面回显原始表达式）', () => {
    expect(describeCron('0 9 1,15 * *')).toBeNull()
    expect(describeCron('10,20,30 * * * *')).toBeNull()
    expect(describeCron('0 9-18 * * *')).toBeNull()
    expect(describeCron('nonsense')).toBeNull()
  })
})

describe('nextCronRun（UTC+8 口径的下次触发点）', () => {
  it('每天 09:00（北京时间）：从 18:00 起算下一次是明天 09:00', () => {
    // 明天（11-29）北京时间 09:00 = UTC 01:00
    expect(nextCronRun('0 9 * * *', NOW)?.toISOString()).toBe('2026-11-29T01:00:00.000Z')
  })

  it('每 15 分钟：对齐到下一个 15 分钟刻度', () => {
    // UTC+8 18:15 = UTC 10:15
    expect(nextCronRun('*/15 * * * *', NOW)?.toISOString()).toBe('2026-11-28T10:15:00.000Z')
  })

  it('当天时刻已过：跳到下一天', () => {
    // 18:00 时刻已过（起点是 18:01）：明天 18:00 = UTC 10:00
    expect(nextCronRun('0 18 * * *', NOW)?.toISOString()).toBe('2026-11-29T10:00:00.000Z')
  })

  it('工作日 09:00：周六起算下一次是周一', () => {
    // 2026-11-28 是周六；周一 11-30 北京时间 09:00 = UTC 01:00
    expect(nextCronRun('0 9 * * 1-5', NOW)?.toISOString()).toBe('2026-11-30T01:00:00.000Z')
  })

  it('每月 1 日 09:00：跨月推到下个月 1 日', () => {
    // 12-01 北京时间 09:00 = UTC 01:00
    expect(nextCronRun('0 9 1 * *', NOW)?.toISOString()).toBe('2026-12-01T01:00:00.000Z')
  })

  it('语法不合法返回 null', () => {
    expect(nextCronRun('bad', NOW)).toBeNull()
  })
})

describe('validateCron（提示性校验）', () => {
  it('合法且会触发：通过', () => {
    expect(validateCron('0 9 * * *')).toBeNull()
    expect(validateCron('*/5 * * * *')).toBeNull()
  })

  it('语法不合法与永远不会触发分开报', () => {
    expect(validateCron('70 * * * *')).toBe('invalid')
    expect(validateCron('0 0 30 2 *')).toBe('never')
  })
})

describe('差分（与后端 cron.go 对齐）：单值带步进按「a 到字段上限」展开', () => {
  it('字段展开：15/5 → 15…55；0/1 → 全域；周 5/2 → 周五与周日（7 归一成 0）', () => {
    expect([...parseCron('15/5 * * * *')!.minutes].sort((a, b) => a - b)).toEqual([
      15, 20, 25, 30, 35, 40, 45, 50, 55,
    ])
    expect([...parseCron('0 0/1 * * *')!.hours].sort((a, b) => a - b)).toEqual([...Array(24).keys()])
    expect([...parseCron('0 9 * * 5/2')!.daysOfWeek!].sort((a, b) => a - b)).toEqual([0, 5])
  })

  it('字段展开：日 1/2 → 全部奇数日；月 2/3 → 2,5,8,11 月', () => {
    expect([...parseCron('0 9 1/2 * *')!.daysOfMonth!].sort((a, b) => a - b)).toEqual(
      [...Array(16).keys()].map((i) => i * 2 + 1),
    )
    expect([...parseCron('0 9 * 2/3 *')!.months!].sort((a, b) => a - b)).toEqual([2, 5, 8, 11])
  })

  it('下次运行：0 0/1 * * * 是当天下一个整点（北京时间 19:00），不是次日 00:00', () => {
    expect(nextCronRun('0 0/1 * * *', NOW)?.toISOString()).toBe('2026-11-28T11:00:00.000Z')
  })

  it('下次运行：0 9 1/2 * * 是 29 日（奇数日）09:00（北京时间）', () => {
    expect(nextCronRun('0 9 1/2 * *', NOW)?.toISOString()).toBe('2026-11-29T01:00:00.000Z')
  })

  it('下次运行：0 9 * * 5/2 是下一个命中日（周日，7 归一成 0）09:00', () => {
    expect(nextCronRun('0 9 * * 5/2', NOW)?.toISOString()).toBe('2026-11-29T01:00:00.000Z')
  })

  it('下次运行：0 9 * 2/3 * 命中 11 月，是明天 09:00（北京时间）', () => {
    expect(nextCronRun('0 9 * 2/3 *', NOW)?.toISOString()).toBe('2026-11-29T01:00:00.000Z')
  })

  it('人话翻译：0/1 起步的步进与展开语义一致；非 0 起步（5/10）不做人话', () => {
    expect(describeCron('0 0/1 * * *')).toEqual({ key: 'automations.cron.everyHour', args: {} })
    expect(describeCron('0 0/2 * * *')).toEqual({ key: 'automations.cron.everyHours', args: { n: 2 } })
    expect(describeCron('0/5 * * * *')).toEqual({ key: 'automations.cron.everyMinutes', args: { n: 5 } })
    expect(describeCron('0 9 * * 5/2')).toEqual({
      key: 'automations.cron.weeklyMulti',
      args: { time: '09:00' },
      weekdays: [0, 5],
    })
    // 1/2 的日集合与 2/3 的月集合翻不成人话：回显原表达式
    expect(describeCron('0 9 1/2 * *')).toBeNull()
    expect(describeCron('0 9 * 2/3 *')).toBeNull()
    expect(describeCron('5/10 * * * *')).toBeNull()
  })

  it('校验口径同步：0 0/1 * * * 合法且会触发', () => {
    expect(validateCron('0 0/1 * * *')).toBeNull()
    expect(validateCron('15/5 * * * *')).toBeNull()
  })
})
