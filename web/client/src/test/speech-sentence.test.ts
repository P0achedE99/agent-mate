import { describe, expect, it } from 'vitest'
import { DEFAULT_MAX_SEGMENT_LENGTH, splitSpeechSegments } from '@/lib/audio/sentence'

/** 朗读切句（G4）：中英混排、结构化内容跳过、超长截断与流式残句 */
describe('splitSpeechSegments：切句', () => {
  it('中英文混排按句边界切分，终止符留在句尾', () => {
    const { segments } = splitSpeechSegments('今天天气很好。The weather is nice! 第三句；最后一句?')
    expect(segments).toEqual(['今天天气很好。', 'The weather is nice!', '第三句；', '最后一句?'])
  })

  it('省略号是完整终止符，不拆成两段', () => {
    const { segments } = splitSpeechSegments('他说……然后走了。')
    expect(segments).toEqual(['他说……', '然后走了。'])
  })

  it('终止符后的收尾引号并入本句', () => {
    const { segments } = splitSpeechSegments('他说："你好！"然后离开。')
    expect(segments).toEqual(['他说："你好！"', '然后离开。'])
  })

  it('围栏代码块整块跳过，前后的文字正常朗读', () => {
    const text = '看这段代码：\n```js\nconst a = 1;\nif (a) { console.log(a) }\n```\n好的。'
    const { segments } = splitSpeechSegments(text)
    expect(segments).toEqual(['看这段代码：', '好的。'])
  })

  it('表格行与分隔行不朗读', () => {
    const text = '| 名称 | 数量 |\n|---|---|\n| 苹果 | 3 |\n上文正常。'
    const { segments } = splitSpeechSegments(text)
    expect(segments).toEqual(['上文正常。'])
  })

  it('图片与链接清洗：图片整体去掉，链接只留文字', () => {
    const text = '看![截图](https://x.com/a.png)这张图，详见[帮助文档](https://help.example.com)。'
    const { segments } = splitSpeechSegments(text)
    expect(segments).toEqual(['看 这张图，详见帮助文档。'])
  })

  it('标题、列表、引用、强调的标记符号剥掉后朗读', () => {
    const text = '## 摘要\n- **第一点**很重要\n> 引用一句话。'
    const { segments } = splitSpeechSegments(text)
    expect(segments).toEqual(['摘要', '第一点很重要', '引用一句话。'])
  })

  it('行内代码与公式不朗读', () => {
    const text = '配置 `AGENTMATE_LOG_LEVEL` 即可，公式 $a+b$ 不读。'
    const { segments } = splitSpeechSegments(text)
    expect(segments).toEqual(['配置 即可，公式 不读。'])
  })

  it('纯标点与空白不成句', () => {
    const { segments } = splitSpeechSegments('。。。\n\n　　')
    expect(segments).toEqual([])
  })

  it(`超长无标点句按 ${DEFAULT_MAX_SEGMENT_LENGTH} 字硬切成多段，每段都不超上限`, () => {
    const { segments } = splitSpeechSegments('a'.repeat(1200) + '。')
    expect(segments.length).toBe(3)
    for (const segment of segments) {
      expect(segment.length).toBeLessThanOrEqual(DEFAULT_MAX_SEGMENT_LENGTH)
    }
    // 句号留在最后一段
    expect(segments[segments.length - 1].endsWith('。')).toBe(true)
  })

  it('超长句优先在逗号等次级标点处下刀，而不是硬切', () => {
    const half = '好'.repeat(DEFAULT_MAX_SEGMENT_LENGTH - 10)
    const text = `${half}，${'坏'.repeat(400)}。`
    const { segments } = splitSpeechSegments(text)
    // 第一段在逗号处收尾，不是正好卡在 max 处
    expect(segments[0].endsWith('，')).toBe(true)
    for (const segment of segments) {
      expect(segment.length).toBeLessThanOrEqual(DEFAULT_MAX_SEGMENT_LENGTH)
    }
  })

  it('流式口径（includeRemainder=false）：末尾未成句的部分留在 remainder', () => {
    const result = splitSpeechSegments('今天天气。明天下雨', { includeRemainder: false })
    expect(result.segments).toEqual(['今天天气。'])
    expect(result.remainder).toBe('明天下雨')

    // 贴着待处理文本末尾的终止符不提交：后面可能还有增量（句点是否成句
    // 取决于下一个字符），留给下一次 feed 或 endStream 收尾
    const final = splitSpeechSegments('今天天气。明下雨。', { includeRemainder: false })
    expect(final.segments).toEqual(['今天天气。'])
    expect(final.remainder).toBe('明下雨。')
  })

  it('整篇口径（includeRemainder=true）把残句也收进结果', () => {
    const { segments, remainder } = splitSpeechSegments('今天天气。明天下雨')
    expect(segments).toEqual(['今天天气。', '明天下雨'])
    expect(remainder).toBe('')
  })

  it('换行是句子边界：多行文本逐行成句', () => {
    const { segments } = splitSpeechSegments('第一行。\n第二行\n第三行。')
    expect(segments).toEqual(['第一行。', '第二行', '第三行。'])
  })

  it('自定义上限生效', () => {
    const { segments } = splitSpeechSegments('甲乙丙丁，戊己庚辛。', { maxSegmentLength: 5 })
    // 「甲乙丙丁，」5 字，「戊己庚辛。」5 字：逗号处恰好可切
    expect(segments).toEqual(['甲乙丙丁，', '戊己庚辛。'])
  })

  // ---- P2-3：英文句号是终止符（排除小数、缩写、域名） ----

  it('英文句号加空白加大写字母/引号是终止符', () => {
    const { segments } = splitSpeechSegments('This is a test. Another one follows. Done.')
    expect(segments).toEqual(['This is a test.', 'Another one follows.', 'Done.'])
  })

  it('小数与常见缩写（e.g. / Mr. / vs.）的句点不切分', () => {
    const { segments } = splitSpeechSegments(
      'Value is 3.14 per e.g. the spec, said Mr. Smith vs. Dr. Lee. Next fact.',
    )
    expect(segments).toEqual([
      'Value is 3.14 per e.g. the spec, said Mr. Smith vs. Dr. Lee.',
      'Next fact.',
    ])
  })

  it('句点紧贴字母（域名/标识符）不切分', () => {
    const { segments } = splitSpeechSegments('See example.com for details.')
    expect(segments).toEqual(['See example.com for details.'])
  })

  it('句点后接小写字母开头不算新句', () => {
    const { segments } = splitSpeechSegments('export const foo. bar stays together')
    expect(segments).toEqual(['export const foo. bar stays together'])
  })

  // ---- P3：朗读质量边角 ----

  it('$5 和 $10 这类金额不当公式剥掉', () => {
    const { segments } = splitSpeechSegments('价格在 $5 和 $10 之间。')
    expect(segments).toEqual(['价格在 $5 和 $10 之间。'])
  })

  it('正文里的 [1] 引用标注不送合成', () => {
    const { segments } = splitSpeechSegments('结论如下[1]，仅供参考。')
    expect(segments).toEqual(['结论如下 ，仅供参考。'])
  })

  it('双反引号包住的内含反引号代码段整体剥掉，不留残缺反引号', () => {
    const { segments } = splitSpeechSegments('这里 ``a`b`` 是代码。')
    expect(segments).toEqual(['这里 是代码。'])
  })

  it('ASCII 感叹号紧贴字母（ABC!def）不切分', () => {
    const { segments } = splitSpeechSegments('变量 ABC!def 不能切')
    expect(segments).toEqual(['变量 ABC!def 不能切'])
  })

  it('缩进 ≥ 4 的围栏同样整块跳过，与提交点共用同一围栏判定', () => {
    const text = '步骤：\n    ```js\n    const a = 1;\n    ```\n说明。结束。'
    const { segments } = splitSpeechSegments(text)
    expect(segments).toEqual(['步骤：', '说明。', '结束。'])
  })

  it('多字母带点缩写（U.S. / Ph.D.）的句点不切分', () => {
    const { segments } = splitSpeechSegments('The U.S. Army arrived. She has a Ph.D.')
    expect(segments).toEqual(['The U.S. Army arrived.', 'She has a Ph.D.'])
  })

  // ---- P2-2：行内 Markdown 跨切点——流式不得把残片送进合成 ----

  it('有序列表序号不单独成段：两条路径合成次数一致（P3）', () => {
    // 多行列表：整篇剥掉行首序号得 2 段；流式会把行首序号单独提交，
    // 跳过纯序号段后两条路径一致
    const multiLine = '1. First item.\n2. Second item.'
    const wholeMulti = splitSpeechSegments(multiLine, { includeRemainder: true }).segments
    expect(wholeMulti).toEqual(['First item.', 'Second item.'])
    expect(
      streamSegments(
        multiLine,
        Array.from({ length: multiLine.length }, (_, i) => i + 1),
      ),
    ).toEqual(wholeMulti)
    expectStreamEqualsWhole(multiLine, 1)
    expectStreamEqualsWhole(multiLine, 2)
    // 单行列表：序号后的句子照常切分，序号不单独占一次合成
    const singleLine = '1. First item. 2. Second item.'
    const wholeSingle = splitSpeechSegments(singleLine, { includeRemainder: true }).segments
    expect(wholeSingle).toEqual(['First item. 2.', 'Second item.'])
    expect(
      streamSegments(
        singleLine,
        Array.from({ length: singleLine.length }, (_, i) => i + 1),
      ),
    ).toEqual(wholeSingle)
    // 不误伤小数与缩写
    expect(splitSpeechSegments('价格 3.14 元。', { includeRemainder: true }).segments).toEqual([
      '价格 3.14 元。',
    ])
    expect(splitSpeechSegments('见 No. 5 条。', { includeRemainder: true }).segments).toEqual([
      '见 No. 5 条。',
    ])
  })

  // ---- P1：流式喂入游标——拼接结果等于整篇结果 ----

  /** 模拟 SpeechPlayer.feed 的游标推进：每次传「到当前为止的完整文本」 */
  function streamSegments(text: string, cuts: number[]): string[] {
    let consumed = 0
    const got: string[] = []
    for (const cut of [...cuts, text.length]) {
      const prefix = text.slice(0, Math.min(cut, text.length))
      // 与 feed 一致：先切出未消费的尾部，再对尾部切句
      const pending = prefix.slice(consumed)
      if (!pending) continue
      const { segments, consumedLength } = splitSpeechSegments(pending, {
        includeRemainder: false,
      })
      consumed += consumedLength
      got.push(...segments)
    }
    // 收尾（endStream 口径）：残句并入
    const tail = text.slice(consumed)
    if (tail) got.push(...splitSpeechSegments(tail, { includeRemainder: true }).segments)
    return got
  }

  it('流式口径返回原文已消费下标，残句是原文残部', () => {
    const result = splitSpeechSegments('第一句。第二**句', { includeRemainder: false })
    expect(result.segments).toEqual(['第一句。'])
    // 游标以原文为准：粗体残部不因清洗变短而被跳过
    expect(result.consumedLength).toBe(4)
    expect(result.remainder).toBe('第二**句')
  })

  /**
   * 穷举所有切点组合（单切点 0..n；双切点 0≤a≤b≤n），逐组合断言
   * 「流式拼接结果 == 整篇结果」：不再手挑选点，增量边界本身就是切点
   *（合并器按动画帧冲刷），漏一个都会在真实流式里读错句。
   */
  function expectStreamEqualsWhole(text: string, cutPoints: 1 | 2): void {
    const whole = splitSpeechSegments(text, { includeRemainder: true }).segments
    const n = text.length
    for (let first = 0; first <= n; first += 1) {
      const last = cutPoints === 1 ? first : n
      for (let second = first; second <= last; second += 1) {
        const cuts = cutPoints === 2 ? [first, second] : [first]
        const streamed = streamSegments(text, cuts)
        expect(streamed, `切点 [${cuts.join(', ')}] 的流式结果与整篇不一致`).toEqual(whole)
      }
    }
  }

  describe.each([
    { name: '普通中文句', text: '今天天气很好。明天有雨。后天放晴。' },
    { name: '链接（句点收尾后接新句）', text: '详见[帮助文档](https://help.example.com)。以上。' },
    { name: '文件名带点', text: '安装依赖请编辑 package.json 文件。' },
    { name: '小数', text: '圆周率约为 3.14159 取两位是 3.14 元。' },
    { name: '字母后紧跟 !?;', text: '变量 ABC!def … why?not 好吗。' },
    {
      name: '缩进 4 的围栏代码块',
      text: '步骤：\n    ```js\n    const a = 1;\n    ```\n说明。结束。',
    },
    { name: '粗体（清洗缩短文本不漏读）', text: '前文。**非常重要**的内容，请注意。' },
    { name: '代码块（缩进 0）', text: '看这段代码：\n```js\nconst a = 1;\n```\n好的。' },
    { name: '行内代码', text: '配置 `AGENTMATE_LOG_LEVEL` 即可，公式 $a+b$ 不读。' },
    { name: '尾随空格', text: 'Hello world. This is fine. ' },
    { name: '英文段落（句点终止符）', text: 'First one. Second one here. Third.' },
    { name: '收尾引号紧跟终止符', text: '他说："你好！"然后离开。' },
    { name: '多字母带点缩写', text: 'The U.S. Army arrived. She has a Ph.D. Next came.' },
    // P2-2：行内构造跨终止符——终止符落在未闭合的行内标记中间时不提交，
    // 整行推迟到行尾 / endStream 清洗，流式与整篇一致且残片不进合成
    { name: '句末成对粗体跨终止符', text: '**请注意，这个操作不可撤销。** 确认后继续。' },
    { name: '链接跨越终止符', text: '[点击这里。查看详情](https://x.y/z) 后文。' },
    { name: '单星强调包住缩写句点', text: '*Dr. Smith* arrived. Next.' },
    { name: '整句加粗收尾', text: '**整句加粗。**' },
    // 行内构造跨终止符的补充样例：图片 alt、删除线、行内公式、含终止符的
    // URL——终止符落在这些构造中间时不得提交，残片（alt 文本、URL 片段、
    // 标记源码）才不会被送进合成
    { name: '图片在句中', text: '前文。![图](a.png) 后文。' },
    { name: '图片独占一行', text: '![架构图](https://x.com/a.png)\n说明文字。' },
    { name: '删除线跨终止符', text: '~~旧方案。~~ 新方案。' },
    { name: '行内公式跨终止符', text: '展示 $$a。b$$ 结束。后文。' },
    { name: '链接 URL 含问号', text: '详见[文档](https://a.com/p?1=2) 说明。' },
    { name: '链接 URL 含叹号', text: '详见[图集](https://a.com/x!/y) 说明。后文。' },
    // 行首列表标记与孤立标记只该影响停排时机，不该改变切句结果：
    // * 开头的列表行、含孤立 * 的长段落都要与整篇路径一致
    { name: '星号列表行', text: '* 第一项。第二项。第三句。' },
    { name: '长段落含孤立标记', text: '这是一段说明。中间有 * 孤立星号。后面继续。' },
  ])('流式拼接 = 整篇（穷举切点）：$name', ({ text }) => {
    it('穷举所有单切点，分片喂入的句子序列与整篇一致', () => {
      expectStreamEqualsWhole(text, 1)
    })

    it('穷举所有双切点，分片喂入的句子序列与整篇一致', () => {
      expectStreamEqualsWhole(text, 2)
    })

    it('逐字符增量连续喂入（最坏增量粒度），句子序列与整篇一致', () => {
      const whole = splitSpeechSegments(text, { includeRemainder: true }).segments
      const everyChar = Array.from({ length: text.length }, (_, i) => i + 1)
      expect(streamSegments(text, everyChar)).toEqual(whole)
    })

    it('送合成的句子里不残留 Markdown 标记（整篇与流式两条路径都查）', () => {
      const whole = splitSpeechSegments(text, { includeRemainder: true }).segments
      // 流式路径也要查：只查整篇时，流式提交点把构造切开产生的残片
      //（alt 文本、URL 片段、~~ / $$ 源码）漏检，修复前这里照样全绿
      const streamed = streamSegments(
        text,
        Array.from({ length: text.length }, (_, i) => i + 1),
      )
      expect(whole.length).toBeGreaterThan(0)
      for (const segment of [...whole, ...streamed]) {
        expect(segment).not.toContain('**')
        expect(segment).not.toContain('](')
        expect(segment).not.toContain('$$')
        expect(segment).not.toContain('~~')
        expect(segment).not.toContain('![')
        expect(segment).not.toContain('$')
      }
    })
  })
})
