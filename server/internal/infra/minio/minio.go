// Package minio 封装 MinIO 客户端：建连、启动时确保桶存在、健康检查。
package miniox

import (
	"context"
	"fmt"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
)

// New 建立 MinIO 客户端并探活。
// 探活只检查配置里的那个桶（HeadBucket），不列举所有桶：生产给本服务的是
// 只授权单个桶的专用 MinIO 用户，没有 s3:ListAllMyBuckets 全局权限，
// 按桶探测才能通过。桶不存在时 BucketExists 返回 (false, nil)——连通性
// 没问题，建不建桶交给 EnsureBucket 处理。
func New(cfg config.OSSConfig, logger zerolog.Logger) (*minio.Client, error) {
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.UseSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("MinIO 客户端构造失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.BucketExists(ctx, cfg.Bucket); err != nil {
		return nil, fmt.Errorf("MinIO 连接失败（检查桶 %s）: %w", cfg.Bucket, err)
	}
	return client, nil
}

// EnsureBucket 启动时检查桶存在，不存在就创建（私有读写）。
// 生产密钥通常只授权已建好的桶、没有建桶权限：无权创建时报错直接指路
// 管理员建桶，错误信息只带桶名，不带任何密钥信息。
func EnsureBucket(ctx context.Context, client *minio.Client, bucket string, logger zerolog.Logger) error {
	exists, err := client.BucketExists(ctx, bucket)
	if err != nil {
		return fmt.Errorf("检查桶 %s 失败: %w", bucket, err)
	}
	if exists {
		return nil
	}
	if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
		if minio.ToErrorResponse(err).Code == minio.AccessDenied {
			return fmt.Errorf("桶 %s 不存在，且当前密钥无权创建，请先用管理员建桶", bucket)
		}
		return fmt.Errorf("创建桶 %s 失败: %w", bucket, err)
	}
	logger.Info().Msgf("MinIO 桶 %s 不存在，已创建（私有）", bucket)
	return nil
}

// HealthCheck 检查目标桶可达，2 秒超时。
func HealthCheck(ctx context.Context, client *minio.Client, bucket string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := client.BucketExists(ctx, bucket); err != nil {
		return fmt.Errorf("MinIO 健康检查失败: %w", err)
	}
	return nil
}
