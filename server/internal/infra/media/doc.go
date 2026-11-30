// Package media 提供图片生成与视频生成的网关客户端，面向用户自配置的
// 「生图」「生视频」两类渠道（能力名 image_generation / video_generation），
// 接口为 OpenAI 兼容风格（BaseURL 一般以 /v1 结尾）。
// 本包是纯基础设施：不连数据库、不依赖任何业务模块；密钥只从调用方传入，
// 仅进请求头，绝不写入日志与错误信息。
//
// # 图片生成（ImageClient）
//
// 覆盖 OpenAI Images 的生成与编辑两个接口。不同上游模型对返回格式不一致
// （有的给图片地址、有的给 base64），本包统一收进 ImageResult，调用方用
// ImageBytes 直接拿字节，不必关心上游到底给了哪种格式：
//
//	client := media.NewImageClient(media.ImageConfig{
//		BaseURL:    "https://api.example.com/v1",
//		APIKey:     cfg.ImageAPIKey,
//		Model:      "gpt-image-2",
//		ProviderID: providerID,
//	}, media.Options{Observer: usageAdapter})
//
//	resp, err := client.Generate(ctx, media.GenerateRequest{
//		Prompt: "一只柴犬在雪地里奔跑", N: 2, Size: "1024x1024",
//	})
//	for _, item := range resp.Data {
//		png, err := client.ImageBytes(ctx, item) // 地址自动下载，base64 直接解码
//		_ = png
//	}
//
// 局部重绘用 client.Edit，可传多张参考图与可选蒙版，走 multipart/form-data。
//
// 客户端固定行为：
//   - 重试：408、429、5xx 最多重试 2 次（指数退避，尊重 Retry-After）；其余 4xx 不重试；
//   - 超时：建立连接 10 秒，生成类请求整体最多 120 秒（调用方 context 已设更紧的
//     截止时间时以调用方为准）；
//   - 并发：图片请求进程内同时最多 4 个（带权重信号量）；
//   - 错误：统一映射为 errs 业务错误，码段 11800-11899，给用户的提示为中文；
//     鉴权失败会明确提示「生图服务的密钥无效」（视频为「生视频服务的密钥无效」）；
//   - 用量：成功后经 Options.Observer 上报，图片按张数、视频按秒数（拿不到秒数
//     则按次数）；字段设计与 internal/infra/usagex 的 Entry 对齐，由业务层适配落库。
//
// # 视频生成（VideoClient，预留）
//
// VideoClient 定义创建任务、查询任务、下载结果三个入口，当前实现按 OpenAI
// 视频接口的公开形态写成骨架：POST {BaseURL}/videos（multipart）、
// GET {BaseURL}/videos/{id}、GET {BaseURL}/videos/{id}/content。
// 该部分【未经真实服务验证】，拿到密钥后需要对齐请求字段、状态取值与
// 进度语义后再投入使用。
//
// 本包所有单测基于 httptest 假服务，不调用任何真实的外部生成服务。
package media
