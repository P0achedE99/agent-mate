// Package paginate 解析与校验分页参数。
package paginate

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

const (
	DefaultPage     = 1
	DefaultPageSize = 20
	MaxPageSize     = 100
	// MaxPage 是页码上限：巨大的页码会让 (page-1)*pageSize 溢出成负数
	// 直接打进 SQL OFFSET。一百万页 × 100 条已远超任何业务表的数据量。
	MaxPage = 1_000_000
)

// Params 是校验后的分页参数，Offset 供 SQL LIMIT/OFFSET 使用。
type Params struct {
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
	Offset   int `json:"-"`
}

// FromQuery 从查询串解析 page 与 page_size，非法值返回业务错误。
func FromQuery(c *gin.Context) (Params, error) {
	page := DefaultPage
	pageSize := DefaultPageSize

	if raw := c.Query("page"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			return Params{}, errs.ErrInvalidParams.WithDetail("page 必须是不小于 1 的整数")
		}
		if v > MaxPage {
			return Params{}, errs.ErrInvalidParams.WithDetail("page 超出上限")
		}
		page = v
	}
	if raw := c.Query("page_size"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			return Params{}, errs.ErrInvalidParams.WithDetail("page_size 必须是不小于 1 的整数")
		}
		pageSize = v
		if pageSize > MaxPageSize {
			return Params{}, errs.ErrInvalidParams.WithDetail("page_size 不能超过 100")
		}
	}
	return Params{Page: page, PageSize: pageSize, Offset: (page - 1) * pageSize}, nil
}
