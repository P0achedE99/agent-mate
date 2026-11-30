package registry

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/voice"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

// 语音模块：Order 85，挂 /api/v1/voice 三个操作（识别、合成、音色清单）。
// 无数据表、无引导步骤、无队列消费者；渠道解析经 providers 的 service 窄接口。
func init() {
	Register(app.Definition{
		Name:  "voice",
		Order: 85,
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			// providers 的 service 无状态，按各注册文件的同一方式现场构造实例
			prov := newProvidersService(c)
			svc := voice.NewService(voiceChannelGateway{inner: prov}, c.Usage, c.Logger)
			h := voice.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	})
}

// voiceChannelGateway 把渠道模块的 service 适配成 voice.ChannelResolver。
// 适配放在注册文件，voice 包不导入 providers 包。
type voiceChannelGateway struct{ inner *providers.Service }

// ResolveDefault 解析某能力（asr/tts）的默认渠道，密钥只在内存传递。
// SpeechVoice 带出渠道配置的语音合成默认音色（未配置为空串）。
func (g voiceChannelGateway) ResolveDefault(ctx context.Context, userID, capability string) (voice.ResolvedChannel, error) {
	r, err := g.inner.ResolveDefault(ctx, userID, capability)
	if err != nil {
		return voice.ResolvedChannel{}, err
	}
	return voice.ResolvedChannel{ID: r.ID, BaseURL: r.BaseURL, APIKey: r.APIKey, SpeechVoice: r.SpeechVoice}, nil
}
