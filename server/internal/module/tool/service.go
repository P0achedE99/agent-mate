package tool

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// maxTestConcurrentPerUser 每个用户同时进行的试调上限。
const maxTestConcurrentPerUser = 4

// toolRefPrefix 是智能体 enabled_tools 里自定义工具的引用格式前缀：
// custom:<工具ID>（引用格式由本模块与智能体模块共同约定）。
const toolRefPrefix = "custom:"

// store 抽象数据访问，便于单元测试用假实现替换（不必连数据库）。
type store interface {
	Create(ctx context.Context, t *Tool) error
	GetByID(ctx context.Context, userID, id string) (*Tool, error)
	List(ctx context.Context, userID, q string, offset, limit int) ([]Tool, int64, error)
	Save(ctx context.Context, t *Tool) error
	Delete(ctx context.Context, userID, id string) (bool, error)
	ExistsName(ctx context.Context, userID, name string) (bool, error)
	GetByName(ctx context.Context, userID, name string) (*Tool, error)
}

// ToolReferenceGateway 是本模块向智能体模块声明的能力（窄接口）：删除工具前
// 的引用统计与级联取消启用。实现由装配层注入，本模块不依赖智能体包的具体
// 类型；未注入时（部分单测环境）删除不做引用检查。引用格式 custom:<工具ID>。
type ToolReferenceGateway interface {
	// CountReferences 统计该用户启用了 toolRef（custom:<工具ID>）的智能体数量。
	CountReferences(ctx context.Context, userID, toolRef string) (int64, error)
	// Unreference 把 toolRef 从该用户全部智能体的启用清单里移除，
	// 返回受影响的智能体数量。
	Unreference(ctx context.Context, userID, toolRef string) (int64, error)
}

// Service 是自定义 HTTP 工具的业务逻辑。
type Service struct {
	st      store
	codec   *crypto.Codec
	exec    *Executor
	refs    ToolReferenceGateway // 可为空：nil 时删除工具不做引用检查
	logger  zerolog.Logger
	semMu   sync.Mutex
	testSem map[string]chan struct{} // 每用户试调并发闸（懒创建）
}

// NewService 构造服务。codec 为 nil 时（开发配置未填加密主密钥），涉及密钥
// 加解密的操作返回 errCodecMissing。
func NewService(st store, codec *crypto.Codec, logger zerolog.Logger) *Service {
	return &Service{
		st:      st,
		codec:   codec,
		exec:    NewExecutor(logger),
		logger:  logger.With().Str("module", "tool").Logger(),
		testSem: map[string]chan struct{}{},
	}
}

// SetReferenceGateway 注入智能体引用统计的窄接口实现（装配层调用）。
// 未注入时删除工具跳过引用检查。
func (s *Service) SetReferenceGateway(g ToolReferenceGateway) { s.refs = g }

// CanUse 供智能体模块的引用校验（装配层适配成 agents.ToolAccess）：判断
// 工具存在且属于该用户。只读、不解密密钥，非本人的工具与不存在的工具一律
// false，不区分（避免拿 ID 探测他人工具的存在性）。
func (s *Service) CanUse(ctx context.Context, userID, id string) (bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return false, nil
	}
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return false, errs.ErrInternal.WithDetail("查询工具失败: " + err.Error())
	}
	return t != nil, nil
}

// SetExecutor 注入执行器（测试用；生产走构造函数里的默认执行器）。
func (s *Service) SetExecutor(e *Executor) { s.exec = e }

// ---- 面向 HTTP 的七个操作 ----

// List 返回当前用户的工具分页列表，密钥只有掩码。
func (s *Service) List(ctx context.Context, userID, q string, page, pageSize int) ([]ToolDTO, int64, error) {
	rows, total, err := s.st.List(ctx, userID, q, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询工具列表失败: " + err.Error())
	}
	out := make([]ToolDTO, 0, len(rows))
	for _, t := range rows {
		out = append(out, toDTO(t))
	}
	return out, total, nil
}

// Create 新建工具：校验 → 加密密钥 → 落库。名称在用户内唯一且不与内置重名。
func (s *Service) Create(ctx context.Context, userID string, req ToolCreateRequest) (ToolDTO, error) {
	if err := validateName(req.Name); err != nil {
		return ToolDTO{}, err
	}
	if req.Kind != KindHTTP {
		return ToolDTO{}, errInvalidTool.WithUserMsg("kind 目前只支持 http")
	}
	if err := validateDefinition(&req.Definition); err != nil {
		return ToolDTO{}, err
	}
	if conflict, err := s.st.ExistsName(ctx, userID, req.Name); err != nil {
		return ToolDTO{}, errs.ErrInternal.WithDetail("检查工具名称失败: " + err.Error())
	} else if conflict {
		return ToolDTO{}, errNameConflict
	}

	toolID := idgen.NewID()
	enc, masked, err := s.encryptKey(req.APIKey, toolID)
	if err != nil {
		return ToolDTO{}, err
	}
	now := time.Now().UTC()
	t := Tool{
		ID:          toolID,
		UserID:      userID,
		Name:        req.Name,
		DisplayName: req.DisplayName,
		Description: req.Description,
		Kind:        req.Kind,
		Definition:  req.Definition,
		Sensitive:   req.Sensitive,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if enc != "" {
		t.APIKeyEncrypted = &enc
		t.APIKeyMasked = &masked
	}
	if err := s.st.Create(ctx, &t); err != nil {
		// 并发撞唯一索引已被 Repo 归一成 errNameConflict：原样透传（422/13101）
		if errors.Is(err, errNameConflict) {
			return ToolDTO{}, err
		}
		return ToolDTO{}, errs.ErrInternal.WithDetail("写入工具失败: " + err.Error())
	}
	return toDTO(t), nil
}

// Get 取当前用户的单个工具；不存在或不是本人的都按 404 处理。
func (s *Service) Get(ctx context.Context, userID, id string) (ToolDTO, error) {
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return ToolDTO{}, err
	}
	return toDTO(*t), nil
}

// Update 只更新出现的字段；APIKey 非空即替换密钥。至少出现一项。
func (s *Service) Update(ctx context.Context, userID, id string, req ToolUpdateRequest) (ToolDTO, error) {
	if req.Name == nil && req.DisplayName == nil && req.Description == nil &&
		req.Kind == nil && req.Definition == nil && req.APIKey == "" && req.Sensitive == nil {
		return ToolDTO{}, errInvalidTool.WithUserMsg("至少要提供一个修改字段")
	}
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return ToolDTO{}, err
	}
	if req.Name != nil && *req.Name != t.Name {
		if err := validateName(*req.Name); err != nil {
			return ToolDTO{}, err
		}
		if conflict, err := s.st.ExistsName(ctx, userID, *req.Name); err != nil {
			return ToolDTO{}, errs.ErrInternal.WithDetail("检查工具名称失败: " + err.Error())
		} else if conflict {
			return ToolDTO{}, errNameConflict
		}
		t.Name = *req.Name
	}
	if req.DisplayName != nil {
		if *req.DisplayName == "" || len(*req.DisplayName) > 128 {
			return ToolDTO{}, errInvalidTool.WithUserMsg("display_name 长度必须在 1 到 128 之间")
		}
		t.DisplayName = *req.DisplayName
	}
	if req.Description != nil {
		if len(*req.Description) > 1024 {
			return ToolDTO{}, errInvalidTool.WithUserMsg("description 不能超过 1024 字符")
		}
		t.Description = *req.Description
	}
	if req.Kind != nil {
		if *req.Kind != KindHTTP {
			return ToolDTO{}, errInvalidTool.WithUserMsg("kind 目前只支持 http")
		}
		t.Kind = *req.Kind
	}
	if req.Definition != nil {
		if err := validateDefinition(req.Definition); err != nil {
			return ToolDTO{}, err
		}
		t.Definition = *req.Definition
	}
	if req.Sensitive != nil {
		t.Sensitive = *req.Sensitive
	}
	if req.APIKey != "" {
		enc, masked, encErr := s.encryptKey(req.APIKey, t.ID)
		if encErr != nil {
			return ToolDTO{}, encErr
		}
		t.APIKeyEncrypted = &enc
		t.APIKeyMasked = &masked
	}
	if err := s.st.Save(ctx, t); err != nil {
		return ToolDTO{}, errs.ErrInternal.WithDetail("更新工具失败: " + err.Error())
	}
	return toDTO(*t), nil
}

// Delete 删除工具。cascade=false 且有智能体启用着它时返回 409
// （data.agent_count 是数量）；cascade=true 先把它们取消启用再删。
// 未接线引用网关时不做保护（智能体模块的扩展由汇合任务完成）。
//
// 取舍说明（与知识库删除同一取舍）：「取消启用」落在智能体侧自己的 repo
// （enabled_tools 是 agents 表的 jsonb 列），跨模块事务要求把数据库事务
// 句柄经窄接口透传，破坏「跨模块只调 service 接口」的边界。当前顺序刻意
// 「先取消启用、后删工具」：中途失败留下的中间态是「工具还在、已无人启用」，
// 重试删除即可完成，不会出现指向已删工具的悬空引用。
func (s *Service) Delete(ctx context.Context, userID, id string, cascade bool) error {
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return err
	}
	if s.refs != nil {
		ref := toolRefPrefix + t.ID
		n, err := s.refs.CountReferences(ctx, userID, ref)
		if err != nil {
			return errs.ErrInternal.WithDetail("统计启用工具的智能体数失败: " + err.Error())
		}
		if n > 0 && !cascade {
			return errToolInUse(n)
		}
		if n > 0 {
			if _, err := s.refs.Unreference(ctx, userID, ref); err != nil {
				return errs.ErrInternal.WithDetail("从智能体取消启用工具失败: " + err.Error())
			}
			s.logger.Info().Str("tool_id", t.ID).Int64("agents", n).Msg("级联删除：已从智能体取消启用工具")
		}
	}
	deleted, err := s.st.Delete(ctx, userID, t.ID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除工具失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("工具不存在")
	}
	return nil
}

// Test 试调一次工具：校验参数 → 渲染请求 → 带防护执行 → 返回结果。
// 参数校验失败返回 422；网络与上游失败在结果里（success=false + 中文说明）。
func (s *Service) Test(ctx context.Context, userID, id string, args map[string]any) (*ToolTestResult, error) {
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	key, err := s.decryptKey(t)
	if err != nil {
		return nil, err
	}
	release, ok := s.acquireTestSlot(userID)
	if !ok {
		return nil, errTestBusy
	}
	defer release()
	return s.exec.Execute(ctx, &t.Definition, key, args)
}

// ImportOpenAPI 解析文档产出候选（只解析，不落库）。
func (s *Service) ImportOpenAPI(_ context.Context, document string) ([]ToolCandidate, error) {
	return importOpenAPI(document)
}

// ---- 对话运行时的复用入口（后续任务调用，本切片只提供能力） ----

// ResolvedTool 是解密后的工具执行材料：APIKey 只在内存里传递，
// 调用方不得写日志、不得放进任何响应。
type ResolvedTool struct {
	ID         string
	Name       string
	Definition ToolDefinition
	APIKey     string
}

// ResolveByName 按工具名取当前用户的工具（对话运行时按 enabled_tools 里的
// custom:<工具ID> 解析；工具名入口留给按名调用场景）。
func (s *Service) ResolveByName(ctx context.Context, userID, name string) (*ResolvedTool, error) {
	t, err := s.st.GetByName(ctx, userID, name)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("按名查询工具失败: " + err.Error())
	}
	if t == nil {
		return nil, errs.ErrNotFound.WithDetail("工具不存在")
	}
	key, err := s.decryptKey(t)
	if err != nil {
		return nil, err
	}
	return &ResolvedTool{ID: t.ID, Name: t.Name, Definition: t.Definition, APIKey: key}, nil
}

// ResolveByID 取指定工具的解密执行材料。
func (s *Service) ResolveByID(ctx context.Context, userID, id string) (*ResolvedTool, error) {
	t, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	key, err := s.decryptKey(t)
	if err != nil {
		return nil, err
	}
	return &ResolvedTool{ID: t.ID, Name: t.Name, Definition: t.Definition, APIKey: key}, nil
}

// ExecuteHTTP 执行一个已解析的工具（对话运行时复用；试调走 Test）。
// 参数校验失败返回 422 业务错误；网络与上游失败在结果里。
func (s *Service) ExecuteHTTP(ctx context.Context, rt *ResolvedTool, args map[string]any) (*ToolTestResult, error) {
	if rt == nil {
		return nil, errs.ErrInternal.WithDetail("工具执行材料为空")
	}
	return s.exec.Execute(ctx, &rt.Definition, rt.APIKey, args)
}

// ---- 内部工具 ----

// mustGet 取当前用户的工具，不存在（或不是本人的）返回 404。
// 路径参数先校验 UUID 格式：不合法直接 404，不打到数据库（uuid 列收到
// 非 UUID 值会在数据库层报语法错误，变成 500）。
func (s *Service) mustGet(ctx context.Context, userID, id string) (*Tool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errs.ErrNotFound
	}
	t, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询工具失败: " + err.Error())
	}
	if t == nil {
		return nil, errs.ErrNotFound.WithDetail("工具不存在")
	}
	return t, nil
}

// encryptKey 加密密钥并生成掩码，用带关联数据的加密（AAD=工具 ID），防止
// 密文在记录之间被调换后仍然可解。空密钥（未提供）返回空串。Codec 未配置
// 且提供了密钥时返回明确错误（500）。
func (s *Service) encryptKey(plain, toolID string) (enc, masked string, err error) {
	if plain == "" {
		return "", "", nil
	}
	if s.codec == nil {
		return "", "", errCodecMissing
	}
	enc, err = s.codec.EncryptWithAAD(plain, toolID)
	if err != nil {
		return "", "", errs.ErrInternal.WithDetail("密钥加密失败")
	}
	return enc, MaskKey(plain), nil
}

// decryptKey 解密工具密钥；旧格式（无关联数据）兼容解密——本模块没有旧
// 数据要迁移，直接按兼容逻辑走即可。
func (s *Service) decryptKey(t *Tool) (string, error) {
	if t.APIKeyEncrypted == nil || *t.APIKeyEncrypted == "" {
		return "", nil
	}
	if s.codec == nil {
		return "", errCodecMissing
	}
	key, err := s.codec.DecryptWithAAD(*t.APIKeyEncrypted, t.ID)
	if err != nil {
		return "", errs.ErrInternal.WithDetail("工具密钥解密失败")
	}
	return key, nil
}

// acquireTestSlot 取该用户的试调并发闸，满了返回 false。
func (s *Service) acquireTestSlot(userID string) (func(), bool) {
	s.semMu.Lock()
	ch, ok := s.testSem[userID]
	if !ok {
		ch = make(chan struct{}, maxTestConcurrentPerUser)
		s.testSem[userID] = ch
	}
	s.semMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, true
	default:
		return nil, false
	}
}
