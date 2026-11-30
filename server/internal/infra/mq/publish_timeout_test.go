package mqx

import (
	"context"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// Publish 的超时与有界性用例（假 broker，不连真实服务）。防的是 broker
// 挂死（连接活着但不应答）时发布协程与 channel 号随调用次数无界堆积、
// 最终耗尽 channel_max 让同连接上的发布与消费全部失败的故障。

// callResult 是一次发布的错误与耗时（打包发送，避免多条 channel 错位）。
type callResult struct {
	err     error
	elapsed time.Duration
}

// 挂起一个测试用 Conn：本地假 broker + 手工装配（与探测用例同一套装配）。
func newHangingBrokerConn(t *testing.T, b *hangingBroker) *Conn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起本地假 broker 失败: %v", err)
	}
	b.ln = ln
	go b.serve()
	t.Cleanup(func() { _ = ln.Close() })

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	c := &Conn{
		cfg:    config.RabbitMQConfig{Host: host, Port: port, User: "probe", Password: "unit-test-secret", VHost: "/"},
		logger: zerolog.Nop(),
	}
	conn, err := amqp.Dial(c.amqpURL())
	if err != nil {
		t.Fatalf("连上假 broker 失败: %v", err)
	}
	c.conn = conn
	c.closed = make(chan struct{})
	t.Cleanup(func() { _ = conn.Close() })
	return c
}

// broker 连 channel.open 都不应答：并发发布全部在预算内按失败返回、
// 在途名额被占满后快速失败「繁忙」（限频 warn 不再更新时间戳）、被挂住的
// 发布协程数有硬上界（每条最多遗留 1 个协程），不随调用次数增长。
func TestPublishAgainstHangingBrokerBounded(t *testing.T) {
	old := publishBudget
	publishBudget = 250 * time.Millisecond
	t.Cleanup(func() { publishBudget = old })

	b := &hangingBroker{hangAll: true, channelMax: 256}
	c := newHangingBrokerConn(t, b)

	const callers = maxPublishInFlight + 16
	// 协程断言的基线在装配完成之后取（dial 的读者/心跳协程与假 broker 的
	// 连接协程都已就位），避免把连接自身的常驻协程算进余量
	base := runtime.NumGoroutine()
	start := make(chan struct{})
	results := make(chan callResult, callers)
	var wg sync.WaitGroup
	begin := time.Now()
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s := time.Now()
			err := c.Publish(context.Background(), AutomationRunQueue, []byte(`{"probe":true}`))
			// 错误与耗时打包发送：分开两条 channel 会在「繁忙」分支跳过
			// 读取时错位，读到别的调用的耗时
			results <- callResult{err: err, elapsed: time.Since(s)}
		}()
	}
	close(start)
	wg.Wait()
	elapsed := time.Since(begin)

	// 每次调用都在预算内返回：整体耗时 ≈ 一个预算（并发挂起同时到期），
	// 远小于 callers × 预算（串行的话 80 × 250ms 要 20 秒）
	if elapsed > 3*publishBudget+time.Second {
		t.Fatalf("全部调用应在约一个预算内返回，实际 %s（预算 %s）", elapsed, publishBudget)
	}
	busy, failed := 0, 0
	for i := 0; i < callers; i++ {
		r := <-results
		if r.err == nil {
			t.Fatal("broker 挂死时发布不应成功")
		}
		if strings.Contains(r.err.Error(), "消息队列繁忙") {
			busy++
			continue
		}
		failed++
		if !strings.Contains(r.err.Error(), "本次投递失败") {
			t.Fatalf("超时发布应返回中文错误「本次投递失败」: %v", r.err)
		}
		if r.elapsed > publishBudget+time.Second {
			t.Fatalf("单次发布应在预算 %s 内返回，实际 %s", publishBudget, r.elapsed)
		}
	}
	if busy != callers-maxPublishInFlight || failed != maxPublishInFlight {
		t.Fatalf("应恰好 %d 次快速失败繁忙、%d 次超时失败，实际繁忙 %d / 超时 %d",
			callers-maxPublishInFlight, maxPublishInFlight, busy, failed)
	}
	nAfterRound := runtime.NumGoroutine()

	// 在途名额恰为上限且不再变化：挂死协程退出（连接断开或预算后 AMQP
	// 往返失败）才释放，期间调用次数再多也不增长
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.publishInFlight.Load() == maxPublishInFlight {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := c.publishInFlight.Load(); got != maxPublishInFlight {
		t.Fatalf("在途发布数应钉在硬上界 %d，实际 %d", maxPublishInFlight, got)
	}

	// 超上限后快速失败，且「繁忙」warn 限频：一分钟内的重复失败不更新时间戳
	for i := 0; i < 3; i++ {
		s := time.Now()
		err := c.Publish(context.Background(), AutomationRunQueue, []byte(`{"probe":true}`))
		if err == nil || !strings.Contains(err.Error(), "消息队列繁忙") {
			t.Fatalf("超上限后应快速返回繁忙错误: %v", err)
		}
		if d := time.Since(s); d > 100*time.Millisecond {
			t.Fatalf("超上限后应快速失败，实际耗时 %s", d)
		}
	}
	first := c.busyWarnAt.Load()
	if first == 0 {
		t.Fatal("繁忙错误应触发限频 warn（时间戳被记录）")
	}
	if err := c.Publish(context.Background(), AutomationRunQueue, []byte(`{"probe":true}`)); err == nil || !strings.Contains(err.Error(), "消息队列繁忙") {
		t.Fatalf("超上限后应继续快速失败繁忙: %v", err)
	}
	if again := c.busyWarnAt.Load(); again != first {
		t.Fatal("一分钟内的繁忙失败不应再次记 warn（限频失效）")
	}

	// 再打一轮超限调用后复测：被挂住的发布协程数有硬上界，且名额占满后
	// 不再新增——超上限的调用在进入协程前就被拒绝，多轮调用之间遗留数
	// 不变（上限/单飞失效时这里会随调用轮数增长）
	for i := 0; i < 8; i++ {
		if err := c.Publish(context.Background(), AutomationRunQueue, []byte(`{"probe":true}`)); err == nil || !strings.Contains(err.Error(), "消息队列繁忙") {
			t.Fatalf("超上限后应继续快速失败繁忙: %v", err)
		}
	}
	if n := runtime.NumGoroutine(); n > nAfterRound {
		t.Fatalf("超限调用不应新增遗留协程：第一轮后 %d，复测 %d", nAfterRound, n)
	}
	if n := runtime.NumGoroutine(); n > base+maxPublishInFlight+10 {
		t.Fatalf("发布协程数应有上界 %d（基线 %d + 上限 %d + 余量），实际 %d",
			base+maxPublishInFlight+10, base, maxPublishInFlight, n)
	}
}

// 调用方 ctx 的期限早于包内预算时以它为准：预算调到 2 秒、ctx 只给 80 毫秒，
// 发布必须在 ctx 期限内按失败返回；调用方放弃后，卡在发布确认上的迟到
// 通道由后台发布协程负责关闭（channel.open 与 channel.close 数量归平）、
// 在途名额随之释放归零，不留悬挂 channel。
func TestPublishTimeoutClosesLateChannel(t *testing.T) {
	old := publishBudget
	publishBudget = 2 * time.Second
	t.Cleanup(func() { publishBudget = old })

	// 默认模式：应答 channel.open 与 confirm.select-ok，但从不发 basic.ack，
	// 发布确认永远等不到——发布协程卡在等确认这一步（受派生 ctx 约束）
	b := &hangingBroker{}
	c := newHangingBrokerConn(t, b)

	s := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	err := c.Publish(ctx, AutomationRunQueue, []byte(`{"probe":true}`))
	cancel()
	if err == nil {
		t.Fatal("发布确认永远等不到时应返回错误")
	}
	// 包内预算 2 秒没起作用：调用方更早的 ctx 期限必须生效
	if elapsed := time.Since(s); elapsed > time.Second {
		t.Fatalf("应按调用方 ctx 期限（80ms）在预算 2s 之前返回，实际 %s: %v", elapsed, err)
	}
	// 文案不得把调用方期限先到误报成预算耗尽（「超过 2s」会带偏排障）；
	// 协程与调用方同瞬到期时等确认阶段的失败也算超时口径，但归因文案
	// 只允许出现「调用方期限已到」或确认等待自己的超时说明
	if strings.Contains(err.Error(), "消息队列未在通知后应答") {
		t.Fatalf("调用方期限先到时不得报预算耗尽文案: %v", err)
	}

	// 迟到的通道由后台协程关闭、在途名额释放：调用方已先拿到错误，
	// 这两件事稍后完成，限时轮询等它们落地
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := c.publishInFlight.Load(); got != 0 {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		opened, closed := b.counts()
		if opened == 0 || opened != closed {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		break
	}
	if got := c.publishInFlight.Load(); got != 0 {
		t.Fatalf("发布协程收尾后在途名额应归零，实际 %d", got)
	}
	opened, closed := b.counts()
	if opened == 0 || opened != closed {
		t.Fatalf("迟到通道应被后台协程关闭（开 %d / 关 %d）", opened, closed)
	}
}

// 调用方期限先到时文案按真实原因归因：协程卡死在感知不到 ctx 的
// channel.open 上（只有调用方的期限在走），必须报「调用方期限已到」，
// 不得报成预算耗尽（「超过 10s」会把排障带偏）。
func TestPublishCallerDeadlineAttribution(t *testing.T) {
	old := publishBudget
	publishBudget = 10 * time.Second
	t.Cleanup(func() { publishBudget = old })

	b := &hangingBroker{hangAll: true}
	c := newHangingBrokerConn(t, b)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := c.Publish(ctx, AutomationRunQueue, []byte(`{"probe":true}`))
	if err == nil {
		t.Fatal("broker 挂死且调用方期限先到时应返回错误")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("应按调用方期限（60ms）返回而不是等满预算，实际 %s", elapsed)
	}
	if !strings.Contains(err.Error(), "调用方期限已到") || strings.Contains(err.Error(), "消息队列未在通知后应答") {
		t.Fatalf("文案应归因到调用方期限而不是预算耗尽: %v", err)
	}
}
