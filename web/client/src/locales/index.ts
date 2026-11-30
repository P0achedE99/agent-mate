import { createI18n } from 'vue-i18n'
import zhCN from './zh-CN'
import en from './en'

// 中文为默认语言；英文目前只是占位，缺键回落中文且不告警
export const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: {
    'zh-CN': zhCN,
    en,
  },
})
