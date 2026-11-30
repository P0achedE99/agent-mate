package knowledge

import (
	"database/sql/driver"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// Vector 是 pgvector 的向量值类型（维度不固定，随知识库锁定的模型）。
// 仓库没有引入 pgvector-go 依赖，按 pgvector 的文本字面量格式
// （如 "[0.1,0.2,0.3]"）经 driver.Valuer / sql.Scanner 读写；查询侧用
// 「参数 :: vector」显式转型（见 repo.go 的近邻查询）。
type Vector []float32

// Value 实现 driver.Valuer：空向量写 NULL。定点格式输出，不用科学计数法。
func (v Vector) Value() (driver.Value, error) {
	if len(v) == 0 {
		return nil, nil
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String(), nil
}

// Scan 实现 sql.Scanner：接受 pgvector 的文本输出（[]byte 或 string）。
func (v *Vector) Scan(src any) error {
	if src == nil {
		*v = nil
		return nil
	}
	var s string
	switch t := src.(type) {
	case []byte:
		s = string(t)
	case string:
		s = t
	default:
		return fmt.Errorf("向量列的驱动输出类型不支持: %T", src)
	}
	parsed, err := ParseVector(s)
	if err != nil {
		return err
	}
	*v = parsed
	return nil
}

// ParseVector 解析 pgvector 文本格式 "[a,b,c]"（方括号可省略）。
func ParseVector(s string) (Vector, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make(Vector, 0, len(parts))
	for _, p := range parts {
		x, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil, fmt.Errorf("向量分量解析失败: %w", err)
		}
		out = append(out, float32(x))
	}
	return out, nil
}

// CosineSimilarity 计算两条向量的余弦相似度；长度不一致或零向量返回 0。
func CosineSimilarity(a, b Vector) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// isHan 判断是否汉字（检索切分只针对汉字做双字词元）。
func isHan(r rune) bool { return unicode.Is(unicode.Han, r) }

// BigramTokens 把文本切成检索词元：连续汉字按「相邻两个汉字一个词元」
// 滑窗切分（单个汉字自成一词元）；非汉字按连续的字母/数字整词切分并小写。
// 仓库的 PostgreSQL 镜像没有中文分词扩展，双字切分让「知识库」能同时命中
// 「知识」「识库」两个词元，不依赖扩展即可做到中文友好。
func BigramTokens(text string) []string {
	runes := []rune(strings.ToLower(text))
	out := make([]string, 0, len(runes)/2+8)
	i := 0
	for i < len(runes) {
		r := runes[i]
		switch {
		case isHan(r):
			// 收集连续汉字段做滑窗：相邻两个汉字一个词元；段长为 1 时
			// 单字自成一词元（已并入大词元的字符不再重复输出）
			j := i + 1
			for j < len(runes) && isHan(runes[j]) {
				j++
			}
			if j-i == 1 {
				out = append(out, string(runes[i]))
			} else {
				for k := i; k+1 < j; k++ {
					out = append(out, string(runes[k:k+2]))
				}
			}
			i = j
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			j := i + 1
			// 汉字虽然也是 Letter，但归上一个分支做双字切分，不并入整词
			for j < len(runes) && !isHan(runes[j]) && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j])) {
				j++
			}
			out = append(out, string(runes[i:j]))
			i = j
		default:
			i++
		}
	}
	return out
}

// SegmentText 把词元用空格连接（写 search_tsv 前的文本形态）。
func SegmentText(text string) string {
	return strings.Join(BigramTokens(text), " ")
}

// maxQueryTerms 是关键词检索查询串的词元数上限：超出的词元丢弃。
// 中文双字切分的查询词元极多（一句 20 字就有 19 个），全部 AND 会把
// 召回压到 0，全部 OR 又几乎没有过滤力；6 个词元以内的 AND 通常正好
// 覆盖一个短语。
const maxQueryTerms = 6

// BuildTsQuery 把查询词元拼成 to_tsquery('simple', ?) 的查询串：
// 去重后不超过 6 个词元用 &（AND，过滤力优先），更多时用 |（OR，保召回）。
// 词元用单引号包裹并转义内部单引号，防止词元里的特殊字符破坏 tsquery 语法。
// 没有有效词元时返回空串（调用方跳过关键词检索）。
func BuildTsQuery(tokens []string) string {
	seen := make(map[string]bool, len(tokens))
	uniq := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		uniq = append(uniq, t)
	}
	if len(uniq) == 0 {
		return ""
	}
	op := " & "
	if len(uniq) > maxQueryTerms {
		op = " | "
	}
	quoted := make([]string, len(uniq))
	for i, t := range uniq {
		quoted[i] = "'" + strings.ReplaceAll(t, "'", "''") + "'"
	}
	return strings.Join(quoted, op)
}

// EstimateTokens 估算文本的 token 数：汉字约 1 字 1 token，其他字符按
// 4 字符 1 token（向上取整）。分块大小、重叠与向量化批次预算都用它计量。
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	han, other := 0, 0
	for _, r := range text {
		if isHan(r) {
			han++
		} else {
			other++
		}
	}
	return han + (other+3)/4
}
