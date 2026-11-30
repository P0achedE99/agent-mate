package chat

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

// 生成流事件中枢的参数（任务简报 C 节）。
const (
	// genPingInterval 是生成期间契约 ping 事件的间隔。
	genPingInterval = 15 * time.Second
	// genStreamTTL 是生成事件 Redis Stream 的保留时长（断线续传窗口）。
	// 流按助手消息一 key、只装一轮生成的事件，TTL 是其大小的唯一上限：
	// 补发必须从第一个事件开始，头部不能按条数裁剪（裁掉后中途接入的
	// 客户端会从「还留在流里的最早一条」开始补发，丢开头正文）。
	genStreamTTL = 30 * time.Minute
	// genSubBufferLen 是订阅者通道的缓冲长度。
	genSubBufferLen = 512
	// genSubSendTimeout 是向单个订阅者投递一帧的等待上限：慢客户端阻塞
	// 投递（带超时），超过后丢弃该帧并告警——无声丢正文会让客户端永远
	// 缺一段回答；超时丢弃可经 Last-Event-ID 补发。
	genSubSendTimeout = 2 * time.Second
	// genRedisFlushInterval / genRedisFlushBatch 是续传流异步批量写的参数：
	// 发布路径只入队，独立协程攒批经 pipeline 刷写，Redis 变慢不再拖住
	// 流式输出的每一帧。
	genRedisFlushInterval = 200 * time.Millisecond
	genRedisFlushBatch    = 64
	genRedisQueueLen      = 4096
)

// GenFrame 是生成流上的一帧：Name 为契约事件名，Data 为契约 data；
// ID 是本次生成内自增的事件 ID。
type GenFrame struct {
	ID   uint64
	Name string
	Data any
}

// Sink 是生成流的输出端，service 层面向它写帧；HTTP 层用 sse.Writer 适配。
type Sink interface {
	// Event 写一条带自增 ID 的事件帧。
	Event(id uint64, name string, data any) error
	// ClientGone 返回客户端断开信号（channel，关闭/可读即断开）。
	ClientGone() <-chan struct{}
}

// genSubscriber 是事件中枢的一个订阅者。sendMu 串行化「投递」与「关闭」：
// 发布在锁外快照订阅者列表，列表里的订阅者可能在投递前被关闭，
// 没有这把锁就会向已关闭的 channel 发送，在后台协程里直接崩掉进程。
type genSubscriber struct {
	ch     chan GenFrame
	sendMu sync.Mutex
	closed bool
}

// deliver 投递一帧：阻塞（带超时）实现背压。返回 (是否已关闭, 是否超时丢弃)。
func (s *genSubscriber) deliver(f GenFrame) (closed bool, dropped bool) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.closed {
		return true, false
	}
	select {
	case s.ch <- f:
		return false, false
	case <-time.After(genSubSendTimeout):
		return false, true
	}
}

// shutdown 关闭订阅者通道（幂等），让还在等待的 pumpHub 立即结束。
func (s *genSubscriber) shutdown() {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if !s.closed {
		close(s.ch)
		s.closed = true
	}
}

// genHub 是一次生成的事件中枢：给每帧分配自增 ID，写 Redis Stream
// （断线续传，异步批量），并扇出给全部订阅者（原始连接与续传连接共用）。
// Redis 为 nil 时退化为进程内内存（单测用）。
type genHub struct {
	streamKey string // Redis Stream 裸 key（写入时再加前缀）；空串表示不写
	redis     *redisx.Client
	log       zerolog.Logger

	mu     sync.Mutex
	seq    uint64
	hist   []GenFrame
	subs   map[*genSubscriber]struct{}
	done   bool
	doneCh chan struct{}

	pingEvery time.Duration
	pingStop  chan struct{}
	once      sync.Once

	// writeCh/writeDone 是续传流的异步写入队列：publish 持锁分配序号后
	// 入队即返回，writeLoop 协程攒批经 pipeline 刷写。
	writeCh   chan GenFrame
	writeDone chan struct{}
}

// newGenHub 构造中枢。redis 可为 nil；pingEvery 覆盖默认心跳间隔（测试用）。
func newGenHub(redis *redisx.Client, streamKey string, pingEvery time.Duration, logger zerolog.Logger) *genHub {
	if pingEvery <= 0 {
		pingEvery = genPingInterval
	}
	h := &genHub{
		streamKey: streamKey,
		redis:     redis,
		log:       logger.With().Str("pkg", "chat.genhub").Logger(),
		subs:      map[*genSubscriber]struct{}{},
		doneCh:    make(chan struct{}),
		pingEvery: pingEvery,
		pingStop:  make(chan struct{}),
		writeCh:   make(chan GenFrame, genRedisQueueLen),
		writeDone: make(chan struct{}),
	}
	go h.pingLoop()
	go h.writeLoop()
	return h
}

// subscribe 注册一个订阅者（先订阅后产帧，保证原始连接不漏帧）。
// 中枢已结束时返回已关闭的订阅者：续传端补发完内存历史后立即结束，
// 不会悬挂在一个永远不会再有事件的通道上。
func (h *genHub) subscribe() *genSubscriber {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		ch := make(chan GenFrame)
		close(ch)
		return &genSubscriber{ch: ch, closed: true}
	}
	sub := &genSubscriber{ch: make(chan GenFrame, genSubBufferLen)}
	h.subs[sub] = struct{}{}
	return sub
}

// unsubscribe 退订并关闭订阅者通道。
func (h *genHub) unsubscribe(sub *genSubscriber) {
	h.mu.Lock()
	_, ok := h.subs[sub]
	if ok {
		delete(h.subs, sub)
	}
	h.mu.Unlock()
	if ok {
		sub.shutdown()
	}
}

// publish 发布一帧：持锁分配自增 ID、记入内存历史、入队异步写 Redis，
// 然后在锁外扇出给订阅者。生成结束（done）后到达的帧被丢弃，
// 避免续传端在收尾后还收到事件。
func (h *genHub) publish(name string, data any) {
	h.mu.Lock()
	if h.done {
		h.mu.Unlock()
		return
	}
	h.seq++
	f := GenFrame{ID: h.seq, Name: name, Data: data}
	h.hist = append(h.hist, f)
	select {
	case h.writeCh <- f:
	default:
		h.log.Warn().Str("event", name).Msg("续传流写入队列已满，该帧未写 Redis（内存补发仍可用）")
	}
	subs := make([]*genSubscriber, 0, len(h.subs))
	for s := range h.subs {
		subs = append(subs, s)
	}
	h.mu.Unlock()

	for _, s := range subs {
		closed, dropped := s.deliver(f)
		if dropped {
			h.log.Warn().Str("event", name).Uint64("id", f.ID).
				Msg("订阅者投递超时，丢弃该帧（可经 Last-Event-ID 补发）")
		}
		_ = closed
	}
}

// writeLoop 把队列里的帧攒批写进 Redis Stream（条目 ID 与帧序一致，
// 断线续传按序补发）。收到 doneCh 关闭信号后先排空队列再退出，
// 保证 close() 返回时最后一帧已落 Redis。
func (h *genHub) writeLoop() {
	defer close(h.writeDone)
	batch := make([]GenFrame, 0, genRedisFlushBatch)
	ticker := time.NewTicker(genRedisFlushInterval)
	defer ticker.Stop()
	flush := func() {
		if len(batch) == 0 || h.redis == nil || h.streamKey == "" {
			batch = batch[:0]
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		pipe := h.redis.Raw().Pipeline()
		for _, f := range batch {
			data, err := json.Marshal(f.Data)
			if err != nil {
				h.log.Warn().Err(err).Str("event", f.Name).Msg("帧数据序列化失败，未写入续传流")
				continue
			}
			// 不设 MaxLen：头部裁剪会让跨实例/收尾后的补发从「流里最早的
			// 幸存条目」开始，丢掉开头正文；保留期由 genStreamTTL 兜底
			pipe.XAdd(ctx, &goredis.XAddArgs{
				Stream: h.redis.Key(h.streamKey),
				ID:     strconv.FormatUint(f.ID, 10) + "-0",
				Values: map[string]any{"event": f.Name, "data": string(data)},
			})
		}
		pipe.Expire(ctx, h.redis.Key(h.streamKey), genStreamTTL)
		if _, err := pipe.Exec(ctx); err != nil {
			h.log.Warn().Err(err).Int("count", len(batch)).
				Msg("生成事件批量写入 Redis Stream 失败（内存补发仍可用）")
		}
		batch = batch[:0]
	}
	for {
		select {
		case f := <-h.writeCh:
			batch = append(batch, f)
			if len(batch) >= genRedisFlushBatch {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-h.doneCh:
			// 排空队列里的剩余帧后做最后一次刷写
			for {
				select {
				case f := <-h.writeCh:
					batch = append(batch, f)
					if len(batch) >= genRedisFlushBatch {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

// pingLoop 生成期间每 pingEvery 发一次契约 ping 事件保活。
func (h *genHub) pingLoop() {
	t := time.NewTicker(h.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-h.pingStop:
			return
		case <-h.doneCh:
			return
		case <-t.C:
			h.publish("ping", struct{}{})
		}
	}
}

// close 收尾：停止心跳，标记结束并关闭全部订阅者通道，等续传流的
// 剩余帧刷完（幂等）。
func (h *genHub) close() {
	h.once.Do(func() {
		close(h.pingStop)
		h.mu.Lock()
		h.done = true
		close(h.doneCh)
		subs := make([]*genSubscriber, 0, len(h.subs))
		for s := range h.subs {
			subs = append(subs, s)
		}
		h.subs = map[*genSubscriber]struct{}{}
		h.mu.Unlock()
		for _, s := range subs {
			s.shutdown()
		}
		<-h.writeDone
	})
}

// replayAfter 取晚于 lastID 的历史帧。只取进程内内存：续传流是异步批量
// 写 Redis 的（最多滞后一个刷写周期），接入时若以 Redis 为准会读到不完整
// 的前缀——已发布未落盘、又先于本次订阅的帧在实时通道里也收不到，内容
// 就丢了。hist 由 publish 持 mu 追加、subscribe 同锁登记、无裁剪，配合
// pumpHub 的水位去重，「先补发后尾随」对本进程的任意接入时点都完整。
// 跨实例与收尾后的补发不走这里，走 tailRedisStream（那里 Redis 已刷完）。
func (h *genHub) replayAfter(lastID uint64) []GenFrame {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]GenFrame, 0, len(h.hist))
	for _, f := range h.hist {
		if f.ID > lastID {
			out = append(out, f)
		}
	}
	return out
}

func indexDash(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '-' {
			return i
		}
	}
	return -1
}
