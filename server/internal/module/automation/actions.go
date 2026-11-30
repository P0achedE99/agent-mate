// actions.go：触发器与动作的校验、webhook 触发令牌的生成与哈希、
// webhook 动作密钥的加密与脱敏、输出截断。
//
// 密钥保护与 MCP 模块的鉴权头同一套做法：入库前 AES-GCM 加密（关联数据
// AAD=自动化 ID，防止密文在记录之间被调换后仍可解），只存密文与掩码；
// 明文只在写入时出现，读取只返回是否已设置与掩码。
package automation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// maxOutputBytes 是运行记录 output 的上限（读取与写入都以它截断）。
const maxOutputBytes = 64 << 10

// maxActions 是动作数组的上限（契约：0-5 个，按顺序执行）。
const maxActions = 5

// onceMaxHorizon 是 once 触发器 run_at 的最远期限：晚于现在且不超过
// 365 天（契约口径），避免存进一个远期到没有执行意义、还长期占着调度
// 扫描的时刻。
const onceMaxHorizon = 365 * 24 * time.Hour

// webhookTokenBytes 是入站触发令牌的随机字节数：32 字节（256 位熵），
// base64url 无填充编码后 43 个字符。
const webhookTokenBytes = 32

// validateTrigger 校验触发器输入并转成存储形态。schedule 必须带合法 cron
// （合法性含「可预见的将来有触发时刻」，见 NextRunAfter）；once 必须带
// run_at（晚于 now、不超过 365 天）；webhook 不接受 cron 与 run_at；其他
// 类型一律 13804。once 的运行时刻经第二个返回值交给调用方写 run_at 列
// （触发器 jsonb 里只存 type，时间不重复存两处）。
func validateTrigger(in TriggerInput, now time.Time) (TriggerColumn, *time.Time, error) {
	switch in.Type {
	case TriggerSchedule:
		if strings.TrimSpace(in.Cron) == "" {
			return TriggerColumn{}, nil, errInvalidCron.WithUserMsg("schedule 触发器必须提供 cron 表达式")
		}
		if in.RunAt != nil {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("schedule 触发器不接受 run_at 字段")
		}
		if _, err := ParseCron(in.Cron); err != nil {
			return TriggerColumn{}, nil, errInvalidCron.WithUserMsg("定时表达式不合法: " + err.Error())
		}
		return TriggerColumn{Type: TriggerSchedule, Cron: strings.TrimSpace(in.Cron)}, nil, nil
	case TriggerOnce:
		if in.RunAt == nil {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("once 触发器必须提供 run_at")
		}
		if in.Cron != "" {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("once 触发器不接受 cron 字段")
		}
		runAt := in.RunAt.UTC()
		if !runAt.After(now) {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("run_at 必须晚于当前时间")
		}
		if runAt.After(now.Add(onceMaxHorizon)) {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("run_at 不能超过 365 天以后")
		}
		return TriggerColumn{Type: TriggerOnce}, &runAt, nil
	case TriggerWebhook:
		if in.Cron != "" {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("webhook 触发器不接受 cron 字段")
		}
		if in.RunAt != nil {
			return TriggerColumn{}, nil, errInvalidAutomation.WithUserMsg("webhook 触发器不接受 run_at 字段")
		}
		return TriggerColumn{Type: TriggerWebhook}, nil, nil
	default:
		return TriggerColumn{}, nil, errUnsupported.WithUserMsg("触发器 type 只支持 schedule、webhook 与 once")
	}
}

// buildStoredActions 校验动作数组并转成存储形态（加密 webhook 密钥）。
// inputs 为空返回空数组。prev 是更新前的动作列表：更新整体替换 actions 时，
// 新输入里没带 secret 的 webhook 动作（客户端读不到明文，表单未改就该
// 保留）按原顺序继承 prev 中尚未被占用的 webhook 动作密文与掩码——按类型
// 匹配而非按位置，动作重排后密钥不丢。带 secret 的新动作照旧加密覆盖、
// 不占继承名额；没被用上的原密钥随整体替换一起丢弃。
func buildStoredActions(inputs []ActionInput, prev ActionList, automationID string, codec *crypto.Codec) (ActionList, error) {
	if len(inputs) > maxActions {
		return nil, errInvalidAutomation.WithUserMsg("动作最多 5 个")
	}
	// carryIdx 指向 prev 里下一个可继承的 webhook 动作（按原顺序推进，
	// 每份原密钥最多被继承一次）。
	carryIdx := 0
	out := make(ActionList, 0, len(inputs))
	for _, in := range inputs {
		switch in.Type {
		case ActionNotify:
			if in.URL != nil || in.Secret != "" {
				return nil, errInvalidAutomation.WithUserMsg("notify 动作不接受 url 与 secret 字段")
			}
			out = append(out, StoredAction{Type: ActionNotify})
		case ActionCreateTodo:
			if in.URL != nil || in.Secret != "" {
				return nil, errInvalidAutomation.WithUserMsg("create_todo 动作不接受 url 与 secret 字段")
			}
			act := StoredAction{Type: ActionCreateTodo}
			if in.TitleTemplate != nil {
				if utf8.RuneCountInString(*in.TitleTemplate) > 500 {
					return nil, errInvalidAutomation.WithUserMsg("title_template 不能超过 500 字符")
				}
				t := *in.TitleTemplate
				act.TitleTemplate = &t
			}
			out = append(out, act)
		case ActionWebhook:
			if in.URL == nil || *in.URL == "" {
				return nil, errInvalidAutomation.WithUserMsg("webhook 动作必须提供 url")
			}
			if err := validateWebhookURL(*in.URL); err != nil {
				return nil, err
			}
			act := StoredAction{Type: ActionWebhook, URL: in.URL}
			if in.Secret != "" {
				enc, masked, err := encryptActionSecret(in.Secret, automationID, codec)
				if err != nil {
					return nil, err
				}
				act.SecretEncrypted, act.SecretMasked = &enc, &masked
			} else {
				// 省略 secret：继承 prev 中下一个尚未被占用的 webhook 密钥
				// （带 secret 的新动作不占名额；无 webhook 或名额用尽的 webhook
				// 动作视为没设密钥）
				for carryIdx < len(prev) && (prev[carryIdx].Type != ActionWebhook || prev[carryIdx].SecretEncrypted == nil) {
					carryIdx++
				}
				if carryIdx < len(prev) {
					act.SecretEncrypted = prev[carryIdx].SecretEncrypted
					act.SecretMasked = prev[carryIdx].SecretMasked
					carryIdx++
				}
			}
			out = append(out, act)
		default:
			return nil, errUnsupported.WithUserMsg("动作 type 只支持 notify、create_todo 与 webhook")
		}
	}
	return out, nil
}

// validateWebhookURL 校验 webhook 动作的目标地址：必须是有主名的 https
// 地址，长度上限 2048（binding 已挡一层，这里兜住拼装路径）。拒绝 http：
// 带密钥的请求头（X-Agentmate-Secret）不能明文穿越公网。只做格式校验：
// 发送时的 SSRF 防护与重定向策略由执行方（第二棒）在拨号层逐 IP 拦。
func validateWebhookURL(raw string) error {
	if utf8.RuneCountInString(raw) > 2048 {
		return errInvalidAutomation.WithUserMsg("webhook 动作的 url 长度不能超过 2048")
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errInvalidAutomation.WithUserMsg("webhook 动作的 url 必须是 https 地址")
	}
	return nil
}

// encryptActionSecret 加密 webhook 动作密钥并生成掩码。AAD 用自动化 ID。
// Codec 未配置（开发配置占位）时返回明确错误（500/13807）。
func encryptActionSecret(plain, automationID string, codec *crypto.Codec) (enc, masked string, err error) {
	if codec == nil {
		return "", "", errCodecMissing
	}
	enc, err = codec.EncryptWithAAD(plain, automationID)
	if err != nil {
		return "", "", errs.ErrInternal.WithDetail("webhook 动作密钥加密失败")
	}
	return enc, MaskSecret(plain), nil
}

// MaskSecret 生成动作密钥掩码：保留前 2 后 2 个字符，中间用星号；不足
// 8 个字符的整体打码（含空串），避免暴露长度。一律按 rune 切（掩码随
// DTO 外发，不能切出半个多字节字符）。
func MaskSecret(secret string) string {
	rs := []rune(secret)
	if len(rs) < 8 {
		return "******"
	}
	return string(rs[:2]) + "****" + string(rs[len(rs)-2:])
}

// generateWebhookToken 生成一对（明文令牌, SHA-256 哈希）：明文 32 字节
// 随机数 base64url 无填充，只在创建 / 修改（改为 webhook 触发器）/ 轮换的
// 响应里返回一次；库里只存哈希，任何日志与列表、详情响应都不出现明文。
func generateWebhookToken() (token, hash string, err error) {
	b := make([]byte, webhookTokenBytes)
	if _, err = rand.Read(b); err != nil {
		return "", "", errs.ErrInternal.WithDetail("触发令牌随机数生成失败")
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashWebhookToken(token), nil
}

// HashWebhookToken 计算入站触发令牌的 SHA-256 十六进制。入站触发按它查
// 自动化（唯一索引），数据库与日志里只有哈希。
func HashWebhookToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// truncateUTF8 把字符串截到 limit 字节以内，且不在多字节字符中间切断
// （截断产物会随运行记录 DTO 外发，出现半个字符就是乱码）。
func truncateUTF8(s string, limit int) *string {
	if len(s) <= limit {
		return &s
	}
	cut := s[:limit]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return &cut
}
