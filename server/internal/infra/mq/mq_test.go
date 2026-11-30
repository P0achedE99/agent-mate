package mqx

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// 契约要求的八个业务队列，一个都不能少。
var expectedQueues = []string{
	"agentmate.title",
	"agentmate.ingest",
	"agentmate.automation.run", // 自动化运行（定时/入站触发/手动）
	"agentmate.agenttask",
	"agentmate.memory",
	"agentmate.summary",            // 长对话滚动摘要
	"agentmate.attachment.summary", // 大文档附件摘要（对话文件问答 G2）
	"agentmate.account.purge",      // 账号注销的后台清理
}

func TestTopologyCoversContractQueues(t *testing.T) {
	got := make(map[string]bool, len(queues))
	for _, q := range queues {
		if !strings.HasPrefix(q, QueuePrefix) {
			t.Fatalf("队列 %s 必须以 %s 开头", q, QueuePrefix)
		}
		got[q] = true
	}
	for _, want := range expectedQueues {
		if !got[want] {
			t.Fatalf("拓扑缺少契约队列 %s", want)
		}
	}
	if len(queues) != len(expectedQueues) {
		t.Fatalf("业务队列应为 %d 个，实际 %d 个", len(expectedQueues), len(queues))
	}
}

func TestQueueNameHelpers(t *testing.T) {
	const q = "agentmate.title"
	if DeadLetterQueueName(q) != "agentmate.title.dlq" {
		t.Fatalf("死信队列名不对: %s", DeadLetterQueueName(q))
	}
	if retryQueueName(q) != "agentmate.title.retry" {
		t.Fatalf("重试队列名不对: %s", retryQueueName(q))
	}
	if deadLetterExchangeName(q) != "agentmate.title.dlx" {
		t.Fatalf("死信交换机名不对: %s", deadLetterExchangeName(q))
	}
}

// 拓扑声明的参数表必须按约定生成，防止有人改坏重试链路。
func TestTopologyArguments(t *testing.T) {
	if retryDelay <= 0 {
		t.Fatal("重试延迟必须为正")
	}
	// 主队列的死信交换机与重试队列的 TTL 由 DeclareTopology 使用，
	// 这里校验换算：TTL 以毫秒写进队列参数
	if ms := int32(retryDelay / time.Millisecond); ms <= 0 {
		t.Fatalf("TTL 毫秒换算不对: %d", ms)
	}
}

// 集成测试：需要真实 RabbitMQ（开发依赖栈）。设置环境变量才执行，例如：
//
//	AGENTMATE_TEST_AMQP_URL='amqp://user:pass@127.0.0.1:5674/agentmate' go test ./internal/infra/mq -run TestRealBroker
//
// 用途：验证拓扑可在真实 broker 上声明齐全，发布能被消费。
func TestRealBroker(t *testing.T) {
	raw := os.Getenv("AGENTMATE_TEST_AMQP_URL")
	if raw == "" {
		t.Skip("未设置 AGENTMATE_TEST_AMQP_URL，跳过 RabbitMQ 集成测试")
	}
	cfg, err := configFromURL(raw)
	if err != nil {
		t.Fatalf("解析 AMQP URL 失败: %v", err)
	}
	conn, err := New(cfg, zerolog.Nop())
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()

	// 拓扑声明 + 幂等重跑
	if err := conn.DeclareTopology(); err != nil {
		t.Fatalf("声明拓扑失败: %v", err)
	}
	if err := conn.DeclareTopology(); err != nil {
		t.Fatalf("重复声明拓扑应幂等: %v", err)
	}

	// 三个系列（主队列/死信/重试）都必须存在
	ch, err := conn.Channel()
	if err != nil {
		t.Fatalf("取 channel 失败: %v", err)
	}
	defer ch.Close()
	for _, q := range queues {
		for _, name := range []string{q, DeadLetterQueueName(q), retryQueueName(q)} {
			if _, err := ch.QueueDeclarePassive(name, true, false, false, false, nil); err != nil {
				t.Fatalf("队列 %s 应已声明: %v", name, err)
			}
		}
	}

	// 发布 → 消费闭环
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target := queues[0]
	if err := conn.Publish(ctx, target, []byte(`{"probe":true}`)); err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	deliveries, err := ch.Consume(target, "", false, false, false, false, nil)
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	select {
	case d := <-deliveries:
		if string(d.Body) != `{"probe":true}` {
			t.Fatalf("消息体不对: %s", d.Body)
		}
		_ = d.Ack(false)
	case <-time.After(5 * time.Second):
		t.Fatal("5 秒内未收到发布的消息")
	}
}

// configFromURL 把 amqp://user:pass@host:port/vhost 拆成配置结构。
func configFromURL(raw string) (config.RabbitMQConfig, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return config.RabbitMQConfig{}, err
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return config.RabbitMQConfig{}, err
	}
	var pass string
	if u.User != nil {
		pass, _ = u.User.Password()
	}
	vhost := strings.TrimPrefix(u.Path, "/")
	return config.RabbitMQConfig{
		Host:     u.Hostname(),
		Port:     port,
		User:     u.User.Username(),
		Password: pass,
		VHost:    vhost,
	}, nil
}

// 发布确认：发布到不存在的队列时消息被 mandatory 退回（basic.return），
// Publish 返回错误而不是静默丢失（真实 broker）。
func TestRealBrokerPublishConfirmFailure(t *testing.T) {
	raw := os.Getenv("AGENTMATE_TEST_AMQP_URL")
	if raw == "" {
		t.Skip("未设置 AGENTMATE_TEST_AMQP_URL，跳过 RabbitMQ 集成测试")
	}
	cfg, err := configFromURL(raw)
	if err != nil {
		t.Fatalf("解析 AMQP URL 失败: %v", err)
	}
	conn, err := New(cfg, zerolog.Nop())
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()
	if err := conn.DeclareTopology(); err != nil {
		t.Fatalf("声明拓扑失败: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = conn.Publish(ctx, QueuePrefix+"no-such-queue", []byte(`{"probe":true}`))
	if err == nil {
		t.Fatal("发布到不存在的队列应返回错误（确认失败）")
	}
}

// 连接地址的用户名、口令、vhost 含特殊字符（@ : / % # 等）时必须经
// net/url 转义：不转义会被 URL 解析器当成定界符，连接串被截断或拼进
// 意外的主机与 vhost（与 PostgreSQL DSN 的转义同一动机）。
func TestAMQPEscapesSpecialChars(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.RabbitMQConfig
	}{
		{
			name: "口令含 @ : / %",
			cfg:  config.RabbitMQConfig{Host: "127.0.0.1", Port: 5674, User: "agentmate", Password: `p@ss:wo/rd%1#0`, VHost: "agentmate"},
		},
		{
			name: "用户名含特殊字符",
			cfg:  config.RabbitMQConfig{Host: "127.0.0.1", Port: 5674, User: "user@tenant", Password: "plain", VHost: "agentmate"},
		},
		{
			name: "vhost 含斜杠与空格",
			cfg:  config.RabbitMQConfig{Host: "127.0.0.1", Port: 5674, User: "u", Password: "p", VHost: "my/vhost 1"},
		},
		{
			name: "默认 vhost 根路径",
			cfg:  config.RabbitMQConfig{Host: "127.0.0.1", Port: 5674, User: "u", Password: "p", VHost: "/"},
		},
		{
			name: "IPv6 主机",
			cfg:  config.RabbitMQConfig{Host: "::1", Port: 5674, User: "u", Password: "p", VHost: "agentmate"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &Conn{cfg: tc.cfg, logger: zerolog.Nop()}
			raw := c.amqpURL()
			// 产物必须能被标准 URL 解析器原样解析回去（amqp.Dial 用同一套
			// net/url 规则拆 user-info 与主机）；@ : / 未转义时 Host 与
			// User 的拆解必然错位，下面的字段断言会抓住
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("拼接出的地址应可解析: %v (%s)", err, raw)
			}
			if got := u.Hostname(); got != tc.cfg.Host && got != "["+tc.cfg.Host+"]" {
				t.Fatalf("主机不对: %s (%s)", got, raw)
			}
			if u.Port() != strconv.Itoa(tc.cfg.Port) {
				t.Fatalf("端口不对: %s (%s)", u.Port(), raw)
			}
			if u.User.Username() != tc.cfg.User {
				t.Fatalf("用户名不对: %s (%s)", u.User.Username(), raw)
			}
			if pass, _ := u.User.Password(); pass != tc.cfg.Password {
				t.Fatalf("口令解析回去应对得上: %q != %q (%s)", pass, tc.cfg.Password, raw)
			}
			wantVHost := strings.TrimSuffix(strings.TrimPrefix(tc.cfg.VHost, "/"), "/")
			if got := strings.Trim(u.Path, "/"); got != wantVHost {
				t.Fatalf("vhost 不对: %q != %q (%s)", got, wantVHost, raw)
			}
			// 明文口令不得未经转义直接出现在地址里（@ 定界符会被截断）
			if tc.cfg.Password != "" && strings.Contains(u.String(), tc.cfg.User+":"+tc.cfg.Password+"@") && strings.ContainsAny(tc.cfg.Password, "@/:%#") {
				t.Fatalf("特殊字符口令应被转义: %s", raw)
			}
		})
	}
}
