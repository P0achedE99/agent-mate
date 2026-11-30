/**
 * 触发器 / cron 描述符 → 人话文本。列表卡片、表单预览与详情展开区三处
 * 曾各自复制同一段「星期参数按语言渲染」的逻辑，抽到这里共用；必须传页面
 * 自己的 t（vue-i18n 的翻译函数不是全局单例）。
 */
import { describeCron, type CronDescriptor } from './cronDescribe'
import { formatDateTime } from '@/lib/datetime'

type Translate = (key: string, args?: Record<string, unknown>) => string

/** 描述符 → 文案；星期参数在调用方按当前语言渲染成「周一」/ "Mon" 等 */
export function cronDescriptorText(descriptor: CronDescriptor, t: Translate): string {
  const args: Record<string, string | number> = { ...descriptor.args }
  if (descriptor.weekdays) {
    if (descriptor.weekdays.length === 1 && 'day' in args) {
      args.day = t(`automations.cron.weekday.${descriptor.weekdays[0]}`)
    } else {
      args.days = descriptor.weekdays
        .map((d) => t(`automations.cron.weekday.${d}`))
        .join(t('automations.cron.weekdayJoin'))
    }
  }
  return t(descriptor.key, args)
}

/**
 * cron 表达式 → 人话文本；翻译不出的复杂组合回显原表达式（与后端 13802
 * 的中文说明同口径，这里只是界面上的快速预览）。
 */
export function cronText(expr: string, t: Translate): string {
  const descriptor = describeCron(expr)
  if (!descriptor) return expr
  return cronDescriptorText(descriptor, t)
}

/**
 * 触发器 → 人话文本：webhook 显示「外部触发」，once 显示「一次性：{时间}」，
 * 定时走 cron 翻译。once 的 run_at 缺失（脏数据兜底）给「未设置时间」。
 */
export function triggerText(
  trigger: { type: string; cron: string | null | undefined; runAt?: string | null },
  t: Translate,
): string {
  if (trigger.type === 'once') {
    return trigger.runAt
      ? t('automations.triggerOnce', { time: formatDateTime(trigger.runAt) })
      : t('automations.triggerOnceMissing')
  }
  if (trigger.type !== 'schedule') return t('automations.triggerWebhook')
  return cronText(trigger.cron ?? '', t)
}
