package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeKnowledge 是 KnowledgeAccess 与 KnowledgeAccessBatch 的假实现：
// 可配置可访问的 ID 集合与名称表，batchCalls 记录批量接口被调用的次数。
type fakeKnowledge struct {
	accessible map[string]bool
	names      map[string]string
	batchCalls int
}

func (f *fakeKnowledge) CanAccess(_ context.Context, _ string, kbID string) (bool, error) {
	return f.accessible[kbID], nil
}

func (f *fakeKnowledge) CanAccessAll(_ context.Context, _ string, kbIDs []string) (bool, error) {
	f.batchCalls++
	for _, id := range kbIDs {
		if !f.accessible[id] {
			return false, nil
		}
	}
	return true, nil
}

func (f *fakeKnowledge) Names(_ context.Context, _ string, kbIDs []string) ([]string, error) {
	out := make([]string, 0, len(kbIDs))
	for _, id := range kbIDs {
		if n, ok := f.names[id]; ok {
			out = append(out, n)
		}
	}
	return out, nil
}

// fakeKnowledgeLegacy 只实现 KnowledgeAccess（不实现批量扩展）：
// 验证批量接口是可选的，未实现时按逐个 CanAccess 兜底也能工作。
type fakeKnowledgeLegacy struct {
	accessible map[string]bool
}

func (f *fakeKnowledgeLegacy) CanAccess(_ context.Context, _ string, kbID string) (bool, error) {
	return f.accessible[kbID], nil
}

func (f *fakeKnowledgeLegacy) Names(_ context.Context, _ string, _ []string) ([]string, error) {
	return []string{}, nil
}

// newKnowledgeEnv 带知识库假实现（已接线，支持批量校验）的测试环境。
func newKnowledgeEnv() (*testEnv, *fakeKnowledge) {
	e := newTestEnv()
	fk := &fakeKnowledge{accessible: map[string]bool{}, names: map[string]string{}}
	e.svc.SetKnowledgeAccess(fk)
	return e, fk
}

// TestServiceCreateCapabilityDefaults 未传能力字段时取契约默认值：
// 知识库空数组、启用记忆、不允许派发子 agent。
func TestServiceCreateCapabilityDefaults(t *testing.T) {
	e := newTestEnv()
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "默认能力"})
	if err != nil {
		t.Fatalf("创建应成功: %v", err)
	}
	if dto.KnowledgeBaseIDs == nil || len(dto.KnowledgeBaseIDs) != 0 {
		t.Fatalf("knowledge_base_ids 应为空数组: %v", dto.KnowledgeBaseIDs)
	}
	if !dto.MemoryEnabled {
		t.Fatal("memory_enabled 默认应为 true")
	}
	if dto.AllowSubagent {
		t.Fatal("allow_subagent 默认应为 false")
	}

	// 显式传值也生效
	memoryOff, subOn := false, true
	dto, err = e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "显式能力", MemoryEnabled: &memoryOff, AllowSubagent: &subOn,
	})
	if err != nil {
		t.Fatalf("显式能力创建应成功: %v", err)
	}
	if dto.MemoryEnabled || !dto.AllowSubagent {
		t.Fatalf("显式值没生效: memory=%v sub=%v", dto.MemoryEnabled, dto.AllowSubagent)
	}
}

// TestServiceCreateKnowledgeBaseValidation 知识库挂载的校验：
// 未接线 422、非法 UUID 422、去重、超上限 422、接线后可访问。
func TestServiceCreateKnowledgeBaseValidation(t *testing.T) {
	kb1 := "01970000-0000-7000-8000-00000000b001"
	kb2 := "01970000-0000-7000-8000-00000000b002"

	// 未接线：非空 knowledge_base_ids → 422/11410，提示知识库尚未就绪
	e := newTestEnv()
	_, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "未接线", KnowledgeBaseIDs: []string{kb1},
	})
	be := errs.From(err)
	if be.Code != 11410 || be.HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("未接线应 422/11410: %v", err)
	}
	if !strings.Contains(be.UserMsg, "知识库") {
		t.Fatalf("提示应指向知识库: %s", be.UserMsg)
	}

	// 非法 UUID → 422 且指出 knowledge_base_ids
	e, fk := newKnowledgeEnv()
	_, err = e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "坏ID", KnowledgeBaseIDs: []string{"not-a-uuid"},
	})
	if codeOf(t, err) != 11400 || !strings.Contains(errs.From(err).UserMsg, "knowledge_base_ids") {
		t.Fatalf("非法 UUID 应 422/11400 并指出字段: %v", err)
	}

	// 只授权了第一个库：挂两个库 → 422/11412
	fk.accessible[kb1] = true
	_, err = e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "半个授权", KnowledgeBaseIDs: []string{kb1, kb2},
	})
	if codeOf(t, err) != 11412 {
		t.Fatalf("含不可访问库应 422/11412: %v", err)
	}

	// 两个库都可访问：重复项去掉、保持首次出现顺序
	fk.accessible[kb2] = true
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "带知识库", KnowledgeBaseIDs: []string{kb1, kb1, kb2},
	})
	if err != nil {
		t.Fatalf("接线且可访问应成功: %v", err)
	}
	if len(dto.KnowledgeBaseIDs) != 2 || dto.KnowledgeBaseIDs[0] != kb1 || dto.KnowledgeBaseIDs[1] != kb2 {
		t.Fatalf("应去重且保持顺序: %v", dto.KnowledgeBaseIDs)
	}

	// 去重后超过 20 个 → 422 且指出 knowledge_base_ids
	ids := make([]string, 0, maxKnowledgeBaseIDs+1)
	for i := 0; i <= maxKnowledgeBaseIDs; i++ {
		id := "01970000-0000-7000-8000-" + fmt.Sprintf("%012x", 0xc000+i)
		fk.accessible[id] = true
		ids = append(ids, id)
	}
	_, err = e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "超上限", KnowledgeBaseIDs: ids,
	})
	if codeOf(t, err) != 11400 || !strings.Contains(errs.From(err).UserMsg, "knowledge_base_ids") {
		t.Fatalf("超上限应 422/11400 并指出字段: %v", err)
	}

	// 重复元素去重后恰好 20 个 → 通过
	dup := make([]string, 0, maxKnowledgeBaseIDs*2)
	for i := 0; i < maxKnowledgeBaseIDs; i++ {
		dup = append(dup, ids[i], ids[i])
	}
	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name: "恰好上限", KnowledgeBaseIDs: dup,
	}); err != nil {
		t.Fatalf("去重后 20 个应通过: %v", err)
	}
}

// TestServiceUpdateCapabilities 修改能力字段：部分更新语义；内置不可改。
func TestServiceUpdateCapabilities(t *testing.T) {
	kb1 := "01970000-0000-7000-8000-00000000b001"
	e, fk := newKnowledgeEnv()
	fk.accessible[kb1] = true
	memoryOff := false
	own := seedAgent(t, e, userA, "能力目标")

	dto, err := e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{
		MemoryEnabled: &memoryOff,
		AllowSubagent: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("改能力字段应成功: %v", err)
	}
	if dto.MemoryEnabled || !dto.AllowSubagent {
		t.Fatalf("能力字段没更新: %+v", dto)
	}

	// 改知识库挂载：接线且可访问 → 生效
	dto, err = e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{
		KnowledgeBaseIDs: &[]string{kb1},
	})
	if err != nil {
		t.Fatalf("改挂载应成功: %v", err)
	}
	if len(dto.KnowledgeBaseIDs) != 1 || dto.KnowledgeBaseIDs[0] != kb1 {
		t.Fatalf("挂载没更新: %v", dto.KnowledgeBaseIDs)
	}

	// 未接线的环境里改挂载 → 422/11410；只改开关不受影响
	e2 := newTestEnv()
	own2 := seedAgent(t, e2, userA, "未接线目标")
	if _, err := e2.svc.Update(context.Background(), userA, own2.ID, UpdateRequest{
		KnowledgeBaseIDs: &[]string{kb1},
	}); codeOf(t, err) != 11410 {
		t.Fatalf("未接线改挂载应 422/11410: %v", err)
	}

	// 只带能力字段的请求对内置智能体 → 403/11401
	if _, err := e2.svc.Update(context.Background(), userA, BuiltinGeneralID, UpdateRequest{
		MemoryEnabled: &memoryOff,
	}); codeOf(t, err) != 11401 {
		t.Fatalf("改内置能力应 403/11401: %v", err)
	}
}

// TestServiceCloneCopiesCapabilities 克隆一并复制三个能力字段；挂载的知识库
// 要按 Update 的同一套校验复核可访问性；内置智能体的能力取固定值。
func TestServiceCloneCopiesCapabilities(t *testing.T) {
	kb1 := "01970000-0000-7000-8000-00000000b001"
	e, fk := newKnowledgeEnv()
	// 克隆内置要把模型配置落到默认对话渠道，给一个渠道假象
	e.channels.resolveDefaultResult = chatChannel("prov-default", "chat-1")
	own := seedAgent(t, e, userA, "能力源")
	own.KnowledgeBaseIDs = StringList{kb1}
	own.MemoryEnabled = false
	own.AllowSubagent = true
	if err := e.st.Save(context.Background(), &own); err != nil {
		t.Fatal(err)
	}

	// 挂载的库可访问：克隆成功，批量校验只查一次
	fk.accessible[kb1] = true
	dto, err := e.svc.Clone(context.Background(), userA, own.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆应成功: %v", err)
	}
	if fk.batchCalls != 1 {
		t.Fatalf("克隆应走批量校验一次: %d", fk.batchCalls)
	}
	if len(dto.KnowledgeBaseIDs) != 1 || dto.KnowledgeBaseIDs[0] != kb1 {
		t.Fatalf("克隆应复制知识库挂载: %v", dto.KnowledgeBaseIDs)
	}
	if dto.MemoryEnabled || !dto.AllowSubagent {
		t.Fatalf("克隆应复制两个开关: memory=%v sub=%v", dto.MemoryEnabled, dto.AllowSubagent)
	}

	// 挂载的库已不可访问：与 Update 一样 422/11412
	delete(fk.accessible, kb1)
	if _, err := e.svc.Clone(context.Background(), userA, own.ID, CloneRequest{}); codeOf(t, err) != 11412 {
		t.Fatalf("克隆挂载不可访问的库应 422/11412: %v", err)
	}

	// 克隆内置：空挂载、启用记忆、不允许子 agent
	dto, err = e.svc.Clone(context.Background(), userA, BuiltinGeneralID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆内置应成功: %v", err)
	}
	if dto.KnowledgeBaseIDs == nil || len(dto.KnowledgeBaseIDs) != 0 || !dto.MemoryEnabled || dto.AllowSubagent {
		t.Fatalf("克隆内置的能力取值不对: %+v", dto)
	}
}

// TestBuiltinCapabilityValues 内置智能体三字段固定：空挂载、开记忆、关子 agent。
func TestBuiltinCapabilityValues(t *testing.T) {
	for _, p := range BuiltinList() {
		if p.KnowledgeBaseIDs == nil || len(p.KnowledgeBaseIDs) != 0 {
			t.Fatalf("%s 的知识库挂载应为空数组: %v", p.Name, p.KnowledgeBaseIDs)
		}
		if !p.MemoryEnabled || p.AllowSubagent {
			t.Fatalf("%s 的能力取值不对: memory=%v sub=%v", p.Name, p.MemoryEnabled, p.AllowSubagent)
		}
	}
	if p := findBuiltin(BuiltinWriterID); p == nil || !p.MemoryEnabled || p.AllowSubagent {
		t.Fatal("findBuiltin 的能力取值不对")
	}
}

// TestServiceExportImportRoundtrip 导出→导入往返：用户可编辑内容逐项一致，
// 头像、渠道与知识库挂载不被恢复。源智能体特意用非默认的能力取值与采样
// 参数：默认值会让「导入原样恢复」与「丢失后回落默认」两种实现都通过。
func TestServiceExportImportRoundtrip(t *testing.T) {
	kb1 := "01970000-0000-7000-8000-00000000b001"
	e, fk := newKnowledgeEnv()
	e.channels.resolveResult = chatChannel("prov-1", "glm-x")
	fk.accessible[kb1] = true
	fk.names[kb1] = "产品手册"
	avatar := "01960000-0000-7000-8000-00000000f001"
	temp, topP, maxTok := 0.25, 0.5, 1234
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "往返智能体",
		Description:  "导出导入往返用",
		AvatarFileID: &avatar,
		SystemPrompt: "你是测试助手， {{用户名}} 请多关照。",
		Greeting:     "你好",
		ModelConfig: &modelConfigIn{
			ProviderID: "prov-1", ModelID: "glm-x",
			Temperature: &temp, TopP: &topP, MaxOutputTokens: &maxTok,
		},
		SuggestedQuestions: []string{"问题一", "问题二"},
		EnabledTools:       []string{ToolWebSearch},
		KnowledgeBaseIDs:   []string{kb1},
		MemoryEnabled:      boolPtr(false),
		AllowSubagent:      boolPtr(true),
	})
	if err != nil {
		t.Fatalf("建源智能体应成功: %v", err)
	}

	doc, err := e.svc.Export(context.Background(), userA, dto.ID)
	if err != nil {
		t.Fatalf("导出应成功: %v", err)
	}
	if doc.Format != ExportFormat || doc.Version != ExportVersion || doc.ExportedAt.IsZero() {
		t.Fatalf("导出文档头不对: %s %d %v", doc.Format, doc.Version, doc.ExportedAt)
	}
	if len(doc.Agent.KnowledgeBaseNames) != 1 || doc.Agent.KnowledgeBaseNames[0] != "产品手册" {
		t.Fatalf("导出应带知识库名称: %v", doc.Agent.KnowledgeBaseNames)
	}
	if doc.Agent.MemoryEnabled == nil || *doc.Agent.MemoryEnabled ||
		doc.Agent.AllowSubagent == nil || !*doc.Agent.AllowSubagent {
		t.Fatalf("导出的开关应是显式的 false/true: %+v", doc.Agent)
	}
	// 文档里的模型设置不含渠道 ID
	raw, _ := json.Marshal(doc)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	mc := m["agent"].(map[string]any)["model_config"].(map[string]any)
	if _, has := mc["provider_id"]; has {
		t.Fatalf("导出的模型设置不应含渠道 ID: %v", mc)
	}
	if mc["model_id"] != "glm-x" || mc["temperature"] != 0.25 || mc["top_p"] != 0.5 || mc["max_output_tokens"] != 1234.0 {
		t.Fatalf("导出的模型设置不对: %v", mc)
	}

	// 导入 → 全新的自定义智能体，可编辑内容一致，挂载与渠道不恢复
	imported, err := e.svc.Import(context.Background(), userA, doc)
	if err != nil {
		t.Fatalf("导入应成功: %v", err)
	}
	if imported.ID == dto.ID || imported.IsBuiltin {
		t.Fatalf("导入应生成新的自定义智能体: %+v", imported)
	}
	if imported.Name != "往返智能体" || imported.Description != "导出导入往返用" {
		t.Fatalf("导入的名称或描述不对: %s %s", imported.Name, imported.Description)
	}
	if imported.SystemPrompt != dto.SystemPrompt || imported.Greeting != dto.Greeting ||
		len(imported.Variables) != 1 || imported.Variables[0] != "用户名" {
		t.Fatalf("导入的提示词内容不一致: %+v", imported)
	}
	if len(imported.SuggestedQuestions) != 2 || len(imported.EnabledTools) != 1 || imported.EnabledTools[0] != ToolWebSearch {
		t.Fatalf("导入的推荐问题或工具不一致: %+v", imported)
	}
	if imported.ModelConfig.ProviderID != "" || imported.ModelConfig.ModelID != "glm-x" {
		t.Fatalf("导入不恢复渠道: %+v", imported.ModelConfig)
	}
	// 采样参数按文档逐项恢复，不回落默认值（0.7/1/4096）
	if imported.ModelConfig.Temperature != 0.25 || imported.ModelConfig.TopP != 0.5 || imported.ModelConfig.MaxOutputTokens != 1234 {
		t.Fatalf("采样参数应按文档恢复: %+v", imported.ModelConfig)
	}
	if len(imported.KnowledgeBaseIDs) != 0 {
		t.Fatalf("导入不恢复知识库挂载: %v", imported.KnowledgeBaseIDs)
	}
	if imported.AvatarFileID != nil {
		t.Fatal("导入不恢复头像")
	}
	// 开关按文档恢复（源是 false/true，与创建默认值 true/false 相反）
	if imported.MemoryEnabled || !imported.AllowSubagent {
		t.Fatalf("导入的开关与源不一致: %+v", imported)
	}
}

// TestServiceImportBuiltinDoc 内置智能体导出的文档也能导入，导入后是
// 普通自建智能体且不落渠道。
func TestServiceImportBuiltinDoc(t *testing.T) {
	e := newTestEnv()
	doc, err := e.svc.Export(context.Background(), userA, BuiltinGeneralID)
	if err != nil {
		t.Fatalf("导出内置应成功: %v", err)
	}
	if doc.Agent.Name != "通用助手" || len(doc.Agent.KnowledgeBaseNames) != 0 {
		t.Fatalf("内置导出内容不对: %v %+v", doc.Agent.Name, doc.Agent.KnowledgeBaseNames)
	}
	imported, err := e.svc.Import(context.Background(), userA, doc)
	if err != nil {
		t.Fatalf("导入内置文档应成功: %v", err)
	}
	if imported.IsBuiltin || imported.Name != "通用助手" {
		t.Fatalf("导入后应为同名普通智能体: %+v", imported)
	}
	if imported.ModelConfig.ProviderID != "" || !imported.MemoryEnabled || imported.AllowSubagent {
		t.Fatalf("导入内置文档的渠道与开关不对: %+v", imported)
	}
}

// TestServiceImportInvalidDoc 非法文档：format/version 不匹配、exported_at
// 缺失或不是合法时间、agent.system_prompt 缺失都 422/11411 并指出字段名；
// 名称为空或超长按创建校验处理。
func TestServiceImportInvalidDoc(t *testing.T) {
	e := newTestEnv()
	prompt := "正常提示词"
	doc := &AgentExportDocument{
		Format: ExportFormat, Version: ExportVersion,
		ExportedAt: ExportTime{Time: time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)},
		Agent:      AgentExportData{Name: "合法", SystemPrompt: &prompt},
	}

	// format 不匹配 → 422/11411 且指出 format
	bad := *doc
	bad.Format = "other.format"
	_, err := e.svc.Import(context.Background(), userA, &bad)
	if codeOf(t, err) != 11411 || !strings.Contains(errs.From(err).UserMsg, "format") {
		t.Fatalf("format 不匹配应 422/11411 并指出字段: %v", err)
	}
	// 缺 format 同理
	noFormat := *doc
	noFormat.Format = ""
	if _, err := e.svc.Import(context.Background(), userA, &noFormat); codeOf(t, err) != 11411 {
		t.Fatalf("缺 format 应 422/11411: %v", err)
	}
	// version 不匹配 → 422/11411 且指出 version
	badVer := *doc
	badVer.Version = 2
	_, err = e.svc.Import(context.Background(), userA, &badVer)
	if codeOf(t, err) != 11411 || !strings.Contains(errs.From(err).UserMsg, "version") {
		t.Fatalf("version 不匹配应 422/11411 并指出字段: %v", err)
	}
	// 缺 exported_at → 422/11411 且指出 exported_at
	noTime := *doc
	noTime.ExportedAt = ExportTime{}
	if _, err := e.svc.Import(context.Background(), userA, &noTime); codeOf(t, err) != 11411 ||
		!strings.Contains(errs.From(err).UserMsg, "exported_at") {
		t.Fatalf("缺 exported_at 应 422/11411 并指出字段: %v", err)
	}
	// exported_at 不是合法时间 → 同样 422/11411（解析层放行、业务层统一拒绝）
	badTime := *doc
	badTime.ExportedAt = ExportTime{invalid: true}
	if _, err := e.svc.Import(context.Background(), userA, &badTime); codeOf(t, err) != 11411 ||
		!strings.Contains(errs.From(err).UserMsg, "exported_at") {
		t.Fatalf("exported_at 非法应 422/11411 并指出字段: %v", err)
	}
	// 缺 agent.system_prompt → 422/11411 且指出 system_prompt
	noPrompt := *doc
	noPrompt.Agent.SystemPrompt = nil
	if _, err := e.svc.Import(context.Background(), userA, &noPrompt); codeOf(t, err) != 11411 ||
		!strings.Contains(errs.From(err).UserMsg, "system_prompt") {
		t.Fatalf("缺 system_prompt 应 422/11411 并指出字段: %v", err)
	}

	// 名称校验沿用创建接口
	empty := *doc
	empty.Agent.Name = "   "
	if _, err := e.svc.Import(context.Background(), userA, &empty); codeOf(t, err) != 11400 {
		t.Fatalf("空名称应 422/11400: %v", err)
	}
	long := *doc
	long.Agent.Name = strings.Repeat("名", 65)
	if _, err := e.svc.Import(context.Background(), userA, &long); codeOf(t, err) != 11400 {
		t.Fatalf("超长名称应 422/11400: %v", err)
	}
}

// TestServiceImportValidatesContent 导入内容走创建接口的同一套校验：
// 坏占位符与未知工具都 422。
func TestServiceImportValidatesContent(t *testing.T) {
	e := newTestEnv()
	mk := func(name, prompt string, tools []string) *AgentExportDocument {
		sp := prompt
		return &AgentExportDocument{
			Format: ExportFormat, Version: ExportVersion,
			ExportedAt: ExportTime{Time: time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)},
			Agent:      AgentExportData{Name: name, SystemPrompt: &sp, EnabledTools: tools},
		}
	}
	if _, err := e.svc.Import(context.Background(), userA, mk("坏占位符", "你好 {{a b}}", nil)); codeOf(t, err) != 11407 {
		t.Fatalf("坏占位符应 422/11407: %v", err)
	}
	if _, err := e.svc.Import(context.Background(), userA, mk("坏工具", "正常提示词", []string{"weather"})); codeOf(t, err) != 11405 {
		t.Fatalf("未知工具应 422/11405: %v", err)
	}
}

// TestExportContentDisposition 导出附件头：非法文件名字符去掉、
// 非 ASCII 按 RFC 5987 编码、引号内永远安全、空名兜底带智能体 ID。
func TestExportContentDisposition(t *testing.T) {
	const id = "0197b7e0-0000-7000-8000-000000000001"
	// 纯 ASCII 名称：引号名与编码名一致
	cd := exportContentDisposition("plain-agent", id)
	if cd != `attachment; filename="agent-plain-agent.json"; filename*=UTF-8''agent-plain-agent.json` {
		t.Fatalf("ASCII 名的附件头不对: %s", cd)
	}
	// 中文与非法字符：引号内只剩安全 ASCII（此处全被去掉后兜底为
	// agent-<ID 前 8 位>，避免多个非 ASCII 名称导出成同名文件），
	// 编码段保留中文
	cd = exportContentDisposition(`翻译:助手/终极?版`, id)
	if !strings.HasPrefix(cd, `attachment; filename="agent-0197b7e0.json"`) {
		t.Fatalf("附件头结构不对: %s", cd)
	}
	quoted := cd[strings.Index(cd, `"`)+1 : strings.LastIndex(cd, `"`)]
	if strings.ContainsAny(quoted, `:/?"\ <>|`) {
		t.Fatalf("引号内不允许非法字符: %s", quoted)
	}
	star := cd[strings.Index(cd, "''")+2:]
	if !strings.Contains(star, "%E7%BF%BB") { // 「翻」的 UTF-8 百分号编码
		t.Fatalf("非 ASCII 应按 RFC 5987 编码: %s", star)
	}
	// 名称含引号、换行、分号：引号与控制字符从引号名里去掉，分号保留；
	// 编码段里分号与控制字符按 RFC 5987 百分号编码，不出现裸字符
	cd = exportContentDisposition("he\"llo\nwo;rld", id)
	if !strings.HasPrefix(cd, `attachment; filename="agent-hellowo;rld.json"`) {
		t.Fatalf("含引号换行分号的附件头不对: %s", cd)
	}
	quoted = cd[strings.Index(cd, `"`)+1 : strings.LastIndex(cd, `"`)]
	if strings.ContainsAny(quoted, "\"\n\r\\") {
		t.Fatalf("引号内不允许引号与换行: %q", quoted)
	}
	star = cd[strings.Index(cd, "''")+2:]
	if !strings.Contains(star, "%3B") { // 「;」的百分号编码
		t.Fatalf("分号应按 RFC 5987 编码: %s", star)
	}
	if strings.ContainsAny(star, "\n\r") {
		t.Fatalf("编码段不允许裸换行: %s", star)
	}
	// 全部字符都被去掉时空名兜底（同样带 ID 前 8 位）
	cd = exportContentDisposition(`<>:"/\|?`, id)
	if !strings.Contains(cd, `filename="agent-0197b7e0.json"`) ||
		!strings.Contains(cd, `filename*=UTF-8''agent-0197b7e0.json`) {
		t.Fatalf("空名应兜底为 agent-<ID前8位>.json: %s", cd)
	}
}

// TestHandlerExportImport HTTP 层：导出带附件头，导入 201；坏文档 422。
func TestHandlerExportImport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := newTestEnv()
	h := NewHandler(e.svc, stubVerifier{userID: userA}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{Name: "接口往返"})
	if err != nil {
		t.Fatal(err)
	}

	// 导出：200 + attachment 头 + 文档体（不套统一响应包）。
	// 中文名不进引号兜底名（只留安全 ASCII），按 RFC 5987 编码进 filename*。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents/"+dto.ID+"/export", nil)
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("导出应 200: %d %s", w.Code, w.Body.String())
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="`) || !strings.Contains(cd, "''agent-%E6%8E%A5") {
		t.Fatalf("附件头不对: %s", cd)
	}
	var doc AgentExportDocument
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("导出体应是文档 JSON: %v", err)
	}
	if doc.Format != ExportFormat {
		t.Fatalf("导出文档 format 不对: %s", doc.Format)
	}

	// 导出内置智能体：任何登录用户 200
	req = httptest.NewRequest(http.MethodGet, "/api/v1/agents/"+BuiltinGeneralID+"/export", nil)
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("导出内置应 200: %d %s", w.Code, w.Body.String())
	}

	// 导入刚导出的文档 → 201
	body, _ := json.Marshal(doc)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/agents/import", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("导入应 201: %d %s", w.Code, w.Body.String())
	}

	// 坏 format → 422 且指出 format
	bad, _ := json.Marshal(map[string]any{"format": "nope", "version": 1, "agent": map[string]any{"name": "x"}})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/agents/import", strings.NewReader(string(bad)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("坏 format 应 422: %d %s", w.Code, w.Body.String())
	}
	var env map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if msg, _ := env["message"].(string); !strings.Contains(msg, "format") {
		t.Fatalf("错误说明应指出 format: %v", env["message"])
	}

	// 空请求体 → 422
	req = httptest.NewRequest(http.MethodPost, "/api/v1/agents/import", nil)
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("空请求体应 422: %d %s", w.Code, w.Body.String())
	}

	// version 是字符串 "1" → JSON 解析进 int 失败，拒绝（422）
	badVer, _ := json.Marshal(map[string]any{
		"format": ExportFormat, "version": "1",
		"agent": map[string]any{"name": "版本串", "system_prompt": "正常"},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/agents/import", strings.NewReader(string(badVer)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("version 字符串应 422: %d %s", w.Code, w.Body.String())
	}

	// agent.model_config.temperature 越界 → 422。agent 与 model_config 两个
	// 嵌套字段都没有 binding tag，这条用例证明校验器确实递归 dive 进无 tag
	// 的嵌套结构体，叶子字段的 gte/lte 仍然生效。
	badTemp, _ := json.Marshal(map[string]any{
		"format": ExportFormat, "version": 1,
		"exported_at": "2026-01-02T15:04:05Z",
		"agent": map[string]any{
			"name": "温度越界", "system_prompt": "正常",
			"model_config": map[string]any{"temperature": 2.5},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/agents/import", strings.NewReader(string(badTemp)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("temperature 越界应 422: %d %s", w.Code, w.Body.String())
	}
	var tempEnv map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &tempEnv)
	if msg, _ := tempEnv["message"].(string); !strings.Contains(msg, "Temperature") {
		t.Fatalf("错误说明应指出 temperature 字段: %v", tempEnv["message"])
	}
}

// TestServiceCreateNormalizesKnowledgeBaseIDs 知识库 ID 写法规范化：
// uuid.Parse 放行大写、花括号、urn 前缀等写法，落库前统一成小写连字符的
// 规范形式，同一库的两种写法去重后只算一个。
func TestServiceCreateNormalizesKnowledgeBaseIDs(t *testing.T) {
	lower := "01970000-0000-7000-8000-00000000b001"
	e, fk := newKnowledgeEnv()
	fk.accessible[lower] = true

	dto, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:             "写法规范化",
		KnowledgeBaseIDs: []string{strings.ToUpper(lower), "{" + lower + "}"},
	})
	if err != nil {
		t.Fatalf("大小写与花括号写法应被接受: %v", err)
	}
	if len(dto.KnowledgeBaseIDs) != 1 || dto.KnowledgeBaseIDs[0] != lower {
		t.Fatalf("应规范化成小写连字符形式且两种写法只算一个: %v", dto.KnowledgeBaseIDs)
	}
}

// TestServiceUpdateKnowledgeBaseIDsClearAndKeep 修改挂载：传 [] 清空、
// 不传保持原值。
func TestServiceUpdateKnowledgeBaseIDsClearAndKeep(t *testing.T) {
	kb1 := "01970000-0000-7000-8000-00000000b001"
	e, fk := newKnowledgeEnv()
	fk.accessible[kb1] = true
	own := seedAgent(t, e, userA, "挂载目标")

	empty := []string{}
	dto, err := e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{
		KnowledgeBaseIDs: &empty,
	})
	if err != nil {
		t.Fatalf("清空挂载应成功: %v", err)
	}
	if len(dto.KnowledgeBaseIDs) != 0 {
		t.Fatalf("传空数组应清空挂载: %v", dto.KnowledgeBaseIDs)
	}

	// 重新挂上后，只改其他字段：挂载保持原值
	if _, err := e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{
		KnowledgeBaseIDs: &[]string{kb1},
	}); err != nil {
		t.Fatalf("挂载应成功: %v", err)
	}
	newName := "改名不影响挂载"
	dto, err = e.svc.Update(context.Background(), userA, own.ID, UpdateRequest{Name: &newName})
	if err != nil {
		t.Fatalf("改名应成功: %v", err)
	}
	if len(dto.KnowledgeBaseIDs) != 1 || dto.KnowledgeBaseIDs[0] != kb1 {
		t.Fatalf("不传 knowledge_base_ids 应保持原值: %v", dto.KnowledgeBaseIDs)
	}
}

// TestServiceExportPermissions 导出权限：别人的智能体与不存在的智能体都
// 404；内置智能体任何登录用户可导出，且文档再导入得到同名的自定义智能体。
func TestServiceExportPermissions(t *testing.T) {
	e := newTestEnv()
	others := seedAgent(t, e, userB, "别人的")

	_, err := e.svc.Export(context.Background(), userA, others.ID)
	if errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("导出别人的智能体应 404: %v", err)
	}
	_, err = e.svc.Export(context.Background(), userA, "01970000-0000-7000-8000-00000000dead")
	if errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("导出不存在的智能体应 404: %v", err)
	}

	doc, err := e.svc.Export(context.Background(), userA, BuiltinGeneralID)
	if err != nil {
		t.Fatalf("导出内置应成功: %v", err)
	}
	imported, err := e.svc.Import(context.Background(), userA, doc)
	if err != nil {
		t.Fatalf("导入内置文档应成功: %v", err)
	}
	if imported.IsBuiltin || imported.ID == BuiltinGeneralID || imported.Name != doc.Agent.Name {
		t.Fatalf("内置文档应导入成同名的自定义智能体: %+v", imported)
	}
}

// TestServiceImportDefaultSwitches 文档里没写两个能力开关时，导入按创建
// 接口的默认口径落库（memory_enabled=true、allow_subagent=false），
// 而不是把缺省落成 false。
func TestServiceImportDefaultSwitches(t *testing.T) {
	e := newTestEnv()
	prompt := "默认开关"
	doc := &AgentExportDocument{
		Format: ExportFormat, Version: ExportVersion,
		ExportedAt: ExportTime{Time: time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)},
		Agent:      AgentExportData{Name: "默认开关", SystemPrompt: &prompt},
	}
	dto, err := e.svc.Import(context.Background(), userA, doc)
	if err != nil {
		t.Fatalf("导入应成功: %v", err)
	}
	if !dto.MemoryEnabled || dto.AllowSubagent {
		t.Fatalf("缺省开关应与创建接口同口径（true/false）: %+v", dto)
	}
}

// TestServiceCheckKnowledgeAccessFallback 只实现 KnowledgeAccess（没实现
// 批量扩展）的接线方仍能工作：逐个 CanAccess 兜底，语义与批量一致。
func TestServiceCheckKnowledgeAccessFallback(t *testing.T) {
	kb1 := "01970000-0000-7000-8000-00000000b001"
	e := newTestEnv()
	e.svc.SetKnowledgeAccess(&fakeKnowledgeLegacy{accessible: map[string]bool{kb1: true}})

	if _, err := e.svc.Create(context.Background(), userA, CreateRequest{
		Name:             "单查兜底",
		KnowledgeBaseIDs: []string{kb1},
	}); err != nil {
		t.Fatalf("单查实现应可用: %v", err)
	}

	e2 := newTestEnv()
	e2.svc.SetKnowledgeAccess(&fakeKnowledgeLegacy{accessible: map[string]bool{}})
	if _, err := e2.svc.Create(context.Background(), userA, CreateRequest{
		Name:             "单查兜底不可访问",
		KnowledgeBaseIDs: []string{kb1},
	}); codeOf(t, err) != 11412 {
		t.Fatalf("单查实现下不可访问应 422/11412: %v", err)
	}
}

// ---- 小工具 ----

func boolPtr(v bool) *bool { return &v }
