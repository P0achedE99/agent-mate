package media

// 用量上报的业务类型与计量单位。BusinessType 直接沿用能力名；
// images 不在 usagex.Unit 的预设枚举里，业务层适配 usagex.Entry 时按
// 字符串透传即可（Entry.Unit 底层就是 string）。
const (
	BizImageGeneration = "image_generation"
	BizVideoGeneration = "video_generation"

	UnitImages  = "images"
	UnitSeconds = "seconds"
	UnitCalls   = "calls"
)

// UsageRecord 是一次媒体生成的用量记录，字段设计与 usagex.Entry 对齐，
// 去掉了对话类才有的 token 字段；业务层逐字段搬运成 Entry 即可落库。
type UsageRecord struct {
	UserID       string  // 用户 ID（uuid 字符串）
	ProviderID   string  // 渠道 ID，可空
	BusinessType string  // image_generation / video_generation
	Model        string  // 生成用的模型 ID，用量按模型聚合靠它
	Quantity     float64 // 图片张数或视频秒数
	Unit         string  // images / seconds / calls
	Cost         float64 // 费用（元），未知填 0
	RequestID    string  // 请求 ID，串起一次调用的全链路
	SessionID    string  // 会话 ID，非对话场景可空
}

// UsageObserver 是用量观察者。客户端在生成成功后同步调用，
// 实现必须快速返回不阻塞业务路径（例如转投 usagex.Recorder 异步入队）。
type UsageObserver interface {
	OnUsage(UsageRecord)
}
