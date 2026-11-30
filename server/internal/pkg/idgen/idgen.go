// Package idgen 统一生成业务实体 ID：字符串形式的 UUID v7。
// v7 带毫秒级时间前缀，作为主键时对 B 树索引友好（插入近似有序）。
package idgen

import "github.com/google/uuid"

// NewID 生成一个新的 UUID v7 字符串。生成失败时退回随机 v4
// （v7 依赖系统时间源，失败概率极低，但 ID 唯一性不能妥协）。
func NewID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}
