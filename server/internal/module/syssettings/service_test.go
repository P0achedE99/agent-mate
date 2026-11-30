package syssettings

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeStore 是 store 的内存实现：校验、缓存、默认值单测不必连数据库。
type fakeStore struct {
	rows   map[string]json.RawMessage
	writes []struct {
		key string
		raw string
	}
	loadErr error
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: map[string]json.RawMessage{}}
}

func (f *fakeStore) LoadKnown(_ context.Context, ks []string) (map[string]json.RawMessage, error) {
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	out := make(map[string]json.RawMessage, len(ks))
	for _, k := range ks {
		if v, ok := f.rows[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

// UpsertAll 与事务版同语义（内存实现无事务），记录每次写入供断言。
func (f *fakeStore) UpsertAll(_ context.Context, kv map[string]string) error {
	for k, raw := range kv {
		f.writes = append(f.writes, struct {
			key string
			raw string
		}{k, raw})
		f.rows[k] = json.RawMessage(raw)
	}
	return nil
}

func newTestService(st store, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{st: st, logger: zerolog.Nop(), now: now}
}

// TestRegistryComplete 注册表完整性：每个设置项有键名与合法类型，
// 布尔项默认值是布尔、字符串项默认值是字符串且限长为正；键不重复。
func TestRegistryComplete(t *testing.T) {
	seen := make(map[string]struct{}, len(settingsRegistry))
	for _, d := range settingsRegistry {
		if d.Key == "" {
			t.Fatal("设置项键名不能为空")
		}
		if _, dup := seen[d.Key]; dup {
			t.Fatalf("设置项键名重复: %s", d.Key)
		}
		seen[d.Key] = struct{}{}
		switch d.Kind {
		case kindBool:
			if _, ok := d.Default.(bool); !ok {
				t.Fatalf("布尔设置 %s 的默认值应是布尔", d.Key)
			}
		case kindString:
			if _, ok := d.Default.(string); !ok {
				t.Fatalf("字符串设置 %s 的默认值应是字符串", d.Key)
			}
			if d.MaxRunes <= 0 {
				t.Fatalf("字符串设置 %s 应声明长度上限", d.Key)
			}
		default:
			t.Fatalf("设置 %s 的类型未知: %d", d.Key, d.Kind)
		}
	}
	// 本切片约定的键必须都在注册表里（两个渠道开关已随全局渠道移除）
	for _, k := range []string{KeyLoginNotice} {
		if _, ok := descriptorOf(k); !ok {
			t.Fatalf("注册表缺少约定的设置键 %s", k)
		}
	}
	// 未知键查不到
	if _, ok := descriptorOf("no_such_key"); ok {
		t.Fatal("未知键不应命中注册表")
	}
}

// TestDefaultsWhenMissing 表里没有的键按默认值读：公告空串；未知键按零值。
func TestDefaultsWhenMissing(t *testing.T) {
	svc := newTestService(newFakeStore(), nil)
	ctx := context.Background()
	if svc.String(ctx, KeyLoginNotice) != "" {
		t.Fatal("login_notice 缺省应为空串")
	}
	// 未知键的便捷读取按零值
	if svc.Bool(ctx, "nope") || svc.String(ctx, "nope") != "" {
		t.Fatal("未知键应按零值读取")
	}
}

// TestPutValidationAndUnknownKeys Put：类型不符与超长 422/15300 且指出字段；
// 未知键忽略不写；存储里非本模块的键原样保留；成功后返回全量值。
func TestPutValidationAndUnknownKeys(t *testing.T) {
	st := newFakeStore()
	// 预置一个非本模块的键（如引导标记），验证 PUT 不碰它
	st.rows["bootstrap_done"] = json.RawMessage("true")
	svc := newTestService(st, nil)
	ctx := context.Background()

	// 公告超长 → 422/15300，说明含键名
	_, err := svc.Put(ctx, map[string]any{KeyLoginNotice: string(make([]rune, 501))})
	be := errs.From(err)
	if be.Code != 15300 || !contains(be.UserMsg, KeyLoginNotice) {
		t.Fatalf("公告超长应 422/15300 且指出字段: %v", err)
	}
	// 以上校验失败不得写库
	if len(st.writes) != 0 {
		t.Fatalf("校验失败不应写库，实际写了 %d 条", len(st.writes))
	}

	// 正常提交：已知键写入、未知键忽略、外来键保留
	values, err := svc.Put(ctx, map[string]any{
		KeyLoginNotice: "维护公告",
		"unknown_key":  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if values[KeyLoginNotice] != "维护公告" {
		t.Fatalf("公告应写入库并返回: %v", values[KeyLoginNotice])
	}
	if _, ok := st.rows["unknown_key"]; ok {
		t.Fatal("未知键不应写库")
	}
	if v, _ := decodeScalar(st.rows["bootstrap_done"]); v != true {
		t.Fatal("存储里非本模块的键应原样保留")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// TestCacheTTLAndInvalidation 缓存：TTL 内读库一次；写后立即失效（下一次读
// 是新值）；TTL 过期后重新读库。
func TestCacheTTLAndInvalidation(t *testing.T) {
	st := newFakeStore()
	st.rows[KeyLoginNotice] = json.RawMessage(`"初值公告"`)
	current := time.Unix(1_000_000, 0)
	svc := newTestService(st, func() time.Time { return current })
	ctx := context.Background()

	if svc.String(ctx, KeyLoginNotice) != "初值公告" {
		t.Fatal("初值应为「初值公告」")
	}
	// 绕过服务直接改假库：TTL 内的读取仍命中缓存
	st.rows[KeyLoginNotice] = json.RawMessage(`"改过的公告"`)
	if svc.String(ctx, KeyLoginNotice) != "初值公告" {
		t.Fatal("TTL 内应命中缓存")
	}
	// TTL 过期 → 重新读库拿到新值
	current = current.Add(cacheTTL + time.Second)
	if svc.String(ctx, KeyLoginNotice) != "改过的公告" {
		t.Fatal("TTL 过期后应重新读库")
	}
	// 写后立即失效：Put 的返回值与下一次读取都是新值
	values, err := svc.Put(ctx, map[string]any{KeyLoginNotice: "写入公告"})
	if err != nil {
		t.Fatal(err)
	}
	if values[KeyLoginNotice] != "写入公告" {
		t.Fatalf("Put 应返回最新值: %v", values)
	}
	st.rows[KeyLoginNotice] = json.RawMessage(`"绕过写入"`)
	current = current.Add(time.Second)
	if svc.String(ctx, KeyLoginNotice) != "写入公告" {
		t.Fatal("写后缓存应已失效（1 秒内读到写入值）")
	}
}

// TestReadErrorFallsBackToDefault 读库失败时便捷读取按默认值兜底，不 panic
// 也不阻断业务。
func TestReadErrorFallsBackToDefault(t *testing.T) {
	st := newFakeStore()
	st.loadErr = context.DeadlineExceeded
	svc := newTestService(st, nil)
	ctx := context.Background()
	if svc.String(ctx, KeyLoginNotice) != "" {
		t.Fatal("读库失败公告应按默认值空串兜底")
	}
}
