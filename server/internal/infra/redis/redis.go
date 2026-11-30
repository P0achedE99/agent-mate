// Package redis 封装 go-redis v9 客户端：所有 key 统一加配置前缀。
package redisx

import (
	"context"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// Client 包装 go-redis 客户端，Get/Set 等读写方法自动拼前缀。
type Client struct {
	rdb    *goredis.Client
	prefix string
}

// New 建立连接（Ping 探活）。
func New(cfg config.RedisConfig) (*Client, error) {
	rdb := goredis.NewClient(&goredis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Password: cfg.Password,
		DB:       cfg.DB,
		PoolSize: cfg.PoolSize,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("Redis 连接失败: %w", err)
	}
	return &Client{rdb: rdb, prefix: cfg.KeyPrefix}, nil
}

// Key 给裸 key 拼上统一前缀。业务侧直接操作底层客户端时也必须经此方法。
func (c *Client) Key(k string) string { return c.prefix + k }

// Raw 返回底层客户端（管道、事务、订阅等高级用法）。
// 注意：使用时 key 必须经 Key() 加前缀。
func (c *Client) Raw() *goredis.Client { return c.rdb }

// HealthCheck 检查连通性，2 秒超时。
func (c *Client) HealthCheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := c.rdb.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("Redis ping 失败: %w", err)
	}
	return nil
}

// Close 关闭客户端。
func (c *Client) Close() error { return c.rdb.Close() }
