// expire.go 是对话文件的 7 天保留期：过期判定、批量保留期查询、清理任务
// （file.expire_media，与孤儿头像清理同轮串跑，见 avatar_expiry.go）与内容流
// 读取。保留期是固定口径（不加配置项）：image、video、audio 用途与对话用的
// document 附件在上传 7 天后不可再访问；知识库引用的 document（MarkPersistent
// 写入 expires_at=NULL）与在用的 avatar 不受保留期约束（被替换的旧头像由
// ScheduleAvatarExpiry 写回保留期，到期同样走这里的清理）。预计过期时刻落库
// 在 expires_at 列（迁移 000069），清理任务每小时一轮、单轮多批推进，先删对象、
// 成功后写 expired_at 标记（删失败下轮重试，删除对象是幂等的）。
package file

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/minio/minio-go/v7"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// MediaRetention 对话媒体保留期：image / video / audio 用途与对话用的
// document 附件在上传 7 天后过期（预计过期时刻 = created_at + MediaRetention）。
const MediaRetention = 7 * 24 * time.Hour

const (
	// expireBatchSize 清理任务单批查询的行数：单批小一点，推进更顺滑。
	expireBatchSize = 500
	// expireTotalCap 清理任务单轮处理的总上限：首次上线积压多时防止单轮
	// 跑满整个超时预算，剩下的下一轮接着清。
	expireTotalCap = 5000
	// expireDeadlineMargin 单轮临近任务超时的余量：少于此时间就停手，
	// 不在超时边缘硬抢（对象删除还有各自的超时预算）。
	expireDeadlineMargin = 30 * time.Second
)

// expiryApplies 判断该行是否受保留期约束：expires_at 非空即受约束
// （写入时按用途决定，document 在 MarkPersistent 后置 NULL 脱离约束）。
func expiryApplies(f *File) bool { return f.ExpiresAt != nil }

// expiresAt 预计过期时刻：取落库列（迁移 000069 起写入时按用途决定），
// 长期保留的行（知识库文档、头像）为 nil（与契约 File.expires_at 同义）。
func (f *File) expiresAt() *time.Time { return f.ExpiresAt }

// expiredByTime 时间口径的过期判定：受保留期约束且已过预计过期时刻即为过期，
// 或清理任务已把对象删掉（expired_at 非空）。清理任务还没跑到（expired_at
// 还是 nil）时同样成立——过期即刻不可访问，不等清理；对象实际删除由清理
// 任务异步完成。
func (f *File) expiredByTime() bool {
	if f.ExpiredAt != nil {
		return true
	}
	if !expiryApplies(f) {
		return false
	}
	return time.Now().UTC().After(*f.ExpiresAt)
}

// ensureAlive 未过期的文件原样返回；已过期返回 410/11309（契约：对话里的
// 图片、视频、语音与文档附件只保留 7 天），data 带文件 ID 与过期标记——客户端
// 把这次失败按「已过期」处理而不是按「加载失败」。Presign、Get 与内容接口
// 统一走这道闸。
func (f *File) ensureAlive() error {
	if f.expiredByTime() {
		return ErrFileExpired.WithData(FileExpiredData{FileID: f.ID, Expired: true})
	}
	return nil
}

// FileExpiry 是批量保留期查询（ExpiryOf）的行。不受访问闸拦截：已过期
// （含被清理）的文件同样返回，供消息列表补齐旧附件快照缺失的 expires_at。
type FileExpiry struct {
	ExpiresAt *time.Time
	ExpiredAt *time.Time
}

// ExpiryOf 批量取本人文件的预计过期时刻与清理标记（user_id 过滤，expires_at
// 为落库列，读时直接带出）。查不到的文件不出现在结果里，调用方保留原值。
func (s *service) ExpiryOf(ctx context.Context, userID string, fileIDs []string) (map[string]FileExpiry, error) {
	if len(fileIDs) == 0 {
		return map[string]FileExpiry{}, nil
	}
	rows, err := s.repo.expiryOf(ctx, userID, fileIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]FileExpiry, len(rows))
	for i := range rows {
		out[rows[i].ID] = FileExpiry{ExpiresAt: rows[i].expiresAt(), ExpiredAt: rows[i].ExpiredAt}
	}
	return out, nil
}

// RunExpireMedia 清理任务体（registry 登记 file.expire_media）：键集分页
// 循环取「已到期但 expired_at 为空」的文件，逐个先删对象、成功后写标记，
// 直到取不满一批、达到单轮总上限或临近任务超时。
//
// 语义约定：
//   - 不经过 Delete 的引用检查——到期清理就是要清被消息引用的文件，
//     Delete 的 409 语义（用户手动删除）不受影响；
//   - 对象删除失败只记警告、跳过该文件继续往后清（键集分页越过它，不挡
//     后面的文件），下一轮重试（每小时一轮）；
//   - RemoveObject 对不存在的对象按成功处理，所以「删成功、写标记前崩溃」
//     的重试是幂等的；
//   - 写标记失败收集起来继续处理，结尾汇总返回（Worker 落 worker_failures），
//     重试仍幂等；
//   - ctx 取消 / 超时立即返回 ctx 错误，让任务正确记为失败。
func (s *service) RunExpireMedia(ctx context.Context) error {
	now := time.Now().UTC()
	err := expireLoop(ctx, expireTotalCap, expireBatchSize, now,
		func(ctx context.Context, limit int, afterCreated time.Time, afterID string) ([]File, error) {
			return s.repo.listExpiredMedia(ctx, limit, afterCreated, afterID, now)
		},
		s.removeObject,
		s.repo.markExpired,
		func(fileID string, err error) {
			s.log.Warn().Err(err).Str("file_id", fileID).
				Msg("到期媒体对象删除失败，本轮跳过，下一轮重试")
		})
	if err != nil {
		if ctx.Err() != nil {
			return err // 取消 / 超时：原样上抛让任务记为失败
		}
		var me markErrors
		if errors.As(err, &me) {
			return errs.ErrInternal.WithDetail(
				fmt.Sprintf("清理任务 %d 个文件写标记失败（下一轮重试）: %v", len(me), err))
		}
		return errs.ErrInternal.WithDetail("清理任务失败: " + err.Error())
	}
	return nil
}

// markErrors 是标记失败的汇总错误（errors.Join 的产物），让外层区分
// 「部分标记失败」与「查询 / 取消失败」。
type markErrors []error

func (me markErrors) Error() string   { return errors.Join(me...).Error() }
func (me markErrors) Unwrap() []error { return me }

// expireLoop 单轮清理的主循环：键集分页（按 created_at, id 前进）逐批处理，
// 删除 / 标记失败都不挡住后面的文件。fetch / remove / mark 是注入点（生产
// 是 repo 与 MinIO 客户端，测试用记录式假实现）。fetch 返回不满一批即视为
// 清空收尾；达到 totalCap 或临近 ctx 超时（expireDeadlineMargin）也停手。
// 返回 markErrors 表示有文件删除成功但标记失败（下一轮幂等重试）；
// ctx 取消时原样返回 ctx 错误。
func expireLoop(
	ctx context.Context,
	totalCap, batchSize int,
	now time.Time,
	fetch func(ctx context.Context, limit int, afterCreated time.Time, afterID string) ([]File, error),
	remove func(ctx context.Context, key string) error,
	mark func(ctx context.Context, id string, now time.Time) error,
	onSkip func(fileID string, err error),
) error {
	var (
		markErrs     markErrors
		processed    int
		cursorTime   time.Time
		cursorID     string
		nearDeadline = func() bool {
			dl, ok := ctx.Deadline()
			return ok && time.Until(dl) < expireDeadlineMargin
		}
	)
	for processed < totalCap {
		if err := ctx.Err(); err != nil {
			return err
		}
		if nearDeadline() {
			if len(markErrs) > 0 {
				return markErrs
			}
			return nil
		}
		limit := batchSize
		if remaining := totalCap - processed; remaining < limit {
			limit = remaining
		}
		rows, err := fetch(ctx, limit, cursorTime, cursorID)
		if err != nil {
			if len(markErrs) > 0 {
				return append(markErrs, err)
			}
			return err
		}
		if len(rows) == 0 {
			break
		}
		for i := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			// 先删后标的顺序是硬约束：标记不可逆，删除可重试，反过来会在
			// 对象还活着时把行标成已清理
			if err := remove(ctx, rows[i].ObjectKey); err != nil {
				onSkip(rows[i].ID, err)
				continue
			}
			if err := mark(ctx, rows[i].ID, now); err != nil {
				markErrs = append(markErrs, err)
				continue
			}
		}
		last := rows[len(rows)-1]
		cursorTime, cursorID = last.CreatedAt, last.ID
		processed += len(rows)
		if len(rows) < limit {
			break
		}
	}
	if len(markErrs) > 0 {
		return markErrs
	}
	return nil
}

// removeObject 删除单个对象，带独立超时：清理任务的 ctx 是整轮共享的，
// 单个对象卡住不该吃掉整轮预算。超时只取消本次删除，不影响任务继续。
func (s *service) removeObject(ctx context.Context, key string) error {
	c, cancel := context.WithTimeout(ctx, removeObjectTimeout)
	defer cancel()
	return s.oss.RemoveObject(c, s.bucket, key, minio.RemoveObjectOptions{})
}

// FileContent 是内容接口的读取句柄：元数据用于响应头，Body 由调用方关闭。
type FileContent struct {
	FileName  string
	MimeType  string
	Purpose   string
	SizeBytes int64
	Body      io.ReadCloser
}

// OpenContent 打开本人文件的内容流（契约 GET /files/{fileId}/content）。
// 过期拦截在 getOwned 里统一完成。先 Stat 对象把「对象已不在」的错误提前
// 到响应头写出之前——过期判定已过但清理刚删掉对象的窄窗口里，按已过期
// 答复（410）而不是把半截响应发给客户端。
func (s *service) OpenContent(ctx context.Context, userID, fileID string) (*FileContent, error) {
	rec, err := s.getOwned(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	stat, err := s.oss.StatObject(ctx, s.bucket, rec.ObjectKey, minio.StatObjectOptions{})
	if err != nil {
		if isNoSuchKey(err) {
			// 对象已不在：只能是过期清理删掉了（元数据行还在），按过期口径答复
			if rec.expiredByTime() {
				return nil, ErrFileExpired.WithData(FileExpiredData{FileID: rec.ID, Expired: true})
			}
			return nil, errs.ErrNotFound
		}
		return nil, errs.ErrInternal.WithDetail("对象状态查询失败: " + err.Error())
	}
	obj, err := s.oss.GetObject(ctx, s.bucket, rec.ObjectKey, minio.GetObjectOptions{})
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("对象读取失败: " + err.Error())
	}
	size := stat.Size
	if size == 0 {
		size = rec.SizeBytes
	}
	return &FileContent{
		FileName:  rec.FileName,
		MimeType:  rec.MimeType,
		Purpose:   rec.Purpose,
		SizeBytes: size,
		Body:      obj,
	}, nil
}

// isNoSuchKey 判断 MinIO 错误是否是对象不存在。
func isNoSuchKey(err error) bool {
	var er minio.ErrorResponse
	if errors.As(err, &er) {
		return er.Code == "NoSuchKey"
	}
	return false
}
