package chat

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 同步通道的参数（任务简报 H 节）。
const (
	// syncStreamMaxLen 每个用户的 Redis Stream 保留的事件条数上限。
	syncStreamMaxLen = 200
	// syncStreamTTL 事件保留时长。
	syncStreamTTL = 24 * time.Hour
	// syncPubSubChannel 是跨实例转发的 Redis Pub/Sub 频道名（裸 key，读取时加前缀）。
	syncPubSubChannel = "chat:sync"
	// syncSeqTTL 序号 key 的过期时间，与事件保留时长一致。
	syncSeqTTL = 24 * time.Hour
	// subBufferLen 是订阅者通道的缓冲长度；满了就丢弃该订阅者的事件
	// （SSE 推送是通知语义，客户端可经 Last-Event-ID 重连补齐）。
	subBufferLen = 256
)

// SyncFrame 是同步通道上的一条事件：ID 供客户端作为 Last-Event-ID 回传，
// Data 是已序列化的契约事件 data。
type SyncFrame struct {
	ID   uint64
	Type string
	Data any
}

// ---- 同步事件的契约 data 结构（与 openapi.yaml 的 *EventData 一致） ----

// conversationUpdatedData 对应契约 ConversationUpdatedEventData。
type conversationUpdatedData struct {
	ConversationID string           `json:"conversation_id"`
	Action         string           `json:"action"` // created / updated / deleted
	Conversation   *ConversationDTO `json:"conversation"`
}

// messageCreatedData 对应契约 MessageCreatedEventData。
type messageCreatedData struct {
	Message MessageDTO `json:"message"`
}

// Events 是同步通道对外暴露的接口（供以后的模块发布事件）。
type Events interface {
	// Publish 向单个用户发布一条事件（跨实例经 Redis Pub/Sub 转发）。
	Publish(ctx context.Context, userID, eventType string, data any) error
	// Subscribe 订阅某用户的事件流；lastEventID 非空时先补发其后的历史事件。
	Subscribe(ctx context.Context, userID, lastEventID string) (*EventSubscription, error)
}

// EventSubscription 是一个用户事件订阅：C 为事件通道，Close 退订。
type EventSubscription struct {
	C <-chan SyncFrame

	hub  *EventHub
	key  *subscriber
	once sync.Once
}

// Close 退订并释放通道。
func (s *EventSubscription) Close() {
	s.once.Do(func() { s.hub.unsubscribe(s.key) })
}

// subscriber 是同步通道的一个本地订阅者。
type subscriber struct {
	userID string
	ch     chan SyncFrame
}

// EventHub 是同步通道的事件中枢：进程内每个用户一个订阅集合；
// 跨实例经 Redis Pub/Sub 转发；每用户的事件流写 Redis Stream 供断线补发。
// Redis 为 nil 时退化为仅本进程内投递（单测用）。
type EventHub struct {
	redis *redisx.Client
	log   zerolog.Logger

	// selfID 标识本实例：转发消息带回 selfID 时忽略，避免本实例重复投递。
	selfID string

	mu    sync.Mutex
	subs  map[string]map[*subscriber]struct{}
	seqIn memSeq // Redis 不可用时的进程内序号
	seqMu sync.Mutex

	closeOnce sync.Once
	closed    chan struct{}
}

// memSeq 是进程内每用户的自增序号（Redis 缺席时的兜底）。
type memSeq map[string]uint64

// NewEventHub 构造中枢。redis 非 nil 时启动 Pub/Sub 转发循环。
func NewEventHub(redis *redisx.Client, logger zerolog.Logger) *EventHub {
	h := &EventHub{
		redis:  redis,
		log:    logger.With().Str("pkg", "chat.events").Logger(),
		selfID: idgen.NewID(),
		subs:   map[string]map[*subscriber]struct{}{},
		seqIn:  memSeq{},
		closed: make(chan struct{}),
	}
	if redis != nil {
		go h.relay()
	}
	return h
}

// Close 停止转发循环并关闭全部订阅通道。
func (h *EventHub) Close() {
	h.closeOnce.Do(func() {
		close(h.closed)
		h.mu.Lock()
		for _, m := range h.subs {
			for s := range m {
				close(s.ch)
			}
		}
		h.subs = map[string]map[*subscriber]struct{}{}
		h.mu.Unlock()
	})
}

// relay 循环读取跨实例转发消息并投递给本实例的订阅者。
func (h *EventHub) relay() {
	sub := h.redis.Raw().Subscribe(context.Background(), h.redis.Key(syncPubSubChannel))
	defer sub.Close()
	msgs := sub.Channel()
	for {
		select {
		case <-h.closed:
			return
		case msg, ok := <-msgs:
			if !ok {
				return
			}
			var m relayMessage
			if err := json.Unmarshal([]byte(msg.Payload), &m); err != nil {
				h.log.Warn().Err(err).Msg("同步通道转发消息解析失败")
				continue
			}
			if m.From == h.selfID {
				continue // 本实例发布的，已在本地投递过
			}
			data := json.RawMessage(m.Data)
			h.deliver(m.UserID, SyncFrame{ID: m.ID, Type: m.Type, Data: data})
		}
	}
}

// relayMessage 是 Pub/Sub 频道上的转发消息体。
type relayMessage struct {
	From   string `json:"from"` // 发布方实例 ID
	UserID string `json:"user_id"`
	ID     uint64 `json:"id"`
	Type   string `json:"type"`
	Data   string `json:"data"` // 已序列化的 JSON
}

// Publish 实现 Events。
func (h *EventHub) Publish(ctx context.Context, userID, eventType string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	seq, err := h.nextSeq(ctx, userID)
	if err != nil {
		return err
	}
	frame := SyncFrame{ID: seq, Type: eventType, Data: json.RawMessage(raw)}

	// 事件流落 Redis Stream（补发用）；失败不阻断推送，只丢补发能力
	if h.redis != nil {
		if err := h.xadd(ctx, userID, frame); err != nil {
			h.log.Warn().Err(err).Str("user_id", userID).Msg("同步事件写入 Redis Stream 失败")
		}
		// 跨实例转发
		m, _ := json.Marshal(relayMessage{
			From:   h.selfID,
			UserID: userID,
			ID:     seq,
			Type:   eventType,
			Data:   string(raw),
		})
		if err := h.redis.Raw().Publish(ctx, h.redis.Key(syncPubSubChannel), m).Err(); err != nil {
			h.log.Warn().Err(err).Msg("同步事件跨实例转发失败")
		}
	}
	h.deliver(userID, frame)
	return nil
}

// Subscribe 实现 Events。先注册实时通道，再从 Redis Stream 补发漏掉的事件
// （订阅先行的目的是保证补发与实时之间不丢帧；重复帧由 lastID 去重）。
func (h *EventHub) Subscribe(ctx context.Context, userID, lastEventID string) (*EventSubscription, error) {
	sub := &subscriber{userID: userID, ch: make(chan SyncFrame, subBufferLen)}
	h.mu.Lock()
	if h.subs[userID] == nil {
		h.subs[userID] = map[*subscriber]struct{}{}
	}
	h.subs[userID][sub] = struct{}{}
	h.mu.Unlock()

	var last uint64
	if lastEventID != "" {
		last, _ = strconv.ParseUint(lastEventID, 10, 64)
	}
	// 补发历史（Redis 不可用时跳过）
	if h.redis != nil && lastEventID != "" {
		frames, err := h.xrangeAfter(ctx, userID, last)
		if err != nil {
			h.log.Warn().Err(err).Str("user_id", userID).Msg("补发同步事件失败")
		}
		for _, f := range frames {
			if f.ID > last {
				select {
				case sub.ch <- f:
				default:
				}
			}
		}
	}
	return &EventSubscription{C: sub.ch, hub: h, key: sub}, nil
}

// deliver 把事件投给某用户在本实例的全部订阅者，缓冲满则丢弃并记日志。
func (h *EventHub) deliver(userID string, f SyncFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[userID] {
		select {
		case s.ch <- f:
		default:
			h.log.Warn().Str("user_id", userID).Msg("订阅者通道已满，丢弃该条同步事件")
		}
	}
}

// unsubscribe 退订。
func (h *EventHub) unsubscribe(sub *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m, ok := h.subs[sub.userID]; ok {
		delete(m, sub)
		if len(m) == 0 {
			delete(h.subs, sub.userID)
		}
	}
}

// nextSeq 取该用户事件流的下一个序号：Redis INCR（跨实例唯一），缺席时用进程内计数。
func (h *EventHub) nextSeq(ctx context.Context, userID string) (uint64, error) {
	if h.redis != nil {
		key := h.redis.Key("chat:sync:seq:" + userID)
		n, err := h.redis.Raw().Incr(ctx, key).Result()
		if err != nil {
			return 0, err
		}
		h.redis.Raw().Expire(ctx, key, syncSeqTTL)
		return uint64(n), nil
	}
	h.seqMu.Lock()
	defer h.seqMu.Unlock()
	h.seqIn[userID]++
	return h.seqIn[userID], nil
}

// xadd 把一条事件写进该用户的 Redis Stream（保留最近 200 条、24 小时）。
// 显式用 seq 作为条目 ID，保证补发序与推送序一致。
func (h *EventHub) xadd(ctx context.Context, userID string, f SyncFrame) error {
	data, err := json.Marshal(f.Data)
	if err != nil {
		return err
	}
	key := h.redis.Key("chat:sync:" + userID)
	if err := h.redis.Raw().XAdd(ctx, &goredis.XAddArgs{
		Stream: key,
		ID:     strconv.FormatUint(f.ID, 10) + "-0",
		MaxLen: syncStreamMaxLen,
		Approx: true,
		Values: map[string]any{"type": f.Type, "data": string(data)},
	}).Err(); err != nil {
		return err
	}
	h.redis.Raw().Expire(ctx, key, syncStreamTTL)
	return nil
}

// xrangeAfter 读该用户事件流里晚于 last 的事件（不含 last）。
func (h *EventHub) xrangeAfter(ctx context.Context, userID string, last uint64) ([]SyncFrame, error) {
	key := h.redis.Key("chat:sync:" + userID)
	msgs, err := h.redis.Raw().XRange(ctx, key, "("+strconv.FormatUint(last, 10)+"-0", "+").Result()
	if err != nil {
		return nil, err
	}
	out := make([]SyncFrame, 0, len(msgs))
	for _, m := range msgs {
		idStr := strings.SplitN(m.ID, "-", 2)[0]
		id, _ := strconv.ParseUint(idStr, 10, 64)
		t, _ := m.Values["type"].(string)
		d, _ := m.Values["data"].(string)
		out = append(out, SyncFrame{ID: id, Type: t, Data: json.RawMessage(d)})
	}
	return out, nil
}
