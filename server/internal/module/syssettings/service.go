package syssettings

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// cacheTTL 是进程内缓存的存活时间：热点键（每次对话解析渠道都会读）不必
// 每个请求都打库；写路径立即失效，本进程内读到的一定是最新的，多进程部署
// 下其它实例最迟 TTL 后看到新值（管理员设置属低频操作，可接受）。
const cacheTTL = 30 * time.Second

// store 抽象数据访问，单测用假实现替换（不必连数据库）。
type store interface {
	LoadKnown(ctx context.Context, ks []string) (map[string]json.RawMessage, error)
	UpsertAll(ctx context.Context, kv map[string]string) error
}

// Service 是系统设置的业务逻辑。
type Service struct {
	st       store
	logger   zerolog.Logger
	mu       sync.Mutex
	cache    map[string]any // 已解析的键值（含默认值兜底），nil 表示缓存为空
	cachedAt time.Time
	now      func() time.Time // 单测可替换
}

// NewService 构造服务。
func NewService(db *gorm.DB, logger zerolog.Logger) *Service {
	return &Service{
		st:     NewRepo(db),
		logger: logger.With().Str("module", "syssettings").Logger(),
		now:    time.Now,
	}
}

// snapshot 返回全部已知键的当前值（缺省为默认值），带 TTL 缓存。
// 读库失败返回错误（键值是调用方要用的真实数据，静默降级会让「设置改了
// 却不生效」无声无息）；Bool/String 这类便捷读取会把错误折回默认值并记日志，
// 避免设置读取失败阻断业务主链路。
func (s *Service) snapshot(ctx context.Context) (map[string]any, error) {
	s.mu.Lock()
	if s.cache != nil && s.now().Sub(s.cachedAt) < cacheTTL {
		defer s.mu.Unlock()
		return s.cache, nil
	}
	s.mu.Unlock()

	raw, err := s.st.LoadKnown(ctx, keys())
	if err != nil {
		return nil, err
	}
	values := defaults()
	for k, d := range raw {
		v, derr := decodeScalar(d)
		if derr != nil {
			// 存储侧脏值（不会经本模块写入）按默认值处理，不阻断读取
			s.logger.Warn().Str("key", k).Msg("系统设置存储值不是合法 JSON，按默认值处理")
			continue
		}
		desc, known := descriptorOf(k)
		if !known {
			continue // 不在注册表里的键不属于本模块的读取范围
		}
		if !valueMatchesKind(desc, v) {
			s.logger.Warn().Str("key", k).Msg("系统设置存储值类型不符，按默认值处理")
			continue
		}
		values[k] = v
	}

	s.mu.Lock()
	s.cache = values
	s.cachedAt = s.now()
	s.mu.Unlock()
	return values, nil
}

// valueMatchesKind 判断解码后的存储值是否符合设置项声明的类型。
func valueMatchesKind(d descriptor, v any) bool {
	switch d.Kind {
	case kindBool:
		_, ok := v.(bool)
		return ok
	case kindString:
		_, ok := v.(string)
		return ok
	}
	return false
}

// Bool 读布尔设置：未知键按 false，读库失败或类型不符按该项默认值并记日志。
// 读库失败按默认值放行是有意的取舍：布尔键是限制类开关，设置存储故障时
// 放行，不让设置读取故障阻断业务主链路；写路径失败会如实报错，不存在
// 「改了却被静默吞掉」的组合。当前注册表已无布尔键，方法保留给后续键。
func (s *Service) Bool(ctx context.Context, key string) bool {
	desc, known := descriptorOf(key)
	if !known || desc.Kind != kindBool {
		return false
	}
	values, err := s.snapshot(ctx)
	if err != nil {
		s.logger.Warn().Err(err).Str("key", key).Msg("读取系统设置失败，按默认值处理")
		b, _ := desc.Default.(bool)
		return b
	}
	b, _ := values[key].(bool)
	return b
}

// String 读字符串设置：未知键按空串，读库失败或类型不符按该项默认值并记日志。
func (s *Service) String(ctx context.Context, key string) string {
	desc, known := descriptorOf(key)
	if !known || desc.Kind != kindString {
		return ""
	}
	values, err := s.snapshot(ctx)
	if err != nil {
		s.logger.Warn().Err(err).Str("key", key).Msg("读取系统设置失败，按默认值处理")
		str, _ := desc.Default.(string)
		return str
	}
	str, _ := values[key].(string)
	return str
}

// LoginNotice 登录页公告的只读投影（公开接口用，未设置返回空串）。
func (s *Service) LoginNotice(ctx context.Context) string {
	return s.String(ctx, KeyLoginNotice)
}

// GetAll 返回全部已知键的当前值（管理员 GET 用；未知键不返回——
// 存储里可能有引导标记等非本模块的键，不对外暴露）。
func (s *Service) GetAll(ctx context.Context) (map[string]any, error) {
	return s.snapshot(ctx)
}

// Put 整体提交设置：只写请求体里出现的已知键（类型与限长校验，422 带明确
// 字段名）；未知键忽略不写（存储里非本模块的键原样保留，与 users.preferences
// 的合并口径一致）。全部写成功后失效缓存并返回最新全量值。
func (s *Service) Put(ctx context.Context, in map[string]any) (map[string]any, error) {
	if in == nil {
		return nil, errInvalidSetting.WithUserMsg("请求体必须是设置键值对象").WithDetail("请求体不是对象")
	}
	// 先全部校验再落库：校验失败（422）不碰库；通过后在一个事务里整体写入，
	// 要么全成功要么全回滚，不会留下半截更新
	updates := make(map[string]string, len(in))
	for k, v := range in {
		desc, known := descriptorOf(k)
		if !known {
			continue // 未知键：忽略，存储原样保留
		}
		raw, err := encodeValue(desc, v)
		if err != nil {
			return nil, err
		}
		updates[k] = raw
	}
	if err := s.st.UpsertAll(ctx, updates); err != nil {
		return nil, errs.ErrInternal.WithDetail("写入系统设置失败: " + err.Error())
	}
	// 写后失效缓存：下一次读取拿到最新值
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return s.snapshot(ctx)
}

// encodeValue 校验并把请求值编码成 jsonb 标量：布尔键必须传布尔、
// 字符串键必须传字符串且不超长；错误信息指出具体字段，不回显提交值。
func encodeValue(d descriptor, v any) (string, error) {
	switch d.Kind {
	case kindBool:
		if _, ok := v.(bool); !ok {
			return "", errInvalidSetting.WithUserMsg("设置 " + d.Key + " 必须是布尔值").WithDetail("设置 " + d.Key + " 的值不是布尔")
		}
	case kindString:
		str, ok := v.(string)
		if !ok {
			return "", errInvalidSetting.WithUserMsg("设置 " + d.Key + " 必须是字符串").WithDetail("设置 " + d.Key + " 的值不是字符串")
		}
		if utf8.RuneCountInString(str) > d.MaxRunes {
			return "", errInvalidSetting.WithUserMsg(
				fmt.Sprintf("设置 %s 不能超过 %d 字", d.Key, d.MaxRunes)).
				WithDetail("设置 " + d.Key + " 超过长度上限")
		}
		b, err := json.Marshal(str)
		if err != nil {
			return "", errs.ErrInternal.WithDetail("序列化设置值失败: " + err.Error())
		}
		return string(b), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", errs.ErrInternal.WithDetail("序列化设置值失败: " + err.Error())
	}
	return string(b), nil
}
