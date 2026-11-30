// Package passwordx 提供 Argon2id 密码哈希与校验（规划书第 8 章安全要求）。
// 哈希串自带全部参数与盐，格式: $argon2id$v=19$m=65536,t=2,p=4$<salt-b64>$<hash-b64>。
package passwordx

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// 默认参数：按 OWASP 建议，64 MiB 内存、2 轮、4 并行度。
const (
	saltLen    = 16
	keyLen     = 32
	iterDef    = 2
	memoryKiB  = 64 * 1024
	threadsDef = 4
)

// Verify 接受的哈希串参数边界。哈希串是外部可注入的数据，上界按本包实际
// 使用参数（m=65536, t=2, p=4）留出数倍余量收紧：先前 16 GiB / 2^20 的
// 通用上限过宽，一条恶意构造的合法格式哈希串就能让校验吃掉巨量内存与
// CPU 时间，把 Verify 变成拒绝服务入口。Argon2id 规范要求 memory >= 8*iterations（KiB）。
const (
	minMemoryKiB = 8 * iterDef   // Argon2id 规范下限
	maxMemoryKiB = 8 * memoryKiB // 512 MiB：实际使用值（64 MiB）的 8 倍
	maxIters     = 16            // 实际使用值（2）的 8 倍
	maxThreads   = 16            // 实际使用值（4）的 4 倍
)

// Hash 用 Argon2id 哈希密码，返回自带参数的自校验哈希串。
func Hash(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, uint32(iterDef), memoryKiB, uint8(threadsDef), keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, memoryKiB, iterDef, threadsDef,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// Verify 校验密码是否匹配哈希串。恒定时间比较，防时序侧信道。
func Verify(password, encoded string) (bool, error) {
	// PHC 格式按 $ 拆出 6 段: ["", "argon2id", "v=19", "m=65536,t=2,p=4", "<salt>", "<hash>"]
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("哈希串格式不合法")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return false, errors.New("哈希串版本不合法")
	}
	var memory, iters uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iters, &threads); err != nil {
		return false, errors.New("哈希串参数不合法")
	}
	// 解析出的参数加上下界：哈希串是外部可注入的数据（历史库、手改），
	// 越界值会让 argon2 直接 panic（m=0、t=0）或吃掉海量内存（m 巨大），
	// 把校验接口变成拒绝服务入口。
	switch {
	case memory < minMemoryKiB || memory > maxMemoryKiB:
		return false, errors.New("哈希串内存参数越界")
	case iters < 1 || iters > maxIters:
		return false, errors.New("哈希串迭代参数越界")
	case threads < 1 || threads > maxThreads:
		return false, errors.New("哈希串并行度越界")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, errors.New("盐不合法")
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, errors.New("哈希值不合法")
	}
	got := argon2.IDKey([]byte(password), salt, iters, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
