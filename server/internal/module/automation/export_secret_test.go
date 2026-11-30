package automation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// fakeSecretStore 只实现导出小接口（嵌入 store 以满足 NewService 的参数
// 类型；导出路径不会调用被嵌入的接口值）。夹具带真实的密钥 / 令牌形状，
// 用来验证真实导出器的剔除逻辑（P2-K）。
type fakeSecretStore struct{ store }

func (f fakeSecretStore) ListAutomationsForExport(context.Context, string) ([]Automation, error) {
	secret := "X-Agentmate-Secret: LIVE-SECRET-VALUE"
	return []Automation{{
		ID: "a-1", UserID: "u-1", Name: "hook", AgentID: "agent-1",
		Trigger:          TriggerColumn{Type: TriggerWebhook},
		Actions:          ActionList{{Type: ActionWebhook, SecretEncrypted: &secret, SecretMasked: ptr("LI********UE")}},
		WebhookTokenHash: ptr("webhook-token-hash-value"),
		CreatedAt:        time.Now(), UpdatedAt: time.Now(),
	}}, nil
}

func (f fakeSecretStore) ListRunsForExport(context.Context, string) ([]AutomationRun, error) {
	return nil, nil
}

func (f fakeSecretStore) PurgeUserData(context.Context, string) error { return nil }

func ptr[T any](v T) *T { return &v }

// TestExportStripsSecrets（P2-K）：真实导出器 + 带密钥夹具，断言密钥密文
// 与入站令牌哈希的键名（两种命名风格）与值都不出现在导出 JSON 里。
func TestExportStripsSecrets(t *testing.T) {
	s := NewService(fakeSecretStore{}, nil, nil, zerolog.Nop())
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	raw, _ := json.Marshal(out)
	text := string(raw)
	norm := strings.ReplaceAll(strings.ToLower(text), "_", "")
	for _, banned := range []string{
		"webhooktokenhash", "secretencrypted", "webhook-token-hash-value",
		"x-agentmate-secret", "live-secret-value",
	} {
		if strings.Contains(norm, strings.ReplaceAll(banned, "_", "")) {
			t.Fatalf("导出不应包含 %s：%s", banned, text)
		}
	}
	// 掩码允许出现（供用户核对配置的是哪把密钥）
	if !strings.Contains(text, "secret_masked") {
		t.Fatal("掩码应保留在导出里")
	}
}
