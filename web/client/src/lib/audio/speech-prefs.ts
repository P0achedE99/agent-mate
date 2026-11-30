/**
 * 语音朗读偏好（localStorage）：朗读音色与「边生成边朗读」开关。
 *
 * 不进用户配置表：这是纯客户端的界面偏好，跨端同步没有意义（移动端有自己的
 * 设置）。读写都做 try/catch 兜底——隐私模式下写不进去就退回默认值，不报错。
 */

const VOICE_KEY = 'am.speech.voice'
/** 键名统一连字符风格（与 am.ui.sidebar-collapsed 一致） */
const AUTO_READ_KEY = 'am.speech.auto-read'
/** 旧版本的蛇形键：只读做一次迁移，写入永远走新键 */
const AUTO_READ_LEGACY_KEY = 'am.speech.auto_read'

export type SpeechVoicePref = 'stella' | 'tide' | null

/**
 * 当前朗读音色；null = 未设置（「跟随渠道」）：合成请求不带 voice，由服务端用
 * 渠道配置的默认音色（Provider.speech_voice），渠道也没配时用内置 stella。
 * 没存过偏好（老用户升级后）与存的值不合法都算未设置。
 */
export function getSpeechVoice(): SpeechVoicePref {
  try {
    const raw = localStorage.getItem(VOICE_KEY)
    return raw === 'stella' || raw === 'tide' ? raw : null
  } catch {
    return null
  }
}

export function setSpeechVoice(voice: Exclude<SpeechVoicePref, null>): void {
  try {
    localStorage.setItem(VOICE_KEY, voice)
  } catch {
    /* 写不进去就只对本次会话生效 */
  }
}

/** 回到「跟随渠道」：移除个人偏好，之后合成请求不再带 voice */
export function clearSpeechVoice(): void {
  try {
    localStorage.removeItem(VOICE_KEY)
  } catch {
    /* 同上 */
  }
}

/** 「边生成边朗读」开关；默认关（涉及按量计费的合成调用，不默认开） */
export function isAutoReadEnabled(): boolean {
  try {
    const current = localStorage.getItem(AUTO_READ_KEY)
    if (current !== null) return current === '1'
    // 老版本写的是蛇形键：新键缺失时读旧键（读一次迁移；写入只写新键）
    return localStorage.getItem(AUTO_READ_LEGACY_KEY) === '1'
  } catch {
    return false
  }
}

export function setAutoReadEnabled(enabled: boolean): void {
  try {
    if (enabled) localStorage.setItem(AUTO_READ_KEY, '1')
    else localStorage.removeItem(AUTO_READ_KEY)
    // 旧键清掉，避免两处状态不一致
    localStorage.removeItem(AUTO_READ_LEGACY_KEY)
  } catch {
    /* 同上 */
  }
}
