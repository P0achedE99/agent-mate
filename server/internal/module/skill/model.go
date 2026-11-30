// Package skill 提供技能包模块（规划书「技能包」）：用户用 Markdown 写一份
// 说明（如某设备的配置步骤、某流程的操作手册），作为「技能包」挂到自建
// 智能体上。对话里的问题命中触发词时由会话模块直接注入正文；否则只给模型
// 一个紧凑索引，模型需要细节时经隐式工具 skill_read 读取。表结构见迁移
// 000057_skills（skills 与 agent_skills）。
//
// 本模块只拥有 skills 与 agent_skills 两张表；智能体归属校验经窄接口
// （AgentOwnership，实现由装配层适配 agents 模块），元数据自动生成经
// ChatGateway（实现由装配层适配渠道模块并挂用量记录），不直接访问对方 repo。
package skill

import (
	"database/sql/driver"
	"net/http"
	"time"

	"github.com/lib/pq"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务约束（任务简报的接口规格）。
const (
	maxNameRunes        = 60    // 名称上限（按字符数，即 rune 数）
	maxDescriptionRunes = 200   // 描述上限
	maxContentRunes     = 20000 // 正文上限（Markdown）
	maxTriggers         = 20    // 每个技能包的触发词个数上限
	maxTriggerRunes     = 30    // 单个触发词的字数上限
	maxQueryRunes       = 100   // 列表关键词上限（与 note 模块同一量级）
	// maxSkillsPerUser 是每用户技能包总数上限：正文可达 2 万字，无上限的
	// 创建会让单用户数据量失控；200 个远超正常用法。
	maxSkillsPerUser = 200
	// maxMountPerAgent 是单个智能体的挂载上限（契约：PUT skill_ids 最多 20 个）。
	maxMountPerAgent = 20
)

// 业务错误：151xx 号段（本模块专用，全仓与契约均未占用）。资源不存在与
// 越权统一走通用 404（不区分原因、不泄露存在性）。
var (
	// ErrInvalidSkill 参数不合法（422）：名称/正文缺失或超长、触发词个数
	// 超限或空白或超长、描述超长等。
	ErrInvalidSkill = errs.New(15100, http.StatusUnprocessableEntity, "请求参数不合法")
	// ErrSkillLimit 技能包数量达到每用户上限（422）。
	ErrSkillLimit = errs.New(15101, http.StatusUnprocessableEntity,
		"技能包数量已达上限（200 个），请先删除一些再试")
	// ErrMountLimit 挂载数量超过智能体上限（422）。
	ErrMountLimit = errs.New(15102, http.StatusUnprocessableEntity,
		"一个智能体最多挂载 20 个技能包")
	// ErrMountDisabled 试图挂载已停用的技能包（422）；响应时带上技能包名。
	ErrMountDisabled = errs.New(15103, http.StatusUnprocessableEntity,
		"已停用的技能包不能挂载，请先启用后再挂")
	// ErrNameDup 同一用户下已有同名技能包（大小写不敏感，422）。
	ErrNameDup = errs.New(15104, http.StatusUnprocessableEntity, "已有同名技能包")
)

// Skill 对应迁移 000057 的 skills 表。主键由应用层生成（uuid v7）；
// triggers 列是 text[]，经 TriggerList 做数组字面量与参数的互转。
type Skill struct {
	ID                string      `gorm:"column:id"`
	UserID            string      `gorm:"column:user_id"`
	Name              string      `gorm:"column:name"`
	Description       string      `gorm:"column:description"`
	Content           string      `gorm:"column:content"`
	Triggers          TriggerList `gorm:"column:triggers;type:text[]"`
	Enabled           bool        `gorm:"column:enabled"`
	MetadataGenerated bool        `gorm:"column:metadata_generated"`
	CreatedAt         time.Time   `gorm:"column:created_at"`
	UpdatedAt         time.Time   `gorm:"column:updated_at"`
}

// TableName 供 GORM 定位表。
func (Skill) TableName() string { return "skills" }

// AgentMount 对应 agent_skills 关联表的一行（复合主键 agent_id + skill_id）。
type AgentMount struct {
	AgentID   string    `gorm:"column:agent_id"`
	SkillID   string    `gorm:"column:skill_id"`
	Position  int       `gorm:"column:position"`
	MountedAt time.Time `gorm:"column:mounted_at"`
}

// TableName 供 GORM 定位表。
func (AgentMount) TableName() string { return "agent_skills" }

// TriggerList 是 triggers 列（text[]）的值类型：数组字面量的转义与解析复用
// lib/pq 的 StringArray（触发词里可能出现逗号、引号等字符）。GORM 的字段
// 解析器只认带显式 driver.Valuer / sql.Scanner 的具名类型，所以要在这里
// 包一层具名类型，不能直接用别名。
type TriggerList []string

// Value 实现 driver.Valuer：按 PostgreSQL 数组字面量编码。
func (t TriggerList) Value() (driver.Value, error) {
	return pq.StringArray(t).Value()
}

// Scan 实现 sql.Scanner：解析 PostgreSQL 数组字面量；NULL 按空数组处理
// （列有 NOT NULL DEFAULT '{}'，正常路径不会遇到）。
func (t *TriggerList) Scan(v any) error {
	var a pq.StringArray
	if err := a.Scan(v); err != nil {
		return err
	}
	*t = TriggerList(a)
	return nil
}

// SkillDTO 是对外数据对象，字段与契约 Skill schema 一致。triggers 恒为
// 非 null 数组；metadata_generated 为 false 表示创建时元数据走了回退，
// 提示用户自行补全。
type SkillDTO struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	Content           string    `json:"content"`
	Triggers          []string  `json:"triggers"`
	Enabled           bool      `json:"enabled"`
	MetadataGenerated bool      `json:"metadata_generated"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// CreateRequest 是 POST /skills 的请求体：name 与 content 必填；
// description / triggers 缺省时由服务端用对话模型生成一次（失败回退为
// 「描述取正文首段、触发词为空」）。长度类校验在 service 做（去首尾空白
// 后再判空判长，binding 的 min 挡不住纯空白）。
type CreateRequest struct {
	Name        string   `json:"name" binding:"required,max=60"`
	Content     string   `json:"content" binding:"required,max=20000"`
	Description *string  `json:"description"`
	Triggers    []string `json:"triggers"`
}

// UpdateRequest 是 PUT /skills/{id} 的请求体（整份更新）：name 与 content
// 必填；description / triggers / enabled 未出现时保持原值（元数据是自动
// 生成的，用户只想改正文时不必被迫重填它们；要清空就传空数组）。
type UpdateRequest struct {
	Name        string    `json:"name" binding:"required,max=60"`
	Content     string    `json:"content" binding:"required,max=20000"`
	Description *string   `json:"description"`
	Triggers    *[]string `json:"triggers"`
	Enabled     *bool     `json:"enabled"`
}

// ListFilter 是 GET /skills 的过滤条件：Q 按名称与描述模糊匹配。
type ListFilter struct {
	Q string
}

// MountRequest 是 GET / PUT /agents/{agentId}/skills 的数据形状：挂载清单
// 即 skill_ids 数组（整体替换语义）。
type MountRequest struct {
	SkillIDs []string `json:"skill_ids"`
}

// SkillRef 是挂载技能包的摘要（给会话模块组装紧凑索引用，不含正文；
// 跨模块经窄接口透传，本包不导入会话模块的类型）。
type SkillRef struct {
	Name        string
	Description string
	Triggers    []string
}

// SkillContent 是一条命中技能包的名称与正文（触发词命中注入与 skill_read
// 工具共用；跨模块经窄接口透传）。
type SkillContent struct {
	Name    string
	Content string
}

// toDTO 单条换算：triggers 恒为非 null 数组。
func toDTO(s *Skill) *SkillDTO {
	triggers := s.Triggers
	if triggers == nil {
		triggers = TriggerList{}
	}
	return &SkillDTO{
		ID:                s.ID,
		Name:              s.Name,
		Description:       s.Description,
		Content:           s.Content,
		Triggers:          []string(triggers),
		Enabled:           s.Enabled,
		MetadataGenerated: s.MetadataGenerated,
		CreatedAt:         s.CreatedAt,
		UpdatedAt:         s.UpdatedAt,
	}
}

// isUUID 判断字符串是否是合法的 UUID（ID 形状校验：不合法的 ID 与不存在
// 的资源同一响应，不泄露存在性）。
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}
