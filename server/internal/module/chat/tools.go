package chat

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// base64Of 编码为标准 base64 字符串。
func base64Of(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}

// 工具能力标识，与渠道模块的能力取值一致。
const (
	capabilitySearch = "search"
	capabilityFetch  = "fetch"
)

// buildTools 按本轮参数装配工具集（启用清单取智能体画像）。联网搜索与网页
// 抓取复用运行时（agentkit）的工具实现——排版、条数校验与正文截断只在运行时
// 维护一份；这里注入的执行函数在调用时按 context 里的用户解析默认渠道，
// 用户没配渠道时返回一句中文说明（作为工具结果给模型，不中断运行）。
// 知识库检索只在智能体挂载了知识库且检索窄接口已接线时装配，命中分块经
// 传入的生成参数下发事件并进引用池。read_attachment 不在 EnabledTool 枚举
// 里（智能体不可勾选）：只要本轮上下文存在已就绪的文档附件就隐式装配，
// 按非敏感工具注册并计入工具轮次上限。
// custom:<工具ID> 引用经网关解析成自定义工具（工具名、描述与参数 schema 都
// 来自工具定义，敏感标记透传给运行时的确认流程）；mcp:<服务器ID>:<工具名>
// 引用经网关解析成 MCP 工具（工具名与已发现的清单比对，敏感标记随服务器
// 透传）；image_generation 经生图网关装配（同步等待图片生成）；
// video_generation 经生视频网关装配（提交即返回，异步回挂）。单个解析
// 失败只跳过它并记一条警告。
func (s *Service) buildTools(ctx context.Context, p *genParams) []agentkit.Tool {
	enabled := p.agent.EnabledTools
	out := make([]agentkit.Tool, 0, len(enabled)+3)
	// 无头工具策略的「不可信输入」级别：webhook 触发的运行 prompt 里是
	// 外部数据，可能指挥模型乱写用户数据——todo_manage 与 expense_manage
	// 这两个写数据的工具不装配（notify 性质的查询类照常；fetch_url 保留，
	// 对 payload 里的链接做摘要是 webhook 的正当用途）。只在装配处生效，
	// 不在各装配助手里复制逻辑。
	untrustedHeadless := p.headless && p.untrusted
	// 模型接口要求工具名唯一：预置内置工具名与生图工具名（先装配谁都会
	// 占住名字），自定义工具与 MCP 工具等后装配的重名时改名字
	used := make(map[string]struct{}, len(builtinToolNames)+3)
	for _, n := range builtinToolNames {
		used[n] = struct{}{}
	}
	used[agentToolReadAttachment] = struct{}{}
	used[generateImageToolName] = struct{}{}
	used[generateVideoToolName] = struct{}{}
	// memory_manage 是隐式工具，名字同样保留（自定义 / MCP 工具不得占用）
	used[agentToolMemoryManage] = struct{}{}
	// 主对话的两个隐式工具（速记 / 自动化）名字同样保留
	used[agentToolVoiceNoteManage] = struct{}{}
	used[agentToolAutomationManage] = struct{}{}
	// 历史对话问答（history_search / history_read）与网页剪藏（clip_page）
	// 三个隐式工具的名字同样保留
	used[agentToolHistorySearch] = struct{}{}
	used[agentToolHistoryRead] = struct{}{}
	used[agentToolClipPage] = struct{}{}
	// 换头像（agent_avatar）是隐式工具，名字同样保留
	used[agentAvatarToolName] = struct{}{}
	// 技能包读取（skill_read）是隐式工具：只在本轮确实会装配它时保留名字
	// （skills.go 的装配条件一致：网关接线且挂载了启用的技能包）。没挂载
	// 技能包的智能体上，用户恰好把自定义 / MCP 工具命名为 skill_read 时
	// 不应被误改名字
	skillReadAssembled := s.skills != nil && len(p.skills) > 0
	if skillReadAssembled {
		used[agentToolSkillRead] = struct{}{}
	}
	imageAssembled := false
	videoAssembled := false
	todoAssembled := false
	expenseAssembled := false
	for _, name := range enabled {
		// custom:/mcp: 不是内置工具名（BuiltinToolNames 三份清单的一致性
		// 不受影响），前缀分流放在内置 switch 之前
		if id, ok := strings.CutPrefix(name, customToolRefPrefix); ok {
			if t := s.customTool(ctx, p, id, used); t != nil && s.headlessAllowed(p, t) {
				out = append(out, t)
			}
			continue
		}
		if ref, ok := strings.CutPrefix(name, mcpToolRefPrefix); ok {
			if serverID, toolName, ok := splitMcpToolRef(ref); ok {
				if t := s.mcpTool(ctx, p, serverID, toolName, used); t != nil && s.headlessAllowed(p, t) {
					out = append(out, t)
				}
			}
			continue
		}
		switch name {
		case agentToolWebSearch:
			out = append(out, agentkit.NewWebSearchTool(s.webSearch))
		case agentToolFetchURL:
			out = append(out, agentkit.NewFetchTool(s.webFetch))
		case agentToolTime:
			out = append(out, agentkit.NewTimeTool())
		case agentToolCalculator:
			out = append(out, agentkit.NewCalculatorTool())
		case agentToolWeather:
			out = append(out, agentkit.NewWeatherTool())
		case agentToolKnowledgeSearch:
			if s.knowledge != nil && len(p.agent.KnowledgeBaseIDs) > 0 {
				out = append(out, s.knowledgeSearchTool(p))
			}
		case agentToolImageGeneration:
			// 生图工具用固定的保留名：引用重复出现时跳过后到的，不给模型
			// 两个同名工具（名字已在 used 里，自定义/MCP 工具不会占用它）。
			// 无头模式不装配：按张计费而用户不在场，不能替用户花钱
			if !imageAssembled && !p.headless {
				imageAssembled = true
				if t := s.imageGenTool(p); t != nil {
					out = append(out, t)
				}
			}
		case agentToolVideoGeneration:
			// 生视频工具与生图同口径（固定的保留名、勾选装配、新建智能体
			// 默认不勾）。整个无头域都不装配（p.headless 同时覆盖定时 /
			// 手动触发的自动化与不可信的外部 Webhook 运行）：它花钱且慢
			//（一段 3-6 分钟），用户不在场时既不该花钱也没人等结果——
			// 先不对自动化开放，之后要放开再在这里区分 untrusted 细分
			if !videoAssembled && !p.headless {
				videoAssembled = true
				if t := s.videoGenTool(p); t != nil {
					out = append(out, t)
				}
			}
		case agentToolTodoManage:
			// 待办工具（F7）：网关未接线时不装配（同 knowledge_search 的
			// 门控口径）；不可信输入的无头运行也不装配（会写用户数据）
			if s.todoOps != nil && !untrustedHeadless {
				todoAssembled = true
				out = append(out, s.todoManageTool(p))
			}
		case agentToolExpenseManage:
			// 记账工具（P5）：网关未接线时不装配；不可信输入的无头运行同上
			if s.financeOps != nil && !untrustedHeadless {
				expenseAssembled = true
				out = append(out, s.expenseManageTool(p))
			}
		}
	}
	// 主对话默认工具（T1 第一棒；主对话第二棒加 voice_note_manage 与
	// automation_manage）：写数据的内置工具不取决于智能体的工具勾选，
	// 主对话里默认可用——主对话是用户长期使用的会话，智能体预设没勾工具
	// 不该让「帮我记个待办 / 记笔账 / 记条速记 / 定个提醒」落空。其他会话
	// 维持现状；不可信输入的无头运行照旧不装配（主对话永不是无头会话，
	// 判断只是防御）。两个隐式工具各持一份每轮调用计数。
	if p.isMain && !untrustedHeadless {
		if !todoAssembled && s.todoOps != nil {
			out = append(out, s.todoManageTool(p))
		}
		if !expenseAssembled && s.financeOps != nil {
			out = append(out, s.expenseManageTool(p))
		}
		if s.voiceNoteOps != nil {
			out = append(out, s.voiceNoteManageTool(p, &callCounter{limit: voiceNoteToolMaxCalls}))
		}
		if s.automationOps != nil {
			out = append(out, s.automationManageTool(p, &callCounter{limit: automationToolMaxCalls}))
		}
	}
	// 记忆管理工具（E6）：隐式装配，可用条件与记忆召回相同（会话开启记忆、
	// 智能体开启记忆、记忆模块已接线），任何会话都可用。guard 是本轮的
	// 调用计数（每轮一个，防循环空转）。
	if p.memoryEnabled && s.memoryOps != nil {
		out = append(out, s.memoryManageTool(p, &callCounter{limit: memoryToolMaxCalls}))
	}
	// 历史对话问答的两个隐式工具（I3）：所有会话可用（回溯历史不分会话）；
	// 不可信输入的无头运行不装配（外部 payload 可能借工具翻用户历史）。
	// 各持一份每轮调用计数。
	if !untrustedHeadless {
		out = append(out, s.historySearchTool(p, &callCounter{limit: historyToolMaxCalls}))
		out = append(out, s.historyReadTool(p, &callCounter{limit: historyToolMaxCalls}))
	}
	// 网页剪藏（D10）：所有会话可用；候选库清单为空（用户一个自建库都
	// 没有，或预取失败）时不装配；不可信输入的无头运行同上不装配。
	if s.clipOps != nil && !untrustedHeadless && len(p.clipKBs) > 0 {
		out = append(out, s.clipPageTool(p, &callCounter{limit: clipToolMaxCalls}))
	}
	// 技能包读取（skills.go）：隐式工具，仅当智能体挂载了启用的技能包且
	// 网关已接线时装配（与前面的保留名判断同口径）；非敏感（参考资料），
	// 无头运行照常可用——自动化与子 agent 任务同样能读到挂载的技能包。
	// 每轮最多调用 5 次。
	if skillReadAssembled {
		out = append(out, s.skillReadTool(p, &callCounter{limit: skillToolMaxCalls}))
	}
	// 派发子 agent 任务（T3）：隐式工具，只在非无头的普通对话里、当前
	// 智能体 allow_subagent=true 且网关已接线时装配；每次生成最多 1 次。
	// 无头运行不装配——只允许一层子 agent。
	if s.taskOps != nil && !p.headless && p.agent.AllowSubagent {
		out = append(out, s.taskDispatchTool(p, &callCounter{limit: taskDispatchMaxCalls}))
	}
	// 换头像（agent_avatar）：隐式工具，三个条件同时满足才装配——(a) 当前
	// 智能体是用户的自建智能体（画像带归属加载，内置不可改不提供）；(b) 该
	// 智能体勾选了 image_generation（按张计费的功能不默认打开，沿用这条
	// 既有保护）；(c) 生图渠道可用（解析不到按功能不存在处理）。无头运行
	// 不装配（与生图工具同一口径：按张计费而用户不在场，不能替用户花钱）。
	// 每轮最多 1 次。渠道探测只在 (a)(b) 都成立时发生，不拖累普通会话。
	if s.avatarOps != nil && !p.headless && !p.agent.IsBuiltin && hasEnabledTool(p.agent.EnabledTools, agentToolImageGeneration) {
		if _, chErr := s.channels.ResolveToolChannel(ctx, p.userID, capabilityImageGeneration); chErr == nil {
			out = append(out, s.agentAvatarTool(p, &callCounter{limit: agentAvatarToolMaxCalls}))
		}
	}
	if p.attPlan != nil && p.attPlan.toolReady {
		out = append(out, s.readAttachmentTool(p))
	}
	return out
}

// headlessAllowed 是无头模式的工具闸门：敏感工具执行前需要用户确认，而
// 自动化触发时用户不在场，确认永远不会到来（运行器只能按拒绝处理），所以
// 干脆不装配；非敏感工具（联网搜索、抓取、知识库、待办等）照常。子 agent
// 任务模式（p.confirmTask）是例外：敏感工具照常装配，遇到确认经任务侧
// 「暂停并询问」（confirmTaskTool）。开关只在装配处生效（p.headless），
// 不在各装配助手里复制逻辑。交互式生成恒放行。
func (s *Service) headlessAllowed(p *genParams, t agentkit.Tool) bool {
	if !p.headless {
		return true
	}
	if p.confirmTask {
		return true
	}
	return !t.Sensitive()
}

// hasEnabledTool 判断智能体的启用清单里是否有某个内置工具名（隐式工具的
// 装配条件用，如 agent_avatar 要求显式勾选 image_generation）。
func hasEnabledTool(tools []string, name string) bool {
	for _, t := range tools {
		if t == name {
			return true
		}
	}
	return false
}

// 与智能体模块的工具名常量一致（本模块不导入 agents 包，字符串保持同步）。
const (
	agentToolWebSearch       = "web_search"
	agentToolFetchURL        = "fetch_url"
	agentToolTime            = "get_current_time"
	agentToolCalculator      = "calculator"
	agentToolWeather         = "get_weather"
	agentToolImageGeneration = "image_generation"
	agentToolVideoGeneration = "video_generation"
)

// builtinToolNames 是本模块运行时真正装配的内置工具名清单（buildTools 的
// switch 与它一一对应）。三份清单（agents.KnownTools、tool 的清单与本清单）
// 不能互相 import，registry 包的一致性测试经 BuiltinToolNames 读取比对。
var builtinToolNames = []string{
	agentToolWebSearch, agentToolFetchURL, agentToolTime, agentToolCalculator, agentToolWeather,
	agentToolKnowledgeSearch, agentToolImageGeneration, agentToolVideoGeneration,
	agentToolTodoManage, agentToolExpenseManage,
}

// BuiltinToolNames 返回运行时装配的内置工具名清单的稳定副本。仅供
// registry 包的「三份清单一致性」测试比对，业务逻辑用 builtinToolNames。
func BuiltinToolNames() []string {
	out := make([]string, len(builtinToolNames))
	copy(out, builtinToolNames)
	sort.Strings(out)
	return out
}

// webSearch 是注入运行时搜索工具的执行函数。
func (s *Service) webSearch(ctx context.Context, query string, count int) ([]agentkit.WebSearchItem, error) {
	cli, ok := s.toolClient(ctx, capabilitySearch)
	if !ok {
		return nil, errors.New("还没有配置可用的搜索渠道，无法联网搜索。请先到「服务渠道」配置具备搜索能力的渠道")
	}
	resp, err := cli.Search(ctx, deepseek.SearchRequest{Query: query, Count: count})
	if err != nil {
		return nil, sanitizeToolErr(err)
	}
	items := make([]agentkit.WebSearchItem, 0, len(resp.Results))
	for _, r := range resp.Results {
		items = append(items, agentkit.WebSearchItem{
			Title:       r.Title,
			URL:         r.URL,
			Snippet:     r.Snippet,
			Summary:     r.Summary,
			Score:       r.RerankScore,
			SiteName:    r.SiteName,
			PublishedAt: r.Date,
		})
	}
	return items, nil
}

// webFetch 是注入运行时抓取工具的执行函数（正文截断由运行时工具负责）。
func (s *Service) webFetch(ctx context.Context, url string) (string, string, error) {
	cli, ok := s.toolClient(ctx, capabilityFetch)
	if !ok {
		return "", "", errors.New("还没有配置可用的网页抓取渠道，无法读取网页。请先到「服务渠道」配置具备抓取能力的渠道")
	}
	res, err := cli.Fetch(ctx, deepseek.FetchRequest{URL: url})
	if err != nil {
		return "", "", sanitizeToolErr(err)
	}
	return res.Title, res.Content, nil
}

// sanitizeToolErr 把上游网关错误收敛成面向模型的中文说明：业务错误只取
// 给用户看的中文说明（不带业务码，更不带上游原文等内部细节）。
func sanitizeToolErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(errs.From(err).UserMsg)
}

// toolClient 按能力解析当前用户的默认渠道，取按渠道缓存的 DeepSeek 客户端。
// 客户端自带进程内限流，必须按渠道缓存才能生效（此前每次调用新建客户端，
// 限流形同虚设）。渠道密钥轮换后解析结果变化，缓存键里带密钥自然失效。
func (s *Service) toolClient(ctx context.Context, capability string) (*deepseek.Client, bool) {
	tc := agentkit.ToolContextFrom(ctx)
	res, err := s.channels.ResolveToolChannel(ctx, tc.UserID, capability)
	if err != nil {
		return nil, false
	}
	key := res.ProviderID + "|" + res.Endpoint.BaseURL + "|" + res.Endpoint.APIKey
	s.cliMu.Lock()
	defer s.cliMu.Unlock()
	if s.cliCache == nil {
		s.cliCache = make(map[string]*deepseek.Client)
	}
	cli, ok := s.cliCache[key]
	if !ok {
		cli = deepseek.New(deepseek.Config{
			BaseURL:  res.Endpoint.BaseURL,
			APIKey:   res.Endpoint.APIKey,
			Observer: &deepseekUsageBridge{rec: s.usage, providerID: res.ProviderID},
		})
		s.cliCache[key] = cli
	}
	return cli, true
}

// deepseekUsageBridge 把 DeepSeek 网关的用量记录接到 usagex 落库。
// 上游上报的记录不带用户归属（搜索/抓取按渠道计费），用户 ID 在这里从
// context 补齐、渠道 ID 由桥接器自带；补不齐的记录由 usagex 入库前丢弃，
// 不会因为一条坏数据把同批其他用户的用量整批拖垮（P1-1）。
type deepseekUsageBridge struct {
	rec        *usagex.Recorder
	providerID string
}

// OnUsage 实现 deepseek.UsageObserver。必须快速返回，转投异步记录器即可。
func (b *deepseekUsageBridge) OnUsage(ctx context.Context, r deepseek.UsageRecord) {
	if b.rec == nil {
		return
	}
	if r.UserID == "" {
		r.UserID, _ = ctxx.UserID(ctx)
	}
	if r.ProviderID == "" {
		r.ProviderID = b.providerID
	}
	b.rec.Record(ctx, usagex.Entry{
		UserID:       r.UserID,
		ProviderID:   r.ProviderID,
		BusinessType: usagex.BusinessType(r.BusinessType),
		Quantity:     r.Quantity,
		Unit:         usagex.Unit(r.Unit),
		Cost:         r.Cost,
		RequestID:    r.RequestID,
		SessionID:    r.SessionID,
	})
}

// maxImageDownloadBytes 下载历史图片时的大小防线（与校验上限一致）。
const maxImageDownloadBytes = maxImageBytes

// downloadAsDataURL 通过预签名地址下载图片并转成 data URI。
// 失败时返回空串（调用方降级为纯文本，不中断生成）。
func downloadAsDataURL(ctx context.Context, cli *http.Client, url, mime string) string {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	resp, err := cli.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxImageDownloadBytes+1))
	if err != nil || len(body) > maxImageDownloadBytes {
		return ""
	}
	if mime == "" {
		mime = resp.Header.Get("Content-Type")
	}
	if mime == "" {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + base64Of(body)
}
