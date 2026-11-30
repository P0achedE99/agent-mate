package registry

import (
	"context"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// accountdata_int_test.go：导出全部数据 / 注销清理两张汇总表（见
// accountdata.go 的 accountExporterTable / accountPurgerTable）的逐项集成
// 用例。真实事故：voicenote 的分段导出按不存在的 seq 列排序，导出整体
// 500——「SQL 写了不存在的列名」这类缺陷，即使该用户一条数据都没有也会在
// 数据库规划阶段报错，所以这里对每个表项用一个全新的空用户把导出 / 清理
// 语句真正执行一遍（清理跑两遍验证幂等）。单模块先例见
// voicenote/userdata_int_test.go；这里覆盖的是装配层汇总表的**每一项**，
// 以后任何模块的导出 / 清理 SQL 再写出坏列名，都会在这里红。
//
// 这些表在构造与调用时只需要 PostgreSQL（Redis / MQ 缺席的路径各模块
// 自己判空退化，见 redisPurger 与 chat 的停止标记），所以容器复用依赖
// 最少的 chatGatewayIntContainer。设置 AGENTMATE_TEST_PG_DSN 才执行：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:<dsn>@127.0.0.1:55432/agentmate_t_accountdata?sslmode=disable' \
//	  go test ./internal/module/registry -run 'TestIntAccountdata' -count=1 -v
//
// 包级单例（resetAccountdataSingletons）：两张表的构造会取用 chat / 智能体
// / auth 三个进程级 sync.Once 单例。单例在首次取用时绑死当时的容器，容器
// 的库连接一关单例就失效——所以本文件的两个用例都在开始时重置单例（绑到
// 自己的容器）、结束时再重置一次（让同包后面的既有测试按各自的容器重新
// 构造，与本用例是否先跑无关）。本包测试没有 t.Parallel（已核对），顺序
// 执行下这样做是安全的。

// resetAccountdataSingletons 把两张表触达的包级单例重置回未构造状态：
// chatSvcOnce / chatSvcInst（registry/chat.go 的 sharedChatService）、
// accountdataAuthOnce / accountdataAuth（registry/accountdata.go）、
// agentsSvcOnce / agentsSvcInst（registry/agents.go 的
// sharedAgentsService，经 newAgenttaskService 触达）。skillSvcOnce 不在
// 其中：两张表对技能包都是现场构造，不取共享实例。
func resetAccountdataSingletons() {
	chatSvcOnce = sync.Once{}
	chatSvcInst = nil
	accountdataAuthOnce = sync.Once{}
	accountdataAuth = nil
	agentsSvcOnce = sync.Once{}
	agentsSvcInst = nil
}

// TestIntAccountdataTablesOnEmptyUser 两张汇总表的逐项执行，共用同一个
// 容器（一个容器一次迁移、一次连接；子测试分两段，避免第二个容器再踩
// 一次单例绑定）：
//
//	export/<Key>：每个导出器用一个全新的空用户调 ExportUserData，断言
//	无错且结果非 nil。只有 account 导出器要求用户行存在（用户不存在
//	返回 404，导出总发生在已登录的真实账号上），它走 auth 模块真实的
//	建号路径 AdminCreateUser——直接 GORM Create 会踩 users 表的
//	/preferences NOT NULL 约束（生产路径有 normalizePreferences 兜底）；
//	其余 21 个导出器用不存在的随机 ID 即可（只按 user_id 查各自的表）。
//
//	purge/<Name>：每个清理器用一个全新用户 ID（连用户行都没有，比空
//	用户更空）连调两遍 PurgeUserData，两遍都必须成功（清理必须幂等：
//	终局复查与兜底扫描都会重放）。
func TestIntAccountdataTablesOnEmptyUser(t *testing.T) {
	c := chatGatewayIntContainer(t)
	resetAccountdataSingletons()
	t.Cleanup(resetAccountdataSingletons)
	ctx := context.Background()
	authSvc := accountdataAuthOf(c).Service()

	exports := accountExporterTable(c)
	purgers := accountPurgerTable(c)
	if len(exports) == 0 || len(purgers) == 0 {
		t.Fatalf("两张表都不应为空：导出器 %d 项，清理器 %d 项", len(exports), len(purgers))
	}

	t.Run("export", func(t *testing.T) {
		for _, ex := range exports {
			ex := ex
			t.Run(ex.Key, func(t *testing.T) {
				userID := idgen.NewID()
				if ex.Key == "account" {
					res, err := authSvc.AdminCreateUser(ctx, auth.AdminCreateRequest{
						Email:    "export-int-" + idgen.NewID() + "@integration.invalid",
						Nickname: "导出集成测试",
					})
					if err != nil {
						t.Fatalf("为 account 导出器按真实建号路径创建测试用户失败: %v", err)
					}
					userID = res.User.ID
					t.Cleanup(func() {
						_ = c.DB.Exec(`DELETE FROM devices WHERE user_id = ?`, userID).Error
						_ = c.DB.Exec(`DELETE FROM users WHERE id = ?`, userID).Error
					})
				}
				exported, err := ex.Impl.ExportUserData(ctx, userID)
				if err != nil {
					t.Fatalf("导出器 %s 对空用户执行失败（每条导出语句都要能在真实表上执行）: %v", ex.Key, err)
				}
				if exported == nil {
					t.Fatalf("导出器 %s 的结果不应为 nil", ex.Key)
				}
			})
		}
	})

	t.Run("purge", func(t *testing.T) {
		for _, pg := range purgers {
			pg := pg
			t.Run(pg.Name, func(t *testing.T) {
				userID := idgen.NewID()
				for i := 1; i <= 2; i++ {
					if err := pg.Impl.PurgeUserData(ctx, userID); err != nil {
						t.Fatalf("清理器 %s 对空用户第 %d 遍执行失败（清理必须幂等）: %v", pg.Name, i, err)
					}
				}
			})
		}
	})
}

// accountdataLifecyclePairs 是导出 Key ↔ 清理 Name 的显式对应表：同一个
// 模块必须既出现在导出表、也出现在清理表——只导出不清理意味着注销后
// 数据残留，只清理不导出意味着用户拿不到自己的数据。两张表的构造只是
// 组装依赖、不发起任何查询，所以这张守卫不需要数据库、默认执行。
var accountdataLifecyclePairs = []struct{ ExportKey, PurgeName string }{
	{"account", "auth"},            // 账号资料 ↔ 用户行 / 设备行（硬删在终局复查单独一步）
	{"agents", "agents"},           // 智能体
	{"conversations", "chat"},      // 会话与消息
	{"knowledge", "knowledge"},     // 知识库
	{"memories", "memory"},         // 记忆
	{"skills", "skill"},            // 技能包
	{"notes", "note"},              // 笔记
	{"todos", "todo"},              // 待办
	{"voice_notes", "voicenote"},   // 速记
	{"finance", "finance"},         // 记账
	{"automations", "automation"},  // 自动化
	{"inbox", "notify"},            // 收件箱
	{"agent_tasks", "agenttask"},   // 自主任务
	{"tools", "tool"},              // 自定义工具
	{"mcp_servers", "mcp"},         // MCP 服务
	{"providers", "providers"},     // 服务渠道
	{"usage_logs", "usage_logs"},   // 用量记录
	{"usage_billing", "usagebill"}, // 对账记录
	{"shares", "share"},            // 分享链接
	{"files", "file"},              // 文件
	{"image_jobs", "imagegen"},     // 生图任务
	{"video_jobs", "videogen"},     // 生视频任务
}

// accountdataPurgeOnlyNames 是清理表里允许不出现在导出表的名字：redis
// 清的是限速桶与改密尝试桶（按 TTL 过期，没有可导出的内容），其余任何
// 新增的「只清理不导出」项都必须显式登记在这里并写明理由。
var accountdataPurgeOnlyNames = map[string]string{
	"redis": "限速桶与改密尝试桶按 TTL 过期，没有可导出的内容",
}

// TestAccountdataLifecycleTablesComplete 完整性守卫：导出表的 Key 集合与
// 清理表的 Name 集合必须与对应表完全相等（清理表额外允许
// accountdataPurgeOnlyNames）。以后新增模块漏配导出或清理的任何一边，
// 这条守卫都会失败——不需要数据库，默认执行。构造前后各重置一次单例：
// 构造取用 chat / 智能体 / auth 单例，不能让它们绑在守卫的最小容器上
// 拖累同包后面（或前面）的集成用例。
func TestAccountdataLifecycleTablesComplete(t *testing.T) {
	// 最小容器：只填两张表的构造路径会用到的字段（不连任何真实依赖），
	// 与 TestSharedChatServiceSameInstance 同一搭法。
	c := &app.Container{Logger: zerolog.Nop(), Cfg: &config.Config{}}
	resetAccountdataSingletons()
	t.Cleanup(resetAccountdataSingletons)
	exports := accountExporterTable(c)
	purgers := accountPurgerTable(c)
	if len(exports) == 0 || len(purgers) == 0 {
		t.Fatalf("两张表都不应为空：导出器 %d 项，清理器 %d 项", len(exports), len(purgers))
	}

	exportKeys := make(map[string]int, len(exports))
	for _, ex := range exports {
		exportKeys[ex.Key]++
	}
	purgeNames := make(map[string]int, len(purgers))
	for _, pg := range purgers {
		purgeNames[pg.Name]++
	}

	// 表内不允许重复项（重复会让同一模块被导出 / 清理两次，多半是复制行
	// 忘改名字）
	for k, n := range exportKeys {
		if n > 1 {
			t.Errorf("导出器表里 Key %q 出现了 %d 次", k, n)
		}
	}
	for n, cnt := range purgeNames {
		if cnt > 1 {
			t.Errorf("清理器表里 Name %q 出现了 %d 次", n, cnt)
		}
	}

	// 对应表逐项核对：一边缺配即报错，并从集合里划掉，剩下的就是漏配项
	for _, pair := range accountdataLifecyclePairs {
		if exportKeys[pair.ExportKey] == 0 {
			t.Errorf("对应表里的导出 Key %q 不在导出器表中（模块漏配导出？）", pair.ExportKey)
		}
		if purgeNames[pair.PurgeName] == 0 {
			t.Errorf("对应表里的清理 Name %q 不在清理器表中（模块漏配清理？注销后数据会残留）", pair.PurgeName)
		}
		delete(exportKeys, pair.ExportKey)
		delete(purgeNames, pair.PurgeName)
	}
	// 剩下的导出 Key：没有登记对应关系，新模块漏更新对应表
	for k := range exportKeys {
		t.Errorf("导出器表里的 Key %q 没有登记到 accountdataLifecyclePairs（导出了却不知道由谁清理）", k)
	}
	// 剩下的清理 Name：除显式豁免的 redis 外都是漏配
	for n := range purgeNames {
		if _, ok := accountdataPurgeOnlyNames[n]; ok {
			continue
		}
		t.Errorf("清理器表里的 Name %q 没有登记到 accountdataLifecyclePairs，也不在 accountdataPurgeOnlyNames 豁免表里（清理了却导不出来，或对应表漏更新）", n)
	}
}
