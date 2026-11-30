/**
 * 全局快捷键（W4）。
 *
 * 键位判定集中在这里做成可测的纯逻辑：AppLayout 只负责把路由、store 的动作
 * 注入进来。约定：
 * - Windows/Linux 用 Ctrl，macOS 用 Cmd（统一叫 mod，提示文案按平台显示）；
 * - 输入法组合输入期间（isComposing / keyCode 229）一律不触发；
 * - 焦点在单行/多行输入框或文本域里时，只有带 Ctrl/Cmd 的组合才触发；
 * - 有弹层、菜单、对话框打开时，Esc 交给它们自己处理（不停止生成），
 *   其余快捷键也不再触发（键盘焦点归属弹层）；
 * - 已被其他处理器 preventDefault 的事件、按住不放的自动重复不响应；
 * - 浏览器保留的组合键（Ctrl+W/T/N 等）不占用。
 */

/** 组合键描述：mod = Ctrl/Cmd；key 用 e.key 的小写形式，'?' 直接写字面量 */
export interface Combo {
  key: string
  mod?: boolean
  shift?: boolean
  alt?: boolean
}

export const COMBOS = {
  search: { key: 'k', mod: true } satisfies Combo,
  newChat: { key: 'o', mod: true, shift: true } satisfies Combo,
  switchAgent: { key: 'a', mod: true, shift: true } satisfies Combo,
  stopGeneration: { key: 'escape' } satisfies Combo,
  help: { key: '?' } satisfies Combo,
} as const

/** macOS 判定：提示文案与修饰键语义（Ctrl vs Cmd）按平台显示 */
export function isMacPlatform(): boolean {
  if (typeof navigator === 'undefined') return false
  const uaData = (navigator as Navigator & { userAgentData?: { platform?: string } }).userAgentData
  const source = uaData?.platform ?? navigator.platform ?? ''
  return /mac|iphone|ipad/i.test(source)
}

function normalizeKey(key: string): string {
  return key === '?' ? '?' : key.toLowerCase()
}

/** 事件是否命中某个组合键；命中才允许 preventDefault（浏览器保留键不受影响） */
export function matchesCombo(event: KeyboardEvent, combo: Combo): boolean {
  if (event.isComposing || event.keyCode === 229) return false
  if (normalizeKey(event.key) !== combo.key) return false
  const mod = event.ctrlKey || event.metaKey
  if (Boolean(combo.mod) !== mod) return false
  // 「?」是 Shift+/ 的产出，按下时 shiftKey 必为 true，不比较 shift 状态
  if (combo.key !== '?' && Boolean(combo.shift) !== event.shiftKey) return false
  if (Boolean(combo.alt) !== event.altKey) return false
  return true
}

const NON_TEXT_INPUT_TYPES = new Set([
  'button',
  'checkbox',
  'radio',
  'submit',
  'reset',
  'file',
  'image',
])

/** 焦点是否在文本输入控件里（单行输入、多行文本域、contentEditable） */
export function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  if (target.isContentEditable) return true
  if (target instanceof HTMLTextAreaElement) return true
  if (target instanceof HTMLInputElement) return !NON_TEXT_INPUT_TYPES.has(target.type)
  return false
}

/**
 * 是否有弹层/菜单/对话框打开。reka-ui 的浮层都带标准 ARIA 角色
 * （dialog/menu/listbox/tooltip），自绘的浮层抽屉也用 role="dialog"；
 * 布局壳的窄屏抽屉不走 DOM 角色，由调用方结合 ui store 判断。
 */
const OVERLAY_SELECTOR =
  '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], [role="tooltip"]'

export function hasOpenOverlay(root: ParentNode = document): boolean {
  return root.querySelector(OVERLAY_SELECTOR) !== null
}

/** 修饰键 + 主键的显示序列（按平台显示 Ctrl 或 ⌘） */
export function formatCombo(combo: Combo): string[] {
  const mac = isMacPlatform()
  const parts: string[] = []
  if (combo.mod) parts.push(mac ? '⌘ Cmd' : 'Ctrl')
  if (combo.alt) parts.push(mac ? '⌥ Option' : 'Alt')
  if (combo.shift) parts.push(mac ? '⇧ Shift' : 'Shift')
  const key = combo.key
  parts.push(
    key === 'escape' ? 'Esc' : key === 'enter' ? 'Enter' : key === '?' ? '?' : key.toUpperCase(),
  )
  return parts
}

/** 快捷键触发时要执行的动作（AppLayout 注入实现，测试注入 spy） */
export interface ShortcutActions {
  /** 当前是否在已登录的布局壳内 */
  isAuthenticated: () => boolean
  /** 当前会话是否正在生成回答 */
  isGenerating: () => boolean
  /** 窄屏会话抽屉是否已打开（它不是 reka-ui 弹层，单独判断） */
  isNavDrawerOpen: () => boolean
  newChat: () => void
  /** 打开命令面板（Ctrl/Cmd+K，全局搜索 + 快速动作） */
  openCommandPalette: () => void
  openAgentSwitcher: () => void
  stopGeneration: () => void
  openShortcutsHelp: () => void
}

/** 处理一次 keydown；返回是否处理了（测试断言用） */
export function handleShortcutEvent(event: KeyboardEvent, actions: ShortcutActions): boolean {
  // 别的处理器已经处理过（如自绘抽屉的 Esc 关闭）：不再重复响应
  if (event.defaultPrevented) return false
  if (!actions.isAuthenticated()) return false
  if (event.isComposing || event.keyCode === 229) return false
  // 按住不放产生的自动重复没有意义（聚焦/停止这类动作都不该连发）
  if (event.repeat) return false

  // 带 Ctrl/Cmd 的组合在输入框里也生效；其余键位在输入场景下让位给文字输入
  const inEditable = isEditableTarget(event.target)
  const mod = event.ctrlKey || event.metaKey

  if (matchesCombo(event, COMBOS.search)) {
    if (hasOpenOverlay()) return false
    event.preventDefault()
    actions.openCommandPalette()
    return true
  }
  if (matchesCombo(event, COMBOS.newChat)) {
    if (hasOpenOverlay()) return false
    event.preventDefault()
    actions.newChat()
    return true
  }
  if (matchesCombo(event, COMBOS.switchAgent)) {
    if (hasOpenOverlay()) return false
    event.preventDefault()
    actions.openAgentSwitcher()
    return true
  }
  if (matchesCombo(event, COMBOS.help) && !inEditable) {
    if (hasOpenOverlay()) return false
    event.preventDefault()
    actions.openShortcutsHelp()
    return true
  }
  if (
    matchesCombo(event, COMBOS.stopGeneration) &&
    !inEditable &&
    !mod &&
    !hasOpenOverlay() &&
    !actions.isNavDrawerOpen() &&
    actions.isGenerating()
  ) {
    event.preventDefault()
    actions.stopGeneration()
    return true
  }
  return false
}
