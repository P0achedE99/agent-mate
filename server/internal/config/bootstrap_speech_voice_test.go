// bootstrap_speech_voice_test.go 守卫预置渠道模板的默认音色字段：
// JSON 环境变量能解析进 ProviderTemplate.SpeechVoice，非法取值被
// Validate 点名字段拒绝（错误信息不含配置值）。
package config

import (
	"strings"
	"testing"
)

func TestBootstrapProvidersSpeechVoiceValidate(t *testing.T) {
	clearAllEnv(t)
	// 非法取值：Load 内部会跑 Validate，直接报错并点名具体字段
	t.Setenv("AGENTMATE_BOOTSTRAP_DEFAULT_PROVIDERS_JSON",
		`[{"name":"p","type":"deepseek_tools","capabilities":["tts"],"base_url":"https://api.example.com","api_key":"fake_provider_key","models":[],"speech_voice":"echo"}]`)
	_, err := Load(writeFile(t, devConfig))
	if err == nil {
		t.Fatal("bootstrap.default_providers 里的非法音色应校验失败")
	}
	if !strings.Contains(err.Error(), "bootstrap.default_providers[0].speech_voice") {
		t.Fatalf("错误信息应点名字段: %v", err)
	}

	// 合法取值放行且字段解析正确
	clearAllEnv(t)
	t.Setenv("AGENTMATE_BOOTSTRAP_DEFAULT_PROVIDERS_JSON",
		`[{"name":"p","type":"deepseek_tools","capabilities":["tts"],"base_url":"https://api.example.com","api_key":"fake_provider_key","models":[],"speech_voice":"tide"}]`)
	cfg, err := Load(writeFile(t, devConfig))
	if err != nil {
		t.Fatalf("合法音色应通过加载与校验: %v", err)
	}
	if got := cfg.Bootstrap.DefaultProviders[0].SpeechVoice; got != "tide" {
		t.Fatalf("speech_voice 应解析进模板结构: %q", got)
	}

	// 缺省（未配置）放行
	clearAllEnv(t)
	t.Setenv("AGENTMATE_BOOTSTRAP_DEFAULT_PROVIDERS_JSON",
		`[{"name":"p","type":"deepseek_tools","capabilities":["tts"],"base_url":"https://api.example.com","api_key":"fake_provider_key","models":[]}]`)
	if _, err := Load(writeFile(t, devConfig)); err != nil {
		t.Fatalf("缺省音色应放行: %v", err)
	}
}
