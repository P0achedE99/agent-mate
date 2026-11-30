// speech_voice_int_test.go 是渠道级默认音色的真库集成测试（一次性 PG）：
// 创建 / 读取 / 更新（出现才更新、显式 null 清除）/ 能力不匹配 422 /
// 全局渠道与管理员路径 / 解析兜底带出全局渠道音色 / 数据导出。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，指向专用测试库；
// 不连任何真实模型厂商。
package providers

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// ttsPayload 构造带 tts 能力（可选带 speech_voice）的创建请求。
func ttsPayload(name, speechVoice string) map[string]any {
	body := map[string]any{
		"name":         name,
		"type":         "deepseek_tools",
		"base_url":     "https://api.example.com/v1",
		"api_key":      "sk-integration-test-key-1234567890",
		"capabilities": []string{CapTTS},
	}
	if speechVoice != "" {
		body["speech_voice"] = speechVoice
	}
	return body
}

// TestRealSpeechVoiceCRUD 用户渠道的音色创建 / 读取 / 更新 / 清除闭环。
func TestRealSpeechVoiceCRUD(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)

	// 创建带音色 → 201，DTO 带出 tide
	code, env := doJSON(t, r, http.MethodPost, "/api/v1/providers", ttsPayload("语音渠道", "tide"))
	if code != http.StatusCreated {
		t.Fatalf("创建应 201，得到 %d: %v", code, env)
	}
	created := dataOf(t, env)
	if created["speech_voice"] != "tide" {
		t.Fatalf("创建响应应带 speech_voice=tide: %v", created["speech_voice"])
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("创建响应应有 id")
	}

	// 列表也带出
	code, env = doJSON(t, r, http.MethodGet, "/api/v1/providers?page=1&page_size=10", nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200，得到 %d", code)
	}
	list := dataOf(t, env)["list"].([]any)
	if list[0].(map[string]any)["speech_voice"] != "tide" {
		t.Fatalf("列表应带出 speech_voice: %v", list[0].(map[string]any)["speech_voice"])
	}

	// 更新为 stella
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+id, map[string]any{"speech_voice": "stella"})
	if code != http.StatusOK {
		t.Fatalf("更新应 200，得到 %d: %v", code, env)
	}
	if dataOf(t, env)["speech_voice"] != "stella" {
		t.Fatalf("更新后应为 stella: %v", dataOf(t, env)["speech_voice"])
	}

	// 字段缺席不改
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+id, map[string]any{"name": "改名渠道"})
	if code != http.StatusOK {
		t.Fatalf("改名应 200，得到 %d: %v", code, env)
	}
	if dataOf(t, env)["speech_voice"] != "stella" {
		t.Fatalf("字段缺席时音色不应变: %v", dataOf(t, env)["speech_voice"])
	}

	// 空串按契约拒绝
	code, _ = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+id, map[string]any{"speech_voice": ""})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("更新传空串应 422，得到 %d", code)
	}

	// 显式 null 清除
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+id, map[string]any{"speech_voice": nil})
	if code != http.StatusOK {
		t.Fatalf("null 清除应 200，得到 %d: %v", code, env)
	}
	if v, ok := dataOf(t, env)["speech_voice"]; !ok || v != nil {
		t.Fatalf("清除后 speech_voice 应为 null: %v", v)
	}

	// 数据导出带该字段（未配置输出 null）
	raw, err := e.svc.ExportUserData(context.Background(), intUserIDA)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(raw)
	if !strings.Contains(string(b), `"speech_voice":`) {
		t.Fatalf("导出应包含 speech_voice 字段: %s", b)
	}
}

// TestRealSpeechVoiceValidation 枚举校验与能力不匹配（含「去掉 tts 而音色
// 还在」）在真库服务上同样 422。
func TestRealSpeechVoiceValidation(t *testing.T) {
	e := newIntEnv(t)
	r := e.mount(t, intUserIDA)

	code, env := doJSON(t, r, http.MethodPost, "/api/v1/providers", ttsPayload("渠道", "echo"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("未知音色应 422，得到 %d: %v", code, env)
	}

	// 没有 tts 能力却配音色
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/providers", func() map[string]any {
		body := ttsPayload("渠道", "stella")
		body["capabilities"] = []string{CapChat}
		return body
	}())
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("无 tts 能力配音色应 422，得到 %d: %v", code, env)
	}
	msg, _ := env["message"].(string)
	if !strings.Contains(msg, "speech_voice 仅适用于具备语音合成能力的渠道") {
		t.Fatalf("对外说明应点名能力要求: %q", msg)
	}

	// 先建一条配音色的 tts 渠道，再去掉 tts 能力 → 422，要求一并清掉
	code, env = doJSON(t, r, http.MethodPost, "/api/v1/providers", ttsPayload("语音渠道", "tide"))
	if code != http.StatusCreated {
		t.Fatalf("创建应 201，得到 %d: %v", code, env)
	}
	id, _ := dataOf(t, env)["id"].(string)
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+id, map[string]any{"capabilities": []string{CapChat}})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("去掉 tts 而音色还在应 422，得到 %d: %v", code, env)
	}
	// 一并清掉音色 + 去掉能力 → 放行
	code, env = doJSON(t, r, http.MethodPatch, "/api/v1/providers/"+id,
		map[string]any{"capabilities": []string{CapChat}, "speech_voice": nil})
	if code != http.StatusOK {
		t.Fatalf("一并清掉应放行，得到 %d: %v", code, env)
	}
}

// TestRealGlobalSpeechVoice 已随全局渠道功能移除：音色的创建/更新/null
// 清除路径由 TestRealSpeechVoiceCRUD 的用户渠道用例覆盖（同一段服务代码）。

// bootstrap 用户与渠道名走专用常量：其它集成测试可能已占用 intUserIDA 与
// intEmail（同包测试共享一个库），主键与唯一索引都不能撞。
const (
	bootstrapUserID = "01960000-0000-7000-8000-0000000000e1"
	bootstrapEmail  = "admin-bootstrap-sv-test@example.com"
	bootstrapVoiceP = "预置语音渠道"
	bootstrapPlainP = "预置无音色渠道"
)

// TestRealBootstrapSpeechVoice 引导建渠道写入配置模板里的默认音色；
// 模板未配置音色时落 NULL。
func TestRealBootstrapSpeechVoice(t *testing.T) {
	e := newIntEnv(t)
	mustExec(t, e.db, `DELETE FROM providers WHERE user_id = ?`, bootstrapUserID)
	mustExec(t, e.db, `DELETE FROM users WHERE email = ?`, bootstrapEmail)
	insertUser(t, e.db, bootstrapUserID, bootstrapEmail)

	cfg := &config.Config{}
	cfg.Bootstrap.AdminEmail = bootstrapEmail
	cfg.Bootstrap.DefaultProviders = []config.ProviderTemplate{
		{
			Name: bootstrapVoiceP, Type: "deepseek_tools",
			Capabilities: []string{CapTTS},
			BaseURL:      "https://api.example.com/v1",
			APIKey:       "unit-test-secret",
			SpeechVoice:  "tide",
		},
		{
			Name: bootstrapPlainP, Type: "openai_compatible",
			Capabilities: []string{CapChat},
			BaseURL:      "https://api.example.com/v1",
			APIKey:       "unit-test-secret",
			Models:       []string{"glm-5.4"},
		},
	}
	step := NewBootstrapStep(e.db, e.codec, cfg, zerolog.Nop())
	if step == nil {
		t.Fatal("配置了预置渠道应返回引导步骤")
	}
	if err := step(context.Background()); err != nil {
		t.Fatalf("引导步骤执行失败: %v", err)
	}

	var voiced sql.NullString
	if err := e.db.Raw(`SELECT speech_voice FROM providers WHERE user_id = ? AND name = ?`,
		bootstrapUserID, bootstrapVoiceP).Scan(&voiced).Error; err != nil {
		t.Fatal(err)
	}
	if !voiced.Valid || voiced.String != "tide" {
		t.Fatalf("预置渠道应写入默认音色 tide: %v", voiced)
	}
	var plain sql.NullString
	if err := e.db.Raw(`SELECT speech_voice FROM providers WHERE user_id = ? AND name = ?`,
		bootstrapUserID, bootstrapPlainP).Scan(&plain).Error; err != nil {
		t.Fatal(err)
	}
	if plain.Valid {
		t.Fatalf("模板未配置音色应落 NULL: %v", plain.String)
	}
}
