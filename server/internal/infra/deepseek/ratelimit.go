package deepseek

import (
	"context"

	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"
)

// rateLimits 集中管理每账号的本地限流，口径与上游公开限制一致：
//   - 搜索 100 次每秒、抓取 25 次每秒：令牌桶按频率限流；
//   - 语音识别与语音合成各 50 并发、文字识别 15 并发：带权重信号量限并发。
//
// 只做进程内限流，多实例部署时每实例各有一份配额；这是刻意取舍——上游按账号
// 限流，超限会以 429 返回并被重试逻辑处理，本地限流只为压低撞限概率。
type rateLimits struct {
	search *rate.Limiter
	fetch  *rate.Limiter
	asr    *semaphore.Weighted
	tts    *semaphore.Weighted
	ocr    *semaphore.Weighted
}

// newRateLimits 按默认配额构造。令牌桶 burst 取与速率同值，
// 允许瞬时打满一秒的配额，同时把持续速率压在上限内。
func newRateLimits() rateLimits {
	return rateLimits{
		search: rate.NewLimiter(rate.Limit(defaultSearchPerSec), defaultSearchPerSec),
		fetch:  rate.NewLimiter(rate.Limit(defaultFetchPerSec), defaultFetchPerSec),
		asr:    semaphore.NewWeighted(defaultSpeechConc),
		tts:    semaphore.NewWeighted(defaultSpeechConc),
		ocr:    semaphore.NewWeighted(defaultOCRConc),
	}
}

// acquire 占用一份并发名额，返回释放函数。等待期间 context 取消或超时
// 会以业务错误返回。
func (c *Client) acquire(ctx context.Context, sem *semaphore.Weighted) (func(), error) {
	if err := sem.Acquire(ctx, 1); err != nil {
		return nil, classifyCtx(c.set, err)
	}
	return func() { sem.Release(1) }, nil
}
