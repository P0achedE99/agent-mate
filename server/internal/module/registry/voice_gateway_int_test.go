// voice_gateway_int_test.go 是语音模块渠道解析接线的真库集成测试：
// voiceChannelGateway 把 providers 的 ResolveDefault 适配成 voice.ChannelResolver，
// 真库上验证「全局渠道兜底」路径把渠道配置的默认音色（speech_voice）带出到
// voice.ResolvedChannel。设置 AGENTMATE_TEST_PG_DSN 才会执行。
package registry

import (
	"context"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// voiceGatewayKeyBase64 是 32 字节的明显假密钥（base64），仅用于测试。
const voiceGatewayKeyBase64 = "dW5pdC10ZXN0LXNlY3JldC0wMTIzNDU2Nzg5YWJjZGU="

// TestIntVoiceGatewayCarriesSpeechVoice 全局渠道兜底解析把 speech_voice 带进
// voice.ResolvedChannel（用户无自建渠道，走的正是 voice 模块的兜底路径）。
func TestIntVoiceGatewayCarriesSpeechVoice(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过语音网关接线集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	codec, err := crypto.NewCodec(voiceGatewayKeyBase64)
	if err != nil {
		t.Fatal(err)
	}
	svc := providers.NewService(providers.NewRepo(db), codec, nil, zerolog.Nop())

	// 用户自建配音色的语音渠道（全局渠道概念已移除，解析只走本人渠道）
	const testUserID = "01990000-0000-7000-8000-0000000000c1"
	_, err = svc.Create(context.Background(), testUserID, providers.CreateRequest{
		Name:         "接线测试语音渠道",
		Type:         "deepseek_tools",
		BaseURL:      "https://api.example.com/v1",
		APIKey:       "unit-test-secret",
		Capabilities: []string{providers.CapTTS},
		SpeechVoice:  providers.VoiceTide,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 本人默认渠道解析应带出渠道默认音色
	gw := voiceChannelGateway{inner: svc}
	res, err := gw.ResolveDefault(context.Background(), testUserID, "tts")
	if err != nil {
		t.Fatal(err)
	}
	if res.SpeechVoice != providers.VoiceTide {
		t.Fatalf("voice.ResolvedChannel 应带出渠道默认音色 tide: %+v", res)
	}
}
