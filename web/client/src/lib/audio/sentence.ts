/**
 * 朗读用切句（纯函数，无副作用，独立测试）。
 *
 * 目标：把 Markdown 正文切成「适合朗读」的句子序列——
 * - 去掉不适合朗读的内容：代码块 / 行内代码、表格行、图片、公式、Mermaid；
 * - 链接只保留文字，标题与列表只去掉标记符号；
 * - 在中英文句子边界处切分（。！？；!?; 与换行；英文句点需后随空白加大写/
 *   引号或结尾），终止符保留在句尾；
 * - 单句超过上限时再按标点或定长硬切，保证每段都在合成接口
 *   （单段 1–5000 字）可接受的长度内。
 *
 * 流式喂入需要区分「已成句」与「末尾尚未成句的残句」：切句以「原文中可以
 * 安全提交的下标」为准（见 findCommitIndex），只对已提交的原文区间做清洗，
 * 未终止的原始尾部留在游标之后。不能用清洗后的文本算游标——清洗只会缩短
 * 文本，按它的长度推进会漏读。安全提交还要求终止符不落在未闭合的行内
 * 构造（**、~~、$$、[链接、](链接目标、![图片 等）中间，否则 alt 文本、
 * URL 片段或标记源码会被当作残片送进合成读出来。
 *
 * splitSpeechSegments 返回 segments（可直接送合成）、remainder（原文残部）
 * 与 consumedLength（原文已消费下标）；endOfText 时把 remainder 也收进去。
 */

/** 单段最大字符数：远小于合成接口 5000 字上限，单段合成快、首响延迟低 */
export const DEFAULT_MAX_SEGMENT_LENGTH = 500

export interface SplitSpeechOptions {
  maxSegmentLength?: number
  /** true 时把末尾残句也收进结果（整篇朗读）；流式喂入传 false */
  includeRemainder?: boolean
}

export interface SplitSpeechResult {
  /** 切好的句子（已做朗读清洗），按原文顺序 */
  segments: string[]
  /** 末尾未成句的原文残部；includeRemainder 时为空串 */
  remainder: string
  /** 原文中已消费的下标：segments 覆盖原文 [0, consumedLength)，流式喂入用它推进游标 */
  consumedLength: number
}

/** 中英共同的句子终止符：句末保留在上一段里 */
const TERMINATORS = new Set(['。', '！', '？', '；', '!', '?', ';', '…', '\n', '.'])
/** 终止符后紧跟的收尾引号/括号：一并留在上一段，别把引号孤立成残句 */
const CLOSERS = new Set(['”', '’', '」', '』', '）', '】', '》', '"', "'", ')', ']', '}'])

/** 句内可作长句次级切点的标点（逗号、顿号、冒号、破折号与西文逗号） */
const SOFT_BREAKS = new Set(['，', '、', '：', ',', ':', '—'])

/** 常见缩写：句点跟在这些词后不是句子边界（小写比对） */
const PERIOD_ABBREVIATIONS = new Set([
  'e.g',
  'i.e',
  'mr',
  'mrs',
  'ms',
  'dr',
  'prof',
  'vs',
  'etc',
  'st',
  'jr',
  'sr',
  'inc',
  'ltd',
  'co',
  'corp',
  'fig',
  'no',
  'vol',
  'al',
  'cf',
])

/**
 * 这一行是不是围栏开/闭行（``` 或 ~~~，任意缩进）。清洗（strip）与流式
 * 提交点（findCommitIndex）两处的围栏状态机必须用同一判定：两处不一致时，
 * 提交区间会停在清洗视为围栏内部的位置，流式切句与整篇不一致。
 */
function isFenceLine(line: string): boolean {
  return /^(```|~~~)/.test(line.trim())
}

/** 判断一行是否是「不朗读」的结构化内容：表格行与 Mermaid/时序图围栏内部 */
function isNoiseLine(line: string): boolean {
  const trimmed = line.trim()
  if (!trimmed) return false
  // 表格行：以 | 开头/结尾，或含「 | 」分隔（朗读会把竖线读出来）
  if (trimmed.startsWith('|') || trimmed.endsWith('|')) return true
  if (/\S \| \S/.test(trimmed)) return true
  return false
}

/**
 * 朗读清洗：把 Markdown 结构压成纯文本。
 * 逐行处理围栏代码块与表格；行内再剥掉图片 / 链接 / 行内代码 / 公式 / 强调。
 */
function stripMarkdownForSpeech(text: string): string {
  const out: string[] = []
  let inFence = false
  for (const line of text.split('\n')) {
    // 围栏代码块（``` 或 ~~~，任意缩进）：整块跳过
    if (isFenceLine(line)) {
      inFence = !inFence
      continue
    }
    if (inFence) continue
    if (isNoiseLine(line)) continue
    out.push(stripInlineMarkdown(line))
  }
  return out.join('\n')
}

/** 行内清洗：图片、行内代码、公式整段去掉；链接与强调只保留文字 */
function stripInlineMarkdown(line: string): string {
  let result = line
  // 公式块/行内公式（LaTeX 读出来是乱码）。行内公式要求 $ 后与闭 $ 前都不是
  // 空白，避免把「$5 和 $10」这类金额当成公式剥掉
  result = result.replace(/\$\$[\s\S]*?\$\$/g, ' ')
  result = result.replace(/\$[^$\s](?:[^$\n]*[^$\s])?\$/g, ' ')
  // 图片：整个去掉（URL 与 alt 都不适合朗读）
  result = result.replace(/!\[[^\]]*\]\([^)]*\)/g, ' ')
  // 行内代码：代码内容不朗读。开闭界符是等长的反引号串（`` `a`b` `` 这类
  // 内含反引号的代码段也能整体剥掉，不留残缺反引号）
  result = result.replace(/(`+)([\s\S]*?)\1/g, ' ')
  // 引用图片/链接的尖括号自动链接
  result = result.replace(/<((?:https?|mailto):[^>]+)>/g, ' ')
  // 链接：只保留文字
  result = result.replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
  // 正文里的引用标注（[1] / [^1]）：读出来是「中括号一」，去掉
  result = result.replace(/\[\^?\d{1,3}\]/g, ' ')
  // 强调与删除线：保留文字
  result = result.replace(/(\*\*|__|~~)(.*?)\1/g, '$2')
  result = result.replace(/(\*|_)([^*_\n]+)\1/g, '$2')
  // 标题 / 引用 / 列表标记
  result = result.replace(/^\s{0,3}(#{1,6})\s+/, '')
  result = result.replace(/^\s{0,3}>\s?/, '')
  result = result.replace(/^\s{0,3}[-*+]\s+/, '')
  result = result.replace(/^\s{0,3}\d+[.)]\s+/, '')
  // 分隔线
  if (/^\s{0,3}([-*_]\s*){3,}$/.test(result)) return ''
  return result
}

/** 句点前的词是不是常见缩写（e.g. / Mr. / vs. 等）：此时句点不是边界 */
function isAbbreviationPeriod(text: string, periodIndex: number): boolean {
  const before = text.slice(0, periodIndex)
  // 词可以带内部点（e.g / i.e）；前面必须是行首或空白/开括号/引号
  const match = /(?:^|[\s([{"'「『“‘])([A-Za-z]+(?:\.[A-Za-z]+)*)$/.exec(before)
  if (!match) return false
  const word = match[1].toLowerCase()
  // 单个字母加点按人名首字母缩写处理（J. Smith）；单字母用点串（U.S / Ph.D）
  // 同理是缩写，句点不是句子边界
  if (word.length === 1 || /^([a-z]\.)*[a-z]$/.test(word)) return true
  return PERIOD_ABBREVIATIONS.has(word)
}

/**
 * 英文句点是不是句子终止符：句点后（跳过收尾引号）是空白加大写/引号，
 * 或就是文本结尾；排除小数（3.14）、紧贴字母的域名与标识符（example.com）
 * 和常见缩写（e.g. / Mr. / vs.）。
 */
function isEnglishPeriodBoundary(text: string, periodIndex: number): boolean {
  const prev = text[periodIndex - 1] ?? ''
  const next = text[periodIndex + 1] ?? ''
  // 小数：数字.数字
  if (/\d/.test(prev) && /\d/.test(next)) return false
  if (isAbbreviationPeriod(text, periodIndex)) return false
  let i = periodIndex + 1
  while (i < text.length && CLOSERS.has(text[i])) i += 1
  // 句点后直接结尾（可能隔着收尾引号）：终止
  if (i >= text.length) return true
  // 句点后必须先有空白：紧贴其他字符的是域名/标识符，不切
  if (!/\s/.test(text[i])) return false
  while (i < text.length && /\s/.test(text[i])) i += 1
  if (i >= text.length) return true
  // 空白后是大写字母或引号：新句子开始
  return /[A-Z"'「『“‘(【]/.test(text[i])
}

/**
 * text[i] 是句子边界时，返回该边界要一并消费的长度（终止符 + 省略号 +
 * 收尾引号），供「原文提交点」与「清洗后切句」两处共用，保证游标与句子
 * 边界永远一致；不是边界返回 0。
 */
function boundaryLengthAt(text: string, i: number): number {
  const char = text[i]
  if (char === '\n') return 1
  if (char === '.') {
    if (!isEnglishPeriodBoundary(text, i)) return 0
  } else if (!TERMINATORS.has(char)) {
    return 0
  }
  // 「![」是图片语法开头：在叹号处切会把后面的 alt 文本当成新句读出来，
  // 整篇路径却会把整张图片剥掉，两边不一致
  if (char === '!' && text[i + 1] === '[') return 0
  // ASCII 感叹/问号紧贴拉丁字母是标识符的一部分（ABC!def），不切
  if ((char === '!' || char === '?' || char === ';') && /[A-Za-z]/.test(text[i + 1] ?? '')) {
    return 0
  }
  let len = 1
  // 省略号「……」是两个字符：连着吃掉，避免拆成两段
  if (char === '…' && text[i + 1] === '…') len += 1
  // 紧跟的收尾引号/括号并入本句
  while (i + len < text.length && CLOSERS.has(text[i + len])) len += 1
  return len
}

/**
 * 在原文上找「可以安全提交」的下标：句子的边界必须落在结构完整的位置——
 * 不在未闭合的围栏代码块里，行内构造之外。返回已提交区间的长度；
 * 找不到安全边界时返回 0（整个尾部继续等增量）。
 */
function findCommitIndex(raw: string): number {
  const lines = raw.split('\n')
  let commit = 0
  let offset = 0
  let inFence = false
  for (let index = 0; index < lines.length; index += 1) {
    const line = lines[index]
    const lineEnd = offset + line.length
    const hasNewline = index < lines.length - 1
    if (inFence) {
      // 围栏内不找边界；闭合围栏行本身随它的换行一起提交
      if (hasNewline && isFenceLine(line)) inFence = false
      offset = lineEnd + 1
      continue
    }
    if (isFenceLine(line)) {
      inFence = true
      offset = lineEnd + 1
      continue
    }
    // 行尾换行本身是终止符，但只在行内构造都已闭合时才随整行提交：
    // 构造没闭合时终止符落在构造中间（图片 alt、链接目标断在行尾），
    // 整行提交会把残片送进合成，与整篇路径（整体剥掉构造）不一致
    commit = Math.max(commit, lastSafeInlineCommit(line, offset, hasNewline))
    offset = lineEnd + 1
  }
  return Math.min(commit, raw.length)
}

/**
 * 单行内最后一个安全终止符的位置（跳过行内代码段；开闭界符是等长的
 * 反引号串；不在未闭合的行内构造中间提交）。返回原文下标，行内没有安全
 * 终止符时返回 0；行尾换行随整行一起提交的前提是行内构造全部闭合
 * （hasNewline 为 false 的末行不提交贴着行尾的边界：后面可能还有增量）。
 */
function lastSafeInlineCommit(line: string, offset: number, hasNewline: boolean): number {
  let commit = 0
  let codeTicks = 0
  // 行内构造平衡态（只统计行内代码之外的标记 run）：终止符落在未闭合的
  // **、~~、$$、[链接、](链接目标 中间时不提交，残片（如 `**`、`](url)`、
  // alt 文本、公式源码）才不会被送进合成读出来。误判的后果只是把整行推迟
  // 到行尾或 endStream 一次性清洗，与整篇路径自然一致，不会读错
  let ticks = 0
  let brackets = 0
  // 链接 / 图片目标（]( 之后）的括号深度：URL 里的 . ? ! 等都不是终止符，
  // alt 文本也不该读出来，配对的 ) 之前一律不提交、不计标记
  let parenDepth = 0
  // 双字符标记（**、__、~~、$$）与单字符标记（*、_、~、$）各计一个数，
  // 按奇偶判断闭合——和清洗用的成对正则（如 (\*\*|__|~~)(.*?)\1）同构
  const counters = { doubled: 0, singles: 0 }
  const markupClosed = () =>
    ticks % 2 === 0 &&
    counters.doubled % 2 === 0 &&
    counters.singles % 2 === 0 &&
    brackets === 0 &&
    parenDepth === 0
  /**
   * 标记 run 计入平衡态：后随空白或行尾的 run 不是开标记——同类已开时
   * 视作闭标记（收尾标记后面常跟空格或换行），否则整个忽略。孤立的单个
   * * / _ / ~ / $（乘号、金额符之类）不该让整段停排到行尾才开口。
   */
  const tally = (kind: 'doubled' | 'singles', after: string) => {
    if (after === '' || /\s/.test(after)) {
      if (counters[kind] > 0) counters[kind] -= 1
    } else {
      counters[kind] += 1
    }
  }
  // 行首列表标记与清洗的 ^\s{0,3}[-*+]\s+ 用同一判定：标记里的 * 不是强调
  // 记号，否则 * 开头的列表行整行停排到换行
  const listMarker = /^\s{0,3}[-*+]\s+/.exec(line)
  let i = listMarker ? listMarker[0].length : 0
  while (i < line.length) {
    // 链接 / 图片目标内部：只跟踪括号深度，其余一概不看
    if (parenDepth > 0) {
      if (line[i] === '(') parenDepth += 1
      else if (line[i] === ')') parenDepth -= 1
      i += 1
      continue
    }
    if (line[i] === '`') {
      let run = 0
      while (i < line.length && line[i] === '`') {
        run += 1
        i += 1
      }
      ticks += run
      if (codeTicks === 0) codeTicks = run
      else if (codeTicks === run) codeTicks = 0
      continue
    }
    if (codeTicks === 0) {
      const len = boundaryLengthAt(line, i)
      // 贴着待处理文本末尾的边界不提交：「!?; 紧贴字母不切」「句点后直接
      // 结尾」「省略号是否成对」都依赖还没喂到的下一个字符，留给下一次
      // feed 或 endStream 收尾，保证流式切句与整篇完全一致
      if (len > 0 && i + len < line.length) {
        // 英文句点的新句首字符可能隔着一段空白；空白一直延伸到行尾时判定
        // 仍未定（下一个增量可能是数字或小写），这种边界同样不提交
        if (markupClosed() && (line[i] !== '.' || !/^\s*$/.test(line.slice(i + len)))) {
          commit = offset + i + len
        }
      }
      // 把当前字符计入平衡态（放在边界判定之后：终止符本身不是标记字符，
      // 先后等价）。强调 / 删除线 / 公式标记按 run 计：连续同字符算一个
      // run，偶数 run 计入双标记、余下的单字符计入单标记
      const char = line[i]
      if (char === '*' || char === '_' || char === '~' || char === '$') {
        let run = 1
        while (i + run < line.length && line[i + run] === char) run += 1
        const after = line[i + run] ?? ''
        if (run >= 2) tally('doubled', after)
        if (run % 2 === 1) tally('singles', after)
        i += run
        continue
      }
      if (char === '[') {
        brackets += 1
      } else if (char === ']') {
        brackets = Math.max(0, brackets - 1)
        // ]( 是链接 / 图片目标的开始：进入括号跟踪直到配对的 )
        if (line[i + 1] === '(') {
          parenDepth = 1
          i += 1
          continue
        }
      }
    }
    i += 1
  }
  if (hasNewline && markupClosed()) return offset + line.length + 1
  return commit
}

/**
 * 按句子终止符切分：终止符与其后紧跟的收尾引号留在上一段。
 * 返回不含残句的句子序列与残句。
 */
function splitByTerminators(text: string): { sentences: string[]; remainder: string } {
  const sentences: string[] = []
  let start = 0
  let i = 0
  while (i < text.length) {
    const len = boundaryLengthAt(text, i)
    if (len > 0) {
      sentences.push(text.slice(start, i + len))
      i += len
      start = i
      continue
    }
    i += 1
  }
  return { sentences, remainder: text.slice(start) }
}

/**
 * 超长句降级切分：优先在窗口内最后一个次级标点（逗号等）处切，
 * 没有标点再定长硬切，保证每段 ≤ maxSegmentLength（合成接口可接受）。
 */
function splitLongSegment(segment: string, maxSegmentLength: number): string[] {
  if (segment.length <= maxSegmentLength) return [segment]
  const parts: string[] = []
  let rest = segment
  while (rest.length > maxSegmentLength) {
    const window = rest.slice(0, maxSegmentLength + 1)
    let cutAt = -1
    for (let i = window.length - 1; i >= Math.floor(maxSegmentLength / 2); i -= 1) {
      if (SOFT_BREAKS.has(window[i])) {
        cutAt = i + 1
        break
      }
    }
    if (cutAt <= 0) cutAt = maxSegmentLength
    parts.push(rest.slice(0, cutAt))
    rest = rest.slice(cutAt)
  }
  if (rest.length > 0) parts.push(rest)
  return parts
}

/** 段落是否值得朗读：剥完标记后只剩空白或纯标点的跳过 */
function isSpeakable(segment: string): boolean {
  // 有序列表序号单独成段（`1.` / `2)`）不朗读：整篇路径的行首剥号让序号
  // 从不单独出现，流式路径（序号后跟空白加大写）会把序号单独提交出来，
  // 这里两条路径统一跳过，合成次数才一致。`3.14`、`No. 5` 不匹配
  if (/^\d{1,3}[.)]$/.test(segment)) return false
  const meaningful = segment.replace(
    /[\s\u3000·\-–—*#>()（）「」『』《》【】"'“”‘’：:，,。.！!？?；;、…]/g,
    '',
  )
  return meaningful.length > 0
}

/**
 * 切句主入口：先在原文上定「已提交」区间（流式），只对已提交区间做清洗、
 * 切句与超长降级；未终止的原始尾部留在 remainder，consumedLength 是它在
 * 原文中的起点。includeRemainder=true（整篇）时提交到文末并把残句收进结果。
 */
export function splitSpeechSegments(
  rawText: string,
  options: SplitSpeechOptions = {},
): SplitSpeechResult {
  const maxSegmentLength = Math.max(1, options.maxSegmentLength ?? DEFAULT_MAX_SEGMENT_LENGTH)
  const includeRemainder = options.includeRemainder ?? true
  const consumedLength = includeRemainder ? rawText.length : findCommitIndex(rawText)
  const cleaned = stripMarkdownForSpeech(rawText.slice(0, consumedLength))
  const { sentences, remainder } = splitByTerminators(cleaned)

  const segments: string[] = []
  const pieces = includeRemainder ? [...sentences, remainder] : sentences
  for (const sentence of pieces) {
    const normalized = sentence.replace(/\s+/g, ' ').trim()
    if (!normalized || !isSpeakable(normalized)) continue
    for (const part of splitLongSegment(normalized, maxSegmentLength)) {
      const trimmed = part.trim()
      if (trimmed && isSpeakable(trimmed)) segments.push(trimmed)
    }
  }
  return { segments, remainder: rawText.slice(consumedLength), consumedLength }
}
