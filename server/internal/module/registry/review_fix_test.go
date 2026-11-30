package registry

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/module/tool"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 接线审查修复的装配层用例：内置工具三份清单一致性、通知标题上限对齐、
// 共享智能体实例的接线、docparse 适配器的错误换算、能力选模型规则与
// 记忆开关的合并口径。

// TestBuiltinToolNameListsConsistent 内置工具名有三份不能互相 import 的拷贝
// （agents.KnownTools、tool 的 builtinToolNames、chat 运行时装配清单），
// 任何一份漂移都会让「校验放行但运行时没工具」或反向的错配静默发生；
// 这里逐一比对钉死。
func TestBuiltinToolNameListsConsistent(t *testing.T) {
	agentsList := append([]string(nil), agents.KnownTools...)
	sortStrings(agentsList)
	toolList := tool.BuiltinToolNames()
	chatList := chat.BuiltinToolNames()

	if len(agentsList) == 0 {
		t.Fatal("agents.KnownTools 不应为空")
	}
	if !reflect.DeepEqual(agentsList, toolList) {
		t.Fatalf("agents 与 tool 的内置工具清单不一致: %v vs %v", agentsList, toolList)
	}
	if !reflect.DeepEqual(agentsList, chatList) {
		t.Fatalf("agents 与 chat 的内置工具清单不一致: %v vs %v", agentsList, chatList)
	}
	// 钉住知识库检索工具在三份清单里都在场：少一份就会「勾选了但运行时
	// 没工具」或反向错配。
	want := "knowledge_search"
	if !containsString(agentsList, want) || !containsString(toolList, want) || !containsString(chatList, want) {
		t.Fatalf("knowledge_search 应在三份内置工具清单里: agents=%v tool=%v chat=%v",
			agentsList, toolList, chatList)
	}
	// 待办与记账两个对话工具（F7/P5）同样钉死：它们不在三方共识的「通用」
	// 清单里，是最容易在某一份拷贝里漏掉的
	for _, name := range []string{"todo_manage", "expense_manage", "video_generation"} {
		if !containsString(agentsList, name) || !containsString(toolList, name) || !containsString(chatList, name) {
			t.Fatalf("%s 应在三份内置工具清单里: agents=%v tool=%v chat=%v",
				name, agentsList, toolList, chatList)
		}
	}
}

// containsString 判断排序清单里是否含指定元素。
func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// TestNotifyTitleLimitAligned todo 投递前裁剪通知标题的上限必须与通知模块
// 的落库上限一致：两边各自维护，谁调大/调小另一个没跟上，超长标题的提醒
// 就会再次永远发不出去。
func TestNotifyTitleLimitAligned(t *testing.T) {
	if todo.MaxNotifyTitleRunes != notify.MaxTitleLen {
		t.Fatalf("todo 的通知标题上限 %d 应与 notify 的 %d 一致",
			todo.MaxNotifyTitleRunes, notify.MaxTitleLen)
	}
}

// TestSharedAgentsServiceWiredAndSameInstance 共享智能体实例带全部跨模块
// 接线（渠道、文件、会话、知识库、工具、记忆水位），且进程内只构造一次。
// 之前各注册文件现场构造的实例不接网关，从那些实例调 Create/Export 会踩
// 「未接线」的 422。
func TestSharedAgentsServiceWiredAndSameInstance(t *testing.T) {
	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}}
	svc := sharedAgentsService(c)
	if svc == nil {
		t.Fatal("智能体服务实例不应为 nil")
	}
	for i := 0; i < 3; i++ {
		if got := sharedAgentsService(c); got != svc {
			t.Fatal("两个入口应拿到同一个智能体服务实例")
		}
	}
	// 反射读未导出字段：六个接线点都必须非 nil（懒解析的网关在构造时就
	// 已注入，只是首次调用才解析目标实例）
	v := reflect.ValueOf(svc).Elem()
	for _, name := range []string{"channels", "files", "conv", "knowledge", "tools", "memWM"} {
		if v.FieldByName(name).IsNil() {
			t.Fatalf("共享智能体实例缺少 %s 接线", name)
		}
	}
}

// TestDocparseAdapterConvertsCorrupted 解析器对损坏文件（含密码保护、
// 压缩包结构异常）的失败要换成知识库的 422 业务错误，而不是把内部错误
// 透传成预览接口的 500。
func TestDocparseAdapterConvertsCorrupted(t *testing.T) {
	p := docparseSourceParser{}
	// docx 的魔数是 zip：随便一段非 zip 字节解析必失败（ErrCorrupted 或
	// panic 兜底，两者在 docparse 里统一归为损坏）
	garbage := bytes.Repeat([]byte{0x00, 0xFF, 0x13, 0x37}, 64)
	_, err := p.Extract(context.Background(), "docx", bytes.NewReader(garbage), int64(len(garbage)))
	be := errs.From(err)
	if be.HTTP != 422 || be.Code != 12100 {
		t.Fatalf("损坏文件应换算成 422/12100: %d/%d %v", be.HTTP, be.Code, err)
	}
	if !strings.Contains(be.UserMsg, "损坏") && !strings.Contains(be.UserMsg, "密码") {
		t.Fatalf("对外说明应指出损坏或密码保护: %q", be.UserMsg)
	}
}

// TestFirstCapabilityModelSelection 能力选模型的挑选规则（表驱动）：
// 修好的预置渠道形状、单模型渠道、顺序颠倒的渠道、模型单独标注能力的
// 渠道，rerank 与 embedding 都要选中正确的模型；全部模型兼任两种能力时
// 退回第一个（选择侧以 Warn 提示标注能力）。
func TestFirstCapabilityModelSelection(t *testing.T) {
	const (
		emb = providers.CapEmbedding
		rr  = providers.CapRerank
	)
	mk := func(models ...providers.ResolvedModel) *providers.Resolved {
		return &providers.Resolved{ID: "p1", Models: models}
	}
	cases := []struct {
		name       string
		r          *providers.Resolved
		capability string
		want       string
	}{
		{
			// 修好的预置渠道：向量模型只标 embedding、重排序模型只标 rerank
			name: "预置渠道两模型各自专司",
			r: mk(
				providers.ResolvedModel{ID: "BAAI/bge-m3", Capabilities: []string{emb, rr}[0:1]},
				providers.ResolvedModel{ID: "BAAI/bge-reranker-v2-m3", Capabilities: []string{rr}},
			),
			capability: rr,
			want:       "BAAI/bge-reranker-v2-m3",
		},
		{
			name: "预置渠道两模型各自专司_取向量",
			r: mk(
				providers.ResolvedModel{ID: "BAAI/bge-m3", Capabilities: []string{emb}},
				providers.ResolvedModel{ID: "BAAI/bge-reranker-v2-m3", Capabilities: []string{rr}},
			),
			capability: emb,
			want:       "BAAI/bge-m3",
		},
		{
			// 单模型渠道（同时具备两种能力）：没有更专司的选择，退回第一个
			name: "单模型渠道兼任回退第一个",
			r: mk(
				providers.ResolvedModel{ID: "only-model", Capabilities: []string{emb, rr}},
			),
			capability: rr,
			want:       "only-model",
		},
		{
			// 顺序颠倒：重排序模型排在前面，向量选择不受顺序影响
			name: "顺序颠倒_取向量",
			r: mk(
				providers.ResolvedModel{ID: "rr-model", Capabilities: []string{rr}},
				providers.ResolvedModel{ID: "emb-model", Capabilities: []string{emb}},
			),
			capability: emb,
			want:       "emb-model",
		},
		{
			name: "顺序颠倒_取重排",
			r: mk(
				providers.ResolvedModel{ID: "rr-model", Capabilities: []string{rr}},
				providers.ResolvedModel{ID: "emb-model", Capabilities: []string{emb}},
			),
			capability: rr,
			want:       "rr-model",
		},
		{
			// 模型单独标注：向量模型被用户只标了 embedding，重排序必须
			// 选中标了 rerank 的那个（以标注为准）
			name: "单独标注_取重排",
			r: mk(
				providers.ResolvedModel{ID: "bge-m3", Capabilities: []string{emb}},
				providers.ResolvedModel{ID: "custom-rerank", Capabilities: []string{rr}},
			),
			capability: rr,
			want:       "custom-rerank",
		},
		{
			// 存量预置渠道的形状（渠道能力整份复制给每个模型，全部候选
			// 兼任）：按规则 2 的命名启发式，rerank 选 ID 含 rerank 的
			name: "存量复制渠道_取重排",
			r: mk(
				providers.ResolvedModel{ID: "BAAI/bge-m3", Capabilities: []string{emb, rr}},
				providers.ResolvedModel{ID: "BAAI/bge-reranker-v2-m3", Capabilities: []string{emb, rr}},
			),
			capability: rr,
			want:       "BAAI/bge-reranker-v2-m3",
		},
		{
			name: "存量复制渠道_取向量",
			r: mk(
				providers.ResolvedModel{ID: "BAAI/bge-m3", Capabilities: []string{emb, rr}},
				providers.ResolvedModel{ID: "BAAI/bge-reranker-v2-m3", Capabilities: []string{emb, rr}},
			),
			capability: emb,
			want:       "BAAI/bge-m3",
		},
		{
			// 命名启发式的大小写变体（Reranker / RERANK）
			name: "存量复制渠道_大小写变体",
			r: mk(
				providers.ResolvedModel{ID: "Qwen/Qwen3-Embedding-8B", Capabilities: []string{emb, rr}},
				providers.ResolvedModel{ID: "Qwen/Qwen3-Reranker-8B", Capabilities: []string{emb, rr}},
			),
			capability: rr,
			want:       "Qwen/Qwen3-Reranker-8B",
		},
		{
			// 启发式的局限：候选全都不含 rerank 字样，退回第一个
			name: "全都不含rerank字样_取重排退回第一个",
			r: mk(
				providers.ResolvedModel{ID: "model-a", Capabilities: []string{emb, rr}},
				providers.ResolvedModel{ID: "model-b", Capabilities: []string{emb, rr}},
			),
			capability: rr,
			want:       "model-a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstCapabilityModel(tc.r, tc.capability); got != tc.want {
				t.Fatalf("选中 %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestMergeMemoryEnabled 抽取侧的开关合并口径：会话级与智能体级都开启才
// 参与抽取；智能体级未带出（nil）时按开启处理（与 AgentProfile 的缺省一致）。
func TestMergeMemoryEnabled(t *testing.T) {
	on, off := true, false
	cases := []struct {
		conv  bool
		agent *bool
		want  bool
	}{
		{true, &on, true},
		{true, &off, false}, // 智能体关闭：已排队的任务也要跳过
		{false, &on, false},
		{true, nil, true}, // 网关未接线/内置智能体：按开启
		{false, nil, false},
	}
	for i, tc := range cases {
		if got := mergeMemoryEnabled(tc.conv, tc.agent); got != tc.want {
			t.Fatalf("case %d: merge(%v, %v) = %v, 期望 %v", i, tc.conv, tc.agent, got, tc.want)
		}
	}
}

// sortStrings 就地排序（测试辅助，避免只为排序引入 sort 别名冲突）。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// TestAmqpDeaths 附件摘要消费者的重试计数换算（表驱动）：从 x-death 头里
// 只统计本队列的条目并累加，头缺失、形状不对、条目类型不对、计数类型不对
// 时一律 0。amqpDeaths 是 internal/app deathCount 的同口径副本，此前无测试，
// 两份口径漂移只能靠队列行为发现。
func TestAmqpDeaths(t *testing.T) {
	death := func(queue string, count any) amqp.Table {
		return amqp.Table{"queue": queue, "count": count}
	}
	list := func(entries ...any) amqp.Table {
		return amqp.Table{"x-death": entries}
	}
	cases := []struct {
		name    string
		headers amqp.Table
		queue   string
		want    int
	}{
		{"没有头", nil, chat.AttachmentSummaryQueue, 0},
		{"头里没有 x-death", amqp.Table{}, chat.AttachmentSummaryQueue, 0},
		{"x-death 不是列表", amqp.Table{"x-death": "bad"}, chat.AttachmentSummaryQueue, 0},
		{"条目不是表", list("bad"), chat.AttachmentSummaryQueue, 0},
		{"本队列 int64 计数", list(death(chat.AttachmentSummaryQueue, int64(2))), chat.AttachmentSummaryQueue, 2},
		{"本队列 int 计数", list(death(chat.AttachmentSummaryQueue, 3)), chat.AttachmentSummaryQueue, 3},
		{"本队列 int32 计数", list(death(chat.AttachmentSummaryQueue, int32(1))), chat.AttachmentSummaryQueue, 1},
		{"计数类型不对按 0 计", list(death(chat.AttachmentSummaryQueue, "2")), chat.AttachmentSummaryQueue, 0},
		{"其他队列的死亡不统计", list(death(chat.TitleQueue, int64(5))), chat.AttachmentSummaryQueue, 0},
		{"重试队列轮转写的条目不混加", list(
			death(chat.AttachmentSummaryQueue+".retry", int64(9)),
			death(chat.AttachmentSummaryQueue, int64(2)),
		), chat.AttachmentSummaryQueue, 2},
		{"本队列多条目累加", list(
			death(chat.AttachmentSummaryQueue, int64(1)),
			death(chat.TitleQueue, int64(7)),
			death(chat.AttachmentSummaryQueue, int64(2)),
		), chat.AttachmentSummaryQueue, 3},
		{"没有 queue 键的条目跳过", list(amqp.Table{"count": int64(4)}), chat.AttachmentSummaryQueue, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := amqpDeaths(tc.headers, tc.queue); got != tc.want {
				t.Fatalf("amqpDeaths = %d，期望 %d", got, tc.want)
			}
		})
	}
	// 与 internal/app 的 deathCount 同口径：同一份头对同一队列答案一致
	headers := list(death(chat.AttachmentSummaryQueue, int64(2)), death(chat.TitleQueue, int64(5)))
	if got := amqpDeaths(headers, chat.AttachmentSummaryQueue); got != 2 {
		t.Fatalf("组合头应统计本队列计数 2，得到 %d", got)
	}
}
