package mcp

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

// maxDiscoverConcurrentPerUser 每个用户同时进行的发现上限（契约 429/13603）。
const maxDiscoverConcurrentPerUser = 2

// allowedTransports 是 transport 的取值集合（与契约一致；不支持 stdio——
// 服务端不能替用户在本机拉起自定义子进程）。
var allowedTransports = map[string]struct{}{
	TransportStreamableHTTP: {},
	TransportSSE:            {},
}

// McpReferenceGateway 是本模块向智能体模块声明的能力（窄接口）：删除 MCP
// 服务器前的引用统计与级联取消启用。实现由装配层注入，本模块不依赖智能体
// 包的具体类型；未注入时（部分单测环境）删除不做引用检查。引用按服务器 ID
// 前缀匹配（enabled_tools 里的 mcp:<服务器ID>:<工具名>，工具名随发现变化）。
type McpReferenceGateway interface {
	// CountReferences 统计该用户启用了指定 MCP 服务器任一工具的智能体数量。
	CountReferences(ctx context.Context, userID, serverID string) (int64, error)
	// Unreference 把该 MCP 服务器的全部工具引用从该用户全部智能体的启用
	// 清单里移除，返回受影响的智能体数量。
	Unreference(ctx context.Context, userID, serverID string) (int64, error)
}

// Service 是 MCP 服务器的业务逻辑。
type Service struct {
	st        store
	codec     *crypto.Codec
	refs      McpReferenceGateway // 可为空：nil 时删除服务器不做引用检查
	disc      *Discoverer
	logger    zerolog.Logger
	semMu     sync.Mutex
	discSem   map[string]chan struct{} // 每用户发现并发闸（懒创建，归零即删）
	discUsers map[string]int           // 每用户在途发现数（配合 discSem 回收）
}

// NewService 构造服务。codec 为 nil 时（开发配置未填加密主密钥），涉及鉴权头
// 加解密的操作返回 errCodecMissing（13605）。
func NewService(st store, codec *crypto.Codec, logger zerolog.Logger) *Service {
	return &Service{
		st:        st,
		codec:     codec,
		disc:      NewDiscoverer(logger),
		logger:    logger.With().Str("module", "mcp").Logger(),
		discSem:   map[string]chan struct{}{},
		discUsers: map[string]int{},
	}
}

// SetReferenceGateway 注入智能体引用统计的窄接口实现（装配层调用）。
// 未注入时删除服务器跳过引用检查。
func (s *Service) SetReferenceGateway(g McpReferenceGateway) { s.refs = g }

// ---- 面向 HTTP 的六个操作 ----

// List 返回当前用户的 MCP 服务器分页列表，鉴权头只有掩码。
func (s *Service) List(ctx context.Context, userID, q string, page, pageSize int) ([]McpServerDTO, int64, error) {
	rows, total, err := s.st.List(ctx, userID, q, (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, errs.ErrInternal.WithDetail("查询 MCP 服务器列表失败: " + err.Error())
	}
	out := make([]McpServerDTO, 0, len(rows))
	for _, sv := range rows {
		out = append(out, toDTO(sv))
	}
	return out, total, nil
}

// Create 新建 MCP 服务器：校验 → 加密鉴权头 → 落库。名称在用户内唯一。
// 创建时只保存不连接：是否可用以 discover 的结果为准（status=never_connected）。
func (s *Service) Create(ctx context.Context, userID string, req McpServerCreateRequest) (McpServerDTO, error) {
	if err := validateTransport(req.Transport); err != nil {
		return McpServerDTO{}, err
	}
	if err := validateURL(req.URL); err != nil {
		return McpServerDTO{}, err
	}
	if conflict, err := s.st.ExistsName(ctx, userID, req.Name); err != nil {
		return McpServerDTO{}, errs.ErrInternal.WithDetail("检查服务器名称失败: " + err.Error())
	} else if conflict {
		return McpServerDTO{}, errNameConflict
	}

	id := idgen.NewID()
	enc, masked, err := s.encryptAuthHeader(req.AuthHeader, id)
	if err != nil {
		return McpServerDTO{}, err
	}
	now := time.Now().UTC()
	sv := McpServer{
		ID:          id,
		UserID:      userID,
		Name:        req.Name,
		Description: req.Description,
		Transport:   req.Transport,
		URL:         normalizeEndpoint(req.URL),
		Sensitive:   req.Sensitive,
		Tools:       McpToolList{},
		Status:      StatusNeverConnected,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if enc != "" {
		sv.AuthHeaderEncrypted = &enc
		sv.AuthHeaderMasked = &masked
	}
	if err := s.st.Create(ctx, &sv); err != nil {
		// 并发撞唯一索引已被 Repo 归一成 errNameConflict：原样透传（422/13601）
		if errors.Is(err, errNameConflict) {
			return McpServerDTO{}, err
		}
		return McpServerDTO{}, errs.ErrInternal.WithDetail("写入 MCP 服务器失败: " + err.Error())
	}
	return toDTO(sv), nil
}

// Get 取当前用户的单个 MCP 服务器；不存在或不是本人的都按 404 处理。
func (s *Service) Get(ctx context.Context, userID, id string) (McpServerDTO, error) {
	sv, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return McpServerDTO{}, err
	}
	return toDTO(*sv), nil
}

// Update 只更新出现的字段；AuthHeader 非空即替换鉴权头。至少出现一项。
// 修改 transport/url/auth_header 后 status 不自动重置：是否仍可用以再次
// discover 为准（契约口径）。
func (s *Service) Update(ctx context.Context, userID, id string, req McpServerUpdateRequest) (McpServerDTO, error) {
	if req.Name == nil && req.Description == nil && req.Transport == nil &&
		req.URL == nil && req.AuthHeader == "" && req.Sensitive == nil {
		return McpServerDTO{}, errInvalidServer.WithUserMsg("至少要提供一个修改字段")
	}
	sv, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return McpServerDTO{}, err
	}
	if req.Name != nil && *req.Name != sv.Name {
		if *req.Name == "" || utf8.RuneCountInString(*req.Name) > 64 {
			return McpServerDTO{}, errInvalidServer.WithUserMsg("name 长度必须在 1 到 64 之间")
		}
		if conflict, err := s.st.ExistsName(ctx, userID, *req.Name); err != nil {
			return McpServerDTO{}, errs.ErrInternal.WithDetail("检查服务器名称失败: " + err.Error())
		} else if conflict {
			return McpServerDTO{}, errNameConflict
		}
		sv.Name = *req.Name
	}
	if req.Description != nil {
		if utf8.RuneCountInString(*req.Description) > 1024 {
			return McpServerDTO{}, errInvalidServer.WithUserMsg("description 不能超过 1024 字符")
		}
		sv.Description = *req.Description
	}
	if req.Transport != nil {
		if err := validateTransport(*req.Transport); err != nil {
			return McpServerDTO{}, err
		}
		sv.Transport = *req.Transport
	}
	if req.URL != nil {
		if err := validateURL(*req.URL); err != nil {
			return McpServerDTO{}, err
		}
		sv.URL = normalizeEndpoint(*req.URL)
	}
	if req.Sensitive != nil {
		sv.Sensitive = *req.Sensitive
	}
	if req.AuthHeader != "" {
		enc, masked, encErr := s.encryptAuthHeader(req.AuthHeader, sv.ID)
		if encErr != nil {
			return McpServerDTO{}, encErr
		}
		sv.AuthHeaderEncrypted = &enc
		sv.AuthHeaderMasked = &masked
	}
	if err := s.st.Save(ctx, sv); err != nil {
		return McpServerDTO{}, errs.ErrInternal.WithDetail("更新 MCP 服务器失败: " + err.Error())
	}
	return toDTO(*sv), nil
}

// Delete 删除 MCP 服务器。cascade=false 且有智能体启用了它的工具时返回 409
// （data.agent_count 是数量）；cascade=true 先把它们取消启用再删。
// 未接线引用网关时不做保护（与自定义工具同一取舍）。
//
// 顺序刻意「先取消引用、后删服务器」（与工具模块一致）：中途失败留下的
// 中间态是「服务器还在、已无人引用」，重试删除即可完成。
func (s *Service) Delete(ctx context.Context, userID, id string, cascade bool) error {
	sv, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return err
	}
	if s.refs != nil {
		n, err := s.refs.CountReferences(ctx, userID, sv.ID)
		if err != nil {
			return errs.ErrInternal.WithDetail("统计启用 MCP 工具的智能体数失败: " + err.Error())
		}
		if n > 0 && !cascade {
			return errServerInUse(n)
		}
		if n > 0 {
			if _, err := s.refs.Unreference(ctx, userID, sv.ID); err != nil {
				return errs.ErrInternal.WithDetail("从智能体取消启用 MCP 工具失败: " + err.Error())
			}
			s.logger.Info().Str("server_id", sv.ID).Int64("agents", n).Msg("级联删除：已从智能体取消启用 MCP 服务器的工具")
		}
	}
	deleted, err := s.st.Delete(ctx, userID, sv.ID)
	if err != nil {
		return errs.ErrInternal.WithDetail("删除 MCP 服务器失败: " + err.Error())
	}
	if !deleted {
		return errs.ErrNotFound.WithDetail("MCP 服务器不存在")
	}
	return nil
}

// Discover 连接 MCP 服务器，拉取并刷新工具清单。连接失败不进 HTTP 状态码
// （200 + status=error + last_error，tools 保留上次成功的结果）；SSRF 拒绝
// 才是 422/13602（不下发连接）。每用户同时最多 2 个发现（429/13603）。
// 结果落库走列级更新：发现最长 15 秒，期间用户改的配置不能被旧值整行回滚。
func (s *Service) Discover(ctx context.Context, userID, id string) (McpServerDTO, error) {
	sv, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return McpServerDTO{}, err
	}
	auth, err := s.decryptAuthHeader(sv)
	if err != nil {
		return McpServerDTO{}, err
	}
	release, ok := s.acquireDiscoverSlot(userID)
	if !ok {
		return McpServerDTO{}, errDiscoverBusy
	}
	defer release()

	tools, derr := s.disc.Discover(ctx, sv.Transport, sv.URL, auth)
	if derr != nil {
		// SSRF 拒绝是参数层面的拒绝：422/13602，不落任何状态
		if errors.Is(derr, netguard.ErrDenied) {
			return McpServerDTO{}, errSsrfDenied
		}
		msg := derr.Error()
		// last_error 与日志都不含鉴权头内容：万一上游错误串里夹带了（如回显
		// 请求头），把值替换掉
		if auth != "" && strings.Contains(msg, auth) {
			msg = strings.ReplaceAll(msg, auth, "******")
		}
		// 失败要留痕：此前零日志，排查「发现一直失败」没有任何线索
		s.logger.Warn().Str("server_id", sv.ID).Str("detail", msg).Msg("MCP 服务器发现失败")
		sv.Status = StatusError
		sv.LastError = &msg
		if err := s.st.UpdateDiscoverResult(ctx, userID, sv.ID, sv.Tools, StatusError, &msg, nil); err != nil {
			return McpServerDTO{}, errs.ErrInternal.WithDetail("记录发现失败状态失败: " + err.Error())
		}
		return toDTO(*sv), nil
	}
	now := time.Now().UTC()
	sv.Tools = tools
	sv.Status = StatusOK
	sv.LastError = nil
	sv.DiscoveredAt = &now
	if err := s.st.UpdateDiscoverResult(ctx, userID, sv.ID, tools, StatusOK, nil, &now); err != nil {
		return McpServerDTO{}, errs.ErrInternal.WithDetail("保存发现结果失败: " + err.Error())
	}
	return toDTO(*sv), nil
}

// normalizeEndpoint 清理端点地址：只去掉「纯域名后」的末尾斜杠
// （https://example.com/ → https://example.com）；路径末尾的斜杠保留——
// SSE 的相对 endpoint 按 RFC 3986 以当前地址为基点解析（/sse/ 下的
// message 解析成 /sse/message，去掉斜杠就变成 /message），整行截断斜杠
// 会悄悄改变相对解析的基点。
func normalizeEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		// 地址已在 validateURL 过关，这里失败只可能是极端形态：按旧行为兜底
		return strings.TrimRight(trimmed, "/")
	}
	// 路径只有斜杠（纯域名后的一串斜杠）：全部去掉；有实际路径段则保留
	// 末尾斜杠（相对解析基点）
	if strings.Trim(u.Path, "/") == "" {
		u.Path = ""
	}
	return u.String()
}

// ---- 对话运行时的复用入口（后续「在对话里调用 MCP 工具」的任务调用） ----

// ResolvedServer 是对话运行时调用某个 MCP 服务器工具所需的全部材料：
// 鉴权头已解密，只在内存里传递，调用方不得写日志、不得放进任何响应。
type ResolvedServer struct {
	ID         string
	Name       string
	Transport  string // streamable_http / sse
	URL        string
	AuthHeader string // 解密后的 Authorization 头值；未配置为空串
	Sensitive  bool   // 为 true 时该服务器的所有工具在对话里按敏感工具处理
	Tools      McpToolList
}

// ResolveByID 取指定 MCP 服务器的解密执行材料（对话运行时按 enabled_tools
// 里的 mcp:<服务器ID>:<工具名> 解析出服务器 ID 后调用）。
func (s *Service) ResolveByID(ctx context.Context, userID, id string) (*ResolvedServer, error) {
	sv, err := s.mustGet(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	auth, err := s.decryptAuthHeader(sv)
	if err != nil {
		return nil, err
	}
	return &ResolvedServer{
		ID:         sv.ID,
		Name:       sv.Name,
		Transport:  sv.Transport,
		URL:        sv.URL,
		AuthHeader: auth,
		Sensitive:  sv.Sensitive,
		Tools:      sv.Tools,
	}, nil
}

// CanUse 供智能体模块的引用校验（装配层适配）：服务器存在且属于该用户。
// 只读、不解密鉴权头，非本人的与不存在的一律 false，不区分（避免拿 ID
// 探测他人服务器的存在性）。
func (s *Service) CanUse(ctx context.Context, userID, id string) (bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return false, nil
	}
	sv, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return false, errs.ErrInternal.WithDetail("查询 MCP 服务器失败: " + err.Error())
	}
	return sv != nil, nil
}

// ---- 内部工具 ----

// mustGet 取当前用户的 MCP 服务器，不存在（或不是本人的）返回 404。
// 路径参数先校验 UUID 格式：不合法直接 404，不打到数据库（uuid 列收到
// 非 UUID 值会在数据库层报语法错误，变成 500）。
func (s *Service) mustGet(ctx context.Context, userID, id string) (*McpServer, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errs.ErrNotFound
	}
	sv, err := s.st.GetByID(ctx, userID, id)
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("查询 MCP 服务器失败: " + err.Error())
	}
	if sv == nil {
		return nil, errs.ErrNotFound.WithDetail("MCP 服务器不存在")
	}
	return sv, nil
}

// validateTransport 校验 transport 取值：只允许两种，明确拒绝 stdio。
func validateTransport(t string) error {
	if _, ok := allowedTransports[t]; !ok {
		return errInvalidServer.WithUserMsg("transport 只支持 streamable_http 与 sse（不支持 stdio）")
	}
	return nil
}

// validateURL 校验端点地址：必须是有主机名的 http(s) 地址。这里只做格式
// 校验——与自定义工具同一取舍：内网地址在发现（拨号层）逐 IP 拦（防重
// 绑定），保存时拦了反而没法先配好再发现（部分内网网关地址是公网 DNS 记录）。
func validateURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errInvalidURL
	}
	return nil
}

// encryptAuthHeader 加密鉴权头并生成掩码，用带关联数据的加密（AAD=服务器
// ID），防止密文在记录之间被调换后仍然可解。空值（未提供）返回空串。
// Codec 未配置且提供了值时返回明确错误（500/13605）。
func (s *Service) encryptAuthHeader(plain, serverID string) (enc, masked string, err error) {
	if plain == "" {
		return "", "", nil
	}
	if s.codec == nil {
		return "", "", errCodecMissing
	}
	enc, err = s.codec.EncryptWithAAD(plain, serverID)
	if err != nil {
		return "", "", errs.ErrInternal.WithDetail("鉴权头加密失败")
	}
	return enc, MaskAuthHeader(plain), nil
}

// decryptAuthHeader 解密鉴权头；未配置返回空串。
func (s *Service) decryptAuthHeader(sv *McpServer) (string, error) {
	if sv.AuthHeaderEncrypted == nil || *sv.AuthHeaderEncrypted == "" {
		return "", nil
	}
	if s.codec == nil {
		return "", errCodecMissing
	}
	key, err := s.codec.DecryptWithAAD(*sv.AuthHeaderEncrypted, sv.ID)
	if err != nil {
		return "", errs.ErrInternal.WithDetail("MCP 鉴权头解密失败")
	}
	return key, nil
}

// acquireDiscoverSlot 取该用户的发现并发闸，满了返回 false。按用户计数，
// 归零即删（此前 map 只增不减：服务常驻时每个来过的用户都留一个通道，
// 长期是缓慢泄漏）。
func (s *Service) acquireDiscoverSlot(userID string) (func(), bool) {
	s.semMu.Lock()
	defer s.semMu.Unlock()
	ch, ok := s.discSem[userID]
	if !ok {
		ch = make(chan struct{}, maxDiscoverConcurrentPerUser)
		s.discSem[userID] = ch
	}
	select {
	case ch <- struct{}{}:
		s.discUsers[userID]++
	default:
		return nil, false
	}
	return func() {
		s.semMu.Lock()
		defer s.semMu.Unlock()
		<-ch // 持有者释放，必定有缓冲空位，不会阻塞
		s.discUsers[userID]--
		if s.discUsers[userID] == 0 {
			delete(s.discSem, userID)
			delete(s.discUsers, userID)
		}
	}, true
}
