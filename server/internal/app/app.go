package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/httpx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/logger"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// streamingGracePeriod 优雅退出时留给已有流式连接收尾的时间。
const streamingGracePeriod = 30 * time.Second

// App 是接口服务进程的装配结果。
type App struct {
	*deps
	Cfg    *config.Config
	engine *gin.Engine
	api    *gin.RouterGroup // /api/v1 根组，模块挂到这里

	modules        []module.Module
	bootstrapSteps []BootstrapStep
}

// New 完成接口服务的全部装配：依赖连接、中间件、路由、健康检查。
func New(cfg *config.Config) (*App, error) {
	logger, err := buildLogger(cfg)
	if err != nil {
		return nil, err
	}
	d, err := buildDeps(cfg, logger)
	if err != nil {
		return nil, err
	}

	if cfg.Deployment.Production {
		gin.SetMode(gin.ReleaseMode)
	} else {
		gin.SetMode(gin.DebugMode)
	}
	resp.SetLogger(logger.With().Str("pkg", "resp").Logger())

	engine := gin.New()
	// 只信任配置网段传来的 X-Forwarded-For；为空时完全不信任代理头
	if err := engine.SetTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		d.close()
		return nil, fmt.Errorf("server.trusted_proxies 设置失败: %w", err)
	}
	engine.MaxMultipartMemory = 8 << 20

	// 中间件链：请求 ID（清洗客户端值）→ 响应后吸收残留请求体 → 异常恢复 →
	// 请求体上限 → 访问日志 → CORS → 全局限流（令牌桶，按 IP）。
	// 吸收中间件兜住不经统一错误出口的早退响应（路由不匹配 404 / 方法不允许
	// 405 / 预检 204）：客户端稍晚才发请求体时，不吸收会把关闭连接变成重置，
	// 客户端因此读不到已经写出的响应。
	engine.Use(requestIDMiddleware(), httpx.DrainAfterResponse(), recoveryMiddleware(logger),
		bodyLimitMiddleware(), accessLogMiddleware(logger), corsMiddleware(cfg),
		rateLimiterMiddleware(cfg, logger, d.Redis))

	engine.GET("/healthz", appHealthz(d))

	api := engine.Group("/api/v1")

	a := &App{deps: d, Cfg: cfg, engine: engine, api: api}
	// 引导步骤全部来自业务模块的注册；这里不再注册「写完成标记」的默认步骤，
	// 因为完成标记改为每个步骤各自记录（见 bootstrap.go）。
	return a, nil
}

// RegisterModule 登记业务模块，Mount 时统一挂到 /api/v1 下。
func (a *App) RegisterModule(m module.Module) {
	a.modules = append(a.modules, m)
}

// Close 释放依赖连接。
func (a *App) Close() {
	a.deps.close()
}

// Run 挂载已注册的业务模块，启动 HTTP 服务并阻塞，直到 SIGINT/SIGTERM 触发优雅退出。
func (a *App) Run() error {
	// 挂载业务模块（在 Run 前注册的模块都会被挂上）；本切片尚无模块，循环为空转
	for _, m := range a.modules {
		if err := m.Mount(a.api); err != nil {
			return fmt.Errorf("挂载模块失败: %w", err)
		}
	}
	srv := &http.Server{
		Addr:    a.Cfg.ServerAddr(),
		Handler: a.engine,
		// SSE 长连接（对话生成流、GET /events 同步通道、语音合成）在响应
		// 阶段可以挂数分钟，所以不设 WriteTimeout——它会掐断流式响应；
		// 流的活性由业务侧心跳保证（生成流 15 秒、同步通道 25 秒各一次
		// ping，语音流由上游音频数据驱动）。读取与空闲两侧照常设限：
		//   - ReadTimeout 60s：覆盖请求头+请求体读取的总体上限。其余接口
		//     的请求体上限是 1 MB，60 秒足够；两条 multipart 上传路由
		//     （POST /files 64 MiB、POST /voice/transcriptions 8 MiB）在
		//     handler 入口用 httpx.ExtendReadDeadline 单独放宽到 10 分钟，
		//     慢速链路的直连与 chunked 上传不被掐断。请求体读完后哪怕
		//     连接还挂着长响应，读超时也不再起作用（响应写入只归未设置
		//     的 WriteTimeout 管）。
		//   - IdleTimeout 120s：keep-alive 空闲连接的复用等待。取值远大于
		//     最长心跳间隔（25 秒），SSE 这类半空闲长连接不会被误当空闲
		//     掐断；同时把闲置 keep-alive 连接的驻留时间兜住。
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	a.Logger.Info().Msgf("接口服务已启动，监听 %s（/healthz 就绪）", a.Cfg.ServerAddr())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		a.Logger.Info().Msg("收到退出信号，开始优雅退出：停止接收新请求，等待已有连接收尾")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), streamingGracePeriod)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			a.Logger.Warn().Err(err).Msg("部分连接未在宽限期内结束，强制关闭")
		}
	}
	a.Logger.Info().Msg("接口服务已退出")
	return nil
}

// healthVersion 是对外暴露的服务版本号，随 /healthz 返回（契约 HealthResponse.version）。
const healthVersion = "0.1.0"

// Version 返回进程构建版本（monitor 模块经装配层读取），与 /healthz 的
// version 同源。
func Version() string { return healthVersion }

// healthData 是 /healthz 响应的 data 结构，字段与契约 HealthResponse 一致：
// status 恒为 "ok"（不健康走错误响应），time 为 RFC 3339 UTC，version 可选。
type healthData struct {
	Status  string `json:"status"`
	Time    string `json:"time"`
	Version string `json:"version,omitempty"`
}

// healthPayload 探测全部依赖并产出契约形状的健康响应。
// 有依赖不健康时返回统一错误壳（data 为 null），坏的是哪个依赖只进日志。
func healthPayload(ctx context.Context, d *deps) (resp.Envelope, bool) {
	status := d.gatherHealth(ctx)
	healthy := true
	for name, s := range status {
		if !s.Healthy {
			healthy = false
			d.Logger.Error().Str("component", name).Str("detail", s.Message).Msg("健康检查未通过")
		}
	}
	if !healthy {
		return resp.EnvelopeOf(errs.CodeInternal, errs.ErrInternal.UserMsg, nil), false
	}
	return resp.EnvelopeOf(errs.CodeOK, "ok", healthData{
		Status:  "ok",
		Time:    time.Now().UTC().Format(time.RFC3339),
		Version: healthVersion,
	}), true
}

// appHealthz 健康检查：不鉴权；全部健康返回 200，任一依赖不可用按契约返回 500。
func appHealthz(d *deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		env, ok := healthPayload(c.Request.Context(), d)
		if !ok {
			c.JSON(http.StatusInternalServerError, env)
			return
		}
		c.JSON(http.StatusOK, env)
	}
}

// buildLogger 构造进程日志器。
func buildLogger(cfg *config.Config) (zerolog.Logger, error) {
	format := cfg.Log.Format
	if format == "" {
		format = "text"
	}
	l, err := logger.New(cfg.Log.Level, format)
	if err != nil {
		return zerolog.Nop(), fmt.Errorf("log 配置不合法: %w", err)
	}
	return l, nil
}

// accessLogPath 取访问/异常日志里记的路径：带敏感路径参数的路由（公开分享
// 的 GET /api/v1/shares/:token，token 本身就是读取凭证）改记路由模板，
// 凭原文记录等于把访问凭证写进日志，与 share 模块「日志只记分享 ID 不记
// token」的约定相悖。其余路由的路径参数都是 UUID 形态的资源 ID，不构成
// 凭据，按原文记录便于排查；未命中路由时记原文（404 观测需要）——但路径
// 里含 /shares/ 段的请求例外：尾斜杠、多级路径、方法不符等 404/301 都
// 命中不了路由模板（FullPath 为空），token 在路径段里，一律脱敏不记原文。
func accessLogPath(c *gin.Context) string {
	if fp := c.FullPath(); fp != "" && strings.Contains(fp, ":token") {
		return fp
	}
	if strings.Contains(c.Request.URL.Path, "/shares/") {
		return "/api/v1/shares/*"
	}
	return c.Request.URL.Path
}

// accessLogMiddleware 输出结构化访问日志。只记路径不记查询串，避免密钥入
// 日志；敏感路径参数路由记路由模板（见 accessLogPath）。
func accessLogMiddleware(logger zerolog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		lv := zerolog.InfoLevel
		if c.Writer.Status() >= http.StatusInternalServerError {
			lv = zerolog.ErrorLevel
		}
		logger.WithLevel(lv).
			Str("request_id", c.GetString("request_id")).
			Str("method", c.Request.Method).
			Str("path", accessLogPath(c)).
			Int("status", c.Writer.Status()).
			Int64("latency_ms", time.Since(start).Milliseconds()).
			Str("client_ip", c.ClientIP()).
			Msg("请求完成")
	}
}
