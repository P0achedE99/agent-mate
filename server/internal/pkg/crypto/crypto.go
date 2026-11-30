// Package crypto 提供密钥入库用的 AES-GCM 加解密与随机串生成。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// masterKeyLen 主密钥长度：AES-256 要求 32 字节。
const masterKeyLen = 32

// Codec 持有主密钥派生的 AEAD，用于加密入库的渠道密钥等敏感数据。
type Codec struct {
	aead cipher.AEAD
}

// NewCodec 用 base64 编码的 32 字节主密钥构造 Codec。
func NewCodec(masterKeyBase64 string) (*Codec, error) {
	key, err := base64.StdEncoding.DecodeString(masterKeyBase64)
	if err != nil {
		return nil, fmt.Errorf("加密主密钥不是合法 base64: %w", err)
	}
	if len(key) != masterKeyLen {
		return nil, errors.New("加密主密钥解码后必须为 32 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Codec{aead: aead}, nil
}

// aadPrefix 标记带关联数据（AAD）的 v2 密文格式：v2.<base64(nonce||ct)>。
// 旧格式（无前缀，无 AAD）在记录之间可以被整串调换——AES-GCM 只保证内容
// 完整性，不绑定记录；v2 把记录标识（如渠道 ID）作为 AAD 参与认证，
// 调换即解密失败。
const aadPrefix = "v2."

// EncryptWithAAD 用记录标识作为关联数据加密，输出 "v2."+base64(nonce||ct)。
// 新写入一律用本方法；调用方在解密出旧格式后应重新加密保存（迁移方案见
// 审查报告：Resolve/读取路径解密成功且 IsLegacyFormat 时，用
// EncryptWithAAD(plain, 记录ID) 重加密并回写）。
func (c *Codec) EncryptWithAAD(plaintext, aad string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return aadPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptWithAAD 解密 EncryptWithAAD 的输出。兼容旧格式：无 v2 前缀的
// 密文按无关联数据解密（AAD 恒不匹配，走不来），调用方可用 IsLegacyFormat
// 识别并重新加密。
func (c *Codec) DecryptWithAAD(ciphertext, aad string) (string, error) {
	if IsLegacyFormat(ciphertext) {
		return c.Decrypt(ciphertext)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, aadPrefix))
	if err != nil {
		return "", fmt.Errorf("密文不是合法 base64: %w", err)
	}
	nonce, sealed, err := splitNonce(raw)
	if err != nil {
		return "", err
	}
	plain, err := c.aead.Open(nil, nonce, sealed, []byte(aad))
	if err != nil {
		return "", errors.New("密文解密失败：密钥不匹配、关联数据不符或数据被篡改")
	}
	return string(plain), nil
}

// IsLegacyFormat 判断密文是否为无关联数据的旧格式（调用方据此在读取路径
// 上做懒迁移：解密成功后用 EncryptWithAAD 重新加密回写）。
func IsLegacyFormat(ciphertext string) bool {
	return !strings.HasPrefix(ciphertext, aadPrefix)
}

// Encrypt 加密明文，输出 base64(nonce || ciphertext)。保留旧格式用于兼容
// 既有调用方；新写入建议使用 EncryptWithAAD 绑定记录标识。
func (c *Codec) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt 解密 Encrypt 的输出（旧格式）。
func (c *Codec) Decrypt(ciphertext string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("密文不是合法 base64: %w", err)
	}
	nonce, sealed, err := splitNonce(raw)
	if err != nil {
		return "", err
	}
	plain, err := c.aead.Open(nil, nonce, sealed, nil)
	if err != nil {
		return "", errors.New("密文解密失败：密钥不匹配或数据被篡改")
	}
	return string(plain), nil
}

// splitNonce 把解码后的密文拆成 nonce 与密文本体。
func splitNonce(raw []byte) (nonce, sealed []byte, err error) {
	if len(raw) < nonceMinLen {
		return nil, nil, errors.New("密文过短")
	}
	return raw[:nonceMinLen], raw[nonceMinLen:], nil
}

// nonceMinLen 是 GCM 标准随机 nonce 的长度。
const nonceMinLen = 12

const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// RandomString 生成密码学随机的字母数字串，长度为 n。
func RandomString(n int) (string, error) {
	if n <= 0 {
		return "", errors.New("长度必须为正数")
	}
	out := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for i := range out {
		idx, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		out[i] = alphabet[idx.Int64()]
	}
	return string(out), nil
}

// RandomBytes 生成 n 字节的密码学随机数据并按 base64 编码，用于生成密钥类材料。
func RandomBytesBase64(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}
