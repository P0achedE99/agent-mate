// 环境变量合并层：环境变量优先，逐字段覆盖配置文件里的值。
// 命名规则 AGENTMATE_<节名>_<字段名>（大写蛇形），列表与映射类型加 _JSON 后缀。
// 所有报错只提环境变量名与字段路径，绝不回显取值，防止密钥经错误信息泄露。

package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// EnvPrefix 是环境变量命名前缀。
const EnvPrefix = "AGENTMATE_"

// envJSONSuffix 标记"值是一段 JSON"的环境变量后缀，用于列表与映射类型。
const envJSONSuffix = "_JSON"

// envLookup 抽象环境变量读取，便于单测注入、隔离真实进程环境。
type envLookup func(string) (string, bool)

// durationType 用于把 Duration 字段与普通整数区分开（两者底层都是 int64）。
var durationType = reflect.TypeOf(Duration(0))

// applyEnv 把环境变量逐字段合并进 cfg，返回取自环境变量的字段路径列表
// （yaml 风格小写，如 database.password；只含字段名，不含取值）。
func applyEnv(cfg *Config, lookup envLookup) ([]string, error) {
	var applied []string
	v := reflect.ValueOf(cfg).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).PkgPath != "" {
			continue // 跳过未导出的来源记录字段（envFields/fileItems），它们不是配置节
		}
		tag := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		// 环境变量名用大写蛇形，字段路径保持 yaml 小写风格，方便与配置文件对照
		if err := applyEnvStruct(v.Field(i), EnvPrefix+strings.ToUpper(tag), tag, lookup, &applied); err != nil {
			return nil, err
		}
	}
	sort.Strings(applied)
	return applied, nil
}

// applyEnvStruct 对（可能嵌套的）配置节逐字段应用环境变量；envPrefix 是已累积的
// 环境变量前缀（形如 AGENTMATE_DATABASE），pathPrefix 是同构的 yaml 字段路径
// （形如 database），供报错与来源记录使用。
func applyEnvStruct(v reflect.Value, envPrefix, pathPrefix string, lookup envLookup, applied *[]string) error {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		field := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		fv := v.Field(i)
		envKey := envPrefix + "_" + strings.ToUpper(field)
		path := pathPrefix + "." + field
		switch fv.Kind() {
		case reflect.Struct:
			if err := applyEnvStruct(fv, envKey, path, lookup, applied); err != nil {
				return err
			}
		case reflect.Slice, reflect.Map:
			envKeyJSON := envKey + envJSONSuffix
			raw, ok := lookup(envKeyJSON)
			if !ok {
				continue
			}
			if !json.Valid([]byte(raw)) {
				return fmt.Errorf("环境变量 %s 的值不是合法 JSON，无法作为 %s 读取", envKeyJSON, path)
			}
			// JSON 是 YAML 的子集，用 yaml 解码器可以复用结构体上的 yaml tag，
			// 嵌套对象（如 default_providers）无需再挂一套 json tag；未知子字段
			// 与配置文件同样视为错误，及早暴露拼写问题。
			dec := yaml.NewDecoder(strings.NewReader(raw))
			dec.KnownFields(true)
			if err := dec.Decode(fv.Addr().Interface()); err != nil {
				// yaml 的解析错误可能回显输入片段，这里换成固定话术以免泄露取值
				return fmt.Errorf("环境变量 %s 的 JSON 结构与字段 %s 不匹配", envKeyJSON, path)
			}
			*applied = append(*applied, path)
		case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			raw, ok := lookup(envKey)
			if !ok {
				continue
			}
			if err := setScalarFromEnv(fv, raw, envKey, path); err != nil {
				return err
			}
			*applied = append(*applied, path)
		default:
			// 未支持的字段类型：没有对应环境变量就跳过，保持向前兼容
			if _, ok := lookup(envKey); ok {
				return fmt.Errorf("环境变量 %s 暂不支持（字段 %s 的类型不受支持）", envKey, path)
			}
		}
	}
	return nil
}

// setScalarFromEnv 把标量环境变量写入字段。报错只含环境变量名与字段路径，不含取值。
func setScalarFromEnv(fv reflect.Value, raw, envKey, path string) error {
	switch {
	case fv.Type() == durationType:
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("环境变量 %s 的值不是合法时间段（应为 30s、30m、2h 形式），无法作为 %s 读取", envKey, path)
		}
		fv.SetInt(int64(d))
	case fv.Kind() == reflect.String:
		// 空串也算显式设置：允许用环境变量把文件里的值覆盖为空，交给 Validate 把关
		fv.SetString(raw)
	case fv.Kind() == reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("环境变量 %s 的值不是合法布尔值（应为 true 或 false），无法作为 %s 读取", envKey, path)
		}
		fv.SetBool(b)
	default:
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return fmt.Errorf("环境变量 %s 的值不是合法整数，无法作为 %s 读取", envKey, path)
		}
		fv.SetInt(n)
	}
	return nil
}

// allEnvNames 从 Config 结构推导全部环境变量名（列表与映射含 _JSON 后缀），
// 供模板对照表的守卫测试使用，保证模板与结构体不脱节。
func allEnvNames() []string {
	var names []string
	root := reflect.TypeOf(Config{})
	for i := 0; i < root.NumField(); i++ {
		if root.Field(i).PkgPath != "" {
			continue // 跳过未导出的来源记录字段，它们没有环境变量对应物
		}
		// 与 applyEnv 同一构造方式，避免推导名与实际名不一致
		section := EnvPrefix + strings.ToUpper(strings.Split(root.Field(i).Tag.Get("yaml"), ",")[0])
		collectEnvNames(root.Field(i).Type, section, &names)
	}
	sort.Strings(names)
	return names
}

// collectEnvNames 递归收集（可能嵌套的）配置节全部字段的环境变量名。
func collectEnvNames(t reflect.Type, prefix string, names *[]string) {
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).PkgPath != "" {
			continue
		}
		field := strings.ToUpper(strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0])
		name := prefix + "_" + field
		ft := t.Field(i).Type
		if ft.Kind() == reflect.Struct {
			collectEnvNames(ft, name, names)
			continue
		}
		if ft.Kind() == reflect.Slice || ft.Kind() == reflect.Map {
			name += envJSONSuffix
		}
		*names = append(*names, name)
	}
}
