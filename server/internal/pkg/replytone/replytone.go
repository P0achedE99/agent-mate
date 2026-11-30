// Package replytone 是「回复语气」的公共定义（S2 情绪语气自适应）：
// agents（智能体侧校验）、auth（用户偏好校验）与 chat（提示词渲染）三个
// 模块共用同一份取值清单、长度上限与不可见字符清洗，杜绝三份手抄漂移
// （三个业务包互相不能 import，公共基础能力按仓库规约放 internal/pkg）。
// 取值与迁移 000059 的 ck_agents_tone CHECK 约束一致，改动必须三处同步：
// 本包 + 迁移 + 契约（openapi.yaml 的 ReplyTone 枚举）。
package replytone

import (
	"strings"
	"unicode"
)

// 回复语气取值，与迁移 000059 的 ck_agents_tone CHECK 一致。
const (
	// Auto 自适应：按用户消息透出的状态换语气（用户级偏好的默认值）。
	Auto = "auto"
	// Warm 温暖亲切。
	Warm = "warm"
	// Professional 专业严谨。
	Professional = "professional"
	// Concise 简洁直接。
	Concise = "concise"
	// Playful 轻松幽默。
	Playful = "playful"
	// Gentle 温柔耐心。
	Gentle = "gentle"
	// Custom 自定义：按 tone_custom 的描述回复。
	Custom = "custom"
)

// Known 是全部合法取值（含 auto）。
var Known = []string{Auto, Warm, Professional, Concise, Playful, Gentle, Custom}

// MaxCustomRunes 是 custom 描述的长度上限（清洗并去首尾空白后按字符数计），
// 与迁移 000059 的 ck_agents_tone_custom_len 和契约 maxLength 一致。
const MaxCustomRunes = 100

// StripInvisible 剔除不可见字符：控制字符（unicode.IsControl，含 NUL、
// 换行/制表类、DEL 与 C1 区）与 Unicode 格式字符（Cf：零宽字符、bidi
// 覆盖符与定向标记、BOM 等）。这些字符原样落库要么直接失败（NUL 进
// jsonb/text 都是 500），要么进接口响应与系统提示词；写入侧一律先剔除
// 再做 trim 与限长。注意换行 U+000A/U+000D 也是控制字符——custom 描述
// 语义上是单行文本，剔除即可；渲染侧的折行防御另行处理 U+2028/U+2029
// （Zl/Zp，不在控制与格式字符之列）。
func StripInvisible(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// IsKnown 判断取值是否在合法清单内。
func IsKnown(tone string) bool {
	for _, k := range Known {
		if k == tone {
			return true
		}
	}
	return false
}
