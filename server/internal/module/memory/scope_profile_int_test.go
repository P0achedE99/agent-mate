package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// realAgentGateway 用真实的 agents.Service 适配 memory.AgentGateway（与 registry 一致）。
type realAgentGateway struct{ inner *agents.Service }

func (g realAgentGateway) GetAgent(ctx context.Context, userID, agentID string) (*AgentMemoryInfo, error) {
	a, err := g.inner.Get(ctx, userID, agentID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	if a == nil {
		return nil, nil
	}
	return &AgentMemoryInfo{ID: a.ID, IsBuiltin: a.IsBuiltin, MemoryScope: a.MemoryScope}, nil
}

// TestIntMemoryScopeAndProfiles 真实 PostgreSQL 集成测试：覆盖 000038 约束、
// 跨池去重、isolated/global 召回与抽取、删除智能体后每日整理清池、显式记住/忘掉、
// 以及 user_profiles 的自动刷新与手动保护。
func TestIntMemoryScopeAndProfiles(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	userID := idgen.NewID()

	repo := NewRepo(db)
	agSvc := agents.NewService(agents.NewRepo(db), nil, nil, nopLogger())

	isoDTO, err := agSvc.Create(ctx, userID, agents.CreateRequest{
		Name:        "独立记忆测试助手",
		MemoryScope: agents.MemoryScopeIsolated,
	})
	if err != nil {
		t.Fatalf("创建 isolated 智能体失败: %v", err)
	}
	globDTO, err := agSvc.Create(ctx, userID, agents.CreateRequest{
		Name:        "全局记忆测试助手",
		MemoryScope: agents.MemoryScopeGlobal,
	})
	if err != nil {
		t.Fatalf("创建 global 智能体失败: %v", err)
	}

	// 不截断到秒：画像的 generated_at 与共享库里既有记忆的 updated_at 按
	// 全精度比较，截断会让同一秒内后写入的记忆永远「比画像新」，每轮整理
	// 都把那些用户重复选中调模型（全量跑时的偶发 +2 调用）。
	now := time.Now().UTC()
	emb := &fakeEmbedder{fixed: map[string]Vector{
		"常住城市是上海":   vec1024(1, 0),
		"常住城市是北京":   vec1024(0, 1),
		"我在哪个城市\n":  vec1024(0.7, 0.7),
		"我在哪个城市":    vec1024(0.7, 0.7),
		"上海":        vec1024(1, 0, 0),
		"北京":        vec1024(0, 1, 0),
		"喜欢简洁风格":    vec1024(0, 0, 1),
		"两池共有的同一句话": vec1024(0, 0.5, 0.5),
	}}
	profileModel := &capturingChatModel{
		fn: func(_ []llmtypes.Message) string {
			b, _ := json.Marshal(profileOutput{Content: "## 基本情况\n- 常住上海"})
			return string(b)
		},
	}
	svc := NewService(repo, nil, &fakeModels{embed: emb, chat: profileModel}, nil, nil, nopLogger())
	svc.SetAgentGateway(realAgentGateway{inner: agSvc})
	svc.now = func() time.Time { return now }

	// 1) 同内容允许同时存在于全局池与独立池，但在同一池内受 NULLS NOT DISTINCT 约束保护
	if _, err := svc.Create(ctx, userID, CreateMemoryRequest{Type: TypeProfile, Content: "两池共有的同一句话"}); err != nil {
		t.Fatalf("全局池写入失败: %v", err)
	}
	isoSame, err := svc.Create(ctx, userID, CreateMemoryRequest{Type: TypeProfile, Content: "两池共有的同一句话", AgentID: &isoDTO.ID})
	if err != nil || isoSame.Scope != MemoryScopeIsolated {
		t.Fatalf("独立池写入同内容应成功，err=%v dto=%+v", err, isoSame)
	}
	// 直接用 Repo.Create 往全局池插同哈希必须撞 23505
	dupGlobal := Memory{
		ID: idgen.NewID(), UserID: userID, Type: TypeProfile,
		Content: "两池共有的同一句话", ContentHash: ContentHash("两池共有的同一句话"),
		Importance: 0.8, Confidence: 1, MentionCount: 1, Status: StatusActive,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.Create(ctx, &dupGlobal); err == nil || !isUniqueViolation(err) {
		t.Fatalf("全局池重复插入应触发 23505，got %v", err)
	}

	// 2) 分别写入全局池与独立池的特色记忆，验证 Recall 严格按池隔离
	if _, err := svc.RememberExplicit(ctx, userID, globDTO.ID, "常住城市是上海"); err != nil {
		t.Fatalf("全局记住失败: %v", err)
	}
	if _, err := svc.RememberExplicit(ctx, userID, isoDTO.ID, "常住城市是北京"); err != nil {
		t.Fatalf("独立记住失败: %v", err)
	}
	recalledGlobal, err := svc.Recall(ctx, userID, globDTO.ID, "我在哪个城市", "", 5)
	if err != nil {
		t.Fatalf("全局召回失败: %v", err)
	}
	for _, r := range recalledGlobal {
		if r.Content == "常住城市是北京" {
			t.Fatalf("全局召回绝不应包含独立池记忆: %+v", recalledGlobal)
		}
	}
	recalledIso, err := svc.Recall(ctx, userID, isoDTO.ID, "我在哪个城市", "", 5)
	if err != nil {
		t.Fatalf("独立召回失败: %v", err)
	}
	for _, r := range recalledIso {
		if r.Content == "常住城市是上海" {
			t.Fatalf("独立召回绝不应包含全局池记忆: %+v", recalledIso)
		}
	}

	// 3) 每日整理自动生成画像（只刷新有变动的 auto 用户），手动修正后不再被覆盖
	if err := svc.RunDailyTidy(ctx); err != nil {
		t.Fatalf("每日整理失败: %v", err)
	}
	prof, err := svc.GetProfile(ctx, userID)
	if err != nil || prof.Source != ProfileSourceAuto || !strings.Contains(prof.Content, "上海") {
		t.Fatalf("自动生成画像失败: err=%v prof=%+v", err, prof)
	}
	callsAfterFirst := profileModel.calls
	// 无变动再跑一次：不应再调模型
	_ = svc.RunDailyTidy(ctx)
	if profileModel.calls != callsAfterFirst {
		t.Fatalf("记忆无变化时 ListUsersNeedingProfileRefresh 不应再选中该用户: %d vs %d", profileModel.calls, callsAfterFirst)
	}
	// 手动修正后新增全局记忆，每日整理仍不覆盖
	if _, err := svc.UpdateProfile(ctx, userID, "## 基本情况\n- 手动保留"); err != nil {
		t.Fatalf("手动修正失败: %v", err)
	}
	svc.now = func() time.Time { return now.Add(time.Minute) }
	if _, err := svc.Create(ctx, userID, CreateMemoryRequest{Type: TypePreference, Content: "喜欢简洁风格"}); err != nil {
		t.Fatalf("新增全局记忆失败: %v", err)
	}
	_ = svc.RunDailyTidy(ctx)
	profAfter, _ := svc.GetProfile(ctx, userID)
	if profAfter.Source != ProfileSourceManual || profAfter.Content != "## 基本情况\n- 手动保留" {
		t.Fatalf("手动画像不应被每日整理覆盖: %+v", profAfter)
	}

	// 4) 删除 isolated 智能体后，每日整理顺带清掉其独立池记忆，全局记忆不受影响
	if err := agSvc.Delete(ctx, userID, isoDTO.ID, false); err != nil {
		t.Fatalf("删除智能体失败: %v", err)
	}
	_ = svc.RunDailyTidy(ctx)
	isoRemains, err := repo.ListActive(ctx, userID, agentPool(&isoDTO.ID), 100)
	if err != nil || len(isoRemains) != 0 {
		t.Fatalf("已删智能体的独立池记忆应被清理，err=%v left=%d", err, len(isoRemains))
	}
	globRemains, err := repo.ListActive(ctx, userID, globalPool(), 100)
	if err != nil || len(globRemains) == 0 {
		t.Fatalf("全局池记忆应保持完整，err=%v count=%d", err, len(globRemains))
	}

	// 5) 显式忘掉：唯一匹配删掉「常住城市是上海」
	fRes, err := svc.ForgetByQuery(ctx, userID, "", "上海")
	if err != nil || fRes.Status != ForgetStatusDeleted || fRes.Deleted == nil || fRes.Deleted.Content != "常住城市是上海" {
		t.Fatalf("显式忘掉上海失败: err=%v res=%+v", err, fRes)
	}
}

// TestIntMigration000038Reversible 在独立临时库上验证迁移 000038 的 down 与重跑 up：
// 即使库里存在跨池同内容（全局池 + 独立池），down 也能先清理重复独立池行再完整
// 还原原唯一约束 uq_memories_user_content_hash，再跑 up 也能无错恢复。
func TestIntMigration000038Reversible(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 000038 可逆性测试")
	}
	adminDB, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	scratchName := "agentmate_test_m38_" + strings.ReplaceAll(idgen.NewID()[:8], "-", "")
	if err := adminDB.Exec("CREATE DATABASE " + scratchName).Error; err != nil {
		t.Fatalf("创建临时库失败: %v", err)
	}
	defer func() {
		_ = adminDB.Exec("DROP DATABASE IF EXISTS " + scratchName + " WITH (FORCE)")
	}()

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("解析 DSN 失败: %v", err)
	}
	u.Path = "/" + scratchName
	db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接临时库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("全量迁移失败: %v", err)
	}

	// 制造跨池重复数据：同一用户同一 content_hash 同时在全局池和独立池
	uid := idgen.NewID()
	aid := idgen.NewID()
	now := time.Now().UTC()
	hash := ContentHash("跨池重复内容")
	repo := NewRepo(db)
	if err := repo.Create(context.Background(), &Memory{
		ID: idgen.NewID(), UserID: uid, AgentID: nil, Type: TypeProfile,
		Content: "跨池重复内容", ContentHash: hash, Importance: 0.8, Confidence: 1,
		MentionCount: 1, Status: StatusActive, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("写入全局记忆失败: %v", err)
	}
	if err := repo.Create(context.Background(), &Memory{
		ID: idgen.NewID(), UserID: uid, AgentID: &aid, Type: TypeProfile,
		Content: "跨池重复内容", ContentHash: hash, Importance: 0.8, Confidence: 1,
		MentionCount: 1, Status: StatusActive, CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatalf("写入独立池同内容记忆失败: %v", err)
	}

	downSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "000038_memory_scope_profiles.down.sql"))
	if err != nil {
		t.Fatalf("读取 000038 down SQL 失败: %v", err)
	}
	upSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "000038_memory_scope_profiles.up.sql"))
	if err != nil {
		t.Fatalf("读取 000038 up SQL 失败: %v", err)
	}

	// 执行 down：必须能无错执行并还原 uq_memories_user_content_hash
	if _, err := sqlDB.Exec(string(downSQL)); err != nil {
		t.Fatalf("执行 000038 down SQL 失败: %v", err)
	}
	var cnt int64
	if err := db.Raw("SELECT count(*) FROM memories WHERE user_id = ?", uid).Scan(&cnt).Error; err != nil || cnt != 1 {
		t.Fatalf("down 清理跨池重复后应保留全局那 1 条，err=%v cnt=%d", err, cnt)
	}
	var uqCnt int64
	if err := db.Raw(`SELECT count(*) FROM pg_constraint WHERE conname = 'uq_memories_user_content_hash'`).Scan(&uqCnt).Error; err != nil || uqCnt != 1 {
		t.Fatalf("down 后应还原 uq_memories_user_content_hash，err=%v cnt=%d", err, uqCnt)
	}
	var tblCnt int64
	if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'user_profiles'`).Scan(&tblCnt).Error; err != nil || tblCnt != 0 {
		t.Fatalf("down 后 user_profiles 表应已删除，err=%v cnt=%d", err, tblCnt)
	}

	// 重跑 up：恢复完整结构
	if _, err := sqlDB.Exec(string(upSQL)); err != nil {
		t.Fatalf("重跑 000038 up SQL 失败: %v", err)
	}
	if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'user_profiles'`).Scan(&tblCnt).Error; err != nil || tblCnt != 1 {
		t.Fatalf("重跑 up 后 user_profiles 表应存在，err=%v cnt=%d", err, tblCnt)
	}
}
