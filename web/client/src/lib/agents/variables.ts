/**
 * 提示词变量（C2）的本地解析，规则与后端 `server/internal/module/agents/variables.go`
 * （scanPlaceholders / ParseVariables / validVariableName）逐条核对一致：
 * - 占位符写法 `{{变量名}}`；变量名 1 到 32 个字符，可用字母、数字、下划线与
 *   中文（Unicode 字母/数字），不允许空格，**不做 trim**——`{{ 名字 }}` 不合法；
 * - 按首次出现的顺序去重；
 * - 从 `{{` 起到最近的 `}}` 之间不允许再出现 `{`：`{{a {{b}}` 整体视为一个
 *   不合法占位符（其中的 `b` 不再单独提取）；
 * - 只有 `{{` 没有闭合的，从 `{{` 起到文本末尾整体记为不合法；
 * - `{{}}`（空内容）不合法。
 * 后端创建/修改时对不合法占位符返回 422，界面提示原样展示。
 */

/** 变量名：Unicode 字母/数字、下划线，1 到 32 个字符 */
export const VARIABLE_NAME_PATTERN = /^[\p{L}\p{N}_]{1,32}$/u

export interface ParsedPlaceholders {
  /** 合法变量名，按首次出现顺序去重 */
  variables: string[]
  /** 不合法占位符原文（含花括号），供界面提示与后端 422 对照 */
  invalid: string[]
}

export function parsePromptPlaceholders(prompt: string): ParsedPlaceholders {
  const variables: string[] = []
  const invalid: string[] = []
  let cursor = 0
  for (;;) {
    const open = prompt.indexOf('{{', cursor)
    if (open === -1) break
    const close = prompt.indexOf('}}', open + 2)
    if (close === -1) {
      // 未闭合：从 {{ 到文本末尾整体不合法
      invalid.push(prompt.slice(open))
      break
    }
    const content = prompt.slice(open + 2, close)
    if (VARIABLE_NAME_PATTERN.test(content)) {
      if (!variables.includes(content)) variables.push(content)
    } else {
      // 空内容、含空格或嵌套了 {{（content 里含 {）都判不合法
      invalid.push(prompt.slice(open, close + 2))
    }
    cursor = close + 2
  }
  return { variables, invalid }
}
