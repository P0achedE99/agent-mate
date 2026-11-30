package usagequery

// 稳定键的单元用例：远端 /api/log/token 返回的 id 实测是「按时间倒序的
// 行号」（最新一条永远是 1，每来一条新日志所有行号平移），不是稳定标识。
// 账本去重必须改用稳定键：upstream_request_id 优先，其次 request_id，都
// 没有时用计费要素的 SHA-256；同批 upstream_request_id 相同但内容不同的
// 拆条日志加序号区分、不丢。

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// TestStableKeyPriority 稳定键的取值优先级与命名空间前缀。
func TestStableKeyPriority(t *testing.T) {
	uri := Log{UpstreamRequestID: "202611280054173897156368268d9d6HAE6NzKD", RequestID: "task_x"}
	if got := uri.StableKey(); got != "uri:"+uri.UpstreamRequestID {
		t.Fatalf("upstream_request_id 非空应优先，得到 %q", got)
	}
	rid := Log{RequestID: "task_x"}
	if got := rid.StableKey(); got != "rid:task_x" {
		t.Fatalf("只有 request_id 应取它，得到 %q", got)
	}
	hashed := Log{CreatedAt: 1795827257, ModelName: "seedance-2.5", Quota: "1312500"}
	got := hashed.StableKey()
	if !strings.HasPrefix(got, "sha:") || len(got) != 4+64 {
		t.Fatalf("都没有时应为 sha: + 64 位十六进制，得到 %q", got)
	}
	// 三个命名空间互不串：同样的尾串挂在不同前缀下是不同的键
	if uri.StableKey() == rid.StableKey() {
		t.Fatal("前缀应隔离命名空间")
	}
	// 内容任一要素变化都换键
	base := Log{CreatedAt: 1795827257, ModelName: "gpt-image-2.6-exact", Quota: "22500",
		PromptTokens: 98, CompletionTokens: 1584, TokenName: "生图", Type: "2"}
	variants := []func(l Log) Log{
		func(l Log) Log { l.CreatedAt++; return l },
		func(l Log) Log { l.ModelName = "seedance-2.5"; return l },
		func(l Log) Log { l.Quota = "1312500"; return l },
		func(l Log) Log { l.PromptTokens = 99; return l },
		func(l Log) Log { l.CompletionTokens = 1585; return l },
		func(l Log) Log { l.TokenName = "对话"; return l },
		func(l Log) Log { l.Type = "4"; return l },
	}
	for i, mk := range variants {
		if mk(base).StableKey() == base.StableKey() {
			t.Fatalf("要素 %d 变化后键应不同", i)
		}
	}
	// 同内容反复计算：键稳定
	if base.StableKey() != base.StableKey() {
		t.Fatal("同内容应得到同一个键")
	}
}

// TestAssignLogKeysSplitsSameUpstreamID 同一批里 upstream_request_id 相同
// 但计费要素不同的拆条日志：全部保留、加序号区分；完全相同的重复保持同键
// （账本去重吸收）。
func TestAssignLogKeysSplitsSameUpstreamID(t *testing.T) {
	uri := "202611280054173897156368268d9d6HAE6NzKD"
	logs := []Log{
		{ID: "2", UpstreamRequestID: uri, CreatedAt: 1795827257, ModelName: "seedance-2.5", Quota: "0"},
		{ID: "1", UpstreamRequestID: uri, CreatedAt: 1795827257, ModelName: "seedance-2.5", Quota: "1312500"},
		// 另一个请求的日志：不参与上面的编号
		{ID: "3", UpstreamRequestID: uri + "other", CreatedAt: 1795827258, ModelName: "gpt-image-2.6-exact", Quota: "22500"},
	}
	assignLogKeys(logs)
	if logs[0].Key == logs[1].Key {
		t.Fatalf("同键不同内容应加序号区分：%q %q", logs[0].Key, logs[1].Key)
	}
	want := "uri:" + uri
	first, second := logs[0].Key, logs[1].Key
	// 内容字典序小的保持裸键，其余加 "#2"
	if first != want {
		t.Fatalf("第一个内容应保持裸键 %q，得到 %q", want, first)
	}
	if second != want+"#2" {
		t.Fatalf("第二个内容应为 %q，得到 %q", want+"#2", second)
	}
	// 不同请求不受影响
	if logs[2].Key != "uri:"+uri+"other" {
		t.Fatalf("别的请求不该被编号：%q", logs[2].Key)
	}
	// 完全相同的重复：保持同一个键
	dup := []Log{
		{ID: "9", UpstreamRequestID: uri, CreatedAt: 1795827257, ModelName: "seedance-2.5", Quota: "1312500"},
		{ID: "8", UpstreamRequestID: uri, CreatedAt: 1795827257, ModelName: "seedance-2.5", Quota: "1312500"},
	}
	assignLogKeys(dup)
	if dup[0].Key != dup[1].Key || dup[0].Key != want {
		t.Fatalf("完全相同的重复应保持同键 %q：%q %q", want, dup[0].Key, dup[1].Key)
	}
}

// TestLogsAssignStableKeys 拉取路径给每条日志填好稳定键；行号平移不改变键。
func TestLogsAssignStableKeys(t *testing.T) {
	_, root := newFakeRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":[` +
			`{"id":1,"created_at":1795827285,"type":2,"token_name":"生图","model_name":"gpt-image-2.6-exact",` +
			`"quota":22500,"prompt_tokens":98,"completion_tokens":1584,` +
			`"request_id":"task_img","upstream_request_id":"202611280054173897156368268d9d6HAE6NzKD"}]}`))
	})
	c := testClient(t, nil)
	logs, err := c.Logs(context.Background(), root, "sk-unit-test-secret", 1795827000)
	if err != nil {
		t.Fatalf("拉日志失败: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("应 1 条日志，得到 %d", len(logs))
	}
	if want := "uri:202611280054173897156368268d9d6HAE6NzKD"; logs[0].Key != want {
		t.Fatalf("稳定键应为 %q，得到 %q", want, logs[0].Key)
	}
	if logs[0].Type != "2" {
		t.Fatalf("type 应收下并字符串化，得到 %q", logs[0].Type)
	}
}

// TestStableKeyRealWorldSamples 联调里见过的两条真实日志形态（脱敏夹具，
// 数值照抄）：稳定键互不相同，金额分别是 2.625 与 0.045——修复前行号平移
// 曾把视频的 2.625 记到生图头上。
func TestStableKeyRealWorldSamples(t *testing.T) {
	// 一段 Seedance 视频：quota 1312500 = ¥2.625
	video := Log{ID: "3", CreatedAt: 1795827257, TokenName: "视频", ModelName: "seedance-2.5",
		Quota: "1312500", Group: "视频分组", RequestID: "task_seedance_sample",
		UpstreamRequestID: "202611280054173897156368268d9d6HAE6NzKD", Type: "2"}
	// 一张 gpt-image 生图：quota 22500 / 输入 98 / 输出 1584 = ¥0.045
	image := Log{ID: "1", CreatedAt: 1795827299, TokenName: "生图", ModelName: "gpt-image-2.6-exact",
		Quota: "22500", PromptTokens: 98, CompletionTokens: 1584, Group: "特价生图分组",
		RequestID:         "task_image_sample",
		UpstreamRequestID: "2026112801083076d7a2d43f4a4e8fXyZ0QmKwTpR", Type: "2"}
	if video.StableKey() == image.StableKey() {
		t.Fatal("两笔不同的调用稳定键必须不同")
	}
	if video.StableKey() != "uri:"+video.UpstreamRequestID {
		t.Fatalf("视频日志应取 upstream_request_id 作键：%q", video.StableKey())
	}
	costVideo, err := CostOf(video.Quota, "500000", "1")
	if err != nil || costVideo != "2.625000" {
		t.Fatalf("视频金额应为 2.625000：%q %v", costVideo, err)
	}
	costImage, err := CostOf(image.Quota, "500000", "1")
	if err != nil || costImage != "0.045000" {
		t.Fatalf("生图金额应为 0.045000：%q %v", costImage, err)
	}
	// 行号平移：两条日志换一批行号后键不变（只有 ID 变）
	video2, image2 := video, image
	video2.ID, image2.ID = "1", "3"
	if video2.StableKey() != video.StableKey() || image2.StableKey() != image.StableKey() {
		t.Fatal("行号平移不应改变稳定键")
	}
}
