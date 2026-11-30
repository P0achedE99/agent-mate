package providers

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// 本文件覆盖渠道密钥的 AAD 关联数据加密（含旧格式懒迁移）与渠道地址的
// SSRF 校验。TestMain 关闭 netguard 的全局出站校验：既有单测的假地址
// （x.example.com 不解析）与集成测试的 httptest 环回上游都不是真实渠道，
// 校验逻辑由本文件的直连用例与 netguard 包自身的测试覆盖。

func TestMain(m *testing.M) {
	netguard.DisableForTests()
	os.Exit(m.Run())
}

// ---- AAD：新写入与修改一律用带关联数据的加密 ----

func TestCreateAndUpdateUseAADFormat(t *testing.T) {
	svc, st := newGuardService(t)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("AAD渠道"))
	if err != nil {
		t.Fatalf("创建不应失败: %v", err)
	}
	if crypto.IsLegacyFormat(st.items[dto.ID].APIKeyEncrypted) {
		t.Fatal("新建渠道的密文应是带关联数据的新格式")
	}

	if _, err := svc.Update(ctx, unitTestUser, dto.ID, UpdateRequest{APIKey: "sk-updated-abcdef1234567890"}); err != nil {
		t.Fatalf("修改密钥不应失败: %v", err)
	}
	if crypto.IsLegacyFormat(st.items[dto.ID].APIKeyEncrypted) {
		t.Fatal("修改后的密文应是带关联数据的新格式")
	}
}

// ---- AAD：新格式密文换一个渠道 ID 解不开（防密文在记录之间被调换） ----

func TestAADWrongProviderIDFailsDecrypt(t *testing.T) {
	codec := mustCodec(t)
	plain := "sk-unit-test-secret-value"
	enc, err := codec.EncryptWithAAD(plain, "01970000-0000-7000-8000-00000000aaaa")
	if err != nil {
		t.Fatalf("加密不应失败: %v", err)
	}
	if _, err := codec.DecryptWithAAD(enc, "01970000-0000-7000-8000-00000000bbbb"); err == nil {
		t.Fatal("换一个渠道 ID 的 AAD 应解密失败")
	}
	got, err := codec.DecryptWithAAD(enc, "01970000-0000-7000-8000-00000000aaaa")
	if err != nil || got != plain {
		t.Fatalf("正确 AAD 应解密成功: %v %q", err, got)
	}
}

// ---- AAD：旧格式密文能解密并完成懒迁移重写 ----

func TestLegacyKeyDecryptAndRewrite(t *testing.T) {
	svc, st := newGuardService(t)
	codec := mustCodec(t)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("旧格式渠道"))
	if err != nil {
		t.Fatal(err)
	}
	// 手工把密文降级为旧格式，模拟存量数据
	legacy, err := codec.Encrypt("sk-legacy-key-value")
	if err != nil {
		t.Fatal(err)
	}
	if !crypto.IsLegacyFormat(legacy) {
		t.Fatal("Encrypt 产出的应是旧格式")
	}
	st.items[dto.ID].APIKeyEncrypted = legacy

	// 读取路径：旧格式能解出明文，并触发懒迁移重写
	res, err := svc.Resolve(ctx, unitTestUser, dto.ID)
	if err != nil {
		t.Fatalf("旧格式解析不应失败: %v", err)
	}
	if res.Endpoint().APIKey != "sk-legacy-key-value" {
		t.Fatalf("旧格式应能解出明文: %q", res.Endpoint().APIKey)
	}
	if got := st.items[dto.ID].APIKeyEncrypted; got == legacy || crypto.IsLegacyFormat(got) {
		t.Fatalf("读取后应回写为新格式: %q", got)
	}
	// 回写后的新格式仍能解出同一明文
	key, err := svc.decryptKey(ctx, st.items[dto.ID])
	if err != nil || key != "sk-legacy-key-value" {
		t.Fatalf("迁移后的密文应可解且明文一致: %v %q", err, key)
	}
}

// saveFailingStore 在 Save 时失败的假仓储，覆盖懒迁移回写失败的分支。
// WithTx 必须把包装器自身传给 fn，否则事务里走的是内嵌 fakeStore 的 Save。
type saveFailingStore struct {
	*fakeStore
}

func (f *saveFailingStore) Save(_ context.Context, _ *Provider) error {
	return errors.New("模拟数据库写入失败")
}

func (f *saveFailingStore) WithTx(ctx context.Context, fn func(tx store) error) error {
	return fn(f)
}

// TestLegacyRewriteFailureKeepsLegacyCiphertext 回写失败时内存对象必须保留
// 数据库里的旧密文：否则这个 provider 随后被保存（比如用户改渠道的其它字段），
// 库里的密文会被覆盖成空串，用户配置的 API Key 就永久丢失。
func TestLegacyRewriteFailureKeepsLegacyCiphertext(t *testing.T) {
	st := newFakeStore()
	var buf bytes.Buffer
	svc := NewService(st, mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.New(&buf))
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("回写失败渠道"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := mustCodec(t).Encrypt("sk-legacy-persist-secret")
	if err != nil {
		t.Fatal(err)
	}
	st.items[dto.ID].APIKeyEncrypted = legacy

	// 回写路径上的 Save 一律失败，模拟回写时的数据库故障
	svc.st = &saveFailingStore{fakeStore: st}

	p := st.items[dto.ID]
	key, err := svc.decryptKey(ctx, p)
	if err != nil {
		t.Fatalf("回写失败不应影响本次解密: %v", err)
	}
	if key != "sk-legacy-persist-secret" {
		t.Fatalf("应解出明文: %q", key)
	}
	if p.APIKeyEncrypted != legacy {
		t.Fatalf("回写失败后内存对象应保留旧密文，实际: %q", p.APIKeyEncrypted)
	}

	// 这个对象随后被保存，也不能把库里的密文清空
	if err := st.Save(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := st.items[dto.ID].APIKeyEncrypted; got != legacy {
		t.Fatalf("后续保存不应清空库里的密文: %q", got)
	}

	// Warn 日志只含 provider_id，不落任何密钥或密文值
	logged := buf.String()
	if !strings.Contains(logged, "provider_id") || !strings.Contains(logged, dto.ID) {
		t.Fatalf("回写失败应记 Warn 日志并带 provider_id: %q", logged)
	}
	if strings.Contains(logged, "sk-legacy-persist-secret") || strings.Contains(logged, legacy) {
		t.Fatalf("日志不得包含密钥或密文: %q", logged)
	}
}

// TestLegacyRewriteSuccessUpdatesMemoryAndDB 回写成功时内存对象与库里应是
// 同一份新格式密文，且仍能解出同一明文。
func TestLegacyRewriteSuccessUpdatesMemoryAndDB(t *testing.T) {
	svc, st := newGuardService(t)
	ctx := context.Background()

	dto, err := svc.Create(ctx, unitTestUser, sampleCreate("迁移成功渠道"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := mustCodec(t).Encrypt("sk-legacy-ok-secret")
	if err != nil {
		t.Fatal(err)
	}
	st.items[dto.ID].APIKeyEncrypted = legacy

	p := st.items[dto.ID]
	key, err := svc.decryptKey(ctx, p)
	if err != nil {
		t.Fatalf("懒迁移不应失败: %v", err)
	}
	if key != "sk-legacy-ok-secret" {
		t.Fatalf("应解出明文: %q", key)
	}
	if p.APIKeyEncrypted == legacy || crypto.IsLegacyFormat(p.APIKeyEncrypted) {
		t.Fatalf("回写成功后内存应是新格式密文: %q", p.APIKeyEncrypted)
	}
	if got := st.items[dto.ID].APIKeyEncrypted; got != p.APIKeyEncrypted {
		t.Fatalf("内存与库里的新密文应一致: %q != %q", got, p.APIKeyEncrypted)
	}
}

// ---- SSRF：渠道地址校验 ----

func TestNetguardRejectsInternalAddresses(t *testing.T) {
	// 重新打开全局校验（TestMain 为既有假地址用例关闭了它），用完关掉
	netguard.EnableForTests()
	defer netguard.DisableForTests()
	cases := []string{
		"http://127.0.0.1:9100",
		"http://localhost:8000",
		"http://10.0.0.5/v1",
		"http://192.168.1.10/v1",
		"http://172.16.0.9/v1",
		"http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"file:///etc/passwd",
		"ftp://example.com",
	}
	ctx := context.Background()
	for _, addr := range cases {
		if err := netguard.Check(ctx, addr); err == nil {
			t.Fatalf("地址 %s 应被拒绝", addr)
		} else if !strings.Contains(err.Error(), "目标地址不允许访问") {
			t.Fatalf("拒绝说明应为固定中文: %v", err)
		}
	}
	// 公网 https 地址应放行（example.com 公网可解析）
	if err := netguard.Check(ctx, "https://example.com/v1"); err != nil {
		t.Fatalf("公网地址应放行: %v", err)
	}
}

// TestProviderCreateRejectsInternalAddress 渠道创建对环回地址返回 422，
// 说明里不回显解析细节。
func TestProviderCreateRejectsInternalAddress(t *testing.T) {
	netguard.EnableForTests()
	defer netguard.DisableForTests()
	svc, _ := newGuardService(t)
	bad := sampleCreate("内网渠道")
	bad.BaseURL = "http://127.0.0.1:9100"
	_, err := svc.Create(context.Background(), unitTestUser, bad)
	if err == nil {
		t.Fatal("环回地址应被拒绝")
	}
	if !strings.Contains(err.Error(), "渠道地址不允许访问") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("拒绝说明应为固定中文且不回显细节: %v", err)
	}
}

// newGuardService 构造带回假仓储的服务（供本文件的 AAD 用例取密文）。
func newGuardService(t *testing.T) (*Service, *fakeStore) {
	t.Helper()
	st := newFakeStore()
	return NewService(st, mustCodec(t), usagex.NewRecorder(nil, zerolog.Nop()), zerolog.Nop()), st
}
