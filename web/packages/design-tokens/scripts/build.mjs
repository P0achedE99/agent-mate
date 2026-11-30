// 将 tokens.json 编译为 tokens.css（CSS 变量，命名空间 --am-）。
// 只依赖 Node 标准库，保持这个包零运行时依赖。
import { readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import path from 'node:path'

const pkgRoot = path.dirname(path.dirname(fileURLToPath(import.meta.url)))
const tokens = JSON.parse(readFileSync(path.join(pkgRoot, 'tokens.json'), 'utf8'))

/** camelCase 转 kebab-case，用于变量名 */
const kebab = (s) => s.replace(/([a-z0-9])([A-Z])/g, '$1-$2').toLowerCase()

/** 判断是否是可输出的颜色值，排除 tokens.json 里的说明性文字 */
const isColor = (v) => /^#[0-9a-fA-F]{3,8}$/.test(v) || /^(rgb|rgba|hsl|hwb)\(/.test(v)

/** 随主题切换的语义变量名（不含 --am- 前缀），暗色块需要覆盖的键 */
const THEME_COLOR_KEYS = [
  'bg',
  'panel',
  'panelSecondary',
  'text',
  'textSecondary',
  'textPlaceholder',
  'border',
  'primarySoft',
  'link',
  'success',
  'warning',
  'danger',
  'successSoft',
  'warningSoft',
  'dangerSoft',
]

/** 单个主题块的变量行：语义色 + 该主题的阴影 */
const themeVars = (mode) => {
  const lines = THEME_COLOR_KEYS.map((k) => `  --am-${kebab(k)}: ${tokens.color[mode][k]};`)
  const shadows = tokens.shadow[mode]
  for (const [k, v] of Object.entries(shadows)) {
    const level = k.replace(/^e/, '')
    lines.push(`  --am-shadow-${level}: ${v};`)
  }
  return lines
}

/** 与主题无关的共享变量行 */
const sharedVars = () => {
  const lines = []

  for (const [k, v] of Object.entries(tokens.brand)) {
    if (!isColor(v)) continue // gradientUsage 是说明文字，不是样式值
    lines.push(`  --am-${kebab(k)}: ${v};`)
  }

  const typo = tokens.typography
  lines.push(`  --am-font-sans: ${typo.fontFamily.sans};`)
  lines.push(`  --am-font-mono: ${typo.fontFamily.mono};`)
  for (const [k, v] of Object.entries(typo.fontWeight)) {
    lines.push(`  --am-weight-${kebab(k)}: ${v};`)
  }
  for (const [key, def] of Object.entries(typo.fontSize)) {
    lines.push(`  --am-text-${key}: ${def.size};`)
    lines.push(`  --am-text-${key}-line-height: ${def.lineHeight};`)
  }

  for (const [k, v] of Object.entries(tokens.spacing)) {
    if (k.startsWith('$')) continue // 说明性键（如 $comment）不输出
    lines.push(`  --am-space-${k}: ${v};`)
  }

  for (const [k, v] of Object.entries(tokens.radius)) {
    lines.push(`  --am-radius-${kebab(k)}: ${v};`)
  }

  for (const [k, v] of Object.entries(tokens.motion.duration)) {
    lines.push(`  --am-duration-${k}: ${v};`)
  }
  for (const [k, v] of Object.entries(tokens.motion.easing)) {
    lines.push(`  --am-ease-${k}: ${v};`)
  }

  return lines
}

const banner =
  '/* 由 tokens.json 自动生成（pnpm --filter @agentmate/design-tokens build），请勿手改。 */\n'

const css = [
  banner,
  ':root {',
  '  color-scheme: light;',
  ...themeVars('light'),
  ...sharedVars(),
  '}',
  '',
  '.dark {',
  '  color-scheme: dark;',
  ...themeVars('dark'),
  '}',
  '',
].join('\n')

const distDir = path.join(pkgRoot, 'dist')
mkdirSync(distDir, { recursive: true })
writeFileSync(path.join(distDir, 'tokens.css'), css, 'utf8')
console.log(`design-tokens: 写出 dist/tokens.css（${css.split('\n').length} 行）`)
