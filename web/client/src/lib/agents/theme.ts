/**
 * 智能体主题色（跟随头像）的前端落点。
 *
 * 服务端在设置头像时提取主色落库（theme_color，#rrggbb 小写），内置智能体
 * 在预设里给固定值；未设置头像或提取失败时为 null。前端不生成、不持久化
 * 主题色，只消费。
 *
 * 设计令牌经 @theme inline 直接引用 --am-primary / --am-primary-hover /
 * --am-primary-soft，因此在局部元素上覆盖这三个变量即可让该子树内的
 * text-primary / bg-primary-soft / ring-primary 等工具类整体跟随智能体变色；
 * 不覆盖时与全局主色完全一致。
 *
 * 与全局令牌的混入统一走 color-mix：主题色往前景色方向压一档（亮色主题下
 * 前景近黑、暗色主题下前景近白），保证名字等文本用途在两种主题下都有足够
 * 对比度；soft 底色则往页面底色混入少量主题色，两种主题下都是低刺激的浅底。
 */

const THEME_COLOR_RE = /^#[0-9a-f]{6}$/

/** 是否是合法的智能体主题色（#rrggbb 小写，契约口径；脏数据按无主题色处理） */
export function isThemeColor(value: unknown): value is string {
  return typeof value === 'string' && THEME_COLOR_RE.test(value)
}

/**
 * 智能体强调色的局部覆盖变量：挂在卡片 / 行 / 按钮等容器的 style 上，子树内
 * 的 primary 系工具类即随这个智能体变色。没有主题色时返回 undefined，调用方
 * 原样渲染（全局主色）。
 */
export function agentAccentVars(
  themeColor: string | null | undefined,
): Record<string, string> | undefined {
  if (!isThemeColor(themeColor)) return undefined
  const color: string = themeColor
  return {
    '--am-primary': `color-mix(in srgb, ${color} 78%, var(--am-text))`,
    '--am-primary-hover': `color-mix(in srgb, ${color} 62%, var(--am-text))`,
    '--am-primary-soft': `color-mix(in srgb, ${color} 12%, var(--am-bg))`,
  }
}

/**
 * 装饰用途（头像描边、气泡点缀）的强调色表达式：不做文本对比度补偿，保留
 * 主题色本来的观感，只按给定比例与锚点色（默认边框色）混合。没有主题色时
 * 返回 undefined。
 */
export function agentAccentMix(
  themeColor: string | null | undefined,
  percent: number,
  anchor = 'var(--am-border)',
): string | undefined {
  if (!isThemeColor(themeColor)) return undefined
  return `color-mix(in srgb, ${themeColor} ${percent}%, ${anchor})`
}
