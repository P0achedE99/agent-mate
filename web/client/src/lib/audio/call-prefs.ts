/**
 * 语音通话偏好（localStorage）：麦克风灵敏度档位。
 *
 * 不进用户配置表：这是纯客户端的界面偏好，跨端同步没有意义（移动端有自己的
 * 设置）。读写都做 try/catch 兜底——隐私模式下写不进去就退回默认值，不报错。
 * 写法与 speech-prefs.ts 一致。
 */

/** 键名统一连字符风格（与 am.speech.auto-read 一致） */
const MIC_SENSITIVITY_KEY = 'am.call.mic-sensitivity'

/** 麦克风灵敏度：high 阈值最低（最容易把小声当说话），low 阈值最高（最抗噪） */
export type MicSensitivity = 'high' | 'medium' | 'low'

const SENSITIVITIES: readonly MicSensitivity[] = ['high', 'medium', 'low']

/** 当前灵敏度档位；未设置或值不合法时用 medium（固定阈值方案的中档默认） */
export function getMicSensitivity(): MicSensitivity {
  try {
    const raw = localStorage.getItem(MIC_SENSITIVITY_KEY)
    return SENSITIVITIES.find((value) => value === raw) ?? 'medium'
  } catch {
    return 'medium'
  }
}

export function setMicSensitivity(sensitivity: MicSensitivity): void {
  try {
    localStorage.setItem(MIC_SENSITIVITY_KEY, sensitivity)
  } catch {
    /* 写不进去就只对本次会话生效 */
  }
}
