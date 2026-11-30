package mqx

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/rs/zerolog"
)

// QueueStats 的单测（不连 broker）与集成测试（AGENTMATE_TEST_AMQP_URL）。

// 连接不可用：8 项全部带中文错误说明，不 panic，立即返回不拖住调用方。
func TestQueueStatsWithoutConnection(t *testing.T) {
	c := &Conn{logger: zerolog.Nop()}
	start := time.Now()
	stats := c.QueueStats(context.Background())
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("连接不可用时 QueueStats 应立即返回，实际耗时 %s", elapsed)
	}
	if len(stats) != len(expectedQueues) {
		t.Fatalf("应返回 %d 项，实际 %d 项", len(expectedQueues), len(stats))
	}
	for i, st := range stats {
		if st.Name != expectedQueues[i] {
			t.Fatalf("第 %d 项应为 %s，实际 %s", i, expectedQueues[i], st.Name)
		}
		if st.Err == "" {
			t.Fatalf("连接不可用时 %s 应带错误说明", st.Name)
		}
		if st.Missing {
			t.Fatalf("连接不可用时 %s 不应标记 Missing（探测请求根本没发出去）", st.Name)
		}
		if st.MessagesReady != 0 || st.Consumers != 0 || st.Retry != 0 || st.Dead != 0 {
			t.Fatalf("连接不可用时 %s 的计数应全为 0: %+v", st.Name, st)
		}
	}
}

// 调用方 ctx 已取消：同样全部失败返回，不 panic 不挂起。
func TestQueueStatsCanceledContext(t *testing.T) {
	c := &Conn{logger: zerolog.Nop()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan []QueueStat, 1)
	go func() { done <- c.QueueStats(ctx) }()
	select {
	case stats := <-done:
		if len(stats) != len(expectedQueues) {
			t.Fatalf("应返回 %d 项，实际 %d 项", len(expectedQueues), len(stats))
		}
		for _, st := range stats {
			if st.Err == "" {
				t.Fatalf("ctx 已取消时 %s 应带错误说明", st.Name)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 已取消时 QueueStats 不应挂起")
	}
}

// 探测桩覆盖分类分支（不连 broker）：主队列 404 → Missing；主队列探测失败
// 不置 Missing；重试/死信队列缺失或失败只记说明、不影响主队列计数；重试与
// 死信都失败时 Err 拼接不覆盖；其余队列完全不受影响。
func TestQueueStatsStubbedProbes(t *testing.T) {
	c := &Conn{logger: zerolog.Nop()}
	c.probeFn = func(name string) queueProbe {
		switch name {
		case "agentmate.summary": // 主队列 404：Missing
			return queueProbe{missing: true}
		case "agentmate.title": // 主队列探测失败（非 404）
			return queueProbe{err: errors.New("channel/connection is closed")}
		case "agentmate.ingest":
			return queueProbe{ready: 5, consumers: 2}
		case "agentmate.ingest.retry": // 重试队列缺失：不影响主队列计数
			return queueProbe{missing: true}
		case "agentmate.memory":
			return queueProbe{ready: 7, consumers: 1}
		case "agentmate.memory.dlq": // 死信队列探测失败：同样不影响主队列计数
			return queueProbe{err: errors.New("boom")}
		case "agentmate.attachment.summary":
			return queueProbe{ready: 1, consumers: 1}
		case "agentmate.attachment.summary.retry": // 重试与死信都失败：Err 应拼接两者
			return queueProbe{err: errors.New("retry boom")}
		case "agentmate.attachment.summary.dlq":
			return queueProbe{err: errors.New("dlq boom")}
		default:
			return queueProbe{ready: 2, consumers: 1}
		}
	}
	byName := statByName(c.QueueStats(context.Background()))

	missing := byName["agentmate.summary"]
	if !missing.Missing || missing.Err == "" || missing.MessagesReady != 0 {
		t.Fatalf("主队列 404 应 Missing=true、带中文说明、计数为 0: %+v", missing)
	}
	title := byName["agentmate.title"]
	if title.Missing || !strings.Contains(title.Err, "主队列探测失败") || !strings.Contains(title.Err, "消息队列返回错误") {
		t.Fatalf("主队列探测失败应带中文前缀说明且不置 Missing: %+v", title)
	}
	ingest := byName["agentmate.ingest"]
	if ingest.MessagesReady != 5 || ingest.Consumers != 2 || ingest.Retry != 0 ||
		ingest.Err == "" || ingest.Missing {
		t.Fatalf("重试队列缺失不应影响主队列计数与 Missing: %+v", ingest)
	}
	memory := byName["agentmate.memory"]
	if memory.MessagesReady != 7 || memory.Consumers != 1 || memory.Dead != 0 || memory.Err == "" {
		t.Fatalf("死信队列探测失败不应影响主队列计数: %+v", memory)
	}
	attach := byName["agentmate.attachment.summary"]
	if !strings.Contains(attach.Err, "重试队列探测失败") || !strings.Contains(attach.Err, "死信队列探测失败") {
		t.Fatalf("重试与死信都失败时 Err 应拼接两者而不是覆盖: %+v", attach)
	}
	if attach.MessagesReady != 1 || attach.Consumers != 1 {
		t.Fatalf("重试与死信失败时主队列计数应保留: %+v", attach)
	}
	for _, q := range expectedQueues {
		switch q {
		case "agentmate.summary", "agentmate.title", "agentmate.ingest", "agentmate.memory", "agentmate.attachment.summary":
			continue
		}
		if st := byName[q]; st.Err != "" || st.Missing || st.MessagesReady != 2 || st.Consumers != 1 {
			t.Fatalf("其余队列 %s 不应受个别队列影响: %+v", q, st)
		}
	}
}

// 单队列探测挂起（探测桩）：超时后该项带中文说明返回，其余队列照常取数；
// 窗口已过仍未退出的探测被认定为真挂死，同名探测不再开新协程而是立即返回
// 「在途」错误（在途数上界的机制保证）；探测协程退出后在途名额释放，同名
// 探测恢复正常。
func TestQueueStatsProbeHangIsolated(t *testing.T) {
	oldProbe, oldTotal := queueStatProbeBudget, queueStatsTotalBudget
	queueStatProbeBudget, queueStatsTotalBudget = 30*time.Millisecond, 2*time.Second
	t.Cleanup(func() { queueStatProbeBudget, queueStatsTotalBudget = oldProbe, oldTotal })

	hang := expectedQueues[0]
	release := make(chan struct{})
	c := &Conn{logger: zerolog.Nop()}
	c.probeFn = func(name string) queueProbe {
		if name == hang {
			<-release // 模拟 broker 不应答，探测协程被挂住
		}
		return queueProbe{ready: 2, consumers: 1}
	}

	// 第 1 轮：挂起队列超时返回，其余 7 个照常
	stats := c.QueueStats(context.Background())
	byName := statByName(stats)
	h0 := byName[hang]
	if h0.Err == "" || h0.Missing || !strings.Contains(h0.Err, "探测超时") {
		t.Fatalf("挂起队列应超时并带中文说明、不置 Missing: %+v", h0)
	}
	for _, st := range stats {
		if st.Name == hang {
			continue
		}
		if st.Err != "" || st.Missing || st.MessagesReady != 2 || st.Consumers != 1 {
			t.Fatalf("其余队列不应受挂起影响: %+v", st)
		}
	}

	// 等发起窗口过期：预算窗口内算正常探测（后到方等待复用），窗口过后
	// 仍没退出才认定真挂死
	time.Sleep(queueStatProbeBudget + 50*time.Millisecond)

	// 第 2 轮（探测协程仍挂住、窗口已过）：同名立即返回「在途」错误，其余照常
	start := time.Now()
	stats = c.QueueStats(context.Background())
	if elapsed := time.Since(start); elapsed > queueStatProbeBudget {
		t.Fatalf("窗口已过的在途同名探测应立即返回，实际 %s", elapsed)
	}
	h1 := statByName(stats)[hang]
	if !strings.Contains(h1.Err, "上一轮探测仍未返回") {
		t.Fatalf("窗口已过的在途同名探测应返回在途错误: %+v", h1)
	}
	if n := statByName(stats)[expectedQueues[1]]; n.Err != "" || n.MessagesReady != 2 {
		t.Fatalf("第 2 轮其余队列应照常取数: %+v", n)
	}

	// 放行被挂住的探测：名额由探测协程释放，之后同名探测恢复正常
	close(release)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, busy := c.probesInFlight.Load(hang); !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, busy := c.probesInFlight.Load(hang); busy {
		t.Fatal("放行后在途名额应被探测协程释放")
	}
	stats = c.QueueStats(context.Background())
	if st := statByName(stats)[hang]; st.Err != "" || st.Missing || st.MessagesReady != 2 {
		t.Fatalf("在途释放后同名探测应恢复正常: %+v", st)
	}
}

// 并发调用重叠：两个调用方几乎同时发起，同一队列只发起一次探测，后到方
// 等待并复用结果——正常的并发轮询不会被误报成「消息队列未应答」。
func TestQueueStatsConcurrentCallersShareInFlight(t *testing.T) {
	c := &Conn{logger: zerolog.Nop()}
	const target = "agentmate.title"
	release := make(chan struct{})
	var targetProbes atomic.Int64
	c.probeFn = func(name string) queueProbe {
		if name == target {
			targetProbes.Add(1)
			<-release // 模拟这一条探测需要一点时间
		}
		return queueProbe{ready: 4, consumers: 1}
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		close(release)
	}()

	const callers = 2
	start := make(chan struct{})
	results := make(chan []QueueStat, callers)
	for i := 0; i < callers; i++ {
		go func() {
			<-start
			results <- c.QueueStats(context.Background())
		}()
	}
	close(start)

	for i := 0; i < callers; i++ {
		for _, st := range <-results {
			if st.Err != "" || st.Missing || st.MessagesReady != 4 || st.Consumers != 1 {
				t.Fatalf("并发重叠时 %s 不应误报在途失败: %+v", st.Name, st)
			}
		}
	}
	if n := targetProbes.Load(); n != 1 {
		t.Fatalf("重叠窗口内同名探测应只发起一次并复用结果，实际 %d 次", n)
	}
}

// 总预算耗尽：剩余队列不再探测，直接带「探测中止」说明返回，整体耗时被
// 总预算封住。
func TestQueueStatsTotalBudgetCutoff(t *testing.T) {
	oldProbe, oldTotal := queueStatProbeBudget, queueStatsTotalBudget
	queueStatProbeBudget, queueStatsTotalBudget = 20*time.Millisecond, 90*time.Millisecond
	t.Cleanup(func() { queueStatProbeBudget, queueStatsTotalBudget = oldProbe, oldTotal })

	release := make(chan struct{})
	defer close(release)
	c := &Conn{logger: zerolog.Nop()}
	c.probeFn = func(name string) queueProbe {
		<-release // 全部挂起，把总预算耗光
		return queueProbe{ready: 1}
	}
	start := time.Now()
	stats := c.QueueStats(context.Background())
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("总预算应封住整体耗时，实际 %s", elapsed)
	}
	aborted := 0
	for _, st := range stats {
		if st.Err == "" {
			t.Fatalf("全部挂起时 %s 应带说明", st.Name)
		}
		if strings.Contains(st.Err, "探测中止") {
			aborted++
		}
	}
	if aborted == 0 {
		t.Fatal("总预算耗尽后应有剩余项带「探测中止」说明")
	}
}

// 集成测试：拓扑齐全时 8 项全部正常；往同一队列的主/重试/死信三条队列各
// 塞一条消息后三项计数都能读到；删掉一个队列后该项 Missing=true，其余 7 项
// 完全不受影响。
func TestRealBrokerQueueStats(t *testing.T) {
	raw := os.Getenv("AGENTMATE_TEST_AMQP_URL")
	if raw == "" {
		t.Skip("未设置 AGENTMATE_TEST_AMQP_URL，跳过 RabbitMQ 集成测试")
	}
	cfg, err := configFromURL(raw)
	if err != nil {
		t.Fatalf("解析 AMQP URL 失败: %v", err)
	}
	conn, err := New(cfg, zerolog.Nop())
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()
	if err := conn.DeclareTopology(); err != nil {
		t.Fatalf("声明拓扑失败: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), queueStatsTotalBudget+5*time.Second)
	defer cancel()
	target := queues[0]

	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("取 channel 失败: %v", err)
	}
	defer ch.Close()
	// 先清空 target 三条队列的遗留消息，计数断言才不依赖 broker 的历史状态
	for _, name := range queueStatFamily(target) {
		if _, err := ch.QueuePurge(name, false); err != nil {
			t.Fatalf("清空 %s 失败: %v", name, err)
		}
	}

	// 拓扑齐全：8 项全部正常，且总耗时不超过设计上限
	start := time.Now()
	stats := conn.QueueStats(ctx)
	if elapsed := time.Since(start); elapsed > queueStatsTotalBudget+2*time.Second {
		t.Fatalf("QueueStats 耗时应不超过总预算，实际 %s", elapsed)
	}
	if len(stats) != len(expectedQueues) {
		t.Fatalf("应返回 %d 项，实际 %d 项", len(expectedQueues), len(stats))
	}
	for _, st := range stats {
		if st.Err != "" || st.Missing {
			t.Fatalf("拓扑齐全时 %s 不应异常: Err=%q Missing=%v", st.Name, st.Err, st.Missing)
		}
	}

	// 主/重试/死信各塞一条消息，三项计数各读到 1。重试队列有 5 秒 TTL，
	// 塞完立即读（target 在拓扑表首位，最先被探测），不与 TTL 赛跑
	for _, name := range queueStatFamily(target) {
		if err := ch.PublishWithContext(ctx, "", name, false, false, amqp.Publishing{
			ContentType:  "application/json",
			Body:         []byte(`{"probe":"queue-stats"}`),
			DeliveryMode: amqp.Persistent,
		}); err != nil {
			t.Fatalf("往 %s 发布探测消息失败: %v", name, err)
		}
	}
	byName := statByName(conn.QueueStats(ctx))
	ts := byName[target]
	if ts.MessagesReady != 1 || ts.Retry != 1 || ts.Dead != 1 {
		t.Fatalf("三条队列各塞一条后计数应为 1/1/1，实际 %+v", ts)
	}
	if ts.Err != "" || ts.Missing {
		t.Fatalf("计数读取不该伴随错误: %+v", ts)
	}

	// 删掉 victim 全家：该项 Missing=true 且带中文说明，其余 7 项不受影响
	victim := queues[len(queues)-1]
	for _, name := range queueStatFamily(victim) {
		if _, err := ch.QueueDelete(name, false, false, false); err != nil {
			t.Fatalf("删除 %s 失败: %v", name, err)
		}
	}
	stats = conn.QueueStats(ctx)
	byName = statByName(stats)
	vs := byName[victim]
	if !vs.Missing || vs.Err == "" {
		t.Fatalf("队列被删后应 Missing=true 且带中文说明，实际 %+v", vs)
	}
	for _, st := range stats {
		if st.Name == victim {
			continue
		}
		if st.Err != "" || st.Missing {
			t.Fatalf("其余队列不应受 %s 缺失影响: %+v", victim, st)
		}
	}

	// 恢复拓扑（声明幂等），再清掉塞进去的探测消息，别影响同包其他用例
	if err := conn.DeclareTopology(); err != nil {
		t.Fatalf("恢复拓扑失败: %v", err)
	}
	byName = statByName(conn.QueueStats(ctx))
	if vs := byName[victim]; vs.Missing || vs.Err != "" {
		t.Fatalf("重新声明后 victim 应恢复正常: %+v", vs)
	}
	for _, name := range queueStatFamily(target) {
		if _, err := ch.QueuePurge(name, false); err != nil {
			t.Fatalf("清理 %s 失败: %v", name, err)
		}
	}
}

// queueStatFamily 返回一个业务队列的主/重试/死信三个队列名。
func queueStatFamily(q string) []string {
	return []string{q, retryQueueName(q), DeadLetterQueueName(q)}
}

// statByName 把快照列表转成按队列名索引的映射。
func statByName(stats []QueueStat) map[string]QueueStat {
	m := make(map[string]QueueStat, len(stats))
	for _, st := range stats {
		m[st.Name] = st
	}
	return m
}
