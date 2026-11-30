/**
 * 金额展示格式化（用量与费用的十进制字符串）。
 *
 * 只做字符串处理、不做浮点运算：后端费用是十进制字符串（元），先转 number
 * 再格式化会出现精度与尾零问题。规则：最多保留 4 位小数（直接截断不进位），
 * 再去掉小数尾零；没有小数部分时只留整数。非十进制数字串（异常值）原样返回，
 * 不在展示层造数。
 */
export function formatCostAmount(raw: string): string {
  const match = /^(\d+)(?:\.(\d+))?$/.exec(raw.trim())
  if (!match) return raw.trim()
  const whole = match[1] ?? '0'
  // 超长小数截到 4 位再去尾零：0.045 → 0.045、3.0000 → 3、12.500 → 12.5
  const frac = (match[2] ?? '').slice(0, 4).replace(/0+$/, '')
  return frac ? `${whole}.${frac}` : whole
}
