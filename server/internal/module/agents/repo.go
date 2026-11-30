package agents

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
// 内置智能体不经过这里，由服务层直接从预设表返回。
type store interface {
	Create(ctx context.Context, a *Agent) error
	GetByID(ctx context.Context, userID, id string) (*Agent, error)
	GetByIDAny(ctx context.Context, id string) (*Agent, error)
	Save(ctx context.Context, a *Agent) error
	Delete(ctx context.Context, userID, id string) (bool, error)
	List(ctx context.Context, userID string, offset, limit int) ([]Agent, int64, error)
	// CountByProvider 统计模型配置引用某渠道的自建智能体数量。
	CountByProvider(ctx context.Context, userID, providerID string) (int64, error)
	// AvatarFileInUse 判断文件是否被该用户的自建智能体用作头像。
	AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error)
	// CountKBMounts 统计 knowledge_base_ids 里含指定知识库的智能体数量
	// （跨用户，知识库删除保护用）。
	CountKBMounts(ctx context.Context, knowledgeBaseID string) (int64, error)
	// UnmountKB 把指定知识库从全部挂载它的智能体上移除（跨用户），
	// 返回受影响的智能体数（知识库级联删除用）。
	UnmountKB(ctx context.Context, knowledgeBaseID string) (int64, error)
	// CountToolRefs 统计该用户 enabled_tools 里含指定自定义工具引用的
	// 智能体数量（工具删除保护用）。
	CountToolRefs(ctx context.Context, userID, toolRef string) (int64, error)
	// UnreferenceTool 把指定自定义工具引用从该用户全部智能体的启用清单里
	// 移除，返回受影响的智能体数（工具级联删除用）。
	UnreferenceTool(ctx context.Context, userID, toolRef string) (int64, error)
	// UnreferenceMcp 把以指定前缀开头的 MCP 工具引用（mcp:<服务器ID>:<工具名>，
	// 工具名可变所以按前缀匹配）从该用户全部智能体的启用清单里原子移除，
	// 返回受影响的智能体数（MCP 服务器级联删除用）。
	UnreferenceMcp(ctx context.Context, userID, prefix string) (int64, error)
	// ListMemoryDisabledIDs 返回关闭了记忆的自建智能体 ID 集合（对话模块
	// 领取待抽取会话时排除用）。
	ListMemoryDisabledIDs(ctx context.Context) ([]string, error)
}

// Repo 是 agents 表的数据访问层，仅供本模块使用。
type Repo struct {
	db *gorm.DB
}

// NewRepo 构造仓储。
func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// Create 插入一条智能体记录（ID 由应用层生成）。
func (r *Repo) Create(ctx context.Context, a *Agent) error {
	if a.ID == "" {
		a.ID = idgen.NewID()
	}
	return r.db.WithContext(ctx).Create(a).Error
}

// GetByID 取当前用户的指定智能体；不存在返回 (nil, nil)。
func (r *Repo) GetByID(ctx context.Context, userID, id string) (*Agent, error) {
	var a Agent
	err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		First(&a).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &a, nil
}

// GetByIDAny 只按 ID 取智能体（不做归属过滤）。仅供跨模块的摘要展示
// （Brief：ID、名称、头像）使用，返回的信息不含敏感内容；完整读取
// 一律走带归属校验的 GetByID。
func (r *Repo) GetByIDAny(ctx context.Context, id string) (*Agent, error) {
	var a Agent
	err := r.db.WithContext(ctx).
		Where("id = ?", id).
		First(&a).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &a, nil
}

// Save 全量更新一条智能体（先查后改的场景），并刷新 updated_at。
func (r *Repo) Save(ctx context.Context, a *Agent) error {
	return r.db.WithContext(ctx).Model(&Agent{}).
		Where("id = ? AND user_id = ?", a.ID, a.UserID).
		Updates(map[string]any{
			"name":                a.Name,
			"description":         a.Description,
			"avatar_file_id":      a.AvatarFileID,
			"system_prompt":       a.SystemPrompt,
			"model_config":        a.ModelConfig,
			"greeting":            a.Greeting,
			"suggested_questions": a.SuggestedQuestions,
			"enabled_tools":       a.EnabledTools,
			"knowledge_base_ids":  a.KnowledgeBaseIDs,
			"memory_enabled":      a.MemoryEnabled,
			"memory_scope":        memoryScopeOrDefault(a.MemoryScope),
			"allow_subagent":      a.AllowSubagent,
			// tone 是 *string：nil 写 NULL（跟随用户偏好），与 avatar_file_id 同一做法
			"tone":        a.Tone,
			"tone_custom": a.ToneCustom,
			// theme_color 同理：nil 写 NULL（未设置头像或提取失败），取值恒
			// 在迁移 000062 的 CHECK 内（服务层保证）
			"theme_color": a.ThemeColor,
			"updated_at":  time.Now().UTC(),
		}).Error
}

// Delete 删除当前用户的指定智能体，返回是否删除了行。
func (r *Repo) Delete(ctx context.Context, userID, id string) (bool, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Agent{})
	return res.RowsAffected > 0, res.Error
}

// List 按创建时间倒序分页返回用户自建智能体，附总数（契约：按创建时间倒序）。
func (r *Repo) List(ctx context.Context, userID string, offset, limit int) ([]Agent, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("user_id = ?", userID).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []Agent
	err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at DESC, id DESC").
		Offset(offset).Limit(limit).
		Find(&out).Error
	return out, total, err
}

// Search 全局搜索：当前用户自建的智能体里按名称或描述模糊匹配（ILIKE，
// 不建索引——pg_trgm 未装且扩展只能在初始化迁移里建），按 updated_at
// 降序最多返回 limit 条。内置智能体不落库，由服务层在内存里另行匹配。
func (r *Repo) Search(ctx context.Context, userID, q string, limit int) ([]Agent, error) {
	var out []Agent
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND (name ILIKE ? OR description ILIKE ?)", userID, escapeLike(q), escapeLike(q)).
		Order("updated_at DESC, id DESC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// escapeLike 转义 ILIKE 模式里的通配符与转义符，防止用户输入 % _ \ 全表扫。
func escapeLike(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}

// CountByProvider 统计模型配置引用某渠道的自建智能体数量（删除渠道前的
// 引用检查用）。model_config 是 jsonb，取 provider_id 字段比较；条件带
// user_id 收窄范围。内置智能体不落库，天然不在统计内。
func (r *Repo) CountByProvider(ctx context.Context, userID, providerID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("user_id = ? AND model_config->>'provider_id' = ?", userID, providerID).
		Count(&n).Error
	return n, err
}

// AvatarFileInUse 判断文件是否被该用户的自建智能体用作头像（删除文件前的
// 引用检查用）。条件带 user_id 收窄范围。
func (r *Repo) AvatarFileInUse(ctx context.Context, userID, fileID string) (bool, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("user_id = ? AND avatar_file_id = ?", userID, fileID).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

// CountKBMounts 统计 knowledge_base_ids（jsonb 字符串数组）里含指定知识库
// 的智能体数量。不做 user_id 过滤：共享库可以被任何用户挂载，删除保护与
// 级联取消挂载必须覆盖全部挂载者，否则别人的智能体里会留下悬空引用。
// 内置智能体不落库，天然不在统计内。
func (r *Repo) CountKBMounts(ctx context.Context, knowledgeBaseID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("knowledge_base_ids @> to_jsonb(?::text)", knowledgeBaseID).
		Count(&n).Error
	return n, err
}

// UnmountKB 把指定知识库从全部挂载它的智能体上移除（跨用户），返回受影响
// 的智能体数。一条 SQL 完成：先过滤掉目标元素再聚合回写，数组被清空时
// COALESCE 补成空数组（jsonb_agg 对空输入返回 NULL）。
func (r *Repo) UnmountKB(ctx context.Context, knowledgeBaseID string) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE agents SET
			knowledge_base_ids = COALESCE((
				SELECT jsonb_agg(e) FROM jsonb_array_elements(knowledge_base_ids) e
				WHERE e <> to_jsonb(?::text)), '[]'::jsonb),
			updated_at = now()
		WHERE knowledge_base_ids @> to_jsonb(?::text)`, knowledgeBaseID, knowledgeBaseID)
	return res.RowsAffected, res.Error
}

// CountToolRefs 统计该用户 enabled_tools（jsonb 字符串数组）里含指定
// 自定义工具引用（custom:<工具ID>）的智能体数量。工具与智能体都归属
// 同一用户，条件带 user_id 收窄范围。
func (r *Repo) CountToolRefs(ctx context.Context, userID, toolRef string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("user_id = ? AND enabled_tools @> to_jsonb(?::text)", userID, toolRef).
		Count(&n).Error
	return n, err
}

// UnreferenceTool 把指定自定义工具引用从该用户全部智能体的启用清单里移除，
// 返回受影响的智能体数（级联删除工具用）。
func (r *Repo) UnreferenceTool(ctx context.Context, userID, toolRef string) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE agents SET
			enabled_tools = COALESCE((
				SELECT jsonb_agg(e) FROM jsonb_array_elements(enabled_tools) e
				WHERE e <> to_jsonb(?::text)), '[]'::jsonb),
			updated_at = now()
		WHERE user_id = ? AND enabled_tools @> to_jsonb(?::text)`,
		toolRef, userID, toolRef)
	return res.RowsAffected, res.Error
}

// UnreferenceMcp 把以 prefix（mcp:<服务器ID>:）开头的引用从该用户全部智能体
// 的启用清单里移除，返回受影响的智能体数。一条 SQL 原子完成（与
// UnreferenceTool 同构）：引用是 jsonb 字符串数组，按 starts_with 前缀匹配
// ——工具名随每次发现变化，不能整串比对。prefix 只由「mcp:」、UUID 与冒号
// 组成，starts_with 不做模式展开，没有注入面。
func (r *Repo) UnreferenceMcp(ctx context.Context, userID, prefix string) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE agents SET
			enabled_tools = COALESCE((
				SELECT jsonb_agg(e) FROM jsonb_array_elements(enabled_tools) e
				WHERE NOT starts_with(e #>> '{}', ?)), '[]'::jsonb),
			updated_at = now()
		WHERE user_id = ? AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(enabled_tools) e
			WHERE starts_with(e #>> '{}', ?))`,
		prefix, userID, prefix)
	return res.RowsAffected, res.Error
}

// ListMemoryDisabledIDs 返回关闭了记忆（memory_enabled=false）的自建智能体
// ID。内置智能体不落库且恒为开启，不在结果里。
func (r *Repo) ListMemoryDisabledIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("memory_enabled = FALSE").Pluck("id", &ids).Error
	return ids, err
}

// themeStore 是主题色回填与头像落库需要的最小数据访问（*Repo 实现），
// 独立于 store：现有单测的假实现不必跟着补方法（服务层经类型断言取用，
// 未实现时跳过回填与回调落头像）。
type themeStore interface {
	// ListMissingThemeColors 列出「有头像但 theme_color 为空」的全部自建
	// 智能体（跨用户，启动引导的存量补算用）。谓词幂等：补算成功写入
	// theme_color 后不会再被列出。
	ListMissingThemeColors(ctx context.Context) ([]Agent, error)
	// UpdateThemeColor 只更新一行的主题色（含置空），跨用户按 ID 定位
	//（回填路径已从库行带出归属，无需再过滤），返回是否命中。刻意不刷新
	// updated_at：回填是数据修补，不是内容变更，不该把存量智能体顶到全局
	// 搜索与列表的时间排序最前面。
	UpdateThemeColor(ctx context.Context, agentID string, theme *string) (bool, error)
	// SetAvatar 只更新一行的头像与主题色（回调落头像用）：条件带归属过滤，
	// 返回是否命中（0 行 = 智能体已删或不属于任务归属人，调用方不再发事件）。
	// 刻意不用全行 Save：回调前后有多次对象存储往返，全行写回会把用户在这
	// 窗口里改的其他字段静默回滚。
	SetAvatar(ctx context.Context, userID, agentID, fileID string, theme *string) (bool, error)
}

// ListMissingThemeColors 实现 themeStore。
func (r *Repo) ListMissingThemeColors(ctx context.Context) ([]Agent, error) {
	var out []Agent
	err := r.db.WithContext(ctx).
		Where("avatar_file_id IS NOT NULL AND theme_color IS NULL").
		Order("created_at ASC").
		Find(&out).Error
	return out, err
}

// UpdateThemeColor 实现 themeStore（不刷新 updated_at，见接口注释）。
// 用 UpdateColumn 而不是 Updates：GORM 的 Updates 会自动追写 UpdatedAt，
// 只有 UpdateColumn 绕开自动时间戳。
func (r *Repo) UpdateThemeColor(ctx context.Context, agentID string, theme *string) (bool, error) {
	q := r.db.WithContext(ctx).Model(&Agent{}).
		Where("id = ?", agentID).
		UpdateColumn("theme_color", theme)
	return q.RowsAffected > 0, q.Error
}

// SetAvatar 实现 themeStore。
func (r *Repo) SetAvatar(ctx context.Context, userID, agentID, fileID string, theme *string) (bool, error) {
	q := r.db.WithContext(ctx).Model(&Agent{}).
		Where("id = ? AND user_id = ?", agentID, userID).
		Updates(map[string]any{
			"avatar_file_id": fileID,
			"theme_color":    theme,
			"updated_at":     time.Now().UTC(),
		})
	return q.RowsAffected > 0, q.Error
}

var _ themeStore = (*Repo)(nil)

// ListAvatarFileIDs 实现 avatarRefStore（接口声明见 avatar_retire.go）：
// 单列普路查询，内置智能体不落库、天然不在结果里。
func (r *Repo) ListAvatarFileIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&Agent{}).
		Where("avatar_file_id IS NOT NULL").
		Pluck("avatar_file_id", &ids).Error
	return ids, err
}

var _ avatarRefStore = (*Repo)(nil)

// ensure Repo 实现 store 接口（编译期检查）。
var _ store = (*Repo)(nil)
