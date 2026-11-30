package memory

import (
	"database/sql/driver"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Vector 是 pgvector 的向量值类型（固定 1024 维，列定义见迁移 000013）。
// 仓库没有引入 pgvector-go 依赖，这里按 pgvector 的文本字面量格式
// （如 "[0.1,0.2,0.3]"）经 driver.Valuer / sql.Scanner 读写：
// 写入时参数按列类型 vector 解析，读取时驱动返回同格式的文本输出。
type Vector []float32

// Value 实现 driver.Valuer：空向量写 NULL。定点格式（'f'）输出，
// 不用科学计数法（数据库两种都接受，定点更直观也便于排查）。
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

// CosineSimilarity 计算两条向量的余弦相似度；长度不一致或零向量返回 0
// （调用方只在同为 1024 维的模型输出之间比较，异常情况按不相似处理）。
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
