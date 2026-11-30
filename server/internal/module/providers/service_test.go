package providers

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// testCodecKeyBase64 是 32 字节的明显假密钥（base64），仅用于测试。
const testCodecKeyBase64 = "dW5pdC10ZXN0LXNlY3JldC0wMTIzNDU2Nzg5YWJjZGU=" // 'unit-test-secret-0123456789abcde'

func mustCodec(t *testing.T) *crypto.Codec {
	t.Helper()
	c, err := crypto.NewCodec(testCodecKeyBase64)
	if err != nil {
		t.Fatalf("构造测试 Codec 失败: %v", err)
	}
	return c
}

func init() {
	// 保证测试密钥解码后正好 32 字节
	raw, _ := base64.StdEncoding.DecodeString(testCodecKeyBase64)
	if len(raw) != 32 {
		panic("测试加密密钥长度不对")
	}
}

// fakeStore 内存实现，覆盖默认渠道选择等业务逻辑的单测。
type fakeStore struct {
	getByIDCalls int
	items        map[string]*Provider // id → provider
	created      int
	nextCreated  time.Time
}

func newFakeStore() *fakeStore {
	return &fakeStore{items: map[string]*Provider{}, nextCreated: time.Now().UTC().Add(-time.Hour)}
}

func (f *fakeStore) Create(_ context.Context, p *Provider) error {
	f.created++
	if p.ID == "" {
		p.ID = f.createdID()
	}
	if p.CreatedAt.IsZero() {
		f.nextCreated = f.nextCreated.Add(time.Minute)
		p.CreatedAt = f.nextCreated
		p.UpdatedAt = p.CreatedAt
	}
	cp := *p
	f.items[p.ID] = &cp
	return nil
}

func (f *fakeStore) createdID() string {
	return "id-" + strings.Repeat("0", 8) + string(rune('a'+f.created))
}

func (f *fakeStore) GetByID(_ context.Context, userID, id string) (*Provider, error) {
	f.getByIDCalls++
	p, ok := f.items[id]
	if !ok || p.UserID == nil || *p.UserID != userID {
		return nil, nil
	}
	cp := *p
	return &cp, nil
}

// List 与真仓储同序：本人的在前（创建时间倒序），全局渠道在后（创建时间倒序）。
func (f *fakeStore) List(_ context.Context, userID string, offset, limit int) ([]Provider, int64, error) {
	var own []Provider
	for _, p := range f.items {
		if p.UserID != nil && *p.UserID == userID {
			own = append(own, *p)
		}
	}
	for i := 1; i < len(own); i++ {
		for j := i; j > 0 && own[j].CreatedAt.After(own[j-1].CreatedAt); j-- {
			own[j], own[j-1] = own[j-1], own[j]
		}
	}
	if offset >= len(own) {
		return nil, int64(len(own)), nil
	}
	end := offset + limit
	if end > len(own) {
		end = len(own)
	}
	return own[offset:end], int64(len(own)), nil
}

func (f *fakeStore) Save(_ context.Context, p *Provider) error {
	cp := *p
	f.items[p.ID] = &cp
	return nil
}

func (f *fakeStore) Delete(_ context.Context, userID, id string) (bool, error) {
	p, ok := f.items[id]
	if !ok || p.UserID == nil || *p.UserID != userID {
		return false, nil
	}
	delete(f.items, id)
	return true, nil
}

func (f *fakeStore) CountByUser(_ context.Context, userID string) (int64, error) {
	var n int64
	for _, p := range f.items {
		if p.UserID != nil && *p.UserID == userID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ExistsName(_ context.Context, userID, name string) (bool, error) {
	for _, p := range f.items {
		if p.UserID != nil && *p.UserID == userID && p.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) ClearDefaults(_ context.Context, userID string) error {
	for id, p := range f.items {
		if p.UserID != nil && *p.UserID == userID {
			p.IsDefault = false
			f.items[id] = p
		}
	}
	return nil
}

func (f *fakeStore) SetDefaultFlag(_ context.Context, userID, id string) error {
	p, ok := f.items[id]
	if !ok || p.UserID == nil || *p.UserID != userID {
		return errs.ErrNotFound
	}
	p.IsDefault = true
	f.items[id] = p
	return nil
}

// findWithCapability 是真仓储的 jsonb 包含逻辑的内存版。
func (f *fakeStore) findWithCapability(userID, capability string, onlyDefault bool) *Provider {
	var best *Provider
	for _, p := range f.items {
		if p.UserID == nil || *p.UserID != userID || p.Status != statusEnabled {
			continue
		}
		if onlyDefault && !p.IsDefault {
			continue
		}
		if !hasCapability(p.Capabilities, capability) {
			continue
		}
		if best == nil || p.CreatedAt.After(best.CreatedAt) {
			cp := *p
			best = &cp
		}
	}
	return best
}

func (f *fakeStore) FindDefault(ctx context.Context, userID, capability string) (*Provider, error) {
	return f.findWithCapability(userID, capability, true), nil
}

func (f *fakeStore) FindNewestEnabled(ctx context.Context, userID, capability string) (*Provider, error) {
	return f.findWithCapability(userID, capability, false), nil
}

func (f *fakeStore) WithTx(ctx context.Context, fn func(tx store) error) error {
	return fn(f) // 内存实现无需真事务
}

const unitTestUser = "01960000-0000-7000-8000-000000000001"

func testService(t *testing.T) (*Service, *fakeStore) {
	t.Helper()
	return NewService(newFakeStore(), mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.Nop()), nil
}

func sampleCreate(name string) CreateRequest {
	return CreateRequest{
		Name:         name,
		Type:         "openai_compatible",
		BaseURL:      "https://api.example.com/v1/",
		APIKey:       "sk-unit-test-1234567890abcdef",
		Capabilities: []string{CapChat, CapEmbedding},
		Models: []ModelDTO{
			{ModelID: "glm-5.4", DisplayName: "GLM", Capabilities: []string{CapChat}},
		},
	}
}

// 加密入库：库里存的是密文与掩码，DTO 只有掩码。
func TestCreateEncryptsAndMasks(t *testing.T) {
	svc, _ := testService(t)
	st := svc.st.(*fakeStore)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("主渠道"))
	if err != nil {
		t.Fatal(err)
	}
	if dto.APIKeyMasked != MaskKey("sk-unit-test-1234567890abcdef") {
		t.Fatalf("掩码不对: %q", dto.APIKeyMasked)
	}
	if strings.Contains(dto.APIKeyMasked, "1234567890") {
		t.Fatal("掩码里不得出现密钥片段")
	}
	p := st.items[dto.ID]
	if p.APIKeyEncrypted == sampleCreate("").APIKey || strings.Contains(p.APIKeyEncrypted, "1234567890") {
		t.Fatal("库里必须存密文")
	}
	codec := mustCodec(t)
	// 新写入一律走带关联数据（AAD=渠道 ID）的加密，按渠道 ID 解密
	plain, err := codec.DecryptWithAAD(p.APIKeyEncrypted, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if plain != "sk-unit-test-1234567890abcdef" {
		t.Fatalf("解密应还原密钥: %q", plain)
	}
	// base_url 存库前去掉尾部斜杠
	if p.BaseURL != "https://api.example.com/v1" {
		t.Fatalf("base_url 应归一化: %q", p.BaseURL)
	}
}

// 名称冲突：同一用户同名渠道 → 422 业务错误；不同用户不冲突。
func TestCreateNameConflict(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, unitTestUser, sampleCreate("渠道")); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Create(ctx, unitTestUser, sampleCreate("渠道"))
	be := errs.From(err)
	if be == nil || be.Code != 11201 {
		t.Fatalf("同名应返回 11201，得到 %v", err)
	}
	if be.HTTP != 422 {
		t.Fatalf("名称冲突应是 422，得到 %d", be.HTTP)
	}
	other := "01960000-0000-7000-8000-000000000002"
	if _, err := svc.Create(ctx, other, sampleCreate("渠道")); err != nil {
		t.Fatalf("不同用户同名不应冲突: %v", err)
	}
}

// Codec 为 nil（开发配置没填加密主密钥）时返回明确错误。
func TestCreateCodecNil(t *testing.T) {
	svc := NewService(newFakeStore(), nil, nil, zerolog.Nop())
	_, err := svc.Create(context.Background(), unitTestUser, sampleCreate("渠道"))
	be := errs.From(err)
	if be == nil || be.Code != 11203 {
		t.Fatalf("无 Codec 应返回 11203，得到 %v", err)
	}
	if !strings.Contains(be.UserMsg, "加密主密钥") {
		t.Fatalf("提示应说明缺少加密主密钥: %q", be.UserMsg)
	}
}

// 参数校验：未知能力、未知类型、空密钥都拒绝。
func TestCreateValidation(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	bad := sampleCreate("渠道")
	bad.Capabilities = []string{"nope"}
	if _, err := svc.Create(ctx, unitTestUser, bad); errs.From(err).Code != 11200 {
		t.Fatalf("未知能力应 11200: %v", err)
	}
	bad = sampleCreate("渠道")
	bad.Type = "made_up"
	if _, err := svc.Create(ctx, unitTestUser, bad); errs.From(err).Code != 11200 {
		t.Fatalf("未知类型应 11200: %v", err)
	}
	bad = sampleCreate("渠道")
	bad.APIKey = "  "
	if _, err := svc.Create(ctx, unitTestUser, bad); errs.From(err).Code != 11200 {
		t.Fatalf("空密钥应 11200: %v", err)
	}
}

// 更新：api_key 为空不改密钥；提供新密钥则替换；不存在返回 404。
func TestUpdate(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("渠道"))
	if err != nil {
		t.Fatal(err)
	}
	codec := mustCodec(t)
	oldEnc := svc.st.(*fakeStore).items[dto.ID].APIKeyEncrypted

	newName := "改名"
	_, err = svc.Update(ctx, unitTestUser, dto.ID, UpdateRequest{Name: &newName})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := svc.st.GetByID(ctx, unitTestUser, dto.ID)
	if got.Name != "改名" {
		t.Fatalf("名称应更新: %q", got.Name)
	}
	if got.APIKeyEncrypted != oldEnc {
		t.Fatal("不提供 api_key 时密钥必须保持不变")
	}

	newKey := "sk-replaced-key-9876543210"
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, UpdateRequest{APIKey: newKey}); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.st.GetByID(ctx, unitTestUser, dto.ID)
	// 修改后的密文走带关联数据（AAD=渠道 ID）的新格式
	plain, err := codec.DecryptWithAAD(got.APIKeyEncrypted, got.ID)
	if err != nil || plain != newKey {
		t.Fatalf("新密钥应加密替换: %v %q", err, plain)
	}
	if got.APIKeyMasked != MaskKey(newKey) {
		t.Fatalf("掩码应更新: %q", got.APIKeyMasked)
	}

	// 全空更新 → 422
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, UpdateRequest{}); errs.From(err).Code != 11200 {
		t.Fatalf("空更新应 11200: %v", err)
	}
	// 他人渠道不可改
	other := "01960000-0000-7000-8000-000000000002"
	_, err = svc.Update(ctx, other, dto.ID, UpdateRequest{Name: strPtr("x")})
	if errs.From(err).HTTP != 404 {
		t.Fatalf("他人渠道更新应 404: %v", err)
	}
}

// 删除与 404。
func TestDeleteAndNotFound(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("渠道"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, unitTestUser, dto.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, unitTestUser, dto.ID); errs.From(err).HTTP != 404 {
		t.Fatalf("重复删除应 404: %v", err)
	}
	if _, err := svc.Update(ctx, unitTestUser, dto.ID, UpdateRequest{Name: strPtr("x")}); errs.From(err).HTTP != 404 {
		t.Fatalf("删除后更新应 404: %v", err)
	}
}

func strPtr(s string) *string { return &s }

// Resolve：解密端点只在内存里，字段齐全。
func TestResolve(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("渠道"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.Resolve(ctx, unitTestUser, dto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.APIKey != "sk-unit-test-1234567890abcdef" {
		t.Fatalf("Resolve 应解出密钥: %q", r.APIKey)
	}
	ep := r.Endpoint()
	if ep.Type != "openai_compatible" || ep.BaseURL != "https://api.example.com/v1" || ep.APIKey != r.APIKey {
		t.Fatalf("Endpoint 不对: %+v", ep)
	}
	if !r.HasCapability(CapChat) || !r.HasModel("glm-5.4") || r.HasModel("nope") {
		t.Fatalf("能力/模型判断不对: %+v", r)
	}
	if _, err := svc.Resolve(ctx, "01960000-0000-7000-8000-000000000002", dto.ID); errs.From(err).HTTP != 404 {
		t.Fatal("他人渠道不可解析")
	}
}

// ResolveDefault：优先 is_default，兜底最新启用；SetDefault 清其他默认标记。
func TestResolveDefaultSelection(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()

	older, err := svc.Create(ctx, unitTestUser, sampleCreate("旧渠道"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // 保证创建时间可分
	newer, err := svc.Create(ctx, unitTestUser, sampleCreate("新渠道"))
	if err != nil {
		t.Fatal(err)
	}

	// 没有默认 → 兜底取最新的启用渠道
	r, err := svc.ResolveDefault(ctx, unitTestUser, CapChat)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != newer.ID {
		t.Fatalf("无默认时应取最新启用渠道，得到 %s", r.ID)
	}

	// 设旧渠道为默认 → 默认优先于最新
	if err := svc.SetDefault(ctx, unitTestUser, older.ID); err != nil {
		t.Fatal(err)
	}
	r, _ = svc.ResolveDefault(ctx, unitTestUser, CapChat)
	if r.ID != older.ID {
		t.Fatalf("默认渠道应优先，得到 %s", r.ID)
	}
	// SetDefault 清掉其他默认标记
	for _, p := range svc.st.(*fakeStore).items {
		if p.ID != older.ID && p.IsDefault {
			t.Fatalf("其他渠道的默认标记应被清除: %s", p.ID)
		}
	}

	// 默认渠道没有 rerank 能力时（两个渠道都只有 chat/embedding）→ 兜底逻辑同样适用
	if _, err := svc.ResolveDefault(ctx, unitTestUser, CapRerank); errs.From(err).Code != 11205 {
		t.Fatalf("无可用渠道应 11205: %v", err)
	}

	// 已停用渠道不参与兜底（fake store 里 status 恒 enabled，走真实库集成测试覆盖）
	_ = newer
}

// ToEntry：用量换算（成功带 token、失败记调用次数）。
func TestToEntry(t *testing.T) {
	e := ToEntry(llm.CallRecord{
		Kind:    llm.KindChat,
		Success: true,
		Usage:   &llmtypes.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
	}, "u1", "p1")
	if e.BusinessType != usagex.BizChat || e.Unit != usagex.UnitTokens || e.Quantity != 15 ||
		e.InputTokens != 10 || e.OutputTokens != 5 || e.UserID != "u1" || e.ProviderID != "p1" {
		t.Fatalf("成功条目不对: %+v", e)
	}
	e = ToEntry(llm.CallRecord{Kind: llm.KindEmbedding, Success: false, ErrKind: llm.ErrKindAuth}, "u1", "p1")
	if e.BusinessType != usagex.BizEmbedding || e.Unit != usagex.UnitCalls || e.Quantity != 1 {
		t.Fatalf("失败条目不对: %+v", e)
	}
	e = ToEntry(llm.CallRecord{Kind: llm.KindRerank, Success: true, Usage: &llmtypes.Usage{TotalTokens: 3}}, "u1", "p1")
	if e.BusinessType != usagex.BizRerank {
		t.Fatalf("重排序条目不对: %+v", e)
	}
}

// usageBridge：无用户上下文时不记录（不能崩）。
func TestUsageBridgeNoUser(t *testing.T) {
	b := &usageBridge{rec: usagex.NewRecorder(nil, zerolog.Nop()), providerID: "p1"}
	b.OnCall(context.Background(), llm.CallRecord{Kind: llm.KindChat, Success: true}) // 不应 panic
	b.rec.Close()
}

// ResolveEnabled：按 ID 解析「启用且具备指定能力」的渠道（生图模块按渠道
// 提交时校验资格用）。不存在、不是本人的、已停用统一 404（不区分原因，
// 避免拿 ID 探测他人渠道的存在性），缺能力 422/11202。
func TestResolveEnabled(t *testing.T) {
	svc, _ := testService(t)
	ctx := context.Background()
	req := sampleCreate("生图渠道")
	req.Capabilities = []string{CapImageGeneration}
	req.Models = []ModelDTO{
		{ModelID: "gpt-image-2", DisplayName: "GPT Image", Capabilities: []string{CapImageGeneration}},
	}
	dto, err := svc.Create(ctx, unitTestUser, req)
	if err != nil {
		t.Fatal(err)
	}

	r, err := svc.ResolveEnabled(ctx, unitTestUser, dto.ID, CapImageGeneration)
	if err != nil {
		t.Fatalf("启用且具备能力的渠道应解析成功: %v", err)
	}
	if r.ID != dto.ID || r.APIKey == "" || !r.HasCapability(CapImageGeneration) || !r.HasModel("gpt-image-2") {
		t.Fatalf("解析结果不对: %+v", r)
	}

	// 不存在
	if _, err := svc.ResolveEnabled(ctx, unitTestUser, "01960000-0000-7000-8000-000000000099", CapImageGeneration); errs.From(err).HTTP != 404 {
		t.Fatalf("不存在的渠道应 404: %v", err)
	}
	// 不属于当前用户
	if _, err := svc.ResolveEnabled(ctx, "01960000-0000-7000-8000-000000000002", dto.ID, CapImageGeneration); errs.From(err).HTTP != 404 {
		t.Fatalf("他人渠道应 404: %v", err)
	}
	// 已停用（fake store 的 Status 默认 enabled，这里直接改状态）
	svc.st.(*fakeStore).items[dto.ID].Status = statusDisabled
	if _, err := svc.ResolveEnabled(ctx, unitTestUser, dto.ID, CapImageGeneration); errs.From(err).HTTP != 404 {
		t.Fatalf("已停用的渠道应 404: %v", err)
	}
	// 恢复启用后，缺指定能力按 11202 报错
	svc.st.(*fakeStore).items[dto.ID].Status = statusEnabled
	if _, err := svc.ResolveEnabled(ctx, unitTestUser, dto.ID, CapRerank); errs.From(err).Code != 11202 {
		t.Fatalf("缺指定能力应 11202: %v", err)
	}
	// 非法 UUID 不打数据库，直接 404
	if _, err := svc.ResolveEnabled(ctx, unitTestUser, "not-a-uuid", CapImageGeneration); errs.From(err).HTTP != 404 {
		t.Fatalf("非法 UUID 应 404: %v", err)
	}
}
