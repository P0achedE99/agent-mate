// Package deepseek 是 DeepSeek 工具接口的网关客户端，覆盖五类能力：
// 联网搜索（Search）、网页抓取（Fetch）、语音识别（RecognizeSpeech）、
// 语音合成（SynthesizeSpeech 整段 / StreamSpeech 流式）与文字识别（RecognizeDocument）。
// 供上层工具、语音与知识库功能共用；纯基础设施包，不依赖数据库与任何业务模块。
//
// # 使用说明
//
// 构造客户端：
//
//	c := deepseek.New(deepseek.Config{
//		BaseURL: "https://api.deepseek.com", // 可空，取官方默认地址
//		APIKey:  "sk-...",                   // 密钥只进请求头，绝不进日志与错误信息
//		// HTTPClient 可注入（测试用）；Observer、Logger 可选
//	})
//
// Client 构造后即可并发使用；密钥缺失不在构造时报错，统一在发请求时以
// CategoryConfig 类错误返回。进程内已按上游公开限制做本地限流：搜索 100 次/秒、
// 抓取 25 次/秒、语音识别与语音合成各 50 并发、文字识别 15 并发。可重试错误
// （408/429/5xx 与传输层瞬时故障）自动重试最多 2 次，指数退避并尊重 Retry-After；
// 402 按余额不足返回，其余 4xx 不重试。
//
// # 错误处理
//
// 所有方法返回的错误都用 errors.As 取 *deepseek.Error 后按 Category 分支：
// 参数不合法、审核拦截、限流、余额不足、超时（含调用方取消）、上游故障、
// 鉴权失败、渠道未配置。业务码在 11700-11799 段；错误经 errs.From 归一后
// 可直接映射 HTTP 状态与用户提示。内部细节（状态码、上游错误码与简短信息）
// 只进错误串供日志使用，不含完整响应体与密钥。
//
// # 用量回传
//
// 实现 UsageObserver 接口注入 Config.Observer，每次成功调用同步回调 UsageRecord；
// 业务类型与计量单位与 usagex 对齐——搜索、抓取按 calls，语音识别按 seconds，
// 语音合成按计费字符 chars（汉字按 2 估算），文字识别按 pages。观察者必须快速
// 返回（例如转投 usagex.Recorder 异步入队）；网关自己不写数据库。UserID、
// ProviderID 等调用方信息由业务层包装观察者时补齐。
//
// # 语音合成
//
// 整段合成 SynthesizeSpeech：HTTP 一次请求返回整段音频（wav/pcm）。
// 流式合成 StreamSpeech：WebSocket 会话，调用方传入文本段 channel 与音频帧回调，
// 函数阻塞到合成结束或出错，ctx 取消时立即断开；pcm 24kHz 16 位单声道或 opus，
// 单次会话上限 1 万计费字符（本地预检）。服务端每 25 秒发 ping，由本库在读循环中
// 自动回 pong。不支持调语速与中断续传。
//
// # 文字识别
//
// RecognizeDocument 是同步接口：purpose 二选一，响应整体按 JSON 解析；
// 富版面识别的页文本可能带 <｜ref｜>、<｜box｜> 等版面标记与归一化坐标，
// 用 StripLayoutMarks 剥掉只留文字。
package deepseek
