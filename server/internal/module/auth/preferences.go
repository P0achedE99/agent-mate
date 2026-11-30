// preferences.go 是用户个人偏好（users.preferences JSONB 列的读写）：
// GET/PUT /api/v1/auth/preferences 的服务层与跨模块只读投影。存储侧是
// **可扩展的键值结构**——当前定义 tone、tone_custom 与 debug_mode 三个键，
// 后续切片加键时扩键名常量与 UserPreferences 的投影即可；
// 写入走 jsonb 合并（单条 UPDATE），本接口未定义的键原样保留、绝不整列
// 覆盖。users 表归本模块，其他模块（对话生成读语气）只经 Provider 的
// 只读方法取投影，不允许直接读 users 表。
package auth

import (
	"context"
	"strings"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/replytone"
)

// 偏好键名（users.preferences 的 JSON 键）。
const (
	// PrefKeyTone 回复语气。
	PrefKeyTone = "tone"
	// PrefKeyToneCustom tone 为 custom 时的自定义语气描述。
	PrefKeyToneCustom = "tone_custom"
	// PrefKeyDebugMode 调试模式开关：打开后新生成的助手消息记录运行轨迹。
	PrefKeyDebugMode = "debug_mode"
)

// 回复语气的取值：定义在 internal/pkg/replytone（agents/auth/chat 三处
// 共用的单一来源），这里按包内惯用名引用；与迁移 000059 的 CHECK 约束
// 一致。
const (
	// ToneAuto 自适应（用户级偏好的默认值）。
	ToneAuto = replytone.Auto
	// ToneWarm 温暖亲切。
	ToneWarm = replytone.Warm
	// ToneProfessional 专业严谨。
	ToneProfessional = replytone.Professional
	// ToneConcise 简洁直接。
	ToneConcise = replytone.Concise
	// TonePlayful 轻松幽默。
	TonePlayful = replytone.Playful
	// ToneGentle 温柔耐心。
	ToneGentle = replytone.Gentle
	// ToneCustom 自定义：按 tone_custom 的描述回复。
	ToneCustom = replytone.Custom
)

// toneCustomMaxRunes 是自定义语气描述的长度上限（清洗并去首尾空白后按
// 字符数计），与契约 maxLength 一致。
const toneCustomMaxRunes = replytone.MaxCustomRunes

// UserPreferences 是偏好接口（GET/PUT /api/v1/auth/preferences）的请求与
// 响应体。键集合可扩展：新增偏好时加字段并同步 preferencesPatch 投影。
type UserPreferences struct {
	Tone       string `json:"tone"`
	ToneCustom string `json:"tone_custom"`
	// DebugMode 调试模式开关（默认 false）：打开后新生成的助手消息记录
	// 运行轨迹（chat 模块经 Provider.GetPreferences 读取）。
	DebugMode bool `json:"debug_mode"`
}

// PreferencesUpdate 是 PUT 的业务入参（与请求体同形状；tone 空串按默认
// auto 处理，debug_mode 缺省按 false）。
type PreferencesUpdate struct {
	Tone       string
	ToneCustom string
	DebugMode  bool
}

// isKnownTone 判断取值是否在语气枚举内。
func isKnownTone(t string) bool {
	return replytone.IsKnown(t)
}

// preferencesOf 把存储里的键值投影成响应体：tone 未设置或不是字符串时返回
// 默认 auto；存储侧出现枚举外的脏值（不会经本模块写入）也按 auto 输出，
// 保证响应恒满足契约枚举。tone_custom 只投影字符串值；debug_mode 只投影
// 布尔值（脏值按默认 false）。
func preferencesOf(prefs map[string]any) UserPreferences {
	out := UserPreferences{Tone: ToneAuto}
	if prefs == nil {
		return out
	}
	if v, ok := prefs[PrefKeyTone].(string); ok && isKnownTone(v) {
		out.Tone = v
	}
	if v, ok := prefs[PrefKeyToneCustom].(string); ok {
		out.ToneCustom = v
	}
	if v, ok := prefs[PrefKeyDebugMode].(bool); ok {
		out.DebugMode = v
	}
	return out
}

// preferencesPatch 构造写入用的键值补丁：只含本接口定义的键（jsonb 合并
// 保留存储里的其他键）。tone 已过枚举校验，custom 已过清洗、trim 与限长
// 校验，且满足「tone != custom 时描述为空串」的组合不变式。
func preferencesPatch(tone, custom string, debugMode bool) map[string]any {
	return map[string]any{PrefKeyTone: tone, PrefKeyToneCustom: custom, PrefKeyDebugMode: debugMode}
}

// GetPreferences 实现只读投影（Provider 窄接口与 GET 接口共用）：经仓储
// 的窄查询只取 preferences 列（不带口令哈希等其余列），未设置返回默认
// auto；用户不存在或已注销按 404 处理。
func (s *service) GetPreferences(ctx context.Context, userID string) (UserPreferences, error) {
	prefs, found, err := s.repo.FindPreferences(ctx, userID)
	if err != nil {
		return UserPreferences{}, errs.ErrInternal.WithDetail("查询用户偏好失败: " + err.Error())
	}
	if !found {
		return UserPreferences{}, errs.ErrNotFound
	}
	return preferencesOf(prefs), nil
}

// UpdatePreferences 实现 PUT：整体重写本接口定义的键（jsonb 合并保留其余
// 键）。校验与归一口径：tone 空串按默认 auto、必须在枚举内；tone_custom
// 先剔除不可见字符（NUL 等控制字符与零宽/bidi 格式字符——原样落库要么写
// 失败要么进响应与提示词）再去首尾空白、限长 100 字；tone 不是 custom 时
// 描述归一为空串（不报错）；tone 为 custom 而清洗后描述为空返回 422。
// 限流在纯校验之后、写库之前：校验失败（422）不占额度，通过校验的尝试
// 计入（写入失败也计入），成功后回退名额——正常用户连续调整不受影响。
func (s *service) UpdatePreferences(ctx context.Context, userID string, in PreferencesUpdate) (UserPreferences, error) {
	// 1. 纯校验（不读库、不占限流额度）：调用方可自查的错误先挡掉
	tone := in.Tone
	if tone == "" {
		tone = ToneAuto
	}
	if !isKnownTone(tone) {
		return UserPreferences{}, errValidation.WithUserMsg(
			"tone 只允许 auto、warm、professional、concise、playful、gentle、custom").
			WithDetail("tone 取值不合法: " + tone)
	}
	custom := strings.TrimSpace(replytone.StripInvisible(in.ToneCustom))
	if utf8.RuneCountInString(custom) > toneCustomMaxRunes {
		return UserPreferences{}, errValidation.WithUserMsg("tone_custom 清洗后不能超过 100 字").
			WithDetail("tone_custom 超过 100 字")
	}
	if tone != ToneCustom {
		custom = ""
	} else if custom == "" {
		return UserPreferences{}, errValidation.WithUserMsg("tone 为 custom 时必须提供 tone_custom 描述").
			WithDetail("tone=custom 而 tone_custom 为空")
	}

	// 2. 限流（保护到写库为止）→ 存在性检查 → 写入
	bucket := preferencesBucket(userID)
	if err := s.attempt(ctx, bucket, limiterMaxAttempts); err != nil {
		return UserPreferences{}, err
	}
	u, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return UserPreferences{}, errs.ErrInternal.WithDetail("查询用户失败: " + err.Error())
	}
	if u == nil || u.DeletedAt != nil {
		return UserPreferences{}, errs.ErrNotFound
	}
	if err := s.repo.MergePreferences(ctx, userID, preferencesPatch(tone, custom, in.DebugMode)); err != nil {
		return UserPreferences{}, errs.ErrInternal.WithDetail("写入用户偏好失败: " + err.Error())
	}
	// 成功后回退限流预占名额（尽力而为）
	s.releaseAttempt(ctx, bucket)
	return UserPreferences{Tone: tone, ToneCustom: custom, DebugMode: in.DebugMode}, nil
}
