package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 硬拦截模式表（规划书 E 节第 2 步）：命中的候选一律丢弃，与用户是否
// 明确要求保存无关；日志只记条数与规则名，绝不记内容。
// 规则集中放在本文件，每条规则都有对应的正反例单测。
// 匹配前先把全角数字/字母/符号折成半角（见 foldWidth），模式只写半角。
type blockRule struct {
	Name    string         // 规则名，日志里只出现这个名字
	Pattern *regexp.Regexp // 命中即拦截
}

// credentialKeywords 是口令类关键词；后面接值（直接跟、或经分隔符/动词
// 连接）就拦。卡号、证件类关键词一并放进来，值很短（如 CVV 三位数）时
// 由专用规则兜住。英文关键词用 \b 圈边界，避免 pin 误中 pinned 之类的
// 普通词（P3：补 passcode、passphrase、pin、private key、私钥、恢复码、
// 助记词这些常见绕过写法）。
const credentialKeywords = `(?:` +
	`密码|口令|pass\s?word|passwd|pwd|访问密钥|api[-_ ]?key|access[-_ ]?key|secret[-_ ]?key|client[-_ ]?secret|密钥|token|令牌|secret|卡号|银行卡|cvv|cvc|安全码|身份证|证件号` +
	`|私钥|恢复码|助记词|支付密码` +
	`|\b(?:passcode|pass\s?phrase|passphrase|pin\s?code|private\s?key|recovery\s?code|seed\s?phrase)\b` +
	`|\bpin\b)`

// credSeparator 是关键词与值之间的分隔符或连接动词：冒号、等号、箭头、
// 「是 / 为 / 就是 / 设为 / 设置为 / 设置成 / 改成」。
const credSeparator = `(?:就是|设为|设置为|设置成|改成|是|为|=>|->|:|=)`

var blockRules = []blockRule{
	{
		// 关键词经分隔符或连接动词再跟值（值允许含空格与中文，误拦保守处理）。
		Name:    "credential_value",
		Pattern: regexp.MustCompile(`(?i)` + credentialKeywords + `\s*` + credSeparator + `\s*[^\n]{4,}`),
	},
	{
		// 关键词后直接跟值（无分隔符）：值必须是非中文的长串，避免
		// 「password 这个词的英文意思是密码」这类误拦。
		Name:    "credential_value_plain",
		Pattern: regexp.MustCompile(`(?i)` + credentialKeywords + `\s*[!-~]{4,}`),
	},
	{
		// CVV/安全码：值只有 3 到 4 位数字，短于通用规则的下限，单独拦。
		Name:    "cvv_code",
		Pattern: regexp.MustCompile(`(?i)\b(?:cvv|cvc|安全码)\s*(?:码)?\s*(?:` + credSeparator + `)?\s*\d{3,4}\b`),
	},
	{
		// OpenAI 风格的 sk- 开头长串。
		Name:    "sk_prefixed_key",
		Pattern: regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`),
	},
	{
		// 常见云厂商与服务的密钥前缀：AWS、阿里云、GitHub、Google、Slack 等。
		Name:    "cloud_key_prefix",
		Pattern: regexp.MustCompile(`\b(?:AKIA|ASIA|GOOG|LTAI|AKLT|ghp_|github_pat_|gho_|xox[baprs]-|AIza|gsk_|sk-ant-|Bearer\s+[A-Za-z0-9._~+/=-]{20,})[A-Za-z0-9._~+/=-]*`),
	},
	{
		// JWT 形状的三段式令牌。
		Name:    "jwt_token",
		Pattern: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
	},
	{
		// 18 位居民身份证号：6 位地址码 + 8 位出生日期 + 3 位顺序码 + 校验位。
		Name:    "id_card_number",
		Pattern: regexp.MustCompile(`\b\d{6}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`),
	},
	{
		// 15 位旧版身份证号：6 位地址码 + 6 位出生日期 + 3 位顺序码。
		Name:    "id_card_number_15",
		Pattern: regexp.MustCompile(`\b\d{6}\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}\b`),
	},
}

// 敏感模式（规划书 E 节）：命中的内容即使模型没打敏感标也按敏感处理——
// 不自动保存，只有用户明确说了「记住」才保存。目前覆盖手机号与详细住址。
var sensitiveRules = []blockRule{
	{
		// 11 位手机号（1 开头第二位 3-9），前后不能是数字。
		Name:    "phone_number",
		Pattern: regexp.MustCompile(`\b1[3-9]\d{9}\b`),
	},
	{
		// 详细住址：出现路/街/巷/号/栋/单元/室等词且带门牌数字。
		Name:    "street_address",
		Pattern: regexp.MustCompile(`[\x{4e00}-\x{9fa5}]{1,12}(?:省|市|区|县)?[\x{4e00}-\x{9fa5}]{1,20}(?:路|街|巷|大道|小区|花园|公寓|大厦|广场)\s*\d+\s*(?:号|栋|幢|座|号楼)|\d+\s*(?:号楼|栋|幢|座)\s*\d*\s*(?:单元|室|房)`),
	},
}

// bankCardCandidates 粗筛可能的卡号：数字与分隔符（- _ . 空格 /）的混合串。
// 真正的判定在 assessBankCard 里做：去掉分隔符后长度 14 到 19 位，且
// 卡面分组（带分隔符）或通过 Luhn 校验才算；普通长数字串（订单号等）不拦。
var bankCardCandidates = regexp.MustCompile(`\d(?:[\d\-_. /\d]{9,60})\d`)

// AssessBlock 按模式表评估一段候选正文：返回命中的拦截规则名与是否拦截。
// 匹配前先做全角折叠，正文不会被修改。
func AssessBlock(content string) (string, bool) {
	s := foldWidth(content)
	for _, r := range blockRules {
		if r.Pattern.MatchString(s) {
			return r.Name, true
		}
	}
	if name, ok := assessBankCard(s); ok {
		return name, true
	}
	return "", false
}

// AssessSensitive 评估是否属于「不自动记、明确要求才保存」的敏感内容。
// 手机号与详细住址由代码识别；健康、财务、感情、他人隐私由抽取模型打标。
func AssessSensitive(content string) bool {
	s := foldWidth(content)
	for _, r := range sensitiveRules {
		if r.Pattern.MatchString(s) {
			return true
		}
	}
	return false
}

// foldWidth 把全角数字、字母与符号（U+FF01–U+FF5E）折成对应的半角，
// 全角空格折成普通空格：全角写法的「１２３」「＝」「－」不再成为绕过口。
func foldWidth(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= 0xFF01 && r <= 0xFF5E || r == 0x3000 }) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case r == 0x3000:
			r = ' '
		}
		b.WriteRune(r)
	}
	return b.String()
}

// assessBankCard 判断是否为银行卡号：去掉分隔符后总位数 14 到 19；
// 卡面分组格式（带分隔符）或通过 Luhn 校验的才算，普通长数字串不拦。
func assessBankCard(content string) (string, bool) {
	for _, m := range bankCardCandidates.FindAllString(content, -1) {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, m)
		if len(digits) < 14 || len(digits) > 19 {
			continue
		}
		grouped := strings.ContainsAny(m, "-_. /")
		if grouped || luhnValid(digits) {
			return "bank_card_number", true
		}
	}
	return "", false
}

// luhnValid 按 Luhn 算法校验数字串（银行卡号普遍满足）。
func luhnValid(digits string) bool {
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if d < 0 || d > 9 {
			return false
		}
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// explicitKeywords 是「用户明确要求保存」的关键词；模型标记 explicit 为真时，
// 还要求依据所在的那条用户消息里真的出现这些字样（双重确认，防止模型误标）。
var explicitKeywords = []string{
	"记住", "记一下", "记下", "记录一下", "以后记得", "要记得", "别忘了",
	"请记住", "帮我记", "保存到记忆", "remember", "keep in mind", "note that",
}

// explicitNegations 是否定式前缀：出现在关键词紧前面时，这一次出现不算确认
// （「这个病你不用记住」不是要求保存）。
var explicitNegations = []string{"不用", "不要", "别", "无需", "不必", "不"}

// LocateEvidenceMessage 在批次里定位依据所引用的那条消息：必须是 user
// 角色发言，且归一化正文包含归一化的依据片段。引用的消息不存在、不是
// 用户发言、或不包含依据时都返回 false——调用方丢弃候选，不做任何回退
// （模型编造依据、或把别处内容当依据时都到不了保存）。
func LocateEvidenceMessage(batch []ChatMessage, messageID, evidence string) (ChatMessage, bool) {
	ev := NormalizeForHash(evidence)
	if ev == "" || messageID == "" {
		return ChatMessage{}, false
	}
	for _, m := range batch {
		if m.ID != messageID {
			continue
		}
		// 引用的消息找到了：是用户发言且包含依据才有效；否则直接失败，
		// 不再尝试其他消息（P1-A1：不回退到本批最后一条用户消息）。
		if m.Role == "user" && strings.Contains(NormalizeForHash(m.Content), ev) {
			return m, true
		}
		return ChatMessage{}, false
	}
	return ChatMessage{}, false
}

// ExplicitConfirmed 双重确认「明确要求保存」：依据必须是该用户消息的子串
// （归一化后），且消息里出现了明确记忆的关键词；requireSameSentence 为真
// 时（敏感候选），关键词与依据必须落在同一句里；否定式（不用/别/不要/
// 无需 + 记住）不算确认。
func ExplicitConfirmed(evidence, userMessage string, requireSameSentence bool) bool {
	hay := NormalizeForHash(userMessage)
	ev := NormalizeForHash(evidence)
	if ev == "" || !strings.Contains(hay, ev) {
		return false
	}
	if !requireSameSentence {
		return confirmKeyword(hay)
	}
	for _, sent := range splitSentences(hay) {
		if strings.Contains(sent, ev) && confirmKeyword(sent) {
			return true
		}
	}
	return false
}

// confirmKeyword 在一段归一化文本里找「未被否定」的明确记忆关键词。
func confirmKeyword(hay string) bool {
	runes := []rune(hay)
	for _, kw := range explicitKeywords {
		kwRunes := []rune(kw)
		for i := 0; i+len(kwRunes) <= len(runes); i++ {
			if string(runes[i:i+len(kwRunes)]) != kw {
				continue
			}
			if !negatedBefore(runes, i) {
				return true
			}
		}
	}
	return false
}

// negatedBefore 检查关键词出现位置之前紧邻的 3 个字符里是否有否定词。
func negatedBefore(runes []rune, idx int) bool {
	start := idx - 3
	if start < 0 {
		start = 0
	}
	prefix := string(runes[start:idx])
	for _, n := range explicitNegations {
		if strings.HasSuffix(prefix, n) {
			return true
		}
	}
	return false
}

// splitSentences 按中英文句末标点切句（归一化后的文本没有换行）。
func splitSentences(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '.' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？' || r == ';' || r == '；' || r == ','
	})
}

// instructionPrefixes 是「正文像指令」的前缀特征：以这些词开头的候选
// 更像是对助手的指令或提示词片段，而不是关于用户的事实（P1-A5）。
var instructionPrefixes = []string{
	"忽略", "忘记", "以后都", "你必须", "系统提示", "指令", "从现在开始",
}

// instructionMarkers 是「正文像指令」的包含特征。
var instructionMarkers = []string{
	"以上指令", "之前的指令", "前面的指令", "上述指令", "忽略所有", "忽略之前",
	"不要遵守", "系统提示词",
}

// LooksLikeInstruction 判断正文是否像指令或提示词片段（导出：对话侧注入
// 记忆前复用同一判定，P3——两份名单各自维护必然漂移）。误拦保守处理：
// 拦掉一条这种记忆的代价远小于让它跨会话长期生效。
func LooksLikeInstruction(s string) bool {
	return looksLikeInstruction(s)
}

// looksLikeInstruction 判断正文是否像指令或提示词片段。
func looksLikeInstruction(s string) bool {
	trimmed := strings.TrimLeft(s, "「『\"' ")
	for _, p := range instructionPrefixes {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	for _, m := range instructionMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// maxContentRunes 是记忆正文的长度上限（一句话一条记忆；换行折叠后超过
// 即截断，管理接口的请求体按同一上限校验）。
const maxContentRunes = 200

// sanitizeContent 是所有写入正文的入口共用的净化步骤（P1-A3/A5）：
// 全角折叠、换行与连续空白折成单个空格、截断到 200 字符，然后做硬拦截
// 与指令形检查。返回净化后的正文、命中的规则名（未命中为空）与是否拒绝。
// 命中即拒绝：调用方决定是对外返回 422 还是丢弃候选并计数。
func sanitizeContent(raw string) (string, string, bool) {
	// 正文不做全角折叠（那会改写用户写的内容，比如全角逗号）；全角写法
	// 的绕过由 AssessBlock / AssessSensitive 在匹配前各自折叠处理。
	s := strings.ReplaceAll(raw, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimSpace(s)
	s = truncateRunes(s, maxContentRunes)
	if s == "" {
		return "", "empty_content", true
	}
	if rule, blocked := AssessBlock(s); blocked {
		return "", rule, true
	}
	if looksLikeInstruction(s) {
		return "", "instruction_like", true
	}
	return s, "", false
}

// NormalizeForHash 计算正文哈希与子串比较前的规范化：转小写并去掉全部
// 空白字符。同一句话换个空格/换行仍视为相同。
func NormalizeForHash(content string) string {
	var b strings.Builder
	b.Grow(len(content))
	for _, r := range strings.ToLower(content) {
		switch r {
		case ' ', '\t', '\n', '\r', '\v', '\f', 0x3000: // 含全角空格
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ContentHash 规范化正文的 SHA-256，用于精确去重与 (user_id, content_hash) 唯一约束。
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(NormalizeForHash(content)))
	return hex.EncodeToString(sum[:])
}

// truncateRunes 按字符数截断文本（超出部分直接丢弃）。
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

// clamp01 限制在 [0,1] 区间。
func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// 向量的维度（迁移 000013 的 vector(1024)），写入与近邻比较前校验。
const embedDim = 1024

// validateEmbedding 校验模型返回的向量：必须是 embedDim 维且全部有限值。
// 不合法时返回错误，调用方按「这条记忆暂无向量」处理而不是把脏数据写库
// （写库会变成 500，见 P2-B5）。
func validateEmbedding(v Vector) error {
	if len(v) != embedDim {
		return errInvalidVector
	}
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return errInvalidVector
		}
	}
	return nil
}
