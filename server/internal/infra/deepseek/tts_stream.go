package deepseek

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/coder/websocket"
)

// maxStreamBilledChars 流式合成的单次会话计费字符上限（汉字按 2 计）。
const maxStreamBilledChars = 10000

// StreamOptions 流式语音合成参数。Voice 为空取默认 stella；Format 只支持
// pcm（默认）与 opus；FilterMarkdown 为 nil 取上游默认（true）。
type StreamOptions struct {
	Voice          string
	Format         AudioFormat
	FilterMarkdown *bool
}

// StreamFrame 一帧音频，Data 是按请求格式编码的原始数据
// （pcm 为 24kHz 16 位单声道裸数据；opus 为无容器裸包）。
type StreamFrame struct {
	Data []byte
}

// ttsTextEvent 客户端发给上游的文本段消息。
type ttsTextEvent struct {
	Event string `json:"event"` // 固定 "text"
	Text  string `json:"text"`
}

// ttsFinishEvent 上游发给客户端的结束事件文本消息。
type ttsFinishEvent struct {
	Event   string `json:"event"` // 固定 "finish"
	Code    string `json:"code"`  // success / invalid_input / content_filter / input_timeout / service_error
	Message string `json:"message,omitempty"`
}

// finishTextPayload 通知上游文本发送完毕。内容固定，预构造避免重复序列化。
const finishTextPayload = `{"event":"finish_text"}`

// StreamSpeech 发起流式语音合成会话并阻塞到合成结束或出错。调用约定：
//   - textCh 里的每段文本作为一条消息分段发送（空段跳过）；关闭 textCh 表示
//     文本结束，客户端随后发送 finish_text；
//   - onAudio 在接收循环里对每帧音频串行回调，必须快速返回；
//   - 上游下发 finish 事件（code=success）后函数返回 nil；
//   - ctx 取消或到期会立刻关闭连接并以超时类错误返回。
//
// 其余行为：上游失败事件按类别映射（invalid_input→参数不合法、content_filter→
// 审核拦截、input_timeout→超时、service_error→上游故障）；服务端每 25 秒发
// 标准 ping 帧，本库在读循环中自动回 pong；会话最长 30 分钟、60 秒收不到
// 文本服务端会结束会话，均由上游执行。成功结束后按发送文本估算计费字符
// 并上报用量；本地预检单次会话 1 万计费字符上限。
func (c *Client) StreamSpeech(ctx context.Context, opts StreamOptions, textCh <-chan string, onAudio func(StreamFrame)) error {
	if onAudio == nil {
		return c.set.invalidParams.WithDetail("onAudio 回调不能为 nil")
	}
	if err := c.checkConfig(); err != nil {
		return err
	}
	format := opts.Format
	if format == "" {
		format = AudioPCM
	}
	if format != AudioPCM && format != AudioOpus {
		return c.set.invalidParams.WithDetail("流式合成格式只支持 pcm 或 opus")
	}
	voice := opts.Voice
	if voice == "" {
		voice = VoiceStella
	}

	rawURL, err := c.streamURL(voice, format, opts.FilterMarkdown)
	if err != nil {
		return err
	}
	// 会话级 context：任何一环出错都通过它把整条连接拉倒，避免 goroutine 悬挂
	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	dialCtx, dialCancel := context.WithTimeout(sessCtx, dialTimeout)
	defer dialCancel()
	conn, _, err := websocket.Dial(dialCtx, rawURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + c.apiKey}},
		HTTPClient: c.http,
	})
	if err != nil {
		if sessCtx.Err() != nil {
			return classifyCtx(c.set, sessCtx.Err())
		}
		return c.set.upstream.WithDetail("建立 WebSocket 连接失败: " + err.Error())
	}
	// 兜底关闭：正常路径已在下面显式按状态关闭，这里的调用只会空转
	defer conn.Close(websocket.StatusInternalError, "客户端退出")
	conn.SetReadLimit(1 << 20) // 音频帧不会超过 1MB，防异常上游撑爆内存

	// 写协程：顺序消费 textCh 发送文本段，textCh 关闭后发 finish_text。
	// select 会话取消保证 StreamSpeech 返回后写协程必然退出。
	chars := 0
	sendErr := make(chan error, 1)
	sentDone := make(chan struct{})
	go func() {
		defer close(sentDone)
		wctx, wcancel := context.WithCancel(sessCtx)
		defer wcancel()
		writeOne := func(payload string) bool {
			if err := conn.Write(wctx, websocket.MessageText, []byte(payload)); err != nil {
				if wctx.Err() != nil {
					sendErr <- classifyCtx(c.set, wctx.Err())
				} else {
					sendErr <- classifyTransport(c.set, err)
				}
				sessCancel()
				return false
			}
			return true
		}
		for {
			select {
			case <-sessCtx.Done():
				return
			case seg, ok := <-textCh:
				if !ok {
					writeOne(finishTextPayload)
					return
				}
				if seg == "" {
					continue
				}
				if !writeOne(mustMarshalTextEvent(seg)) {
					return
				}
				chars += billableChars(seg)
				if chars > maxStreamBilledChars {
					sendErr <- c.set.invalidParams.WithDetail("本次会话文本超过 1 万计费字符上限")
					sessCancel()
					return
				}
			}
		}
	}()

	// 读循环：二进制帧回调 onAudio，文本事件只认 finish；ping 帧由库自动回 pong
	success := false
	var resultErr error
	for resultErr == nil && !success {
		typ, data, err := conn.Read(sessCtx)
		if err != nil {
			resultErr = classifyWSRead(c.set, sessCtx, err)
			break
		}
		switch typ {
		case websocket.MessageBinary:
			onAudio(StreamFrame{Data: data})
		case websocket.MessageText:
			var ev ttsFinishEvent
			if jerr := json.Unmarshal(data, &ev); jerr != nil || ev.Event != "finish" {
				continue // 未知事件忽略，向前兼容上游新增事件
			}
			if ev.Code == "success" {
				success = true
			} else {
				resultErr = classifyFinishCode(c.set, ev.Code, ev.Message)
			}
		}
	}

	if success {
		_ = conn.Close(websocket.StatusNormalClosure, "合成完成")
	}
	sessCancel()
	<-sentDone
	select {
	case werr := <-sendErr:
		// 写侧主动拉倒会话的错误是根因（如超计费上限），优先于
		// 读循环因取消产生的次生超时错误
		resultErr = werr
	default:
		if resultErr == nil && !success {
			// 读循环没给出结论就以中断处理
			resultErr = c.set.upstream.WithDetail("连接在合成结束前中断")
		}
	}
	if success {
		c.report(ctx, UsageRecord{
			BusinessType: BizTTS,
			Quantity:     float64(chars),
			Unit:         UnitChars,
		})
	}
	return resultErr
}

// streamURL 拼流式合成的 WebSocket 地址：把 BaseURL 的 http(s) 换成 ws(s)，
// 音色、格式与 Markdown 过滤选项放查询参数，鉴权走请求头。
func (c *Client) streamURL(voice string, format AudioFormat, filterMarkdown *bool) (string, error) {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return "", c.set.config.WithDetail("BaseURL 无法解析: " + err.Error())
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", c.set.config.WithDetail("BaseURL 的协议须为 http 或 https")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/tools/tts"
	q := u.Query()
	q.Set("voice_id", voice)
	q.Set("format", string(format))
	if filterMarkdown != nil {
		q.Set("filter_markdown", strconv.FormatBool(*filterMarkdown))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// mustMarshalTextEvent 序列化文本段消息；结构固定不可能失败，失败按空事件兜底。
func mustMarshalTextEvent(text string) string {
	data, err := json.Marshal(ttsTextEvent{Event: "text", Text: text})
	if err != nil {
		return `{"event":"text"}`
	}
	return string(data)
}

// classifyWSRead 归类读循环错误：会话取消按超时，上游正常关闭（未等到 finish）
// 与异常关闭都按上游故障。
func classifyWSRead(set errorSet, sessCtx context.Context, err error) *Error {
	if sessCtx.Err() != nil {
		return classifyCtx(set, sessCtx.Err())
	}
	return set.upstream.WithDetail("WebSocket 连接中断: " + err.Error())
}
