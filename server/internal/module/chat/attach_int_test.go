package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 接入进行中的回答（E7）的补发完整性回归。续传流是异步批量写 Redis 的，
// 修复前接入路径（pumpHub→replayAfter）优先读 Redis Stream：生成挂起期间
// 接入时，Redis 里只有已刷写的严格前缀，而「已发布未落盘、又先于本次订阅」
// 的帧在实时通道里也收不到——两边都拿不到，正文随机缺一段。修复后补发一律
// 以进程内 hist 为准（publish 持锁追加、无裁剪，对本进程一定完整），
// Redis Stream 也不再按条数裁剪头部。

// intStreamGET 发一个流式 GET（E7 接入接口用）并返回响应与 SSE 读取器。
func (fx *intFixture) intStreamGET(t *testing.T, path string, header map[string]string) (*http.Response, *sseStream) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fx.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer int-token")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("流式请求失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("流式请求应 200，得到 %d", resp.StatusCode)
	}
	return resp, &sseStream{resp: resp, rd: bufio.NewReader(resp.Body)}
}

// concatDeltas 读完一个接入流直到终止事件，返回（首个事件名、message.delta
// 拼接正文、message.start 出现次数、是否读到终止事件）。
func concatDeltas(t *testing.T, s *sseStream) (first, content string, starts int, terminated bool) {
	t.Helper()
	var sb strings.Builder
	for {
		f, ok := s.next(t)
		if !ok {
			// 流被服务端关闭却没等到终止事件：终止标志为 false，由调用方判失败
			return first, sb.String(), starts, false
		}
		if first == "" {
			first = f.Name
		}
		switch f.Name {
		case "message.delta":
			var d textDeltaData
			if err := json.Unmarshal(f.Data, &d); err != nil {
				t.Fatalf("message.delta 解析失败: %v", err)
			}
			sb.WriteString(d.Delta)
		case "message.start":
			starts++
		case "message.done", "error":
			return first, sb.String(), starts, true
		}
	}
}

// waitFlushedPrefix 等续传流在 Redis 里出现「严格前缀」（已刷写但未刷完）。
// 首批在批满即刷（与 200ms 周期无关），窗口稳定存在；极慢环境下没等到也
// 不算失败，只影响修复前复现的概率，返回是否观察到。
func waitFlushedPrefix(t *testing.T, fx *intFixture, key string, total int64) bool {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n, err := fx.redis.Raw().XLen(context.Background(), key).Result()
		if err == nil && n >= 64 && n < total {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return false
}

// TestRealRedisAttachMidGenerationCompleteContent：生成挂起、续传流只落盘了
// 严格前缀时接入，接入流（从 message.start 起）的增量拼接必须与完整正文
// 逐字一致——这是修复前会随机丢增量的真实场景（E7 接口全程验证）。
func TestRealRedisAttachMidGenerationCompleteContent(t *testing.T) {
	fx := setupInt(t)
	conv := fx.intCreateConv(t)

	const deltas = 300
	var full strings.Builder
	events := make([]llmtypes.StreamEvent, 0, deltas)
	for i := 0; i < deltas; i++ {
		seg := fmt.Sprintf("第%03d句，接入完整性检查。", i)
		full.WriteString(seg)
		events = append(events, llmtypes.ContentDelta(seg))
	}
	fx.model.script = [][]llmtypes.StreamEvent{events}
	fx.model.block = true
	fx.model.release = make(chan struct{})

	// 第一连接：发起生成，读完 message.start 与全部增量（此刻模型已挂起，
	// 全部事件已发布，但续传流是异步批量落盘的）
	resp, stream := fx.intStream(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"接入完整性"}`, nil)
	defer resp.Body.Close()
	var msgID string
	seen := 0
	for {
		f, ok := stream.next(t)
		if !ok {
			t.Fatalf("首连在读完 %d 条增量前就断流: msgID=%q seen=%d", deltas, msgID, seen)
		}
		switch f.Name {
		case "message.start":
			var d messageStartData
			if err := json.Unmarshal(f.Data, &d); err != nil {
				t.Fatalf("message.start 解析失败: %v", err)
			}
			msgID = d.MessageID
		case "message.delta":
			seen++
		case "error":
			t.Fatalf("首连不应出错: %s", string(f.Data))
		}
		if msgID != "" && seen == deltas {
			break
		}
	}

	// 制造接入窗口：Redis 里只有已刷写的严格前缀（其余还在写队列里）
	key := fx.redis.Key(genStreamKey(msgID))
	waitFlushedPrefix(t, fx, key, 1+deltas)

	// 第二连接：不带 Last-Event-ID 接入，生成仍在挂起
	resp2, stream2 := fx.intStreamGET(t, "/api/v1/conversations/"+conv+"/messages/"+msgID+"/stream", nil)
	defer resp2.Body.Close()

	// 放行模型，让接入流走到终止事件
	fx.model.mu.Lock()
	close(fx.model.release)
	fx.model.mu.Unlock()

	first, content, starts, terminated := concatDeltas(t, stream2)
	if !terminated {
		t.Fatal("接入流应在 message.done/error 终止")
	}
	if first != "message.start" {
		t.Fatalf("接入流应以 message.start 开始，得到 %s", first)
	}
	if starts != 1 {
		t.Fatalf("接入流应只含一次 message.start，得到 %d 次", starts)
	}
	if content != full.String() {
		t.Fatalf("接入流正文不逐字一致：得到 %d 字节，期望 %d 字节", len(content), full.Len())
	}
}

// TestRealRedisHubReplayCoversUnflushedFrames：中枢层直接验证——续传流只
// 落盘了严格前缀时，接入的补发必须覆盖全部已发布帧且内容逐字一致。
// 修复前 replayAfter 以 Redis 为准，这里必然只取到前缀。
func TestRealRedisHubReplayCoversUnflushedFrames(t *testing.T) {
	fx := setupInt(t)

	const n = 300
	var full strings.Builder
	key := genStreamKey(idgen.NewID())
	h := newGenHub(fx.redis, key, 0, zerolog.Nop())
	defer h.close()
	for i := 1; i <= n; i++ {
		seg := fmt.Sprintf("段%03d。", i)
		full.WriteString(seg)
		h.publish("message.delta", textDeltaData{Delta: seg})
	}

	// 等首批落盘，制造「Redis 落后于内存」的窗口；极慢环境没等到只降低
	// 修复前的复现概率，不影响修复后的断言
	waitFlushedPrefix(t, fx, fx.redis.Key(key), n)

	// 此刻接入：订阅 + 补发。补发必须覆盖全部已发布帧
	sub := h.subscribe()
	frames := h.replayAfter(0)
	h.unsubscribe(sub)
	if len(frames) != n {
		t.Fatalf("补发应覆盖全部 %d 帧，得到 %d 帧", n, len(frames))
	}
	var sb strings.Builder
	for i, f := range frames {
		if f.ID != uint64(i+1) {
			t.Fatalf("帧序应连续无缺口：位置 %d 得到 ID %d", i, f.ID)
		}
		d, ok := f.Data.(textDeltaData)
		if !ok {
			t.Fatalf("帧 %d 数据类型不对: %T", f.ID, f.Data)
		}
		sb.WriteString(d.Delta)
	}
	if sb.String() != full.String() {
		t.Fatalf("补发正文不逐字一致：得到 %d 字节，期望 %d 字节", sb.Len(), full.Len())
	}
}
