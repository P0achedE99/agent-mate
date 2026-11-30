// Package agentkit 实现智能体运行时：驱动「调用模型 → 模型要求调用工具 → 执行工具 →
// 把结果回填 → 再调用模型」的循环，直到模型给出最终回答；同时提供内置工具与
// 上下文裁剪等纯逻辑辅助。它是会话模块（HTTP 与流式传输）的地基。
//
// # 用法
//
// 构造 Runner 时注入 ChatModel（infra/llm 的 Adapter 满足该窄接口）：
//
//	r := agentkit.NewRunner(adapter, agentkit.RunnerOptions{})
//	res, err := r.Run(ctx, agentkit.RunRequest{
//		Messages: msgs,     // 完整上下文：系统提示、历史、本轮用户消息
//		Options:  llmtypes.RequestOptions{Model: "xxx"},
//		Tools:    []agentkit.Tool{agentkit.NewTimeTool(), agentkit.NewCalculatorTool()},
//		Emit:     func(ev agentkit.Event) { /* 写入流式响应 */ },
//		Stop:     stopCh,   // 关闭即表示用户要求停止
//		Confirm:  confirmFn, // 敏感工具的确认回调
//	})
//
// 运行结束后 res.Message 是最终回答；res.ToolCalls、res.Citations、res.Usage
// 分别是全部工具调用记录、按出现顺序去重后的引用与各轮累计用量，可直接落库。
// 运行中的每个环节通过 Emit 回调对外发出 Event，JSON 字段名与会话流式契约一致。
//
// # 事件顺序
//
// 每调用一轮模型发一次 message_start（带模型名）；thinking_delta、message_delta、
// tool_call 随流式增量发出；敏感工具在执行前发 confirm_required；每个工具完成时发
// tool_result；收尾先发 usage（各轮累计）再发 message_done。一次正常回答恰好一个
// message_done；模型调用失败时发 error 事件并返回错误，之后不再有其他事件。
//
// # 需要注意的语义
//
//   - 停止：Stop 关闭或 ctx 取消后，运行立刻停止后续工作，取消正在进行的模型流
//     与工具执行，保留已经产生的内容，以 finish_reason=stopped 收尾且不返回错误。
//   - 确认：敏感工具先发 confirm_required 再调用 Confirm；Confirm 为 nil、返回
//     false、返回错误或超过 ConfirmTimeout 都视为拒绝，工具结果回填
//     「用户拒绝了这次操作」，success 为 false。
//   - 轮数上限：达到 MaxRounds（默认 8）仍有工具调用时，不再执行工具，把「未执行」
//     的结果回填后，改为不带工具再调用一次模型做总结回答；该轮计入用量，最终
//     finish_reason 为 length。
//
// 工具执行出错不会中断整个运行：把中文错误说明作为结果回填给模型，让模型决定下一步。
// 本包是纯逻辑库：只依赖标准库与 internal/pkg/llmtypes，不接触数据库、Redis 与 HTTP。
package agentkit
