package knowledge

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func TestBigramTokens(t *testing.T) {
	if got := BigramTokens("知识库"); strings.Join(got, ",") != "知识,识库" {
		t.Fatalf("BigramTokens(知识库) = %v", got)
	}
	if got := BigramTokens("猫"); len(got) != 1 || got[0] != "猫" {
		t.Fatalf("BigramTokens(猫) = %v", got)
	}
	if got := BigramTokens("Hello World"); strings.Join(got, ",") != "hello,world" {
		t.Fatalf("BigramTokens(Hello World) = %v", got)
	}
	if got := BigramTokens("AI助手上线"); strings.Join(got, ",") != "ai,助手,手上,上线" {
		t.Fatalf("BigramTokens(混合) = %v", got)
	}
	// 标点被跳过
	if got := BigramTokens("知识、库"); len(got) == 0 {
		t.Fatalf("标点不应导致空结果")
	}
}

func TestBuildTsQuery(t *testing.T) {
	// 少量词元用 AND
	got := BuildTsQuery([]string{"知识", "识库", "知识"})
	if got != `'知识' & '识库'` {
		t.Fatalf("BuildTsQuery AND = %q", got)
	}
	// 超过 6 个词元用 OR
	many := []string{"a", "b", "c", "d", "e", "f", "g"}
	got = BuildTsQuery(many)
	if !strings.Contains(got, "|") || strings.Contains(got, "&") {
		t.Fatalf("BuildTsQuery OR = %q", got)
	}
	if strings.Count(got, "'a'") != 1 {
		t.Fatalf("词元应去重: %q", got)
	}
	// 单引号转义
	got = BuildTsQuery([]string{"o'brien"})
	if got != `'o''brien'` {
		t.Fatalf("引号转义失败: %q", got)
	}
	// 空词元
	if got := BuildTsQuery(nil); got != "" {
		t.Fatalf("空词元应返回空串: %q", got)
	}
}

func TestEstimateTokens(t *testing.T) {
	// 汉字 1 字 1 token
	if got := EstimateTokens("四个汉字"); got != 4 {
		t.Fatalf("EstimateTokens(汉字) = %d", got)
	}
	// 其他字符 4 字符 1 token
	if got := EstimateTokens("abcdefgh"); got != 2 {
		t.Fatalf("EstimateTokens(latin) = %d", got)
	}
	// 混合
	if got := EstimateTokens("猫猫abcd"); got != 3 {
		t.Fatalf("EstimateTokens(混合) = %d", got)
	}
	if got := EstimateTokens(""); got != 0 {
		t.Fatalf("EstimateTokens(空) = %d", got)
	}
}

func TestChunkingConfigNormalize(t *testing.T) {
	// 全缺省 → 默认值
	cfg, err := ChunkingConfig{}.Normalize()
	if err != nil {
		t.Fatalf("Normalize 失败: %v", err)
	}
	if cfg.Strategy != StrategyFixed || cfg.ChunkSize != DefaultChunkSize ||
		cfg.Overlap != DefaultOverlap || cfg.Separator != DefaultSeparator {
		t.Fatalf("默认值不对: %+v", cfg)
	}
	// overlap >= chunk_size 拒绝
	if _, err := (ChunkingConfig{ChunkSize: 200, Overlap: 200}).Normalize(); err == nil {
		t.Fatalf("overlap >= chunk_size 应被拒绝")
	}
	// 非法策略拒绝
	if _, err := (ChunkingConfig{Strategy: "magic"}).Normalize(); err == nil {
		t.Fatalf("非法策略应被拒绝")
	}
}

func TestSplitPagesFixed(t *testing.T) {
	cfg := ChunkingConfig{Strategy: StrategyFixed, ChunkSize: 10, Overlap: 0, Separator: "\n\n"}
	pages := []ParsedPage{{Number: 1, Text: strings.Repeat("字", 25)}}
	chunks := SplitPages(cfg, pages)
	if len(chunks) != 3 {
		t.Fatalf("25 字按 10 字符应切成 3 块，got %d", len(chunks))
	}
	for i, c := range chunks {
		if c.Index != i {
			t.Fatalf("块序号不对: %d", c.Index)
		}
		if n := len([]rune(c.Content)); n > 10 {
			t.Fatalf("块 %d 超预算: %d 字符", i, n)
		}
		if c.Page == nil || *c.Page != 1 {
			t.Fatalf("块 %d 页码不对", i)
		}
	}
}

func TestSplitPagesSeparatorAndTitle(t *testing.T) {
	cfg := ChunkingConfig{Strategy: StrategySeparator, ChunkSize: 20, Overlap: 0, Separator: "\n\n"}
	text := "# 第一章\n这是第一章的正文内容。\n\n# 第二章\n这是第二章的正文内容。"
	chunks := SplitPages(cfg, []ParsedPage{{Number: 1, Text: text}})
	if len(chunks) != 2 {
		t.Fatalf("按空行分隔应切成 2 块，got %d", len(chunks))
	}
	if chunks[0].Section != "第一章" || chunks[1].Section != "第二章" {
		t.Fatalf("section 不对: %q / %q", chunks[0].Section, chunks[1].Section)
	}
	// 标题行不切断：两个块的首行都是完整标题
	if !strings.HasPrefix(chunks[0].Content, "# 第一章") || !strings.HasPrefix(chunks[1].Content, "# 第二章") {
		t.Fatalf("标题行应保留在块首: %q / %q", chunks[0].Content, chunks[1].Content)
	}
}

func TestSplitPagesOverlap(t *testing.T) {
	cfg := ChunkingConfig{Strategy: StrategyFixed, ChunkSize: 10, Overlap: 4, Separator: "\n\n"}
	text := strings.Repeat("字", 30)
	chunks := SplitPages(cfg, []ParsedPage{{Number: 1, Text: text}})
	if len(chunks) < 2 {
		t.Fatalf("应切成多块")
	}
	// 第二块的正文应以第一块的结尾（重叠字符数 4）开头
	tail := string([]rune(chunks[0].Content)[len([]rune(chunks[0].Content))-4:])
	if !strings.HasPrefix(chunks[1].Content, tail) {
		t.Fatalf("第二块应携带重叠: %q vs %q", chunks[1].Content, tail)
	}
}

func TestSplitPagesPageMapping(t *testing.T) {
	cfg := ChunkingConfig{Strategy: StrategyFixed, ChunkSize: 15, Overlap: 0, Separator: "\n\n"}
	pages := []ParsedPage{
		{Number: 1, Text: strings.Repeat("甲", 20)},
		{Number: 2, Text: strings.Repeat("乙", 20)},
	}
	chunks := SplitPages(cfg, pages)
	if len(chunks) != 4 {
		t.Fatalf("每页 20 字按 15 字符应各切 2 块，got %d", len(chunks))
	}
	if chunks[0].Page == nil || *chunks[0].Page != 1 {
		t.Fatalf("第一块应在第 1 页")
	}
	if chunks[2].Page == nil || *chunks[2].Page != 2 {
		t.Fatalf("第三块应在第 2 页")
	}
}

func TestSplitPagesTitleNotCut(t *testing.T) {
	// 标题行恰好跨越块预算边界时，标题行整体留在新块
	cfg := ChunkingConfig{Strategy: StrategyFixed, ChunkSize: 8, Overlap: 0, Separator: "\n\n"}
	text := strings.Repeat("字", 8) + "\n## 标题行\n" + strings.Repeat("字", 8)
	chunks := SplitPages(cfg, []ParsedPage{{Number: 1, Text: text}})
	var titleChunk *Chunk
	for i := range chunks {
		if strings.Contains(chunks[i].Content, "## 标题行") {
			titleChunk = &chunks[i]
		}
	}
	if titleChunk == nil {
		t.Fatalf("标题应完整出现在某个块里")
	}
	if !strings.Contains(titleChunk.Content, "## 标题行\n") || !strings.HasSuffix(titleChunk.Content, "## 标题行") {
		// 标题行必须整行出现（不出现「## 标」/「题行」劈开的情况）
		if strings.Contains(titleChunk.Content, "## 标\n") || strings.Contains(titleChunk.Content, "题行") &&
			!strings.Contains(titleChunk.Content, "## 标题行") {
			t.Fatalf("标题行被切断: %q", titleChunk.Content)
		}
	}
	if titleChunk.Section != "标题行" {
		t.Fatalf("section 应取标题正文: %q", titleChunk.Section)
	}
}

// sevenSectionDoc 复刻编排者实测的那份带标题文档：一个文档标题加七个
// 章节，约 840 字，超出默认块大小 800。旧逻辑（fixed、块 800、重叠 120）
// 会把它切成两块：第一块从文档标题一路包进后面的章节，第二块以携带的
// 上一块尾部开头（从行中间切断）并重复跨越块边界的那条问答。
const sevenSectionDoc = `# AgentMate 内部报销制度（试行）

## 一、总则
为规范公司日常费用报销流程，明确报销标准与审批权限，结合公司经营实际情况，特制定本制度。本制度适用于全体正式员工与实习生，各部门负责人负责本部门的报销初审与日常宣导。报销标准如有调整，以财务部发布的最新通知为准。

## 二、报销范围
报销范围包括交通费、住宿费、餐费、办公用品费与客户招待费。凡与工作无关的个人消费一律不予报销，生日礼品与部门聚餐费用另行按年度预算执行，不在本制度范围内。出差期间的市内交通按实报销，长途交通以火车硬席、经济舱为上限标准。

## 三、审批流程
员工报销须先在系统内提交电子单据并上传发票照片。金额不超过五百元的由部门负责人审批；超过五百元且不超过两千元的由分管副总审批；超过两千元的须由总经理审批，并经财务复核后付款。审批人应在三个工作日内完成审批，超时未审批的按系统提醒逐级提示。

## 四、票据要求
发票抬头须为公司全称，抬头或税号错误的票据一律退回。电子发票须提交可查验的原文件，截图不予受理。连号票据须附情况说明，同一供应商的连号票据一个月内超过三张的须提前报备。票据内容须与报销事由一致，涂改、伪造的票据一律不予受理并追责。

## 五、报销时限
费用发生后应在三十日内提交报销申请，跨年度费用原则上不再受理。出差费用应在返岗后七个工作日内提交，逾期未提交的视为放弃报销，确有特殊原因的须经分管副总书面批准后补办，并在下一月度内完成补交。

## 六、违规处理
虚报、冒领报销费用属于严重违纪，一经查实除全额追回外，还将视情节轻重给予警告直至解除劳动合同的处分。协助虚构报销事由或提供虚假票据的同事，按同一条款追究责任，部门负责人知情不报的一并处理。

## 七、常见问题
问：发票丢失怎么办？
答：可凭消费凭证与情况说明申请特殊审批，经部门负责人与财务负责人共同签字后按标准的八成报销。
问：审批超时怎么办？
答：系统内超过三个工作日未审批的单据将自动升级至上一级审批人处理。`

// qaLossReimbursement 与 qaApprovalTimeout 是「七、常见问题」里两条完整的
// 问答（问与答相邻两行），用于断言整条问答不被重叠携带重复进两个分块。
const qaLossReimbursement = "问：发票丢失怎么办？\n答：可凭消费凭证与情况说明申请特殊审批，经部门负责人与财务负责人共同签字后按标准的八成报销。"
const qaApprovalTimeout = "问：审批超时怎么办？\n答：系统内超过三个工作日未审批的单据将自动升级至上一级审批人处理。"

// splitNonBlankLines 按行拆分文本并丢弃空行。
func splitNonBlankLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// isWholeLineOf 判断 line 是否为 text 里的一整行（不带行中间截断）。
func isWholeLineOf(line, text string) bool {
	return strings.Contains("\n"+text+"\n", "\n"+line+"\n")
}

func TestSplitPagesSectionAware(t *testing.T) {
	cfg, _ := (ChunkingConfig{}).Normalize() // fixed、块 800、重叠 120，与现状证据同配置
	chunks := SplitPages(cfg, []ParsedPage{{Number: 1, Text: sevenSectionDoc}})
	total := len([]rune(sevenSectionDoc))
	maxChunks := (total+cfg.ChunkSize-1)/cfg.ChunkSize + 1
	if len(chunks) < 2 {
		t.Fatalf("约 %d 字的文档应切成至少 2 块，got %d", total, len(chunks))
	}
	if len(chunks) > maxChunks {
		t.Fatalf("分块数 %d 超过 ceil(总字符/块大小)+1 = %d", len(chunks), maxChunks)
	}
	full := ""
	for i, c := range chunks {
		if c.Index != i {
			t.Fatalf("块序号不对: %d", c.Index)
		}
		first := firstLine(c.Content)
		// 每个分块以标题行开头，且首行是原文里完整的一行（不从行中间开始）
		if !isTitleLine(first) {
			t.Fatalf("分块 %d 不以标题行开头: %q", i, first)
		}
		if !isWholeLineOf(first, sevenSectionDoc) {
			t.Fatalf("分块 %d 的首行不是原文完整行: %q", i, first)
		}
		if p := len([]rune(c.Content)); p > cfg.ChunkSize+cfg.ChunkSize/10 {
			t.Fatalf("分块 %d 超出预算 10%%: %d 字符", i, p)
		}
		if c.Page == nil || *c.Page != 1 {
			t.Fatalf("分块 %d 页码不对", i)
		}
		full += c.Content + "\n"
	}
	// 第一块从文档标题开始，section 记文档标题
	if !strings.HasPrefix(chunks[0].Content, "# AgentMate 内部报销制度（试行）") {
		t.Fatalf("第一块应以文档标题开头: %q", firstLine(chunks[0].Content))
	}
	if chunks[0].Section != "AgentMate 内部报销制度（试行）" {
		t.Fatalf("第一块 section 应取文档标题: %q", chunks[0].Section)
	}
	// 「七、常见问题」的整条问答只出现在一个分块里
	if n := strings.Count(full, qaLossReimbursement); n != 1 {
		t.Fatalf("发票丢失问答应只出现 1 次，got %d", n)
	}
	if n := strings.Count(full, qaApprovalTimeout); n != 1 {
		t.Fatalf("审批超时问答应只出现 1 次，got %d", n)
	}
	if n := strings.Count(full, "## 七、常见问题"); n != 1 {
		t.Fatalf("「七、常见问题」标题应只出现 1 次，got %d", n)
	}
	// 不丢行、不造行：原文每个非空行都出现在分块里，且分块里的每行都是
	// 原文的完整行（重叠携带允许整行重复，这里断言的是覆盖与不劈行）
	for _, line := range splitNonBlankLines(sevenSectionDoc) {
		if !strings.Contains(full, line) {
			t.Fatalf("原文行被丢弃: %q", line)
		}
	}
	for _, c := range chunks {
		for _, line := range splitNonBlankLines(c.Content) {
			if !isWholeLineOf(line, sevenSectionDoc) {
				t.Fatalf("分块 %d 出现原文之外的行或半行: %q", c.Index, line)
			}
		}
	}
}

func TestSplitPagesContextTitleOnContinuation(t *testing.T) {
	// 超长章节被硬切成续切块：续切块在块首补所属标题行，重叠携带按整行
	// 对齐（第二块的正文从上一块尾部的完整行开始，不从行中间开始）。
	cfg := ChunkingConfig{Strategy: StrategyFixed, ChunkSize: 100, Overlap: 15, Separator: "\n\n"}
	longLine := strings.Repeat("勤", 30) // 每行 30 字符，正文共 4 行
	doc := "# 制度汇编\n\n## 第一章 考勤管理\n" +
		longLine + "\n" + longLine + "\n" + longLine + "\n" + longLine +
		"\n\n## 第二章 薪酬保密\n员工薪酬信息属于公司机密不得相互打探。\n泄露他人薪酬信息的将视情节给予相应处分。"
	chunks := SplitPages(cfg, []ParsedPage{{Number: 1, Text: doc}})
	if len(chunks) != 3 {
		t.Fatalf("应切成 3 块（第二章前的标题结块 + 第一章中途超预算结块），got %d", len(chunks))
	}
	want := []string{
		"# 制度汇编\n## 第一章 考勤管理\n" + longLine + "\n" + longLine,
		// 续切块：块首补所属标题行，随后是按整行携带的重叠（完整一行，
		// 携带与正文之间保留既有的一行分隔）
		"## 第一章 考勤管理\n" + longLine + "\n\n" + longLine + "\n" + longLine,
		"## 第二章 薪酬保密\n员工薪酬信息属于公司机密不得相互打探。\n泄露他人薪酬信息的将视情节给予相应处分。",
	}
	for i, c := range chunks {
		if c.Content != want[i] {
			t.Fatalf("分块 %d 内容不符:\n got %q\nwant %q", i, c.Content, want[i])
		}
		if n := len([]rune(c.Content)); n > cfg.ChunkSize+cfg.ChunkSize/10 {
			t.Fatalf("分块 %d 超出预算 10%%: %d 字符", i, n)
		}
	}
	// 续切块的 section 与页码仍按首个真实单位取
	if chunks[1].Section != "第一章 考勤管理" {
		t.Fatalf("续切块 section 应取所属章节: %q", chunks[1].Section)
	}
	if chunks[1].Page == nil || *chunks[1].Page != 1 {
		t.Fatalf("续切块页码不对")
	}
	// 重叠携带是完整的一行：4 个真实行 + 1 个携带行
	if n := strings.Count(fullContent(chunks), longLine); n != 5 {
		t.Fatalf("正文行共 4 行，携带整行重复 1 次应出现 5 次，got %d", n)
	}
}

// fullContent 把分块内容按顺序拼起来（测试辅助）。
func fullContent(chunks []Chunk) string {
	parts := make([]string, 0, len(chunks))
	for _, c := range chunks {
		parts = append(parts, c.Content)
	}
	return strings.Join(parts, "\n")
}

func TestOverlapCarryLineAligned(t *testing.T) {
	// 起点落在行中间时退到行首：宁可略超 overlap，也不从行中间切断
	if got := overlapCarry("aaaa\nbbbbbb\ncccc", 5); got != "bbbbbb\ncccc" {
		t.Fatalf("应从行首携带: %q", got)
	}
	// 起点恰好落在换行符上：下一行整行携带
	if got := overlapCarry("一二三\n四五六", 2); got != "四五六" {
		t.Fatalf("应取下一整行: %q", got)
	}
	// 单行文本退无可退：整行携带
	if got := overlapCarry("abcdef", 3); got != "abcdef" {
		t.Fatalf("单行应整行携带: %q", got)
	}
	// 整块不足 overlap：全部携带；overlap 非正或空串：不携带
	if got := overlapCarry("abc", 10); got != "abc" {
		t.Fatalf("不足 overlap 应全部携带: %q", got)
	}
	if got := overlapCarry("abc", 0); got != "" {
		t.Fatalf("overlap 为 0 不应携带: %q", got)
	}
	if got := overlapCarry("", 5); got != "" {
		t.Fatalf("空串不应携带: %q", got)
	}
}

func TestSplitPagesPlainTextUnchanged(t *testing.T) {
	// 无标题纯文本：行为与改动前一致——按行贪心累积、不补标题、
	// 行内容原样保留。
	cfg := ChunkingConfig{Strategy: StrategyFixed, ChunkSize: 7, Overlap: 0, Separator: "\n\n"}
	text := "aaa\nbbb\nccc\nddd"
	chunks := SplitPages(cfg, []ParsedPage{{Number: 3, Text: text}})
	if len(chunks) != 2 {
		t.Fatalf("4 行短文本按 7 字符应切成 2 块，got %d", len(chunks))
	}
	if chunks[0].Content != "aaa\nbbb" || chunks[1].Content != "ccc\nddd" {
		t.Fatalf("纯文本分块内容不符: %q / %q", chunks[0].Content, chunks[1].Content)
	}
	for _, c := range chunks {
		if c.Section != "" {
			t.Fatalf("无标题文本 section 应为空: %q", c.Section)
		}
		if c.Page == nil || *c.Page != 3 {
			t.Fatalf("页码应取 3")
		}
	}
}

func TestBuiltinParser(t *testing.T) {
	data := []byte("# 标题\n\n正文内容，纯文本。")
	src, err := BuiltinParser().Extract(context.Background(), KindMD, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("md 解析失败: %v", err)
	}
	if len(src.Pages) != 1 || src.Pages[0].Number != 1 {
		t.Fatalf("纯文本应只有一页")
	}
	if src.CharCount == 0 {
		t.Fatalf("字符数不应为 0")
	}
	// pdf 走内置解析器报「暂不支持的格式」
	if _, err := BuiltinParser().Extract(context.Background(), "pdf", bytes.NewReader(data), int64(len(data))); err == nil {
		t.Fatalf("pdf 应被内置解析器拒绝")
	} else if errs.From(err).Code != errUnsupportedFormat.Code {
		t.Fatalf("错误码应为 unsupported_format，got %d", errs.From(err).Code)
	}
	// 二进制内容标记可疑
	binary := []byte{0x00, 0x01, 0x02, 0x03, 0x00, 0x01}
	src, err = BuiltinParser().Extract(context.Background(), KindTXT, bytes.NewReader(binary), int64(len(binary)))
	if err != nil {
		t.Fatalf("txt 解析失败: %v", err)
	}
	if !src.Suspicious {
		t.Fatalf("二进制内容应标记可疑")
	}
}
