package registry

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module/providers"
	"gitee.com/poached-egg666/agentmate/server/internal/module/voicenote"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 会议纪要（S17）装配层的集成用例：纪要生成的模型网关（场景标记 minutes）
// 与待办创建窄接口接真实服务。设置
// AGENTMATE_TEST_PG_DSN / AGENTMATE_TEST_REDIS_ADDR 才执行；不连任何模型，
// 限流计数接真实 Redis（库号默认 12，可用 AGENTMATE_TEST_REDIS_DB 覆盖，
// 键带 voicenote:minutes 前缀并在结束后清掉）。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:55442/agentmate_test_voicenote?sslmode=disable' \
//	AGENTMATE_TEST_REDIS_ADDR='127.0.0.1:6380' \
//	  go test ./internal/module/registry -run TestIntVoicenoteMinutes
func TestIntVoicenoteMinutesGateways(t *testing.T) {
	c := chatGatewayIntContainer(t)
	ctx := context.Background()
	userA, userB := idgen.NewID(), idgen.NewID()
	due := time.Date(2026, 12, 7, 9, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))

	// 待办创建窄接口：纪要建出的待办来源记
	// manual，备注带会议名称与负责人，due_date 作为截止时间
	todos := &voicenoteTodoCreator{c: c}
	taskID, err := todos.CreateTodo(ctx, userA, voicenote.TodoDraft{
		Title: "把测试报告写完",
		Note:  "来自会议纪要《项目周会》，负责人：张三",
		DueAt: &due,
	})
	if err != nil {
		t.Fatalf("创建待办失败: %v", err)
	}
	task, err := newTodoService(c).Get(ctx, userA, taskID)
	if err != nil {
		t.Fatalf("查询待办失败: %v", err)
	}
	if task.Title != "把测试报告写完" || task.Source != "manual" || task.DueAt == nil || !task.DueAt.Equal(due) {
		t.Fatalf("待办字段不对: %+v", task)
	}
	if !strings.Contains(task.Notes, "项目周会") || !strings.Contains(task.Notes, "张三") {
		t.Fatalf("备注应带会议名称与负责人: %q", task.Notes)
	}
	// 字段校验沿用待办模块的现有规则（空标题被拒，给出中文说明）
	if _, err := todos.CreateTodo(ctx, userA, voicenote.TodoDraft{Title: "  "}); err == nil ||
		!strings.Contains(errs.From(err).UserMsg, "title 不能为空") {
		t.Fatalf("空标题应被待办模块拒绝: %v", err)
	}
	// 用户的待办别人动不了（归属隔离在待办模块完成）
	if _, err := newTodoService(c).Get(ctx, userB, taskID); err == nil {
		t.Fatal("别人的待办不应取到")
	}

	// 纪要生成的模型网关：同一对话网关按场景标记 minutes 适配（这里不连
	// 模型，只验证解析路径：用户没有渠道时报 13306，与润色同一口径）。
	prov := providers.NewService(providers.NewRepo(c.DB), c.Codec, c.Usage, c.Logger)
	var gw voicenote.MinutesGateway = voicenoteChatGateway{prov: prov, scene: "minutes"}
	if _, _, err := gw.ChatWithUsage(ctx, userA, "system", "user"); err == nil ||
		errs.From(err).Code != voicenote.ErrNoChatModel.Code {
		t.Fatalf("没有渠道时应报 13306: %v", err)
	}
}

// TestIntVoicenoteMinutesHitCounter 纪要生成的限流计数器接真实 Redis：同一
// 桶自增返回递增计数、键带过期；键带统一前缀且用 voicenote:minutes 前缀的
// 桶，结束后清掉自己的键。库号默认 12（AGENTMATE_TEST_REDIS_DB 可覆盖）。
func TestIntVoicenoteMinutesHitCounter(t *testing.T) {
	addr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未设置 AGENTMATE_TEST_REDIS_ADDR，跳过纪要限流计数器集成测试")
	}
	host, port, _ := strings.Cut(addr, ":")
	var portNum int
	_, _ = fmt.Sscanf(port, "%d", &portNum)
	redisDB := 12
	if raw := os.Getenv("AGENTMATE_TEST_REDIS_DB"); raw != "" {
		_, _ = fmt.Sscanf(raw, "%d", &redisDB)
	}
	rdb, err := redisx.New(config.RedisConfig{Host: host, Port: portNum, Password: os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"), DB: redisDB})
	if err != nil {
		t.Fatalf("连接 Redis 失败: %v", err)
	}
	defer func() { _ = rdb.Close() }()
	counter := voicenoteHitCounter{inner: rdb}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	bucket := fmt.Sprintf("voicenote:minutes:gen:inttest:%s", idgen.NewID())
	// 测试结束清掉自己的键：defer 与 Close 同为 LIFO，注册在后故先于连接
	// 关闭执行
	defer func() {
		_ = rdb.Raw().Del(context.Background(), rdb.Key(bucket)).Err()
	}()
	for i := 1; i <= 3; i++ {
		n, err := counter.Increment(ctx, bucket, time.Minute)
		if err != nil {
			t.Fatalf("第 %d 次计数失败: %v", i, err)
		}
		if n != int64(i) {
			t.Fatalf("计数应递增: n=%d want=%d", n, i)
		}
	}
	ttl, err := rdb.Raw().TTL(ctx, rdb.Key(bucket)).Result()
	if err != nil {
		t.Fatal(err)
	}
	if ttl <= 0 || ttl > time.Minute {
		t.Fatalf("键应带一分钟内的过期: %v", ttl)
	}
}
