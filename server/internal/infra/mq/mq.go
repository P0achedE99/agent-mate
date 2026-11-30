// Package mqx 封装 RabbitMQ（amqp091）：连接、断线自动重连、
// 全量队列拓扑声明与发布入口。业务模块不再在本包追加队列——
// 拓扑一次声明齐全，后续模块直接用 Publish/消费即可。
package mqx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

const (
	initialRetryInterval = 2 * time.Second
	maxRetryInterval     = 30 * time.Second

	// retryDelay 是失败消息经重试队列回到主队列前的等待时长。
	// 固定值起步；要做指数退避时按 x-death 计数换多个不同 TTL 的重试队列。
	retryDelay = 5 * time.Second
)

// QueuePrefix 是本项目的队列名前缀，规划书 2.4 固定为 agentmate.，
// 与共用服务器上的其他项目隔离。
const QueuePrefix = "agentmate."

// AutomationRunQueue 是自动化运行队列名（定时/入站触发/手动共用，见
// internal/module/automation）。在这里导出常量，业务模块不再各写一遍
// 队列名字面量。
const AutomationRunQueue = QueuePrefix + "automation.run"

// AgentTaskQueue 是子 agent 任务队列名（见 internal/module/agenttask）。
// 同上：导出常量让消费与发布两侧共用同一个名字，不再各自拼字面量。
const AgentTaskQueue = QueuePrefix + "agenttask"

// AccountPurgeQueue 是账号注销后台清理队列名（见 internal/module/accountdata）。
// 服务端注销账号后投递，Worker 按固定顺序调用各模块的清理入口。
const AccountPurgeQueue = QueuePrefix + "account.purge"

// queues 是全部业务队列。拓扑一次声明齐全，新模块需要队列时
// 在这里加一行即可，重连后会自动重新声明。
var queues = []string{
	QueuePrefix + "title",              // 会话标题生成
	QueuePrefix + "ingest",             // 文档摄取与向量化
	AutomationRunQueue,                 // 自动化运行（定时/入站触发/手动，见 internal/module/automation）
	AgentTaskQueue,                     // 子 agent 任务（见 internal/module/agenttask）
	QueuePrefix + "memory",             // 记忆抽取与整理
	QueuePrefix + "summary",            // 长对话滚动摘要
	QueuePrefix + "attachment.summary", // 大文档附件摘要（对话文件问答）
	AccountPurgeQueue,                  // 账号注销的后台清理（见 internal/module/accountdata）
}

// DeadLetterQueueName 返回某业务队列对应的死信队列名。
func DeadLetterQueueName(queue string) string { return queue + ".dlq" }

// retryQueueName 返回某业务队列对应的重试队列名。
func retryQueueName(queue string) string { return queue + ".retry" }

// deadLetterExchangeName 返回某业务队列的死信交换机名。
// 消费失败 Nack 进它，路由到重试队列延迟后重回主队列。
func deadLetterExchangeName(queue string) string { return queue + ".dlx" }

// Conn 是可自动重连的 AMQP 连接封装。
type Conn struct {
	cfg    config.RabbitMQConfig
	logger zerolog.Logger

	mu        sync.RWMutex
	conn      *amqp.Connection
	closed    chan struct{}
	closeOnce sync.Once

	// probesInFlight 是按队列名去重的在途探测表（单飞）。被动声明挂死时
	// 调用方只是放弃等待，探测协程仍占着一条 channel；单飞把被挂住的探测
	// 总数压到硬上界（8 个业务队列 × 主/重试/死信 = 24 个名字），轮询再
	// 频繁也不会耗尽 AMQP 的 channel 号空间（channel id space exhausted
	// 会让同连接上的 Publish 全部失败）。
	probesInFlight sync.Map

	// healthProbeInFlight 是健康检查的按连接单飞名额。Channel() 的 AMQP
	// 往返同样感知不到 ctx，broker 挂死时被放弃的探测协程会一直占着一条
	// channel；单飞让遗留协程最多 1 个（名额由探测协程退出时释放），
	// /healthz 与监控的依赖探测轮询再频繁也耗不尽 channel 号空间。
	healthProbeInFlight atomic.Bool

	// publishInFlight 是按连接计的在途发布数。发布协程的 AMQP 往返
	// （channel.open / confirm.select）感知不到 ctx，broker 挂死时每条发布
	// 都会占到预算（甚至挂到连接断开）才退出，没有上限的话协程与 channel 号
	// 会随调用次数无界堆积；名额由发布协程退出时释放，在途数硬上界
	// maxPublishInFlight，超限调用按「繁忙」快速失败。
	publishInFlight atomic.Int64

	// busyWarnAt 是上一条「在途发布达到上限」warn 的 unix 纳秒时间戳，
	// 限频每分钟最多一条：挂死期间每次发布都会快速失败，逐条打会刷屏。
	busyWarnAt atomic.Int64

	// probeFn 是单个队列名的探测实现，默认为 passiveCount。仅测试替换用
	// （不连 broker 也能覆盖超时与 404 分类），生产装配保持零值即默认实现。
	probeFn func(name string) queueProbe
}

// New 建立首条连接（短重试若干次，全部失败返回错误让进程退出）。
func New(cfg config.RabbitMQConfig, logger zerolog.Logger) (*Conn, error) {
	c := &Conn{
		cfg:    cfg,
		logger: logger.With().Str("infra", "rabbitmq").Logger(),
		closed: make(chan struct{}),
	}
	url := c.amqpURL()
	var lastErr error
	for i := 0; i < 5; i++ {
		conn, err := amqp.Dial(url)
		if err == nil {
			c.conn = conn
			go c.watch()
			return c, nil
		}
		lastErr = err
		c.logger.Warn().Int("attempt", i+1).Err(err).Msg("RabbitMQ 连接失败，稍后重试")
		select {
		case <-c.closed:
			return nil, fmt.Errorf("RabbitMQ 连接中止: %w", lastErr)
		case <-time.After(initialRetryInterval):
		}
	}
	return nil, fmt.Errorf("RabbitMQ 连接失败（已重试 5 次）: %w", lastErr)
}

// amqpURL 拼连接地址。用户名、口令、vhost 经 net/url 转义：口令里的
// @ : / % # 等特殊字符不转义会被 URL 解析器当成定界符，连接串被截断或
// 拼进意外的主机与 vhost（与 PostgreSQL DSN 的单引号包裹同一动机）。
// 密码只进 URL，不落日志。
func (c *Conn) amqpURL() string {
	u := url.URL{
		Scheme: "amqp",
		Host:   net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port)),
		// amqp URL 的 vhost 是首个 / 后的整段；vhost "/" 对应空 Path 之外的
		// 单个斜杠。配置校验要求 vhost 非空，这里只把开头的 / 去重。
		Path: "/" + strings.TrimPrefix(c.cfg.VHost, "/"),
	}
	if c.cfg.User != "" || c.cfg.Password != "" {
		u.User = url.UserPassword(c.cfg.User, c.cfg.Password)
	}
	return u.String()
}

// watch 监听连接关闭事件并自动重连。
func (c *Conn) watch() {
	interval := initialRetryInterval
	for {
		c.mu.RLock()
		conn := c.conn
		c.mu.RUnlock()
		if conn == nil {
			return
		}
		closeCh := conn.NotifyClose(make(chan *amqp.Error, 1))
		select {
		case <-c.closed:
			return
		case err := <-closeCh:
			if err != nil {
				c.logger.Warn().Msgf("RabbitMQ 连接断开: %s，开始自动重连", err)
			} else {
				c.logger.Warn().Msg("RabbitMQ 连接断开，开始自动重连")
			}
		}
		// 指数退避重连，直到成功或进程退出
		for {
			select {
			case <-c.closed:
				return
			case <-time.After(interval):
			}
			conn, err := amqp.Dial(c.amqpURL())
			if err == nil {
				c.mu.Lock()
				c.conn = conn
				c.mu.Unlock()
				c.logger.Info().Msg("RabbitMQ 已重新连接")
				// 重连后重新声明拓扑
				if err := c.DeclareTopology(); err != nil {
					c.logger.Error().Err(err).Msg("重连后声明队列拓扑失败")
				}
				interval = initialRetryInterval
				break
			}
			c.logger.Warn().Err(err).Msgf("RabbitMQ 重连失败，%s 后再试", interval)
			interval *= 2
			if interval > maxRetryInterval {
				interval = maxRetryInterval
			}
		}
	}
}

// Channel 从当前连接取一条新 channel；连接不可用时返回错误。
func (c *Conn) Channel() (*amqp.Channel, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.conn == nil || c.conn.IsClosed() {
		return nil, fmt.Errorf("RabbitMQ 连接不可用")
	}
	return c.conn.Channel()
}

// DeclareTopology 一次声明全部队列拓扑。每个业务队列 q 配四件：
//   - q：主队列，带死信交换机参数；
//   - q.dlx：死信交换机（direct），把消费失败的消息路由到重试队列；
//   - q.retry：重试队列，带消息 TTL，到期经默认交换机按路由键回到主队列；
//   - q.dlq：死信队列，终态存放重试超限的消息，仅人工排查消费。
//
// 首次连接与每次重连后都会执行；声明是幂等的，重复执行无副作用。
func (c *Conn) DeclareTopology() error {
	ch, err := c.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()
	for _, q := range queues {
		// 主队列：失败的消息经死信交换机离开，不无限立即重入
		if _, err := ch.QueueDeclare(q, true, false, false, false, amqp.Table{
			"x-dead-letter-exchange": deadLetterExchangeName(q),
		}); err != nil {
			return fmt.Errorf("声明队列 %s 失败: %w", q, err)
		}
		// 死信交换机：按原路由键（即队列名）投递到重试队列
		if err := ch.ExchangeDeclare(deadLetterExchangeName(q), "direct", true, false, false, false, nil); err != nil {
			return fmt.Errorf("声明死信交换机 %s 失败: %w", deadLetterExchangeName(q), err)
		}
		// 重试队列：TTL 到期后经默认交换机（x-dead-letter-exchange 为空串）
		// 按原路由键回到同名主队列，每轮循环 RabbitMQ 会在 x-death 计数加一
		if _, err := ch.QueueDeclare(retryQueueName(q), true, false, false, false, amqp.Table{
			"x-message-ttl":          int32(retryDelay / time.Millisecond),
			"x-dead-letter-exchange": "",
		}); err != nil {
			return fmt.Errorf("声明重试队列 %s 失败: %w", retryQueueName(q), err)
		}
		if err := ch.QueueBind(retryQueueName(q), q, deadLetterExchangeName(q), false, nil); err != nil {
			return fmt.Errorf("绑定重试队列 %s 失败: %w", retryQueueName(q), err)
		}
		// 死信队列：终态，不接任何交换机绑定，只由消费侧重试超限时显式投递
		if _, err := ch.QueueDeclare(DeadLetterQueueName(q), true, false, false, false, nil); err != nil {
			return fmt.Errorf("声明死信队列 %s 失败: %w", DeadLetterQueueName(q), err)
		}
	}
	return nil
}

var (
	// publishBudget 是单次发布的总预算：开 channel、声明确认模式、发布、
	// 等发布确认共用同一个期限（调用方 ctx 的期限更早时以它为准）。用变量
	// 不用常量：假 broker 挂起的单测等不起真实预算，测试里临时调小（用完
	// 恢复）。包级共享状态，包内测试不得用 t.Parallel 并行修改。
	publishBudget = 10 * time.Second
)

// maxPublishInFlight 是按连接计的在途发布上限。broker 挂死期间每条发布
// 都会占到预算（甚至挂到连接断开）才退出，没有上限的话遗留协程与 channel
// 号会随调用次数无界堆积，最终耗尽 channel_max 让同连接上所有发布失败。
const maxPublishInFlight = 64

// Publish 把一条消息发布到指定队列（经默认交换机，路由键即队列名）。
// 消息持久化，与手动 ACK 配合保证至少一次投递。
//
// 发布走 publisher confirm：broker 确认落盘（或路由失败被 nack/连接中断）
// 才返回；队列不存在、代理未确认、等待超时都返回错误，消息不会静默丢失，
// 由调用方决定重试或上报。每次发布开独立 channel（确认模式是 channel 级
// 状态，复用共享 channel 会串确认）。
//
// 超时与有界性：真正干活的 AMQP 往返（channel.open / confirm.select）
// 感知不到 ctx，所以整段发布放独立协程，调用方按预算限时等待——调用方
// ctx 的期限更早就用它的，否则用 publishBudget；超时按失败返回中文错误，
// 放弃后由发布协程收尾（通道由它负责关闭，不留悬挂 channel）。在途发布
// 数按连接设硬上界 maxPublishInFlight，名额由发布协程退出时释放；broker
// 挂死期间在途名额被占满时，后续调用按「繁忙」快速失败（限频 warn），
// 协程与 channel 号不随调用次数增长。
//
// publishBudget=10s 是有意取值：开通道、声明确认、发布、等确认共用这一个
// 预算（旧实现只有等确认单独 5 秒）。请求路径常传无期限的请求 ctx，此时
// 发布自身最多 10 秒返回、不会被 broker 拖到无限期；要更紧的上限由调用方
// 在自己的 ctx 上设期限。
func (c *Conn) Publish(ctx context.Context, queue string, body []byte) error {
	// 已取消的调用先挡掉：发布协程可能卡在感知不到 ctx 的 AMQP 往返上，
	// 不挡的话死调用也占一个在途名额
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("发布已被取消: %w", err)
	}
	// 在途名额：发布协程退出才释放，保证被挂住的发布协程与 channel 号有
	// 硬上界（CAS 失败重读，计数涨过上限后一律走快速失败分支）
	for {
		n := c.publishInFlight.Load()
		if n >= maxPublishInFlight {
			c.warnBusyOnce(n)
			return errors.New("消息队列繁忙，本次投递失败")
		}
		if c.publishInFlight.CompareAndSwap(n, n+1) {
			break
		}
	}

	// 预算期限：调用方 ctx 的期限更早时以它为准；调用方放弃后 cancel 掉
	// 派生 ctx，让协程里感知 ctx 的环节（发布、等确认）尽早退出收尾
	deadline := time.Now().Add(publishBudget)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	pctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer c.publishInFlight.Add(-1)
		done <- c.publishOnce(pctx, queue, body)
	}()
	// 只等 pctx：它的期限就是上面算出的统一期限，Done 会准时触发，不再
	// 另起一个并行 timer（文案也因此能按真实到期原因归因）
	select {
	case err := <-done:
		return err
	case <-pctx.Done():
		// 到期原因分开说，排障不被误导。归因看「统一期限是谁的」而不是
		// ctx.Err()：期限就是调用方自己的期限时，pctx 自带的定时器可能比
		// 调用方 ctx 的定时器早几微秒触发，此刻 ctx.Err() 还是 nil，按它
		// 判断会把调用方期限先到误报成预算耗尽。预算耗尽意味着协程还卡
		// 在感知不到 ctx 的 AMQP 往返上（挂死的 channel.open /
		// confirm.select），它退出时会自己关闭通道并释放名额
		if errors.Is(ctx.Err(), context.Canceled) {
			return fmt.Errorf("发布被取消: %w", ctx.Err())
		}
		if d, ok := ctx.Deadline(); ok && !d.After(deadline) {
			return fmt.Errorf("调用方期限已到，本次投递失败: %w", pctx.Err())
		}
		return fmt.Errorf("消息队列未在通知后应答（超过 %s），本次投递失败: %w", publishBudget, pctx.Err())
	}
}

// publishOnce 执行一次完整发布：开独立 channel → 声明确认模式 → 发布 →
// 等确认。由 Publish 限时等待，pctx 的期限即整条发布的预算。迟到/超时的
// 通道由本协程的 defer 关闭——即使调用方早已放弃，也不留悬挂 channel。
func (c *Conn) publishOnce(ctx context.Context, queue string, body []byte) error {
	// 取消后才拿到名额的调用早退：下面两步（channel.open / confirm.select）
	// 是感知不到 ctx 的同步往返，挂死的 broker 会让这条死调用白占一个在途名额
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("发布已被取消: %w", err)
	}
	ch, err := c.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()
	if err := ch.Confirm(false); err != nil {
		return fmt.Errorf("开启发布确认失败: %w", err)
	}
	// mandatory=true：不可路由（队列不存在）的消息会被 basic.return 退回
	// 而不是被 broker 静默丢弃；RabbitMQ 对不可路由消息先 return 后 ack，
	// 所以确认之后再非阻塞读一次退回通道即可判定。
	returns := ch.NotifyReturn(make(chan amqp.Return, 1))
	confirms := ch.NotifyPublish(make(chan amqp.Confirmation, 1))
	if err := ch.PublishWithContext(ctx, "", queue, true, false, amqp.Publishing{
		ContentType:  "application/json",
		Body:         body,
		Timestamp:    time.Now(),
		DeliveryMode: amqp.Persistent,
	}); err != nil {
		return fmt.Errorf("消息发布失败: %w", err)
	}
	select {
	case conf, ok := <-confirms:
		if !ok {
			return fmt.Errorf("发布确认通道关闭（连接或 channel 中断）")
		}
		if !conf.Ack {
			return fmt.Errorf("broker 拒绝了发布的消息（nack）")
		}
		select {
		case ret, ok := <-returns:
			if ok {
				return fmt.Errorf("消息不可路由（队列 %s 不存在），已被退回", ret.RoutingKey)
			}
		default:
		}
		return nil
	case ret, ok := <-returns:
		if ok {
			return fmt.Errorf("消息不可路由（队列 %s 不存在），已被退回", ret.RoutingKey)
		}
		return fmt.Errorf("发布退回通道关闭（连接或 channel 中断）")
	case <-ctx.Done():
		// 预算耗尽（DeadlineExceeded）或调用方取消（Canceled）都按失败
		// 返回，消息可能已发出但未获确认，交给调用方按超时口径重试
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("等待发布确认超时，本次投递失败: %w", ctx.Err())
		}
		return fmt.Errorf("等待发布确认被取消: %w", ctx.Err())
	}
}

// warnBusyOnce 记「在途发布达到上限」的 warn，限频每分钟最多一条：
// broker 挂死期间每次发布都会快速失败，逐条打日志会把日志刷屏。
func (c *Conn) warnBusyOnce(n int64) {
	now := time.Now().UnixNano()
	last := c.busyWarnAt.Load()
	if now-last < int64(time.Minute) || !c.busyWarnAt.CompareAndSwap(last, now) {
		return
	}
	c.logger.Warn().Int64("in_flight", n).Int("max", maxPublishInFlight).
		Msg("消息队列在途发布数已达上限，本次投递被拒绝")
}

// HealthCheck 检查连接存活，2 秒超时（通过开一条 channel 验证）。
// 按连接单飞：Channel() 的 AMQP 往返感知不到 ctx，broker 挂死时被放弃的
// 探测协程会一直占着一条 channel，单飞让遗留协程最多 1 个——名额由探测
// 协程退出时释放，它没退出就说明还挂着，期间的调用按统一口径快速失败，
// 轮询再频繁也耗不尽 channel 号空间（与 QueueStats 的探测口径一致）。
func (c *Conn) HealthCheck(ctx context.Context) error {
	if !c.healthProbeInFlight.CompareAndSwap(false, true) {
		return errors.New("上一次探测仍未返回（消息队列未应答）")
	}
	done := make(chan error, 1)
	go func() {
		defer c.healthProbeInFlight.Store(false)
		ch, err := c.Channel()
		if err != nil {
			done <- fmt.Errorf("RabbitMQ 不可用: %w", err)
			return
		}
		_ = ch.Close()
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("RabbitMQ 健康检查超时: %w", ctx.Err())
	}
}

// ── 队列积压统计 ──

var (
	// queueStatProbeBudget 是单个队列名（主队列、重试队列、死信队列各算
	// 一次探测）的时间预算。用变量不用常量：假 broker 挂起的单测等不起
	// 真实预算，测试里临时调小（用完恢复，同 worker.go 的 jobShutdownWait）。
	// 这两个变量是包级共享状态，包内测试不得用 t.Parallel 并行修改。
	queueStatProbeBudget = 2 * time.Second
	// queueStatsTotalBudget 是 QueueStats 整体的时间上限：逐个探测是串行的，
	// 没有总预算的话 8 个业务队列最坏要 16 秒，监控接口会被 broker 拖死。
	queueStatsTotalBudget = 10 * time.Second
)

// QueueStat 是一个业务队列（连同它的重试队列、死信队列）的积压快照。
type QueueStat struct {
	Name          string // 业务队列名，如 agentmate.title
	MessagesReady int    // 主队列里 ready 的消息数
	Consumers     int    // 主队列上的消费者数
	Retry         int    // <name>.retry 里 ready 的消息数
	Dead          int    // <name>.dlq 里 ready 的消息数
	Missing       bool   // 主队列被动声明返回 404：拓扑还没被声明过（例如本环境 Worker 从未启动）
	Err           string // 取数失败时的说明（中文），成功为空
}

// queueProbe 是单个队列名的被动声明结果。
type queueProbe struct {
	ready     int
	consumers int
	missing   bool
	err       error
}

// probeCall 是一次在途探测的共享记录：并发撞上的同名调用方经它等待并复用
// 结果（正常探测不算挂死），而不是各自再开一个探测协程。
type probeCall struct {
	started time.Time
	done    chan struct{} // 关闭即结果就绪（先写结果后关闭）
	mu      sync.Mutex
	result  queueProbe
}

func newProbeCall() *probeCall {
	return &probeCall{started: time.Now(), done: make(chan struct{})}
}

// deliver 存结果并唤醒全部等待方。
func (pc *probeCall) deliver(p queueProbe) {
	pc.mu.Lock()
	pc.result = p
	pc.mu.Unlock()
	close(pc.done)
}

// take 在 done 关闭后读取结果（close 与 mu 写之间有先后，读是安全的）。
func (pc *probeCall) take() queueProbe {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.result
}

// probeTimeoutError 表示探测在预算内没有等到应答。独立类型一是为了让
// errors.Is 穿透拿到 context.Canceled / DeadlineExceeded（%w 语义），
// 二是让 queueErrText 识别「这已经是中文文案」而不重复加前缀。
type probeTimeoutError struct{ cause error }

func (e probeTimeoutError) Error() string { return "探测超时或已被取消: " + e.cause.Error() }
func (e probeTimeoutError) Unwrap() error { return e.cause }

// localizedError 是已经是完整中文文案的探测结果错误（如在途跳过），
// queueErrText 对它不再包装。
type localizedError struct{ msg string }

func (e localizedError) Error() string { return e.msg }

// queueErrText 统一探测失败的对外文案：加中文前缀，管理员一眼看出是消息
// 队列侧的异常；底层原因保留原文（便于排查），不含口令等敏感值。本身就是
// 中文文案的错误（超时、在途跳过）不再重复包装。
func queueErrText(err error) string {
	var t probeTimeoutError
	var l localizedError
	if errors.As(err, &t) || errors.As(err, &l) {
		return err.Error()
	}
	return "消息队列返回错误：" + err.Error()
}

// QueueStats 逐个探测全部业务队列（连同各自的重试、死信队列），返回积压
// 快照，顺序与拓扑表一致。约束：
//   - 每个队列名单独开一条新 channel（见 probeQueue）：被动声明遇到不存在的
//     队列会以 404 关掉所在 channel，不能在同一条 channel 上接着探测下一个；
//     全程只开临时 channel，绝不碰消费者的 channel；
//   - 单队列预算 2 秒、整体预算 10 秒（调用方 ctx 的期限更早时以它为准），
//     预算耗尽后剩余项直接按失败返回，绝不卡住调用方；
//   - 同名探测单飞（见 probeQueue）：并发的正常探测等待并复用在途结果，
//     超过预算仍未返回（挂死）的在途探测有硬上界（24 个队列名），不会随
//     轮询次数无限堆积协程与 channel 号；
//   - 任何单项失败都只落进该项的中文 Err（不含连接串、口令等敏感值），
//     不影响其他项，不 panic。
func (c *Conn) QueueStats(ctx context.Context) []QueueStat {
	deadline := time.Now().Add(queueStatsTotalBudget)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	total, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	stats := make([]QueueStat, 0, len(queues))
	for _, q := range queues {
		if err := total.Err(); err != nil {
			stats = append(stats, QueueStat{Name: q, Err: "探测中止（整体预算耗尽或调用方取消）"})
			continue
		}
		stats = append(stats, c.queueStat(total, q))
	}
	return stats
}

// queueStat 组装一个业务队列的快照。主队列 404 说明拓扑整体还没声明过
// （声明是全量的），重试与死信队列必不存在，直接标记返回不再探测。
func (c *Conn) queueStat(ctx context.Context, name string) QueueStat {
	st := QueueStat{Name: name}
	main := c.probeQueue(ctx, name)
	switch {
	case main.err != nil:
		st.Err = "主队列探测失败，" + queueErrText(main.err)
		return st
	case main.missing:
		st.Missing = true
		st.Err = "主队列尚未声明（本环境 Worker 还没运行过）"
		return st
	}
	st.MessagesReady = main.ready
	st.Consumers = main.consumers

	// 重试与死信队列缺失不置 Missing（它专指主队列 404）；两者都失败时
	// 拼接所有问题，不让后面的覆盖前面的
	var problems []string
	if p := c.probeQueue(ctx, retryQueueName(name)); p.err != nil {
		problems = append(problems, "重试队列探测失败，"+queueErrText(p.err))
	} else if p.missing {
		problems = append(problems, "重试队列尚未声明（拓扑不完整）")
	} else {
		st.Retry = p.ready
	}
	if p := c.probeQueue(ctx, DeadLetterQueueName(name)); p.err != nil {
		problems = append(problems, "死信队列探测失败，"+queueErrText(p.err))
	} else if p.missing {
		problems = append(problems, "死信队列尚未声明（拓扑不完整）")
	} else {
		st.Dead = p.ready
	}
	if len(problems) > 0 {
		st.Err = strings.Join(problems, "；")
	}
	return st
}

// probeQueue 被动声明单个队列名，限时返回 ready 数与消费者数。每个队列名
// 都开一条独立的新 channel、用完立即关：被动声明 404 时 broker 会连 channel
// 一起关掉，这条 channel 就废了，复用会殃及后续探测。AMQP 往返感知不到
// ctx，所以真正干活的部分放独立协程，调用方经 select 限时等——超时后探测
// 协程自己收尾（channel 由它关闭），结果丢弃，绝不阻塞调用方。
//
// 单飞（probesInFlight）：并发撞车的同名探测等待并复用在途结果（正常的
// 并发轮询不算挂死）；上一轮超过单队列预算仍未退出的（broker 挂死）按在途
// 失败立即返回，不再开新协程——否则每轮轮询都累积一批协程与 channel 号，
// 最终耗尽 channel_max 让同连接上的 Publish 全部失败。名额由探测协程退出
// 时释放——哪怕它远晚于调用方放弃才退出。
func (c *Conn) probeQueue(ctx context.Context, name string) queueProbe {
	call := newProbeCall()
	if prev, busy := c.probesInFlight.LoadOrStore(name, call); busy {
		return c.joinProbe(ctx, name, prev.(*probeCall))
	}
	go func() {
		defer c.probesInFlight.Delete(name)
		call.deliver(c.probe(name))
	}()
	return c.waitProbe(ctx, call, queueStatProbeBudget)
}

// joinProbe 后到的同名探测：上一轮仍在单队列预算窗口内时等待复用它的结果
// （受自己的 ctx 与剩余窗口双重约束）；窗口已过说明探测真的挂死了，按在途
// 失败返回，不再开新协程（在途上界的保证）。
func (c *Conn) joinProbe(ctx context.Context, name string, call *probeCall) queueProbe {
	remaining := queueStatProbeBudget - time.Since(call.started)
	if remaining <= 0 {
		return queueProbe{err: localizedError{msg: "上一轮探测仍未返回（消息队列未应答），跳过本次"}}
	}
	return c.waitProbe(ctx, call, remaining)
}

// waitProbe 等待一个在途探测的结果，窗口受 remaining 与调用方 ctx 双重约束。
func (c *Conn) waitProbe(ctx context.Context, call *probeCall, remaining time.Duration) queueProbe {
	pctx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	select {
	case <-call.done:
		return call.take()
	case <-pctx.Done():
		return queueProbe{err: probeTimeoutError{cause: pctx.Err()}}
	}
}

// probe 取单个队列名的探测实现（生产为真实现，测试可注入桩）。
func (c *Conn) probe(name string) queueProbe {
	if c.probeFn != nil {
		return c.probeFn(name)
	}
	return c.passiveCount(name)
}

// passiveCount 阻塞执行一次被动声明（由 probeQueue 限时）。
func (c *Conn) passiveCount(name string) queueProbe {
	ch, err := c.Channel()
	if err != nil {
		return queueProbe{err: err}
	}
	q, err := ch.QueueDeclarePassive(name, true, false, false, false, nil)
	if err != nil {
		var amqpErr *amqp.Error
		if errors.As(err, &amqpErr) && amqpErr.Code == amqp.NotFound {
			// 404 时 broker 已连 channel 一起关掉，无需再 Close
			return queueProbe{missing: true}
		}
		return queueProbe{err: err}
	}
	_ = ch.Close()
	return queueProbe{ready: q.Messages, consumers: q.Consumers}
}

// Close 关闭连接（幂等）。
func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closed)
		c.mu.RLock()
		conn := c.conn
		c.mu.RUnlock()
		if conn != nil && !conn.IsClosed() {
			err = conn.Close()
		}
	})
	return err
}
