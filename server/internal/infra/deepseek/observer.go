package deepseek

import "context"

// 用量上报的业务类型与计量单位，取值与 usagex 的 BusinessType/Unit 对齐；
// 业务层逐字段搬运成 usagex.Entry 即可落库，网关自己不写数据库。
const (
	BizSearch BusinessType = "search" // 联网搜索，按次数
	BizFetch  BusinessType = "fetch"  // 网页抓取，按次数
	BizASR    BusinessType = "asr"    // 语音识别，按秒
	BizTTS    BusinessType = "tts"    // 语音合成，按计费字符
	BizOCR    BusinessType = "ocr"    // 文字识别，按页
)

const (
	UnitCalls   Unit = "calls"
	UnitSeconds Unit = "seconds"
	UnitChars   Unit = "chars"
	UnitPages   Unit = "pages"
)

// BusinessType 用量业务类型。
type BusinessType string

// Unit 用量计量单位。
type Unit string

// UsageRecord 是一次工具调用的用量记录，字段设计与 usagex.Entry 对齐，
// 去掉了对话类才有的 token 字段；UserID/ProviderID/RequestID/SessionID
// 由业务层在包装观察者时补齐（基础设施层不知道调用者是谁）。
type UsageRecord struct {
	UserID       string       // 用户 ID（uuid 字符串），业务层补齐
	ProviderID   string       // 渠道 ID，可空
	BusinessType BusinessType // search / fetch / asr / tts / ocr
	Quantity     float64      // 次数、秒数、字符数或页数
	Unit         Unit         // calls / seconds / chars / pages
	Cost         float64      // 费用（元），未知填 0
	RequestID    string       // 请求 ID，串起一次调用的全链路，上游返回了才填
	SessionID    string       // 会话 ID，非对话场景可空
}

// UsageObserver 是用量观察者。客户端在调用成功后同步回调（带上本次调用的
// context），实现必须快速返回不阻塞业务路径（例如转投 usagex.Recorder
// 异步入队）。带 ctx 是因为上游上报的记录不含调用者归属，业务层的观察者
// 从 context 里取用户 ID 补齐（基础设施层不知道调用者是谁）。
type UsageObserver interface {
	OnUsage(ctx context.Context, r UsageRecord)
}

// ObserverFunc 让普通函数直接当观察者用，省去只包一层的样板类型。
type ObserverFunc func(ctx context.Context, r UsageRecord)

func (f ObserverFunc) OnUsage(ctx context.Context, r UsageRecord) { f(ctx, r) }
