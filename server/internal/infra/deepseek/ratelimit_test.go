package deepseek

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSearchRateLimiterAllowsBurst(t *testing.T) {
	rl := newRateLimits()
	// 一秒的配额允许瞬时取满
	if err := rl.search.WaitN(context.Background(), defaultSearchPerSec); err != nil {
		t.Fatalf("突发取满一秒配额不应失败: %v", err)
	}
	// 配额耗尽后再取就要等下个周期；搜索 100/s 的令牌间隔是 10ms，
	// 用 5ms 的等待上限验证「没有立即放行」
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if err := rl.search.WaitN(ctx, 1); err == nil {
		t.Fatal("配额耗尽后短时间内不应再放行")
	}
}

func TestFetchRateLimiterPaces(t *testing.T) {
	rl := newRateLimits()
	start := time.Now()
	for i := 0; i < defaultFetchPerSec+1; i++ {
		if err := rl.fetch.Wait(context.Background()); err != nil {
			t.Fatalf("取令牌失败: %v", err)
		}
	}
	// 超出突发配额的那一次必须等令牌补充（25/s 的间隔约 40ms）才放行
	if elapsed := time.Since(start); elapsed < 30*time.Millisecond {
		t.Fatalf("超过突发配额后应被限速，实际耗时 %v", elapsed)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("限速节奏异常，耗时 %v", elapsed)
	}
}

func TestOCRSemaphoreCapsConcurrency(t *testing.T) {
	rl := newRateLimits()
	// 占满全部 15 个名额
	for i := 0; i < defaultOCRConc; i++ {
		if err := rl.ocr.Acquire(context.Background(), 1); err != nil {
			t.Fatalf("占用名额失败: %v", err)
		}
	}
	// 第 16 个必须等待
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := rl.ocr.Acquire(ctx, 1); err == nil {
		t.Fatal("并发名额占满后不应放行")
	}
	// 释放一个后即可获取
	rl.ocr.Release(1)
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := rl.ocr.Acquire(ctx2, 1); err != nil {
		t.Fatalf("释放后应能获取: %v", err)
	}
}

func TestSpeechSemaphoresIndependent(t *testing.T) {
	rl := newRateLimits()
	// 语音识别与语音合成的并发配额互不影响
	for i := 0; i < defaultSpeechConc; i++ {
		_ = rl.asr.Acquire(context.Background(), 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := rl.tts.Acquire(ctx, 1); err != nil {
		t.Fatal("asr 占满不应影响 tts")
	}
}

func TestAcquireRespectsCtx(t *testing.T) {
	c := New(Config{APIKey: "unit-test-secret"})
	// 占满后 acquire 应因 context 到期而失败，且归类为超时
	for i := 0; i < defaultOCRConc; i++ {
		_ = c.limits.ocr.Acquire(context.Background(), 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.acquire(ctx, c.limits.ocr)
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("等待名额被取消应归类为超时: %v", err)
	}
	// 释放后可正常获取并归还
	for i := 0; i < defaultOCRConc; i++ {
		c.limits.ocr.Release(1)
	}
	release, err := c.acquire(context.Background(), c.limits.ocr)
	if err != nil {
		t.Fatalf("获取名额失败: %v", err)
	}
	release()
}

func TestObserverFunc(t *testing.T) {
	var mu sync.Mutex
	var got []UsageRecord
	c := New(Config{
		APIKey: "unit-test-secret",
		Observer: ObserverFunc(func(_ context.Context, r UsageRecord) {
			mu.Lock()
			got = append(got, r)
			mu.Unlock()
		}),
	})
	c.report(context.Background(), UsageRecord{BusinessType: BizSearch, Quantity: 1, Unit: UnitCalls})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0].BusinessType != BizSearch || got[0].Unit != UnitCalls {
		t.Fatalf("观察者未收到记录: %+v", got)
	}
}
