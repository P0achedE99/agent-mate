// accountdata 模块的自我登记：挂 /api/v1/account 三个高危操作（导出、
// 清空对话、注销）；登记队列 agentmate.account.purge 的消费者（注销的
// 后台清理）与周期任务 accountdata.purge_sweep（兜底扫描：重投久未推进
// 的清理任务，兜住消息丢失与死信残留，不留半删不删的账号）。
//
// 导出器表与清理表在本文件汇总：每个业务模块在自己的 export.go / purge.go
// 里实现 ExportUserData / PurgeUserData（窄接口由 accountdata 声明），
// 这里只做组装与排序，不碰任何模块的内部数据。清理顺序是固定的——
// 业务数据先删，文件对象与用户行最后删（file 清对象、auth 硬删用户行）；
// usagebill / usagex 的用量数据在 providers 之前清（对账游标要借渠道
// 清单定位，渠道行还没删）。
package registry

import (
	"context"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	mqx "gitee.com/poached-egg666/agentmate/server/internal/infra/mq"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/accountdata"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/automation"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/module/finance"
	"gitee.com/poached-egg666/agentmate/server/internal/module/imagegen"
	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
	"gitee.com/poached-egg666/agentmate/server/internal/module/mcp"
	"gitee.com/poached-egg666/agentmate/server/internal/module/memory"
	"gitee.com/poached-egg666/agentmate/server/internal/module/note"
	"gitee.com/poached-egg666/agentmate/server/internal/module/notify"
	"gitee.com/poached-egg666/agentmate/server/internal/module/share"
	"gitee.com/poached-egg666/agentmate/server/internal/module/skill"
	"gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/module/tool"
	"gitee.com/poached-egg666/agentmate/server/internal/module/usagebill"
	"gitee.com/poached-egg666/agentmate/server/internal/module/videogen"
	"gitee.com/poached-egg666/agentmate/server/internal/module/voicenote"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(accountdataDefinition())
}

// accountdataDefinition 组装 accountdata 模块的装配定义。Order 取 900：
// 路由挂载不依赖其他模块的挂载顺序，但放在最后便于观察装配日志。
func accountdataDefinition() Definition {
	return Definition{
		Name:  "accountdata",
		Order: 900,
		Server: func(a *app.App) ([]module.Module, error) {
			svc := newAccountdataService(a.C(), true)
			h := accountdata.NewHandler(svc, authmw.NewDBVerifier(a.C().JWT, a.C().DB))
			return []module.Module{h}, nil
		},
		// 队列消费者：注销账号的后台清理。
		Worker: func(w *app.Worker) map[string]app.ConsumerFunc {
			svc := newAccountdataService(w.C(), false)
			return map[string]app.ConsumerFunc{
				mqx.AccountPurgeQueue: func(ctx context.Context, d amqp.Delivery) error {
					return svc.HandlePurgeDelivery(ctx, d.Body)
				},
			}
		},
		// 周期任务：清理任务的兜底扫描（重投久未推进的 queued / failed 行）。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newAccountdataService(w.C(), false)
			return []app.Job{
				{
					Name:    "accountdata.purge_sweep",
					Every:   accountdata.PurgeSweepInterval(),
					Timeout: 30 * time.Second,
					CatchUp: true,
					Run:     svc.RunPurgeSweep,
				},
			}
		},
	}
}

// newAccountdataService 组装 accountdata 服务：清理表在接口服务与 Worker
// 都要（server 的注销入口不清理但表一致便于排查；实际清理只发生在
// Worker）；导出器表与清空对话 / 取消任务能力只在接口服务接（Worker 用
// 不到，也不该为了装配它们把 chat 的共享实例拖进 Worker）。
// accountdataAuthModule 是 accountdata 用的 auth 模块实例（进程内一次）：
// 密码校验、注销标记与本模块导出 / 清理都从它取用，不挂路由。共享单个
// 实例——auth 的 Argon2 并发限闸是实例级的，每次现场构造新实例会把
// 全进程的密码运算并发上限放大数倍。
var (
	accountdataAuthOnce sync.Once
	accountdataAuth     *auth.Module
)

func accountdataAuthOf(c *app.Container) *auth.Module {
	accountdataAuthOnce.Do(func() {
		accountdataAuth = auth.New(auth.Deps{Logger: c.Logger, DB: c.DB, Redis: c.Redis, JWT: c.JWT})
	})
	return accountdataAuth
}

func newAccountdataService(c *app.Container, withExports bool) *accountdata.Service {
	verifier := accountdataAuthOf(c).AccountData()
	svc := accountdata.NewService(accountdata.NewRepo(c.DB), verifier,
		accountdata.NewRateLimiter(c.Redis), c.MQ, c.Logger)
	svc.SetUserHardDeleter(verifier)
	svc.SetPurgers(accountPurgerTable(c))
	if withExports {
		svc.SetExports(accountExporterTable(c))
		// 停止生成 / 清空对话走 chat 的共享实例：在途生成登记是实例级的，
		// 必须与 mounted handler 同一实例才能真正停到
		svc.SetConversationCleaner(sharedChatService(c))
		svc.SetGenerationStopper(sharedChatService(c))
		svc.SetTaskCanceller(newAgenttaskService(c))
		svc.SetImageJobCanceller(imagegen.NewService(imagegen.NewRepo(c.DB), nil, nil, nil, c.Logger))
		svc.SetVideoJobCanceller(videogen.NewService(videogen.NewRepo(c.DB), nil, nil, nil, c.Logger))
		svc.SetShareRevoker(share.NewService(share.NewRepo(c.DB), nil, nil, nil, c.Logger))
		// 存储概览与一键清除走文件模块（与导出 / 注销清理同一构造方式）
		svc.SetStorageManager(accountdataStorageGateway{inner: file.NewService(c)})
	}
	return svc
}

// accountdataStorageGateway 把文件模块的存储能力适配成 accountdata.StorageManager：
// 概览与一键清除的数据落点都在文件模块自己的表与对象存储，这里只做类型转换。
type accountdataStorageGateway struct{ inner file.Service }

// StorageOverview 转发存储概览（额度、已用与四类别小计）。
func (g accountdataStorageGateway) StorageOverview(ctx context.Context, userID string) (accountdata.StorageSummary, error) {
	s, err := g.inner.StorageOverview(ctx, userID)
	if err != nil {
		return accountdata.StorageSummary{}, err
	}
	categories := make(map[string]accountdata.StorageBucket, len(s.Categories))
	for k, v := range s.Categories {
		categories[k] = accountdata.StorageBucket{Bytes: v.Bytes, Count: v.Count}
	}
	return accountdata.StorageSummary{
		LimitBytes: s.LimitBytes,
		UsedBytes:  s.UsedBytes,
		Categories: categories,
	}, nil
}

// ClearStorageCategories 转发一键清除（硬删除对象并把行标为已清除）。
func (g accountdataStorageGateway) ClearStorageCategories(ctx context.Context, userID string, categories []string) (accountdata.StorageClearResult, error) {
	res, err := g.inner.ClearStorageCategories(ctx, userID, categories)
	if err != nil {
		return accountdata.StorageClearResult{}, err
	}
	return accountdata.StorageClearResult{
		ReleasedBytes: res.ReleasedBytes,
		ReleasedCount: res.ReleasedCount,
		Remaining:     res.Remaining,
	}, nil
}

// accountExporterTable 汇总各模块的导出器（顺序即导出文档的分节顺序）。
// 每一项的 Description 直白说明「包含什么、不包含什么」，会原样出现在
// 导出文档的分节说明里。
func accountExporterTable(c *app.Container) []accountdata.NamedExporter {
	authSvc := accountdataAuthOf(c).AccountData()
	return []accountdata.NamedExporter{
		{Key: "account", Title: "账号资料", Description: "个人资料与设备会话清单；不含密码哈希与任何令牌。", Impl: authSvc},
		{Key: "agents", Title: "智能体", Description: "你创建的全部智能体（内置智能体不落库，不在其中）。", Impl: agents.NewService(agents.NewRepo(c.DB), nil, nil, c.Logger)},
		{Key: "conversations", Title: "会话与消息", Description: "全部会话与消息（含分支关系与附件元数据）；文件本体不打包。", Impl: sharedChatService(c)},
		{Key: "knowledge", Title: "知识库", Description: "知识库元数据与文档元数据（含文件名与大小）；文档正文分块与向量不导出。", Impl: knowledge.NewService(knowledge.NewRepo(c.DB), nil, nil, nil, nil, nil, nil, nil, nil, nil, c.Logger)},
		{Key: "memories", Title: "记忆", Description: "全部记忆、记忆开关与画像；向量数据不导出。", Impl: memory.NewService(memory.NewRepo(c.DB), nil, nil, nil, nil, c.Logger)},
		{Key: "skills", Title: "技能包", Description: "你创建的技能包与智能体挂载记录。", Impl: skill.NewService(skill.NewRepo(c.DB), c.Logger)},
		{Key: "notes", Title: "笔记", Description: "全部笔记与标签。", Impl: note.NewService(note.NewRepo(c.DB), c.Logger)},
		{Key: "todos", Title: "待办", Description: "全部待办与提醒。", Impl: todo.NewService(todo.NewRepo(c.DB), nil, nil, c.Logger)},
		{Key: "voice_notes", Title: "速记", Description: "速记元数据与转写文本；录音文件本体不打包。", Impl: voicenote.NewService(voicenote.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Key: "finance", Title: "记账", Description: "全部收支记录与预算。", Impl: finance.NewService(finance.NewRepo(c.DB), nil, nil, c.Logger)},
		{Key: "automations", Title: "自动化", Description: "自动化配置与运行记录；不含入站触发令牌与出站鉴权头的明文（密钥只保留掩码）。", Impl: automation.NewService(automation.NewRepo(c.DB), c.Codec, c.MQ, c.Logger)},
		{Key: "inbox", Title: "收件箱", Description: "全部站内通知。", Impl: notify.NewService(notify.NewRepo(c.DB), nil, c.Logger)},
		{Key: "agent_tasks", Title: "自主任务", Description: "子 agent 任务与执行步骤。", Impl: newAgenttaskService(c)},
		{Key: "tools", Title: "自定义工具", Description: "自定义 HTTP 工具配置；不含 API Key（只保留掩码）。", Impl: tool.NewService(tool.NewRepo(c.DB), c.Codec, c.Logger)},
		{Key: "mcp_servers", Title: "MCP 服务", Description: "MCP 服务器配置与发现到的工具清单；不含鉴权头（只保留掩码）。", Impl: mcp.NewService(mcp.NewRepo(c.DB), c.Codec, c.Logger)},
		{Key: "providers", Title: "服务渠道", Description: "渠道名称、接口地址、模型清单；不含 API Key。", Impl: newProvidersService(c)},
		{Key: "usage_logs", Title: "用量记录", Description: "模型与工具调用的本地用量明细。", Impl: usagex.NewUserDataStore(c.DB)},
		{Key: "usage_billing", Title: "对账记录", Description: "渠道对账的账本与游标记录。", Impl: usagebill.NewService(usagebill.NewRepo(usagex.NewBillingStore(c.DB)), usagebillProvidersGateway{inner: newProvidersService(c)}, usagebillProvidersGateway{inner: newProvidersService(c)}, nil, nil, c.Logger)},
		{Key: "shares", Title: "分享链接", Description: "会话分享链接的状态记录；不含令牌明文（令牌只存哈希，无法还原链接）。", Impl: share.NewService(share.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Key: "files", Title: "文件", Description: "上传与生成的文件清单（文件名、大小、用途）；文件本体需另行下载。", Impl: file.NewService(c)},
		{Key: "image_jobs", Title: "生图任务", Description: "图片生成任务记录。", Impl: imagegen.NewService(imagegen.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Key: "video_jobs", Title: "生视频任务", Description: "视频生成任务记录。", Impl: videogen.NewService(videogen.NewRepo(c.DB), nil, nil, nil, c.Logger)},
	}
}

// accountPurgerTable 汇总各模块的清理器（顺序即清理执行顺序，全部幂等）：
// 1) 有会话 / 任务引用的业务数据先删（chat 的无头会话、agenttask 的任务）；
// 2) 独立业务数据随后；
// 3) usagebill 与 usagex 的用量在 providers 之前（对账游标按渠道清单定位）；
// 4) file 清对象存储与文件行；auth 最后硬删用户行收尾。
func accountPurgerTable(c *app.Container) []accountdata.NamedPurger {
	return []accountdata.NamedPurger{
		{Name: "agenttask", Impl: newAgenttaskService(c)},
		{Name: "automation", Impl: automation.NewService(automation.NewRepo(c.DB), c.Codec, c.MQ, c.Logger)},
		{Name: "share", Impl: share.NewService(share.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Name: "chat", Impl: sharedChatService(c)},
		{Name: "knowledge", Impl: knowledge.NewService(knowledge.NewRepo(c.DB), nil, nil, nil, nil, nil, nil, nil, nil, nil, c.Logger)},
		{Name: "memory", Impl: memory.NewService(memory.NewRepo(c.DB), nil, nil, nil, nil, c.Logger)},
		{Name: "skill", Impl: skill.NewService(skill.NewRepo(c.DB), c.Logger)},
		{Name: "note", Impl: note.NewService(note.NewRepo(c.DB), c.Logger)},
		{Name: "todo", Impl: todo.NewService(todo.NewRepo(c.DB), nil, nil, c.Logger)},
		{Name: "voicenote", Impl: voicenote.NewService(voicenote.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Name: "finance", Impl: finance.NewService(finance.NewRepo(c.DB), nil, nil, c.Logger)},
		{Name: "tool", Impl: tool.NewService(tool.NewRepo(c.DB), c.Codec, c.Logger)},
		{Name: "mcp", Impl: mcp.NewService(mcp.NewRepo(c.DB), c.Codec, c.Logger)},
		{Name: "usagebill", Impl: usagebill.NewService(usagebill.NewRepo(usagex.NewBillingStore(c.DB)), usagebillProvidersGateway{inner: newProvidersService(c)}, usagebillProvidersGateway{inner: newProvidersService(c)}, nil, nil, c.Logger)},
		{Name: "usage_logs", Impl: usagex.NewUserDataStore(c.DB)},
		{Name: "providers", Impl: newProvidersService(c)},
		{Name: "imagegen", Impl: imagegen.NewService(imagegen.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Name: "videogen", Impl: videogen.NewService(videogen.NewRepo(c.DB), nil, nil, nil, c.Logger)},
		{Name: "notify", Impl: notify.NewService(notify.NewRepo(c.DB), nil, c.Logger)},
		{Name: "agents", Impl: agents.NewService(agents.NewRepo(c.DB), nil, nil, c.Logger)},
		{Name: "file", Impl: file.NewService(c)},
		{Name: "auth", Impl: accountdataAuthOf(c).AccountData()},
		// redisPurger 清掉能定位到的该用户限速桶（accrl / authrl:pwd）：
		// 设备级刷新桶与宽限记录按设备 ID 键控，设备行已删、无法反查，
		// 交给它们自带的 TTL 过期（注释即说明，避免误以为遗漏）
		{Name: "redis", Impl: redisPurger{c: c}},
	}
}

// redisPurger 清掉按用户 ID 能定位到的 Redis 残留：四个高危操作（导出、
// 清空对话、存储清除、注销）的限速桶与改密尝试桶。逐键删除（键名规则固定），
// Redis 未接线时是空操作。
type redisPurger struct{ c *app.Container }

// PurgeUserData 实现 accountdata.Purger（幂等：键不存在是空操作）。
func (p redisPurger) PurgeUserData(ctx context.Context, userID string) error {
	if p.c.Redis == nil {
		return nil
	}
	keys := []string{
		p.c.Redis.Key("accrl:export:" + userID),
		p.c.Redis.Key("accrl:clear:" + userID),
		p.c.Redis.Key("accrl:delete:" + userID),
		p.c.Redis.Key("accrl:storage:" + userID),
		p.c.Redis.Key("authrl:pwd:" + userID),
	}
	return p.c.Redis.Raw().Del(ctx, keys...).Err()
}
