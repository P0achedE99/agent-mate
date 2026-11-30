/** WCAG 对比度计算（相对亮度公式），供测试与设计展示页共用 */
export function relativeLuminance(hex: string): number {
  const value = hex.replace('#', '')
  const full =
    value.length === 3
      ? value
          .split('')
          .map((ch) => ch + ch)
          .join('')
      : value
  const channel = (i: number) => {
    const raw = parseInt(full.slice(i * 2, i * 2 + 2), 16) / 255
    return raw <= 0.04045 ? raw / 12.92 : ((raw + 0.055) / 1.055) ** 2.4
  }
  return 0.2126 * channel(0) + 0.7152 * channel(1) + 0.0722 * channel(2)
}

export function contrastRatio(colorA: string, colorB: string): number {
  const la = relativeLuminance(colorA)
  const lb = relativeLuminance(colorB)
  const [lighter, darker] = la >= lb ? [la, lb] : [lb, la]
  return (lighter + 0.05) / (darker + 0.05)
}
