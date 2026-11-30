// speech_voice_test.go 是渠道级默认音色（speech_voice）的单元测试：
// 创建 / 更新（出现才更新、显式 null 清除）/ 解析带出音色 / 能力不匹配 422 /
// 连通性探测携带音色 / 导出带该字段。真库行为（CHECK 约束、全局渠道、
// 导出落库链路）由集成测试与迁移测试覆盖。
package providers

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// sampleTTSCreate 构造带 tts 能力的创建请求样例。
func sampleTTSCreate(name, speechVoice string) CreateRequest {
	req := sampleCreate(name)
	req.Capabilities = []string{CapTTS}
	req.SpeechVoice = speechVoice
	return req
}

// TestCreateSpeechVoice 创建时写入默认音色；空串按未配置（NULL）落库。
func TestCreateSpeechVoice(t *testing.T) {
	svc, _ := testService(t)
	st := svc.st.(*fakeStore)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("配音色", VoiceTide))
	if err != nil {
		t.Fatal(err)
	}
	if dto.SpeechVoice == nil || *dto.SpeechVoice != VoiceTide {
		t.Fatalf("DTO 应带出 speech_voice=tide: %v", dto.SpeechVoice)
	}
	p := st.items[dto.ID]
	if p.SpeechVoice == nil || *p.SpeechVoice != VoiceTide {
		t.Fatalf("库里应存 tide: %v", p.SpeechVoice)
	}

	// 空串 = 未配置
	dto2, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("不配音色", ""))
	if err != nil {
		t.Fatal(err)
	}
	if dto2.SpeechVoice != nil {
		t.Fatalf("未配置音色应为 null: %v", *dto2.SpeechVoice)
	}
	if st.items[dto2.ID].SpeechVoice != nil {
		t.Fatalf("未配置音色落库应为 NULL: %v", st.items[dto2.ID].SpeechVoice)
	}
}

// TestCreateSpeechVoiceValidation 创建校验：枚举外的值 11200；
// 没有 tts 能力却配音色 11211（422）。
func TestCreateSpeechVoiceValidation(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()

	bad := sampleTTSCreate("渠道", "echo")
	if _, err := svc.Create(ctx, unitTestUser, bad); errs.From(err).Code != 11200 {
		t.Fatalf("未知音色应 11200: %v", err)
	}

	noTTS := sampleCreate("渠道")
	noTTS.Capabilities = []string{CapChat}
	noTTS.SpeechVoice = VoiceStella
	be := errs.From(func() error { _, err := svc.Create(ctx, unitTestUser, noTTS); return err }())
	if be == nil || be.Code != 11211 || be.HTTP != 422 {
		t.Fatalf("无 tts 能力配音色应 11211/422，得到 %v", be)
	}
	if be.UserMsg != "speech_voice 仅适用于具备语音合成能力的渠道" {
		t.Fatalf("对外说明应点名 speech_voice 与能力的关系: %q", be.UserMsg)
	}

	// 合法路径兜底确认：有 tts 能力时不受影响
	if _, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("渠道", VoiceStella)); err != nil {
		t.Fatalf("tts 渠道配置音色不应报错: %v", err)
	}
}

// TestUpdateSpeechVoice 更新语义：字段出现才更新、显式 null 清除、
// 空串按契约拒绝、去掉 tts 能力而音色还在 422。
func TestUpdateSpeechVoice(t *testing.T) {
	svc, _ := testService(t)
	st := svc.st.(*fakeStore)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("渠道", ""))
	if err != nil {
		t.Fatal(err)
	}

	// 设置音色
	req := UpdateRequest{}
	req.SpeechVoice = clearableString{Set: true, Value: VoiceTide}
	updated, err := svc.Update(ctx, unitTestUser, dto.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	if updated.SpeechVoice == nil || *updated.SpeechVoice != VoiceTide {
		t.Fatalf("更新后应带 tide: %v", updated.SpeechVoice)
	}

	// 字段缺席不改
	req2 := UpdateRequest{Name: ptrString("改名")}
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, req2); err != nil {
		t.Fatal(err)
	}
	if p := st.items[dto.ID]; p.SpeechVoice == nil || *p.SpeechVoice != VoiceTide {
		t.Fatalf("字段缺席时音色不应变: %v", p.SpeechVoice)
	}

	// 空串按契约拒绝（清除请传 null）
	req3 := UpdateRequest{}
	req3.SpeechVoice = clearableString{Set: true, Value: ""}
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, req3); errs.From(err).Code != 11200 {
		t.Fatalf("更新音色传空串应 11200: %v", err)
	}

	// 显式 null 清除
	req4 := UpdateRequest{}
	req4.SpeechVoice = clearableString{Set: true, Null: true}
	cleared, err := svc.Update(ctx, unitTestUser, dto.ID, req4)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.SpeechVoice != nil {
		t.Fatalf("显式 null 应清除音色: %v", *cleared.SpeechVoice)
	}
	if p := st.items[dto.ID]; p.SpeechVoice != nil {
		t.Fatalf("清除后落库应为 NULL: %v", p.SpeechVoice)
	}

	// 设置音色后去掉 tts 能力 → 422，要求一并清掉
	req5 := UpdateRequest{}
	req5.SpeechVoice = clearableString{Set: true, Value: VoiceStella}
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, req5); err != nil {
		t.Fatal(err)
	}
	caps := []string{CapChat}
	req6 := UpdateRequest{Capabilities: &caps}
	be := errs.From(func() error { _, err := svc.Update(ctx, unitTestUser, dto.ID, req6); return err }())
	if be == nil || be.Code != 11211 {
		t.Fatalf("去掉 tts 能力而音色还在应 11211，得到 %v", be)
	}

	// 同一次请求里一并清掉音色 + 去掉能力 → 放行
	req7 := UpdateRequest{Capabilities: &caps}
	req7.SpeechVoice = clearableString{Set: true, Null: true}
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, req7); err != nil {
		t.Fatalf("一并清掉音色与能力不应报错: %v", err)
	}
}

// TestResolveDefaultCarriesSpeechVoice 解析结果带出渠道配置的默认音色；
// 未配置的渠道解析出空串。一次只留一条渠道，避开假仓储对相同 created_at
// 的平局排序（真库按 created_at DESC, id DESC，由集成测试覆盖）。
func TestResolveDefaultCarriesSpeechVoice(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, mustCodec(t), nil, zerolog.Nop())
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("语音渠道", VoiceTide))
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.ResolveDefault(ctx, unitTestUser, CapTTS)
	if err != nil {
		t.Fatal(err)
	}
	if res.SpeechVoice != VoiceTide {
		t.Fatalf("解析结果应带出渠道默认音色 tide: %q", res.SpeechVoice)
	}

	// 未配置音色的渠道解析出空串
	delete(st.items, dto.ID)
	if _, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("无音色渠道", "")); err != nil {
		t.Fatal(err)
	}
	res2, err := svc.ResolveDefault(ctx, unitTestUser, CapTTS)
	if err != nil {
		t.Fatal(err)
	}
	if res2.SpeechVoice != "" {
		t.Fatalf("未配置音色应解析出空串: %q", res2.SpeechVoice)
	}
}

// probeCapture 捕获探测入参的假 Prober。
type probeCapture struct {
	got  ProbeRequest
	caps []string
}

func (p *probeCapture) Probe(_ context.Context, _ llm.Endpoint, capability string, req ProbeRequest) error {
	p.got = req
	p.caps = append(p.caps, capability)
	return nil
}

// TestConnectivityProbeCarriesSpeechVoice 测 tts 能力时探测入参带上渠道
// 配置的默认音色（未配置为空串）；非 tts 能力不涉及。
func TestConnectivityProbeCarriesSpeechVoice(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	capture := &probeCapture{}
	svc.SetProber(capture)

	dto, err := svc.Create(ctx, unitTestUser, sampleTTSCreate("语音渠道", VoiceTide))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Test(ctx, unitTestUser, dto.ID, TestRequest{Capability: CapTTS}); err != nil {
		t.Fatal(err)
	}
	if capture.got.SpeechVoice != VoiceTide {
		t.Fatalf("tts 探测应携带渠道默认音色 tide: %+v", capture.got)
	}
}

// speechVoiceExportStore 是导出用的内存假实现（带音色字段夹具）。
type speechVoiceExportStore struct{ store }

func (f speechVoiceExportStore) ListForExport(context.Context, string) ([]Provider, error) {
	tide := VoiceTide
	return []Provider{
		{ID: "p-1", UserID: userIDPtr("u-1"), Name: "配音色", Type: "deepseek_tools",
			BaseURL: "https://api.example.com/v1", APIKeyEncrypted: "encrypted-provider-key-ciphertext",
			APIKeyMasked: "sk****cd", Capabilities: CapabilityList{CapTTS},
			SpeechVoice: &tide, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "p-2", UserID: userIDPtr("u-1"), Name: "不配音色", Type: "openai_compatible",
			BaseURL: "https://api.example.com/v1", APIKeyEncrypted: "encrypted-provider-key-ciphertext",
			APIKeyMasked: "sk****cd", Capabilities: CapabilityList{CapChat},
			CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}, nil
}

func (f speechVoiceExportStore) DeleteAllByUser(context.Context, string) (int64, error) {
	return 0, nil
}

// TestExportIncludesSpeechVoice 数据导出带渠道默认音色（非密钥字段），
// 未配置的输出 null。
func TestExportIncludesSpeechVoice(t *testing.T) {
	s := NewService(speechVoiceExportStore{}, nil, nil, zerolog.Nop())
	out, err := s.ExportUserData(context.Background(), "u-1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("应导出 2 条渠道: %s", raw)
	}
	if rows[0]["speech_voice"] != VoiceTide {
		t.Fatalf("配音色渠道应导出 %q: %v", VoiceTide, rows[0]["speech_voice"])
	}
	if v, ok := rows[1]["speech_voice"]; !ok || v != nil {
		t.Fatalf("未配置渠道的 speech_voice 应为 null: %v", v)
	}
}

// TestClearableStringJSON 三态字符串的 JSON 解析：缺席 / 显式 null / 有值。
func TestClearableStringJSON(t *testing.T) {
	var req UpdateRequest
	if err := json.Unmarshal([]byte(`{"name":"改名"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.SpeechVoice.Set {
		t.Fatal("字段缺席时 Set 应为 false")
	}
	if err := json.Unmarshal([]byte(`{"speech_voice":null}`), &req); err != nil {
		t.Fatal(err)
	}
	if !req.SpeechVoice.Set || !req.SpeechVoice.Null {
		t.Fatalf("显式 null 应记为 Set+Null: %+v", req.SpeechVoice)
	}
	if err := json.Unmarshal([]byte(`{"speech_voice":"tide"}`), &req); err != nil {
		t.Fatal(err)
	}
	if !req.SpeechVoice.Set || req.SpeechVoice.Null || req.SpeechVoice.Value != VoiceTide {
		t.Fatalf("有值应记为 Set+Value: %+v", req.SpeechVoice)
	}
	if err := json.Unmarshal([]byte(`{"speech_voice":42}`), &req); err == nil {
		t.Fatal("非字符串值应解析报错")
	}
}

// ptrString 构造字符串指针。
func ptrString(s string) *string { return &s }
