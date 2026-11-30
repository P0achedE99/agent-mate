// Package syssettings 是系统设置模块：管理员可改的进程级设置，存储在
// 现有的 system_settings 表（键 + JSONB 标量值）。设置项以**注册表**方式
// 声明（键名、类型、默认值、校验都在 descriptor 里），新增设置项只在
// settingsRegistry 加一行；其它模块经各自定义的窄接口读设置，不直接访问
// 本模块的 repo（providers 原经 SettingsGate 读渠道开关，接口已随全局
// 渠道功能移除）。
package syssettings

import (
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 15300-15399。HTTP 状态按契约：校验类 422。
var (
	errInvalidSetting = errs.New(15300, 422, "系统设置不合法")
)

// 设置键名（system_settings.key）。
// allow_user_providers 与 global_provider_fallback 两个开关已随全局渠道
// 功能移除（所有调用只解析用户自己的渠道），存量设置行由迁移 000068 删除。
const (
	// KeyLoginNotice 登录页公告文本（空串表示没有公告）。
	KeyLoginNotice = "login_notice"
)

// loginNoticeMaxRunes 是公告文本的字符数上限（按 rune 计），与契约一致。
const loginNoticeMaxRunes = 500

// valueKind 是设置值的类型。
type valueKind int

const (
	kindBool valueKind = iota
	kindString
)

// descriptor 声明一个设置项：键名、类型、默认值与校验规则。
// 缺省即默认：表里没有对应行（或值类型不符）时读取方拿到默认值。
type descriptor struct {
	Key      string
	Kind     valueKind
	Default  any
	MaxRunes int // 仅 kindString：长度上限（按 rune 计）
}

// settingsRegistry 是设置项注册表：新增设置项只在这里加一行。
var settingsRegistry = []descriptor{
	{Key: KeyLoginNotice, Kind: kindString, Default: "", MaxRunes: loginNoticeMaxRunes},
}

// descriptorOf 取设置项声明；未知键返回 false。
func descriptorOf(key string) (descriptor, bool) {
	for _, d := range settingsRegistry {
		if d.Key == key {
			return d, true
		}
	}
	return descriptor{}, false
}

// keys 返回全部已知键名（repo 查询用）。
func keys() []string {
	out := make([]string, 0, len(settingsRegistry))
	for _, d := range settingsRegistry {
		out = append(out, d.Key)
	}
	return out
}

// defaults 返回全部已知键的默认值快照。
func defaults() map[string]any {
	out := make(map[string]any, len(settingsRegistry))
	for _, d := range settingsRegistry {
		out[d.Key] = d.Default
	}
	return out
}

// SystemNotice 是登录页公告的响应体（不需要登录的只读投影；空字符串
// 也返回，前端自行决定不显示）。
type SystemNotice struct {
	LoginNotice string `json:"login_notice"`
}
