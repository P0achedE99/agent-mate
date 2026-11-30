package mqx

import (
	"context"
	"errors"
	"io"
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

// 最小假 AMQP broker：应答协议握手（start/tune/open）与 channel.open，
// 对 queue.declare 不应答（挂起探测），并周期发心跳保持连接不被客户端
// 判死。用它证明：broker 挂死时 QueueStats 仍按总预算返回、每项带中文
// 说明，且在途探测被单飞拦住、总数不随轮数增长——防的是挂死的探测耗尽
// AMQP channel 号空间、让同连接上的 Publish 全部失败的故障。

const (
	frameMethod    = 1
	frameHeartbeat = 8
	frameEnd       = 0xCE
)

// frameWriter 带锁写帧：响应帧与心跳帧来自两个协程，不加锁会交织出坏帧。
type frameWriter struct {
	mu sync.Mutex
	nc net.Conn
}

func (w *frameWriter) writeFrame(typ byte, channel int, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	// 帧结构：type(1) + channel(2) + size(4) + payload + 帧尾 0xCE
	buf := make([]byte, 7, 8+len(payload))
	buf[0] = typ
	buf[1] = byte(channel >> 8)
	buf[2] = byte(channel)
	size := len(payload)
	buf[3] = byte(size >> 24)
	buf[4] = byte(size >> 16)
	buf[5] = byte(size >> 8)
	buf[6] = byte(size)
	buf = append(buf, payload...)
	buf = append(buf, frameEnd)
	_, err := w.nc.Write(buf)
	return err
}

// writeMethod 写一个方法帧（payload = class + method + args）。
func (w *frameWriter) writeMethod(channel, class, method int, args []byte) error {
	p := make([]byte, 4, 4+len(args))
	p[0] = byte(class >> 8)
	p[1] = byte(class)
	p[2] = byte(method >> 8)
	p[3] = byte(method)
	p = append(p, args...)
	return w.writeFrame(frameMethod, channel, p)
}

// readFrame 读一帧（envelope + payload + 帧尾），不解析方法参数。
func readFrame(nc net.Conn) (typ byte, channel int, payload []byte, err error) {
	var head [7]byte
	if _, err = io.ReadFull(nc, head[:]); err != nil {
		return
	}
	typ = head[0]
	channel = int(head[1])<<8 | int(head[2])
	size := int(head[3])<<24 | int(head[4])<<16 | int(head[5])<<8 | int(head[6])
	payload = make([]byte, size)
	if _, err = io.ReadFull(nc, payload); err != nil {
		return
	}
	var tail [1]byte
	if _, err = io.ReadFull(nc, tail[:]); err != nil {
		return
	}
	if tail[0] != frameEnd {
		err = errors.New("假 broker 收到坏帧尾")
	}
	return
}

// hangingBroker 在本地端口挂起对 queue.declare 的应答；hangAll 为真时连
// channel.open 也不应答（验证健康检查与发布在途有界的用例用）。挂起之外
// 的应答按需补充：!hangAll 时会应答 channel.open-ok 与 confirm.select-ok，
// 但从不发 basic.ack/basic.return——发布确认永远等不到（验证发布超时与
// 迟到通道关闭的用例用）。channelMax 是 tune 协商值，0 取默认 20；发布
// 在途上限用例需要远多于 20 条并发通道，须调大。
type hangingBroker struct {
	ln         net.Listener
	hangAll    bool
	channelMax int

	mu         sync.Mutex
	openCount  int // 已应答 open-ok 的 channel 数
	closeCount int // 收到 channel.close 的数量
}

// counts 返回累计的 channel 开、关数量（迟到的通道是否被关闭据此判定）。
func (b *hangingBroker) counts() (opened, closed int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openCount, b.closeCount
}

func (b *hangingBroker) serve() {
	for {
		nc, err := b.ln.Accept()
		if err != nil {
			return
		}
		go b.handle(nc)
	}
}

func (b *hangingBroker) handle(nc net.Conn) {
	defer nc.Close()
	w := &frameWriter{nc: nc}

	// 协议头 8 字节（AMQP 0-9-1），版本不校验
	var header [8]byte
	if _, err := io.ReadFull(nc, header[:]); err != nil {
		return
	}

	// connection.start：版本 0-9、空 server-properties 表、PLAIN、en_US
	_ = w.writeMethod(0, 10, 10, []byte{
		0x00, 0x09,
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x05, 'P', 'L', 'A', 'I', 'N',
		0x00, 0x00, 0x00, 0x05, 'e', 'n', '_', 'U', 'S',
	})
	// connection.tune：channel_max 默认 20（够探测用例，单飞失效会很快耗尽）、
	// frame_max=131072、heartbeat=30；发布在途上限用例需协商更大的值
	channelMax := b.channelMax
	if channelMax <= 0 {
		channelMax = 20
	}
	_ = w.writeMethod(0, 10, 30, []byte{
		byte(channelMax >> 8), byte(channelMax),
		0x00, 0x02, 0x00, 0x00,
		0x00, 0x1E,
	})

	// 心跳半秒一跳：客户端按 3×interval 刷新读超时，不发会被判死断连
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if w.writeFrame(frameHeartbeat, 0, nil) != nil {
					return
				}
			}
		}
	}()

	for {
		typ, ch, payload, err := readFrame(nc)
		if err != nil {
			return
		}
		if typ != frameMethod || len(payload) < 4 {
			continue // 客户端心跳等帧直接忽略
		}
		class := int(payload[0])<<8 | int(payload[1])
		method := int(payload[2])<<8 | int(payload[3])
		switch {
		case class == 10 && method == 40: // connection.open → open-ok
			_ = w.writeMethod(0, 10, 41, []byte{0x00})
		case class == 10 && method == 50: // connection.close → close-ok（不回客户端 Close 会永远等）
			_ = w.writeMethod(0, 10, 51, nil)
		case class == 20 && method == 10: // channel.open → open-ok（注意 method 是 11，0-9-1 规范如此）
			b.mu.Lock()
			b.openCount++
			b.mu.Unlock()
			if !b.hangAll {
				_ = w.writeMethod(ch, 20, 11, []byte{0x00, 0x00, 0x00, 0x00})
			}
		case class == 20 && method == 40: // channel.close → close-ok
			b.mu.Lock()
			b.closeCount++
			b.mu.Unlock()
			_ = w.writeMethod(ch, 20, 41, nil)
		case class == 85 && method == 10: // confirm.select → select-ok：确认模式是同步往返，不应答会挂死发布协程
			if !b.hangAll {
				_ = w.writeMethod(ch, 85, 11, nil)
			}
		case class == 50 && method == 10: // queue.declare：不应答，挂住探测协程
		}
	}
}

// 假 broker 挂起：对 queue.declare 不应答时，单轮 QueueStats 在总预算
// 内返回且每项带中文说明；后续轮次对仍在途的队列名立即返回（不再开新探测
// 协程），在途探测数有硬上界，不随轮数增长耗尽 channel 号空间。
func TestQueueStatsAgainstHangingBroker(t *testing.T) {
	// 机制不变，预算临时调小：真实预算下本用例要等约 20 秒
	oldProbe, oldTotal := queueStatProbeBudget, queueStatsTotalBudget
	queueStatProbeBudget, queueStatsTotalBudget = 60*time.Millisecond, 900*time.Millisecond
	t.Cleanup(func() { queueStatProbeBudget, queueStatsTotalBudget = oldProbe, oldTotal })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起本地假 broker 失败: %v", err)
	}
	b := &hangingBroker{ln: ln}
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

	base := runtime.NumGoroutine()
	for round := 1; round <= 5; round++ {
		start := time.Now()
		stats := c.QueueStats(context.Background())
		elapsed := time.Since(start)
		// 第 1 轮：每个队列的主队列探测挂满单队列预算后被放弃，总预算封顶；
		// 第 2 轮起：在途队列名被单飞拦截立即返回，必须明显快于总预算
		maxWait := queueStatsTotalBudget + 2*time.Second
		if round > 1 {
			maxWait = 500 * time.Millisecond
		}
		if elapsed > maxWait {
			t.Fatalf("第 %d 轮应在 %s 内返回，实际 %s（在途探测疑似未被单飞拦截）", round, maxWait, elapsed)
		}
		if len(stats) != len(expectedQueues) {
			t.Fatalf("第 %d 轮应返回 %d 项，实际 %d 项", round, len(expectedQueues), len(stats))
		}
		for _, st := range stats {
			if st.Err == "" {
				t.Fatalf("第 %d 轮 broker 挂起时 %s 应带错误说明", round, st.Name)
			}
			if st.Missing {
				t.Fatalf("第 %d 轮 broker 挂起时 %s 不应标记 Missing（挂起不是 404）", round, st.Name)
			}
		}
	}

	// 在途探测数有硬上界：设计上限为 24 个队列名（8 业务队列 × 主/重试/死信）
	inFlight := 0
	c.probesInFlight.Range(func(_, _ any) bool { inFlight++; return true })
	if inFlight > 24 {
		t.Fatalf("在途探测应有硬上界 24，实际 %d", inFlight)
	}
	// 被挂住的探测协程数不随轮数增长：单飞失效时每轮会再挂一批，
	// 5 轮下来远超这里给协程框架噪音留的余量
	if n := runtime.NumGoroutine(); n > base+25 {
		t.Fatalf("探测协程数应有上界: 基线 %d，现在 %d", base, n)
	}
}

// 假 broker 连 channel.open 都不应答：HealthCheck 的被放弃探测最多遗留一个
// 协程与一个 channel 号（按连接单飞），连续调用不累积；在途期间的调用按
// 统一口径快速失败，broker 恢复（或连接断开）后名额随之释放。
func TestHealthCheckAgainstHangingBrokerBounded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起本地假 broker 失败: %v", err)
	}
	b := &hangingBroker{ln: ln, hangAll: true}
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

	base := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		err := c.HealthCheck(ctx)
		cancel()
		if i == 0 {
			// 第一次：名额空闲，探测发出后被挂住，调用方按超时放弃
			if err == nil || !strings.Contains(err.Error(), "健康检查超时") {
				t.Fatalf("第一次调用应因 broker 不应答而超时: %v", err)
			}
			continue
		}
		// 名额被卡住的第一个探测占着：后续调用应快速返回在途错误
		if !strings.Contains(err.Error(), "上一次探测仍未返回") {
			t.Fatalf("第 %d 次调用应因在途单飞快速失败: %v", i+1, err)
		}
	}
	// 20 次调用只遗留 1 个卡住的探测协程：无单飞时每轮都会再挂一个
	if n := runtime.NumGoroutine(); n > base+5 {
		t.Fatalf("HealthCheck 的在途协程应有上界（最多遗留 1 个）: 基线 %d，现在 %d", base, n)
	}
}
