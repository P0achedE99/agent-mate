package auth

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
)

// 刷新令牌轮换的宽限窗口（服务端部分，对应网站「续期响应丢失后整台设备
// 被下线」的问题）：轮换后，上一枚刷新令牌在 graceWindow 内再来续期视为
// 同一次续期的重试——正常轮换并返回新令牌对，不吊销设备；窗口之外仍按
// 重放处理，吊销设备。
//
// graceMinAge 是重试的最小间隔：并发把同一枚令牌同时提交（双重提交）
// 时，输家的条件更新必然失败且发生在赢家轮换后的极短时间内；只有让宽限
// 重试至少晚于轮换 graceMinAge，才能把「同一请求的并发副本」（按重放处理，
// 见 Refresh）与「响应丢失后的顺序重试」（宽限放行）区分开。
const (
	graceWindow = 30 * time.Second
	graceMinAge = 1 * time.Second
)

// GraceStore 保留每台设备「上一枚刷新令牌」的哈希、被替换（轮换）的时间
// 与发起轮换的客户端指纹。宽限重试必须同指纹（同 IP+UA）才适用——换了一
// 个客户端就按重放处理，防止令牌被窃取后在别处无限续命。实现由装配层
// 注入（Redis 实现，见下）；为 nil 或查询失败时退化为严格的重放检测
// （无宽限），不会引入安全缺口，只是丢了重试体验。
type GraceStore interface {
	// Save 记录设备刚被替换掉的刷新令牌哈希、轮换时间与客户端指纹
	//（记录自带窗口过期）。只在正常轮换路径调用；宽限重试不改写，
	// 保证上一枚令牌在首次轮换的窗口结束后永久失效。
	Save(ctx context.Context, deviceID, prevHash string, rotatedAt time.Time, clientFP string) error
	// Load 取设备上一枚令牌的哈希与轮换时间；没有记录或指纹不匹配
	// 返回 ok=false。
	Load(ctx context.Context, deviceID, clientFP string) (prevHash string, rotatedAt time.Time, ok bool)
}

// redisGraceStore 是 GraceStore 的 Redis 实现。值形如 "<hash>|<unixnano>"，
// TTL 即宽限窗口：窗口过了记录自然消失，无需清理任务。
type redisGraceStore struct{ rdb *redisx.Client }

// newRedisGraceStore 构造 Redis 宽限存取；rdb 为 nil 时返回 nil（无宽限）。
func newRedisGraceStore(rdb *redisx.Client) GraceStore {
	if rdb == nil {
		return nil
	}
	return redisGraceStore{rdb: rdb}
}

func graceRedisKey(rdb *redisx.Client, deviceID string) string {
	return rdb.Key("auth:grace:" + deviceID)
}

// Save 实现 GraceStore。值形如 "<hash>|<fp>|<nano>"。
func (g redisGraceStore) Save(ctx context.Context, deviceID, prevHash string, rotatedAt time.Time, clientFP string) error {
	val := fmt.Sprintf("%s|%s|%d", prevHash, clientFP, rotatedAt.UnixNano())
	return g.rdb.Raw().Set(ctx, graceRedisKey(g.rdb, deviceID), val, graceWindow).Err()
}

// Load 实现 GraceStore。指纹不匹配按无记录处理（换客户端不适用宽限）。
func (g redisGraceStore) Load(ctx context.Context, deviceID, clientFP string) (string, time.Time, bool) {
	val, err := g.rdb.Raw().Get(ctx, graceRedisKey(g.rdb, deviceID)).Result()
	if err != nil || val == "" {
		return "", time.Time{}, false
	}
	hash, rest, ok := strings.Cut(val, "|")
	if !ok {
		return "", time.Time{}, false
	}
	fp, raw, ok := strings.Cut(rest, "|")
	if !ok {
		return "", time.Time{}, false
	}
	nano, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	if clientFP != "" && fp != clientFP {
		return "", time.Time{}, false
	}
	return hash, time.Unix(0, nano), true
}
